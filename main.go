// Command diffguard reviews a git diff the way a human would sign off on
// AI-generated code: it groups every changed file by intent, flags risky
// patterns and behavior changes that shipped without a test, and prints a
// sign-off checklist a reviewer can actually work through.
//
// It is deliberately deterministic and local-only: no LLM, no network, no
// test execution. It reads a unified diff from stdin, a file (--diff), or
// `git diff` (--git), and exits non-zero when the review finds blocking
// issues, so it can gate a PR in CI the same way a reviewer would.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ---------------------------------------------------------------------------
// Severity
// ---------------------------------------------------------------------------

type severity int

const (
	sevOK severity = iota
	sevInfo
	sevWarn
	sevBlock
)

func (s severity) String() string {
	switch s {
	case sevBlock:
		return "BLOCK"
	case sevWarn:
		return "REVIEW"
	case sevInfo:
		return "NOTE"
	default:
		return "OK"
	}
}

func maxSev(a, b severity) severity {
	if a > b {
		return a
	}
	return b
}

// ---------------------------------------------------------------------------
// Model
// ---------------------------------------------------------------------------

// riskFlag is one finding on one file.
type riskFlag struct {
	Code     string   `json:"code"`
	Message  string   `json:"message"`
	Severity severity `json:"severity"`
	Line     int      `json:"line,omitempty"` // new-file line number, 0 if file-wide
}

type fileReview struct {
	Path      string     `json:"path"`
	OldPath   string     `json:"old_path,omitempty"`
	Status    string     `json:"status"` // added, modified, deleted, renamed
	Intent    string     `json:"intent"`
	Added     int        `json:"added"`
	Deleted   int        `json:"deleted"`
	IsTest    bool       `json:"is_test"`
	Generated bool       `json:"generated"`
	Behavior  bool       `json:"behavior_change"`
	Flags     []riskFlag `json:"flags"`
	Verdict   severity   `json:"verdict"`
}

type review struct {
	Files        []*fileReview `json:"files"`
	TotalAdded   int           `json:"total_added"`
	TotalDeleted int           `json:"total_deleted"`
	Verdict      severity      `json:"verdict"`
}

// ---------------------------------------------------------------------------
// Diff parsing
// ---------------------------------------------------------------------------

type diffFile struct {
	OldPath  string
	NewPath  string
	IsNew    bool
	IsDelete bool
	IsRename bool
	Added    []addedLine
	Deleted  int
}

type addedLine struct {
	Text string
	Num  int // line number in the new file
}

