package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const sampleDiff = `diff --git a/pkg/auth/auth.go b/pkg/auth/auth.go
index 1111111..2222222 100644
--- a/pkg/auth/auth.go
+++ b/pkg/auth/auth.go
@@ -10,6 +10,9 @@ func Login(u string) error {
 	if u == "" {
 		return errEmpty
 	}
+	token := "sk-test1234567890abcdef"
+	resp, err := http.Get("https://example.com/verify?token=" + token)
+	_ = resp
 	return nil
 }
diff --git a/pkg/auth/auth_test.go b/pkg/auth/auth_test.go
new file mode 100644
index 0000000..3333333
--- /dev/null
+++ b/pkg/auth/auth_test.go
@@ -0,0 +1,5 @@
+package auth
+
+func TestLogin(t *testing.T) {
+	// TODO: fill in
+}
diff --git a/go.mod b/go.mod
index 4444444..5555555 100644
--- a/go.mod
+++ b/go.mod
@@ -1,3 +1,4 @@
 module example.com/x
+
 go 1.23
diff --git a/README.md b/README.md
index 6666666..7777777 100644
--- a/README.md
+++ b/README.md
@@ -1,2 +1,3 @@
 # x
+New docs line.
`

func parse(t *testing.T, s string) []*diffFile {
	t.Helper()
	files, err := parseDiff(strings.NewReader(s))
	if err != nil {
		t.Fatalf("parseDiff: %v", err)
	}
	return files
}

func reviewOf(t *testing.T, s string) *review {
	t.Helper()
	return buildReview(parse(t, s), options{MaxAdditions: 500})
}

func findFile(rv *review, path string) *fileReview {
	for _, f := range rv.Files {
		if f.Path == path {
			return f
		}
	}
	return nil
}

func hasFlag(f *fileReview, code string) bool {
	for _, fl := range f.Flags {
		if fl.Code == code {
			return true
		}
	}
	return false
}

func TestParseCountsFilesAndLines(t *testing.T) {
	files := parse(t, sampleDiff)
	if len(files) != 4 {
		t.Fatalf("got %d files, want 4", len(files))
	}
	auth := files[0]
	if auth.NewPath != "pkg/auth/auth.go" {
		t.Fatalf("path = %q", auth.NewPath)
	}
	if len(auth.Added) != 3 {
		t.Fatalf("added lines = %d, want 3", len(auth.Added))
	}
	if auth.Deleted != 0 {
		t.Fatalf("deleted = %d, want 0", auth.Deleted)
	}
}

func TestParseNewFile(t *testing.T) {
	files := parse(t, sampleDiff)
	if !files[1].IsNew {
		t.Fatal("auth_test.go should be marked new")
	}
}

func TestIntentClassification(t *testing.T) {
	rv := reviewOf(t, sampleDiff)
	cases := map[string]string{
		"pkg/auth/auth.go":      "behavior change",
		"pkg/auth/auth_test.go": "test",
		"go.mod":                "dependency",
		"README.md":             "docs",
	}
	for path, want := range cases {
		f := findFile(rv, path)
		if f == nil {
			t.Fatalf("missing file %s", path)
		}
		if f.Intent != want {
			t.Errorf("%s intent = %q, want %q", path, f.Intent, want)
		}
	}
}

func TestHardcodedSecretBlocks(t *testing.T) {
	rv := reviewOf(t, sampleDiff)
	f := findFile(rv, "pkg/auth/auth.go")
	if !hasFlag(f, "hardcoded-secret") {
		t.Error("expected hardcoded-secret flag")
	}
	if f.Verdict != sevBlock {
		t.Errorf("verdict = %v, want BLOCK", f.Verdict)
	}
	if rv.Verdict != sevBlock {
		t.Errorf("overall verdict = %v, want BLOCK", rv.Verdict)
	}
}

func TestNetworkCallWarns(t *testing.T) {
	rv := reviewOf(t, sampleDiff)
	f := findFile(rv, "pkg/auth/auth.go")
	if !hasFlag(f, "network-call") {
		t.Error("expected network-call flag")
	}
}

func TestTestFileCoversBehaviorChange(t *testing.T) {
	// auth_test.go is in the same diff, so auth.go is covered.
	rv := reviewOf(t, sampleDiff)
	f := findFile(rv, "pkg/auth/auth.go")
	if hasFlag(f, "untested-change") {
		t.Error("auth.go should be covered by auth_test.go in the same diff")
	}
}

