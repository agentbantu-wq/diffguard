# diffguard

Review a git diff the way a human would sign off on AI-generated code.

`diffguard` groups every changed file by intent, flags risky patterns and
behavior changes that shipped without a test, and prints a sign-off
checklist a reviewer can actually work through. It exists because the
volume problem with AI-generated code is not writing it — it is reading,
verifying, and signing off on 2,000 lines an hour.

It is deterministic and local-only: no LLM, no network, no test execution.

## Install

```sh
go install github.com/agentbantu-wq/diffguard@latest
```

Or build from source:

```sh
git clone https://github.com/agentbantu-wq/diffguard
cd diffguard
go build -o diffguard .
```

## Usage

```sh
# Review the working tree diff
git diff | diffguard

# Or let diffguard run git diff itself
diffguard --git

# Review a saved diff
diffguard --diff pr-123.diff

# Markdown sign-off checklist (paste it into the PR)
diffguard --diff pr-123.diff --markdown

# Machine-readable output for CI
diffguard --git --json
```

Exit codes: `0` clean (or below the fail threshold), `1` the review
verdict meets `--fail-on` (default `block`), `2` usage/input error.

```sh
# Fail the build on any review-level finding, not just blocking ones
diffguard --git --fail-on review

# Never fail; report only
diffguard --git --fail-on never

# Skip generated files and vendor trees
diffguard --git --ignore "*.gen.go,vendor/*"

# Flag single-file additions above 200 lines as needing chunked review
diffguard --git --max-additions 200
```

## What it checks

**Intent grouping** — each file is classified as new code, behavior
change, test, config, dependency, docs, generated, infra, CI, or cleanup,
so the reviewer sees the shape of the change before the details.

**Risk patterns on added lines:**

| Code | Severity | What it catches |
| --- | --- | --- |
| `hardcoded-secret` | BLOCK | AWS keys, GitHub tokens, `sk-` keys, `password = "..."` literals |
| `private-key` | BLOCK | PEM private key material |
| `destructive-sql` | BLOCK | `DROP TABLE`, `DROP DATABASE`, `TRUNCATE TABLE` |
| `destructive-delete` | BLOCK | `DELETE FROM x;` with no `WHERE` |
| `destructive-rm` | BLOCK | `rm -rf`, `os.RemoveAll`, `shutil.rmtree` |
| `shell-exec` | REVIEW | `exec.Command`, `subprocess`, `os.system`, `eval` |
| `network-call` | REVIEW | new HTTP/socket calls — check timeouts and retries |
| `auth-handling` | REVIEW | touches passwords, tokens, JWT, crypto |
| `sql-concat` | REVIEW | SQL built by string concatenation |
| `swallowed-error` | REVIEW | `_ = call()`, `except: pass`, empty `catch {}` |
| `todo-left` | NOTE | TODO/FIXME left in new code |
| `debug-left` | NOTE | stray `fmt.Println` / `console.log` / `pdb` |

**Untested behavior change** — a source file with behavior-changing added
lines and no test file changed in the same diff (same package/directory)
is flagged REVIEW. Changing the test in the same PR clears it.

**Large additions** — a file with more than `--max-additions` added lines
(default 500) is flagged for chunked review.

## Example

```sh
$ diffguard --diff examples/demo.diff --fail-on never
diffguard review — 4 file(s), +16/-0 lines — verdict: BLOCK

## behavior change
  [BLOCK] internal/billing/invoice.go  +9/-0
      - hardcoded-secret: <redacted>
      - shell-exec: shells out to an external command — check arguments are not user-controlled (line 17)
      - network-call: new network call — check timeout, retry, and failure handling (line 21)

## config
  [OK] deploy/values.yaml  +1/-0

## dependency
  [OK] go.mod  +1/-0

## test
  [OK] internal/billing/invoice_test.go  +5/-0 (added)

Sign-off checklist:
  [ ] internal/billing/invoice.go — hardcoded-secret: <redacted>
  ...
```

## Why this exists

Built from Hacker News demand: the Nov 17, 2026 analysis of 4,400 HN
posts (Aug 19 – Nov 17, 2026) ranked "Reviewing and verifying
AI-generated code" #8 of the 10 tools people most want built, and the
Ask HN thread ["How do you read, sign off, verify, manage the volume of
generated slop?"](https://news.ycombinator.com/item?id=49831618) is the
same question teams are asking everywhere: the bottleneck moved from
writing code to verifying it. `diffguard` is the deterministic,
reviewable half of that answer — it does not explain code, it tells you
exactly where to look before you sign.

## License

MIT — see [LICENSE](LICENSE).

## Citation

If you use diffguard in your work, please cite it using the metadata in [CITATION.cff](CITATION.cff) — GitHub's "Cite this repository" button uses the same file. Author: Shiva Sampathi.

## Related tools

Part of a small set of deterministic, local-first reliability tools by the same author:

- [testpick](https://github.com/agentbantu-wq/testpick) — run only the tests your change can actually affect (CI test selection by import graph)
- [code-relay](https://github.com/agentbantu-wq/code-relay) — AI SRE reliability reviewer for code changes (error budgets, SLO and paging risk)
- [promptlint](https://github.com/agentbantu-wq/promptlint) — scan a repo for hidden instructions aimed at AI agents