var (
	headerRe   = regexp.MustCompile(`^diff --git a/(.*) b/(.*)$`)
	hunkRe     = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,\d+)? @@`)
	newFileRe  = regexp.MustCompile(`^new file mode`)
	delFileRe  = regexp.MustCompile(`^deleted file mode`)
	renameFrom = regexp.MustCompile(`^rename from (.*)$`)
	renameTo   = regexp.MustCompile(`^rename to (.*)$`)
	binaryRe   = regexp.MustCompile(`^Binary files .* differ$`)
)

// parseDiff turns unified-diff text into per-file change records.
// Lines that are not part of any file header are ignored, so feeding it a
// `git log -p` stream or a pasted diff both work.
func parseDiff(r io.Reader) ([]*diffFile, error) {
	var files []*diffFile
	var cur *diffFile
	newLine := 0
	inHunk := false

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if m := headerRe.FindStringSubmatch(line); m != nil {
			cur = &diffFile{OldPath: m[1], NewPath: m[2]}
			files = append(files, cur)
			inHunk = false
			continue
		}
		if cur == nil {
			continue
		}
		switch {
		case newFileRe.MatchString(line):
			cur.IsNew = true
		case delFileRe.MatchString(line):
			cur.IsDelete = true
		case renameFrom.MatchString(line):
			cur.IsRename = true
			cur.OldPath = renameFrom.FindStringSubmatch(line)[1]
		case renameTo.MatchString(line):
			cur.NewPath = renameTo.FindStringSubmatch(line)[1]
		case binaryRe.MatchString(line):
			// Binary content: nothing to review line by line.
			inHunk = false
		case hunkRe.MatchString(line):
			n, _ := strconv.Atoi(hunkRe.FindStringSubmatch(line)[1])
			newLine = n
			inHunk = true
		case inHunk && strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
			cur.Added = append(cur.Added, addedLine{Text: line[1:], Num: newLine})
			newLine++
		case inHunk && strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
			cur.Deleted++
		case inHunk && strings.HasPrefix(line, " "):
			newLine++
		case inHunk && strings.HasPrefix(line, "\\"):
			// "\ No newline at end of file" — no line consumed.
		case strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ "):
			// File markers outside a git header; keep hunk state as-is.
		}
	}
	return files, sc.Err()
}

// ---------------------------------------------------------------------------
// Language / intent classification
// ---------------------------------------------------------------------------

func base(p string) string { return filepath.Base(p) }

func ext(p string) string { return strings.ToLower(filepath.Ext(p)) }

func isTestPath(p string) bool {
	b := base(p)
	lower := strings.ToLower(p)
	switch {
	case strings.HasSuffix(b, "_test.go"):
		return true
	case strings.HasPrefix(b, "test_") && (ext(p) == ".py" || ext(p) == ".rb"):
		return true
	case strings.HasSuffix(b, "_test.py") || strings.HasSuffix(b, "_test.rb"):
		return true
	case strings.HasSuffix(b, ".test.js") || strings.HasSuffix(b, ".test.ts") ||
		strings.HasSuffix(b, ".spec.js") || strings.HasSuffix(b, ".spec.ts") ||
		strings.HasSuffix(b, ".test.jsx") || strings.HasSuffix(b, ".test.tsx"):
		return true
	case strings.Contains(lower, "/test/") || strings.Contains(lower, "/tests/") ||
		strings.Contains(lower, "/__tests__/") || strings.HasPrefix(lower, "test/") ||
		strings.HasPrefix(lower, "tests/"):
		return true
	}
	return false
}

var dependencyFiles = map[string]bool{
	"go.mod": true, "go.sum": true, "package.json": true, "package-lock.json": true,
	"yarn.lock": true, "pnpm-lock.yaml": true, "Cargo.lock": true, "Cargo.toml": true,
	"Gemfile.lock": true, "Pipfile.lock": true, "poetry.lock": true,
	"requirements.txt": true, "requirements-dev.txt": true, "composer.lock": true,
}

var generatedMarkers = []string{
	"// Code generated", "DO NOT EDIT", "@generated", "auto-generated",
	"Generated by", "generated by protoc",
}

func isGeneratedPath(p string) bool {
	b := base(p)
	lower := strings.ToLower(p)
	switch {
	case strings.HasSuffix(b, ".min.js") || strings.HasSuffix(b, ".min.css"):
		return true
	case strings.HasSuffix(b, ".pb.go") || strings.HasSuffix(b, ".pb.cc") ||
		strings.HasSuffix(b, ".pb.py"):
		return true
	case strings.Contains(lower, "/vendor/") || strings.HasPrefix(lower, "vendor/"):
		return true
	case strings.HasSuffix(b, ".lock") || strings.HasSuffix(b, ".sum"):
		return true
	}
	return false
}

// classifyIntent assigns the review intent for a file, from its path and
// (for new files) its added content.
func classifyIntent(f *diffFile) string {
	p := f.NewPath
	if f.IsDelete {
		p = f.OldPath
	}
	b := base(p)
	lower := strings.ToLower(p)

	if isTestPath(p) {
		return "test"
	}
	if dependencyFiles[b] {
		return "dependency"
	}
	if isGeneratedPath(p) {
		return "generated"
	}
	for _, l := range f.Added {
		for _, m := range generatedMarkers {
			if strings.Contains(l.Text, m) {
				return "generated"
			}
		}
	}
	switch ext(p) {
	case ".md", ".rst", ".txt", ".adoc":
		return "docs"
	case ".yaml", ".yml", ".toml", ".ini", ".cfg", ".env":
		if strings.Contains(lower, ".github/workflows/") || strings.Contains(lower, "ci") {
			return "ci"
		}
		return "config"
	case ".json":
		if strings.Contains(lower, ".github/workflows/") {
			return "ci"
		}
		return "config"
	}
	switch b {
	case "Dockerfile", "docker-compose.yml", "docker-compose.yaml", "Makefile", "Justfile":
		return "infra"
	}
	if strings.HasSuffix(b, ".tf") || strings.HasSuffix(b, ".tfvars") {
		return "infra"
	}
	if strings.Contains(lower, ".github/workflows/") {
		return "ci"
	}
	if f.IsNew {
		return "new code"
	}
	if len(f.Added) == 0 && f.Deleted > 0 {
		return "cleanup"
	}
	return "behavior change"
}

// isSource reports whether a path is code that can carry behavior.
func isSource(p string) bool {
	switch ext(p) {
	case ".go", ".py", ".js", ".ts", ".jsx", ".tsx", ".rb", ".java", ".kt",
		".rs", ".c", ".cc", ".cpp", ".h", ".cs", ".php", ".sh", ".swift":
		return true
	}
	return false
}

var commentPrefixes = []string{"//", "#", "--", "/*", "*", "<!--"}

// behaviorLine reports whether an added line changes runtime behavior rather
// than being a comment, blank line, import, or package declaration.
func behaviorLine(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" {
		return false
	}
	for _, p := range commentPrefixes {
		if strings.HasPrefix(t, p) {
			return false
		}
	}
	// Imports, package/module declarations, and bare braces/brackets are
	// structure, not behavior.
	lower := strings.ToLower(t)
	for _, p := range []string{"import ", "from ", "package ", "export ", "use ", "#include"} {
		if strings.HasPrefix(lower, p) {
			return false
		}
	}
	if t == "}" || t == "{" || t == "};" || t == "]," || t == ")," || t == "});" {
		return false
	}
	return true
}

// ---------------------------------------------------------------------------
// Risk patterns
// ---------------------------------------------------------------------------

type pattern struct {
	Code    string
	Message string
	Sev     severity
	Re      *regexp.Regexp
}

func mustRe(s string) *regexp.Regexp { return regexp.MustCompile(s) }

var riskPatterns = []pattern{
	// Block: hardcoded secrets.
	{"hardcoded-secret", "hardcoded secret or credential in added code", sevBlock,
		mustRe(`(?i)(AKIA[0-9A-Z]{16}|ghp_[A-Za-z0-9]{20,}|gho_[A-Za-z0-9]{20,}|sk-[A-Za-z0-9]{20,}|xox[baprs]-[A-Za-z0-9-]{10,})`)},
	{"hardcoded-secret", "hardcoded secret or credential in added code", sevBlock,
		mustRe(`(?i)(password|passwd|api[_-]?key|secret|private[_-]?key)\s*[:=]\s*["'][^"'\s]{8,}["']`)},
	{"private-key", "private key material committed", sevBlock,
		mustRe(`-----BEGIN (RSA |EC |OPENSSH |DSA )?PRIVATE KEY-----`)},
	// Block: destructive operations.
	{"destructive-sql", "destructive SQL without a guard — verify scope before merging", sevBlock,
		mustRe(`(?i)\b(DROP\s+TABLE|DROP\s+DATABASE|TRUNCATE\s+TABLE)\b`)},
	{"destructive-delete", "DELETE without WHERE — deletes every row unless scoped", sevBlock,
		mustRe(`(?i)\bDELETE\s+FROM\s+\w+\s*(;|$)`)},
	{"destructive-rm", "recursive/forced delete in added code", sevBlock,
		mustRe(`rm\s+-rf\s|os\.RemoveAll|shutil\.rmtree|fs\.rm\([^)]*recursive`)},
	// Warn: shelling out, network, auth, SQL construction, swallowed errors.
	{"shell-exec", "shells out to an external command — check arguments are not user-controlled", sevWarn,
		mustRe(`os/exec|exec\.Command|subprocess\.|os\.system\(|os\.popen|child_process|Runtime\.exec|eval\(|shell\s*=\s*True`)},
	{"network-call", "new network call — check timeout, retry, and failure handling", sevWarn,
		mustRe(`http\.(Get|Post|Do|Client)|requests\.(get|post|put|delete)|fetch\(|axios\.|net\.Dial|socket\.|urlopen\(`)},
	{"auth-handling", "touches auth, tokens, or crypto — verify handling, not just presence", sevWarn,
		mustRe(`(?i)\b(password|passwd|api[_-]?key|secret|access[_-]?token|jwt|bcrypt|Authorization)\b`)},
	{"sql-concat", "SQL built by string concatenation — prefer parameters", sevWarn,
		mustRe(`(?i)(fmt\.Sprintf\([^)]*(SELECT|INSERT|UPDATE|DELETE)|"\s*\+\s*.*(SELECT|INSERT|UPDATE|DELETE)|f["'][^"']*(SELECT|INSERT|UPDATE|DELETE))`)},
	{"swallowed-error", "error swallowed or ignored — silent failures hide incidents", sevWarn,
		mustRe(`_ = \w+\(|except\s*:\s*pass|except\s+Exception\s*:\s*pass|catch\s*\([^)]*\)\s*\{\s*\}|//\s*ignore (the )?error`)},
	// Info: leftovers that make review harder.
	{"todo-left", "TODO/FIXME left in new code — track it or drop it", sevInfo,
		mustRe(`(?i)\b(TODO|FIXME|XXX|HACK)\b`)},
	{"debug-left", "debug print left in new code", sevInfo,
		mustRe(`fmt\.Println\(|console\.log\(|print\(.*debug|pdb\.set_trace|debugger;?`)},
}

// scanFile runs the risk patterns over a file's added lines.
func scanFile(f *diffFile) []riskFlag {
	var flags []riskFlag
	for _, l := range f.Added {
		for _, p := range riskPatterns {
			if p.Re.MatchString(l.Text) {
				flags = append(flags, riskFlag{Code: p.Code, Message: p.Message, Severity: p.Sev, Line: l.Num})
			}
		}
	}
	return flags
}

// ---------------------------------------------------------------------------
// Review assembly
// ---------------------------------------------------------------------------

type options struct {
	MaxAdditions int
	Ignore       []string
}

// testCovered reports whether a test file in the diff plausibly covers a
// source file: same directory and matching stem, or any test in the same
// directory (a package-level test run covers the package).
func testCovered(src string, testFiles map[string]bool) bool {
	dir := filepath.Dir(src)
	stem := strings.TrimSuffix(base(src), ext(src))
	for tf := range testFiles {
		if filepath.Dir(tf) != dir {
			continue
		}
		tb := base(tf)
		if strings.HasPrefix(tb, stem) || strings.HasPrefix(tb, "test_"+stem) ||
			strings.HasPrefix(tb, stem+"_test") {
			return true
		}
		// Any test in the same directory covers the package.
		if isTestPath(tf) {
			return true
		}
	}
	return false
}

func ignored(path string, patterns []string) bool {
	for _, pat := range patterns {
		if ok, _ := filepath.Match(pat, path); ok {
			return true
		}
		if ok, _ := filepath.Match(pat, base(path)); ok {
			return true
		}
	}
	return false
}

func buildReview(files []*diffFile, opts options) *review {
	rv := &review{}
	testFiles := map[string]bool{}
	for _, f := range files {
		if isTestPath(f.NewPath) {
			testFiles[f.NewPath] = true
		}
	}
	for _, f := range files {
		path := f.NewPath
		if f.IsDelete {
			path = f.OldPath
		}
		if ignored(path, opts.Ignore) {
			continue
		}
		fr := &fileReview{
			Path:    path,
			OldPath: f.OldPath,
			Added:   len(f.Added),
			Deleted: f.Deleted,
		}
		switch {
		case f.IsNew:
			fr.Status = "added"
		case f.IsDelete:
			fr.Status = "deleted"
		case f.IsRename:
			fr.Status = "renamed"
		default:
			fr.Status = "modified"
		}
		fr.IsTest = isTestPath(path)
		fr.Generated = isGeneratedPath(path)
		fr.Intent = classifyIntent(f)
		if fr.Generated && fr.Intent != "dependency" {
			fr.Intent = "generated"
		}
		rv.TotalAdded += fr.Added
		rv.TotalDeleted += fr.Deleted

		// Behavior: any added line that changes runtime behavior.
		if isSource(path) && !fr.IsTest && !fr.Generated {
			for _, l := range f.Added {
				if behaviorLine(l.Text) {
					fr.Behavior = true
					break
				}
			}
		}

		// Risk scan (skip generated and deleted files).
		if !fr.Generated && !f.IsDelete {
			fr.Flags = append(fr.Flags, scanFile(f)...)
		}

		// Untested behavior change.
		if fr.Behavior && !fr.IsTest && !testCovered(path, testFiles) {
			fr.Flags = append(fr.Flags, riskFlag{
				Code:     "untested-change",
				Message:  "behavior change with no test changed in this diff — add a test or note why none is needed",
				Severity: sevWarn,
			})
		}

		// Large additions need chunked review.
		if fr.Added > opts.MaxAdditions {
			fr.Flags = append(fr.Flags, riskFlag{
				Code:     "large-diff",
				Message:  fmt.Sprintf("%d added lines in one file — review in chunks, not one pass", fr.Added),
				Severity: sevWarn,
			})
		}

		// Verdict is the worst flag; generated files are informational.
		fr.Verdict = sevOK
		for _, fl := range fr.Flags {
			fr.Verdict = maxSev(fr.Verdict, fl.Severity)
		}
		if fr.Generated && fr.Verdict == sevOK {
			fr.Verdict = sevInfo
		}
		rv.Files = append(rv.Files, fr)
		rv.Verdict = maxSev(rv.Verdict, fr.Verdict)
	}
	sort.Slice(rv.Files, func(i, j int) bool {
		if rv.Files[i].Verdict != rv.Files[j].Verdict {
			return rv.Files[i].Verdict > rv.Files[j].Verdict
		}
		return rv.Files[i].Path < rv.Files[j].Path
	})
	return rv
}

// ---------------------------------------------------------------------------
// Output
// ---------------------------------------------------------------------------

func verdictWord(v severity) string {
	switch v {
	case sevBlock:
		return "BLOCK"
	case sevWarn:
		return "REVIEW"
	case sevInfo:
		return "NOTE"
	default:
		return "OK"
	}
}

func printText(w io.Writer, rv *review) {
	fmt.Fprintf(w, "diffguard review — %d file(s), +%d/-%d lines — verdict: %s\n\n",
		len(rv.Files), rv.TotalAdded, rv.TotalDeleted, verdictWord(rv.Verdict))
	// Group by intent, worst verdict first within each group.
	groups := map[string][]*fileReview{}
	var order []string
	for _, f := range rv.Files {
		if _, ok := groups[f.Intent]; !ok {
			order = append(order, f.Intent)
		}
		groups[f.Intent] = append(groups[f.Intent], f)
	}
	sort.Strings(order)
	for _, intent := range order {
		fmt.Fprintf(w, "## %s\n", intent)
		for _, f := range groups[intent] {
			fmt.Fprintf(w, "  [%s] %s  +%d/-%d", verdictWord(f.Verdict), f.Path, f.Added, f.Deleted)
			if f.Status != "modified" {
				fmt.Fprintf(w, " (%s)", f.Status)
			}
			fmt.Fprintln(w)
			for _, fl := range f.Flags {
				loc := ""
				if fl.Line > 0 {
					loc = fmt.Sprintf(" (line %d)", fl.Line)
				}
				fmt.Fprintf(w, "      - %s: %s%s\n", fl.Code, fl.Message, loc)
			}
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w, "Sign-off checklist:")
	if rv.Verdict == sevOK {
		fmt.Fprintln(w, "  [x] No blocking or review findings — safe to sign off.")
	} else {
		for _, f := range rv.Files {
			for _, fl := range f.Flags {
				if fl.Severity >= sevWarn {
					fmt.Fprintf(w, "  [ ] %s — %s: %s\n", f.Path, fl.Code, fl.Message)
				}
			}
		}
	}
}

func printMarkdown(w io.Writer, rv *review) {
	fmt.Fprintf(w, "# diffguard review\n\n**Verdict: %s** — %d file(s), +%d/-%d lines\n\n",
		verdictWord(rv.Verdict), len(rv.Files), rv.TotalAdded, rv.TotalDeleted)
	fmt.Fprintln(w, "## Files")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "| File | Intent | Verdict | +/− |")
	fmt.Fprintln(w, "| --- | --- | --- | --- |")
	for _, f := range rv.Files {
		fmt.Fprintf(w, "| %s | %s | %s | +%d/-%d |\n", f.Path, f.Intent, verdictWord(f.Verdict), f.Added, f.Deleted)
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "## Findings")
	fmt.Fprintln(w)
	any := false
	for _, f := range rv.Files {
		for _, fl := range f.Flags {
			any = true
			loc := ""
			if fl.Line > 0 {
				loc = fmt.Sprintf(" (line %d)", fl.Line)
			}
			fmt.Fprintf(w, "- **%s** `%s`: %s%s\n", verdictWord(fl.Severity), fl.Code, fl.Message, loc)
			_ = f
		}
	}
	if !any {
		fmt.Fprintln(w, "No findings.")
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "## Sign-off checklist")
	fmt.Fprintln(w)
	if rv.Verdict == sevOK {
		fmt.Fprintln(w, "- [x] No blocking or review findings — safe to sign off.")
	} else {
		for _, f := range rv.Files {
			for _, fl := range f.Flags {
				if fl.Severity >= sevWarn {
					fmt.Fprintf(w, "- [ ] %s — %s: %s\n", f.Path, fl.Code, fl.Message)
				}
			}
		}
	}
}

type jsonReview struct {
	Verdict      string        `json:"verdict"`
	TotalAdded   int           `json:"total_added"`
	TotalDeleted int           `json:"total_deleted"`
	Files        []*fileReview `json:"files"`
}

func printJSON(w io.Writer, rv *review) error {
	out := jsonReview{
		Verdict:      verdictWord(rv.Verdict),
		TotalAdded:   rv.TotalAdded,
		TotalDeleted: rv.TotalDeleted,
		Files:        rv.Files,
	}
	if out.Files == nil {
		out.Files = []*fileReview{}
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// ---------------------------------------------------------------------------
// Input
// ---------------------------------------------------------------------------

func readInput(diffPath string, useGit bool, repoDir string) ([]byte, error) {
	if useGit {
		cmd := exec.Command("git", "-C", repoDir, "diff", "--no-color")
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("git diff failed: %w", err)
		}
		return out.Bytes(), nil
	}
	if diffPath != "" {
		return os.ReadFile(diffPath)
	}
	return io.ReadAll(os.Stdin)
}

func parseFailOn(s string) (severity, error) {
	switch strings.ToLower(s) {
	case "block":
		return sevBlock, nil
	case "review", "warn":
		return sevWarn, nil
	case "never", "none":
		return severity(99), nil // never fail
	default:
		return sevOK, fmt.Errorf("unknown --fail-on value %q (want block, review, or never)", s)
	}
}

func run(args []string) int {
	fs := flag.NewFlagSet("diffguard", flag.ContinueOnError)
	diffPath := fs.String("diff", "", "unified diff file to review (default: stdin)")
	useGit := fs.Bool("git", false, "review `git diff` in --repo (default: current directory)")
	repoDir := fs.String("repo", ".", "repository directory for --git")
	asJSON := fs.Bool("json", false, "emit JSON instead of the human report")
	asMD := fs.Bool("markdown", false, "emit a Markdown sign-off checklist")
	failOn := fs.String("fail-on", "block", "minimum severity that fails the run: block, review, never")
	maxAdd := fs.Int("max-additions", 500, "added lines in one file above which review-in-chunks is flagged")
	ignore := fs.String("ignore", "", "comma-separated file globs to skip (e.g. \"*.gen.go,vendor/*\")")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	threshold, err := parseFailOn(*failOn)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	raw, err := readInput(*diffPath, *useGit, *repoDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	files, err := parseDiff(bytes.NewReader(raw))
	if err != nil {
		fmt.Fprintln(os.Stderr, "parse error:", err)
		return 2
	}
	var ign []string
	if *ignore != "" {
		for _, p := range strings.Split(*ignore, ",") {
			if p = strings.TrimSpace(p); p != "" {
				ign = append(ign, p)
			}
		}
	}
	rv := buildReview(files, options{MaxAdditions: *maxAdd, Ignore: ign})
	switch {
	case *asJSON:
		if err := printJSON(os.Stdout, rv); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	case *asMD:
		printMarkdown(os.Stdout, rv)
	default:
		printText(os.Stdout, rv)
	}
	if rv.Verdict >= threshold {
		return 1
	}
	return 0
}

func main() {
	os.Exit(run(os.Args[1:]))
}