func TestUntestedChangeFlagged(t *testing.T) {
	diff := "diff --git a/pkg/db/db.go b/pkg/db/db.go\n" +
		"--- a/pkg/db/db.go\n+++ b/pkg/db/db.go\n" +
		"@@ -1,2 +1,4 @@\n func Open() {\n+    rows, err := db.Query(\"SELECT * FROM users\")\n+    _ = rows\n }\n"
	rv := reviewOf(t, diff)
	f := findFile(rv, "pkg/db/db.go")
	if f == nil {
		t.Fatal("missing db.go")
	}
	if !f.Behavior {
		t.Error("expected behavior change")
	}
	if !hasFlag(f, "untested-change") {
		t.Error("expected untested-change flag")
	}
	if f.Verdict != sevWarn {
		t.Errorf("verdict = %v, want REVIEW", f.Verdict)
	}
}

func TestDestructiveSQLBlocks(t *testing.T) {
	diff := "diff --git a/migrate.sql b/migrate.sql\n" +
		"--- a/migrate.sql\n+++ b/migrate.sql\n" +
		"@@ -1,1 +1,2 @@\n SELECT 1;\n+DROP TABLE users;\n"
	rv := reviewOf(t, diff)
	f := findFile(rv, "migrate.sql")
	if !hasFlag(f, "destructive-sql") {
		t.Error("expected destructive-sql flag")
	}
	if f.Verdict != sevBlock {
		t.Errorf("verdict = %v, want BLOCK", f.Verdict)
	}
}

func TestDeleteWithoutWhereBlocks(t *testing.T) {
	diff := "diff --git a/cleanup.sql b/cleanup.sql\n" +
		"--- a/cleanup.sql\n+++ b/cleanup.sql\n" +
		"@@ -1,1 +1,2 @@\n SELECT 1;\n+DELETE FROM sessions;\n"
	rv := reviewOf(t, diff)
	if !hasFlag(findFile(rv, "cleanup.sql"), "destructive-delete") {
		t.Error("expected destructive-delete flag")
	}
}

func TestShellExecAndSwallowedError(t *testing.T) {
	diff := "diff --git a/tools/run.py b/tools/run.py\n" +
		"--- a/tools/run.py\n+++ b/tools/run.py\n" +
		"@@ -1,2 +1,5 @@\n import os\n+subprocess.run(cmd, shell=True)\n+try:\n+    do_thing()\n+except: pass\n"
	rv := reviewOf(t, diff)
	f := findFile(rv, "tools/run.py")
	if !hasFlag(f, "shell-exec") {
		t.Error("expected shell-exec flag")
	}
	if !hasFlag(f, "swallowed-error") {
		t.Error("expected swallowed-error flag")
	}
}

func TestGeneratedFileIsInformational(t *testing.T) {
	diff := "diff --git a/api/api.pb.go b/api/api.pb.go\n" +
		"--- a/api/api.pb.go\n+++ b/api/api.pb.go\n" +
		"@@ -1,1 +1,3 @@\n package api\n+// Code generated by protoc. DO NOT EDIT.\n+func Register() {}\n"
	rv := reviewOf(t, diff)
	f := findFile(rv, "api/api.pb.go")
	if f.Intent != "generated" {
		t.Errorf("intent = %q, want generated", f.Intent)
	}
	if f.Verdict != sevInfo {
		t.Errorf("verdict = %v, want NOTE (informational)", f.Verdict)
	}
}

func TestLargeAdditionFlagged(t *testing.T) {
	var b strings.Builder
	b.WriteString("diff --git a/big.go b/big.go\n--- a/big.go\n+++ b/big.go\n@@ -1,1 +1,10 @@\n package big\n")
	for i := 0; i < 12; i++ {
		b.WriteString("+x := 1\n")
	}
	rv := buildReview(parse(t, b.String()), options{MaxAdditions: 10})
	f := findFile(rv, "big.go")
	if !hasFlag(f, "large-diff") {
		t.Error("expected large-diff flag")
	}
}

func TestEmptyDiffIsOK(t *testing.T) {
	rv := reviewOf(t, "")
	if len(rv.Files) != 0 {
		t.Fatalf("got %d files, want 0", len(rv.Files))
	}
	if rv.Verdict != sevOK {
		t.Errorf("verdict = %v, want OK", rv.Verdict)
	}
}

func TestIgnoreGlobsSkipFiles(t *testing.T) {
	rv := buildReview(parse(t, sampleDiff), options{MaxAdditions: 500, Ignore: []string{"*.md", "go.mod"}})
	if findFile(rv, "README.md") != nil || findFile(rv, "go.mod") != nil {
		t.Error("ignored files should be skipped")
	}
	if findFile(rv, "pkg/auth/auth.go") == nil {
		t.Error("auth.go should remain")
	}
}

func TestRenameParsed(t *testing.T) {
	diff := "diff --git a/old.go b/new.go\n" +
		"similarity index 90%\nrename from old.go\nrename to new.go\n" +
		"--- a/old.go\n+++ b/new.go\n" +
		"@@ -1,2 +1,2 @@\n func A() {}\n-func B() {}\n+func C() {}\n"
	files := parse(t, diff)
	if !files[0].IsRename || files[0].OldPath != "old.go" || files[0].NewPath != "new.go" {
		t.Fatalf("rename not parsed: %+v", files[0])
	}
}

func TestJSONOutputShape(t *testing.T) {
	rv := reviewOf(t, sampleDiff)
	var buf bytes.Buffer
	if err := printJSON(&buf, rv); err != nil {
		t.Fatal(err)
	}
	var out jsonReview
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if out.Verdict != "BLOCK" {
		t.Errorf("verdict = %q, want BLOCK", out.Verdict)
	}
	if len(out.Files) != 4 {
		t.Errorf("files = %d, want 4", len(out.Files))
	}
}

func TestMarkdownChecklist(t *testing.T) {
	rv := reviewOf(t, sampleDiff)
	var buf bytes.Buffer
	printMarkdown(&buf, rv)
	s := buf.String()
	if !strings.Contains(s, "# diffguard review") {
		t.Error("missing markdown heading")
	}
	if !strings.Contains(s, "- [ ] pkg/auth/auth.go") {
		t.Error("missing unchecked checklist item for the blocking file")
	}
}

func TestTextChecklistWhenClean(t *testing.T) {
	rv := reviewOf(t, "")
	var buf bytes.Buffer
	printText(&buf, rv)
	if !strings.Contains(buf.String(), "safe to sign off") {
		t.Error("clean review should say it is safe to sign off")
	}
}

func TestFailOnMapping(t *testing.T) {
	// BLOCK verdict: fails on "block" and "review", passes on "never".
	if code := runWith(t, []string{"--diff", writeTempDiff(t, sampleDiff), "--fail-on", "block"}); code != 1 {
		t.Errorf("block fail-on exit = %d, want 1", code)
	}
	if code := runWith(t, []string{"--diff", writeTempDiff(t, sampleDiff), "--fail-on", "never"}); code != 0 {
		t.Errorf("never fail-on exit = %d, want 0", code)
	}
	if code := runWith(t, []string{"--diff", writeTempDiff(t, ""), "--fail-on", "review"}); code != 0 {
		t.Errorf("empty diff exit = %d, want 0", code)
	}
}

func writeTempDiff(t *testing.T, s string) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "*.diff")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
	f.Close()
	return f.Name()
}

// runWith captures stdout/stderr while running the CLI in-process.
func runWith(t *testing.T, args []string) int {
	t.Helper()
	old := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	code := run(args)
	w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	buf.ReadFrom(r)
	_ = buf
	return code
}

func TestGitModeReadsRealRepo(t *testing.T) {
	dir := t.TempDir()
	runCmd := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runCmd("init", "-q")
	runCmd("config", "user.email", "test@example.com")
	runCmd("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n\nfunc A() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runCmd("add", ".")
	runCmd("commit", "-qm", "init")
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n\nfunc A() {}\n\nfunc B() {\n\tpanic(\"boom\")\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code := runWith(t, []string{"--git", "--repo", dir, "--fail-on", "never"})
	if code != 0 {
		t.Fatalf("--git run exit = %d, want 0", code)
	}
	// Re-run and capture the report text to confirm the file was reviewed.
	old := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	_ = run([]string{"--git", "--repo", dir, "--fail-on", "never"})
	w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	buf.ReadFrom(r)
	if !strings.Contains(buf.String(), "a.go") {
		t.Errorf("git-mode report should mention a.go, got:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "untested-change") {
		t.Errorf("git-mode report should flag untested change, got:\n%s", buf.String())
	}
}
