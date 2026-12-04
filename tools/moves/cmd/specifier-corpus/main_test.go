package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

func runCLI(stdin string, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run(args, strings.NewReader(stdin), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestCompare(t *testing.T) {
	dir := t.TempDir()
	const commit = "0123456789abcdef0123456789abcdef01234567"

	writeFile := func(name, content string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	baseLines := strings.Join([]string{
		`{"set":"a","commit":"` + commit + `","path":"src/a.ts","start":18,"end":24,"form":"import","text":"\"./b\""}`,
		`{"set":"a","commit":"` + commit + `","path":"src/a.ts","start":40,"end":46,"form":"import-call","text":"\"./c\""}`,
		`{"set":"a","commit":"` + commit + `","path":"src/d.ts","start":7,"end":13,"form":"export","text":"\"./e\""}`,
	}, "\n") + "\n"

	tsPath := writeFile("ts.jsonl", baseLines)

	t.Run("equal lists exit 0", func(t *testing.T) {
		scanPath := writeFile("equal.jsonl", baseLines)
		code, stdout, stderr := runCLI("", "compare", scanPath, tsPath)
		if code != 0 {
			t.Fatalf("code = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		if strings.Contains(stdout, "differs:") {
			t.Errorf("unexpected differs line:\n%s", stdout)
		}
		if !strings.Contains(stdout, "files (a): 2\n") || !strings.Contains(stdout, "specifiers: 3\n") {
			t.Errorf("unexpected counts:\n%s", stdout)
		}
	})

	t.Run("one entry fewer exits 1 with differs", func(t *testing.T) {
		fewer := strings.Join([]string{
			`{"set":"a","commit":"` + commit + `","path":"src/a.ts","start":18,"end":24,"form":"import","text":"\"./b\""}`,
			`{"set":"a","commit":"` + commit + `","path":"src/d.ts","start":7,"end":13,"form":"export","text":"\"./e\""}`,
		}, "\n") + "\n"
		scanPath := writeFile("fewer.jsonl", fewer)
		code, stdout, stderr := runCLI("", "compare", scanPath, tsPath)
		if code != 1 {
			t.Fatalf("code = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		wantDiff := "differs: a " + commit + " src/a.ts"
		if !strings.Contains(stdout, wantDiff) {
			t.Errorf("stdout missing %q:\n%s", wantDiff, stdout)
		}
	})

	t.Run("other byte range exits 1 with differs", func(t *testing.T) {
		otherRange := strings.Join([]string{
			`{"set":"a","commit":"` + commit + `","path":"src/a.ts","start":18,"end":25,"form":"import","text":"\"./b\""}`,
			`{"set":"a","commit":"` + commit + `","path":"src/a.ts","start":40,"end":46,"form":"import-call","text":"\"./c\""}`,
			`{"set":"a","commit":"` + commit + `","path":"src/d.ts","start":7,"end":13,"form":"export","text":"\"./e\""}`,
		}, "\n") + "\n"
		scanPath := writeFile("range.jsonl", otherRange)
		code, stdout, stderr := runCLI("", "compare", scanPath, tsPath)
		if code != 1 {
			t.Fatalf("code = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		wantDiff := "differs: a " + commit + " src/a.ts"
		if !strings.Contains(stdout, wantDiff) {
			t.Errorf("stdout missing %q:\n%s", wantDiff, stdout)
		}
	})

	t.Run("other form exits 1 with differs", func(t *testing.T) {
		otherForm := strings.Join([]string{
			`{"set":"a","commit":"` + commit + `","path":"src/a.ts","start":18,"end":24,"form":"import","text":"\"./b\""}`,
			`{"set":"a","commit":"` + commit + `","path":"src/a.ts","start":40,"end":46,"form":"import-type","text":"\"./c\""}`,
			`{"set":"a","commit":"` + commit + `","path":"src/d.ts","start":7,"end":13,"form":"export","text":"\"./e\""}`,
		}, "\n") + "\n"
		scanPath := writeFile("form.jsonl", otherForm)
		code, stdout, stderr := runCLI("", "compare", scanPath, tsPath)
		if code != 1 {
			t.Fatalf("code = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		wantDiff := "differs: a " + commit + " src/a.ts"
		if !strings.Contains(stdout, wantDiff) {
			t.Errorf("stdout missing %q:\n%s", wantDiff, stdout)
		}
	})

	t.Run("scanner refusal exits 1 with differs", func(t *testing.T) {
		refused := `{"set":"a","commit":"` + commit + `","path":"src/bad.ts","refused":"unterminated string literal starting at line 3"}` + "\n"
		scanPath := writeFile("refused.jsonl", refused)
		emptyTS := writeFile("empty.jsonl", "")
		code, stdout, stderr := runCLI("", "compare", scanPath, emptyTS)
		if code != 1 {
			t.Fatalf("code = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		wantDiff := "differs: a " + commit + " src/bad.ts"
		if !strings.Contains(stdout, wantDiff) {
			t.Errorf("stdout missing %q:\n%s", wantDiff, stdout)
		}
	})

	t.Run("empty lists exit 1 with UNKNOWN", func(t *testing.T) {
		scanPath := writeFile("none-scanner.jsonl", "")
		noneTS := writeFile("none-typescript.jsonl", "")
		code, stdout, stderr := runCLI("", "compare", scanPath, noneTS)
		if code != 1 {
			t.Fatalf("code = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		if !strings.Contains(stdout, "files (a): 0\nfiles (b): 0\nspecifiers: 0\nUNKNOWN: ") {
			t.Errorf("stdout has no UNKNOWN line after the zero counts:\n%s", stdout)
		}
	})

	t.Run("files with no specifier exit 1 with UNKNOWN", func(t *testing.T) {
		scanPath := writeFile("nospec-scanner.jsonl", `{"set":"a","commit":"`+commit+`","path":"src/bad.ts","refused":"unterminated string literal starting at line 3"}`+"\n")
		noSpecTS := writeFile("nospec-typescript.jsonl", `{"set":"a","commit":"`+commit+`","path":"src/bad.ts","diagnostic":"Unterminated string literal."}`+"\n")
		code, stdout, stderr := runCLI("", "compare", scanPath, noSpecTS)
		if code != 1 {
			t.Fatalf("code = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		if !strings.Contains(stdout, "files (a): 1\nfiles (b): 0\nspecifiers: 0\nUNKNOWN: ") {
			t.Errorf("stdout has no UNKNOWN line after the counts of one file and no specifier:\n%s", stdout)
		}
	})

	t.Run("usage error exits 2", func(t *testing.T) {
		code, _, _ := runCLI("", "compare", tsPath)
		if code != 2 {
			t.Fatalf("code = %d, want 2", code)
		}
	})
}

func TestList(t *testing.T) {
	testrepo.Isolate(t)

	writePRs := func(t *testing.T, lines ...string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "prs.tsv")
		content := ""
		if len(lines) > 0 {
			content = strings.Join(lines, "\n") + "\n"
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("set (a) skips symlink x.ts and .css file", func(t *testing.T) {
		dir := testrepo.Init(t, map[string]string{
			"src/a.ts":      "export const a = 1;\n",
			"src/b.tsx":     "export const b = <div/>;\n",
			"src/c.mts":     "export const c = 1;\n",
			"src/d.cts":     "export const d = 1;\n",
			"src/e.js":      "export const e = 1;\n",
			"src/f.jsx":     "export const f = <div/>;\n",
			"src/g.mjs":     "export const g = 1;\n",
			"src/h.cjs":     "module.exports = 1;\n",
			"src/style.css": ".a { color: red; }\n",
		})
		// Add a symbolic link named x.ts (mode 120000).
		if err := os.Symlink("a.ts", filepath.Join(dir, "src/x.ts")); err != nil {
			t.Fatal(err)
		}
		testrepo.Git(t, dir, "add", "src/x.ts")
		testrepo.Git(t, dir, "commit", "-q", "--no-verify", "-m", "add symlink")
		head := testrepo.Git(t, dir, "rev-parse", "HEAD")

		prFile := writePRs(t)
		code, stdout, stderr := runCLI("", "list", "-C", dir, "--head", head, "--pull-requests", prFile)
		if code != 0 {
			t.Fatalf("code = %d, want 0\nstderr:\n%s", code, stderr)
		}
		got := strings.Split(strings.TrimSpace(stdout), "\n")
		if len(got) != 8 {
			t.Fatalf("got %d lines, want 8:\n%s", len(got), stdout)
		}
		if strings.Contains(stdout, "src/x.ts") {
			t.Errorf("symlink src/x.ts must not be listed:\n%s", stdout)
		}
		if strings.Contains(stdout, "src/style.css") {
			t.Errorf("css file must not be listed:\n%s", stdout)
		}
		for _, line := range got {
			if !strings.HasPrefix(line, "a\t"+head+"\tsrc/") {
				t.Errorf("unexpected line %q", line)
			}
		}
	})

	t.Run("set (b) empty diff, stacked base, deleted file, and outside trees", func(t *testing.T) {
		dir := testrepo.Init(t, map[string]string{
			"packages/dispatch/base.ts": "export const base = 1;\n",
			"packages/dispatch/del.ts":  "export const del = 1;\n",
		})
		mainCommit := testrepo.Git(t, dir, "rev-parse", "HEAD")

		// PR 101: no changed paths (empty commit).
		testrepo.Git(t, dir, "checkout", "-q", "-b", "pr101", mainCommit)
		pr101Head := testrepo.Commit(t, dir, nil, nil, "empty commit")

		// PR 102 (parent branch): changes parent.ts under packages/dispatch.
		testrepo.Git(t, dir, "checkout", "-q", "-b", "pr102", mainCommit)
		pr102Head := testrepo.Commit(t, dir, map[string]string{
			"packages/dispatch/parent.ts": "export const parent = 1;\n",
		}, nil, "parent change")

		// PR 103 (stacked on PR 102): adds child.ts under packages/dispatch, deletes del.ts,
		// adds a file outside the five trees, and adds a file under scripts/e2e.
		testrepo.Git(t, dir, "checkout", "-q", "-b", "pr103", pr102Head)
		pr103Head := testrepo.Commit(t, dir, map[string]string{
			"packages/dispatch/child.ts": "export const child = 1;\n",
			"scripts/e2e/run.ts":         "export const run = 1;\n",
			"other/outside.ts":           "export const outside = 1;\n",
		}, []string{"packages/dispatch/del.ts"}, "child change")

		prFile := writePRs(t,
			"101\t"+pr101Head+"\t"+mainCommit,
			"103\t"+pr103Head+"\t"+pr102Head,
		)
		code, stdout, stderr := runCLI("", "list", "-C", dir, "--head", mainCommit, "--pull-requests", prFile)
		if code != 0 {
			t.Fatalf("code = %d, want 0\nstderr:\n%s", code, stderr)
		}

		var setB []string
		for _, line := range strings.Split(strings.TrimSpace(stdout), "\n") {
			if strings.HasPrefix(line, "b\t") {
				setB = append(setB, line)
			}
		}
		wantB := []string{
			"b\t" + pr103Head + "\tpackages/dispatch/child.ts",
			"b\t" + pr103Head + "\tscripts/e2e/run.ts",
		}
		if strings.Join(setB, "\n") != strings.Join(wantB, "\n") {
			t.Errorf("set (b) =\n%s\nwant:\n%s", strings.Join(setB, "\n"), strings.Join(wantB, "\n"))
		}
	})

	t.Run("criss-cross history with two merge bases exits 1 naming PR and prints no list", func(t *testing.T) {
		dir := testrepo.Init(t, map[string]string{
			"packages/dispatch/base.ts": "export const base = 1;\n",
		})
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")

		testrepo.Git(t, dir, "checkout", "-q", "-b", "branchA", base)
		commitA := testrepo.Commit(t, dir, map[string]string{"packages/dispatch/a.ts": "export const a = 1;\n"}, nil, "A")

		testrepo.Git(t, dir, "checkout", "-q", "-b", "branchB", base)
		commitB := testrepo.Commit(t, dir, map[string]string{"packages/dispatch/b.ts": "export const b = 1;\n"}, nil, "B")

		// Merge B into A -> head H.
		testrepo.Git(t, dir, "checkout", "-q", "-b", "headH", commitA)
		testrepo.Git(t, dir, "merge", "-q", "--no-edit", commitB)
		headH := testrepo.Git(t, dir, "rev-parse", "HEAD")

		// Merge A into B -> base K.
		testrepo.Git(t, dir, "checkout", "-q", "-b", "baseK", commitB)
		testrepo.Git(t, dir, "merge", "-q", "--no-edit", commitA)
		baseK := testrepo.Git(t, dir, "rev-parse", "HEAD")

		prFile := writePRs(t, "777\t"+headH+"\t"+baseK)
		code, stdout, stderr := runCLI("", "list", "-C", dir, "--head", base, "--pull-requests", prFile)
		if code != 1 {
			t.Fatalf("code = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		if stdout != "" {
			t.Errorf("stdout must be empty on error, got:\n%s", stdout)
		}
		if !strings.Contains(stderr, "777") {
			t.Errorf("stderr must name pull request 777, got:\n%s", stderr)
		}
	})

	t.Run("missing PR head commit exits 1 naming PR and prints no list", func(t *testing.T) {
		dir := testrepo.Init(t, map[string]string{
			"packages/dispatch/base.ts": "export const base = 1;\n",
		})
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		missing := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"

		prFile := writePRs(t, "888\t"+missing+"\t"+base)
		code, stdout, stderr := runCLI("", "list", "-C", dir, "--head", base, "--pull-requests", prFile)
		if code != 1 {
			t.Fatalf("code = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		if stdout != "" {
			t.Errorf("stdout must be empty on error, got:\n%s", stdout)
		}
		if !strings.Contains(stderr, "888") {
			t.Errorf("stderr must name pull request 888, got:\n%s", stderr)
		}
	})
}

func TestScanSpecifiersRefusalsAndEscapes(t *testing.T) {
	const head = "import { foo } from \"./ui/foo\";\nfoo;\n"
	unscanned := []struct {
		name, src string
	}{
		{"block_comment", head + "/* a comment with no end"},
		{"single_string", head + "const s = 'a string a line break ends\nfoo;\n"},
		{"double_string", head + "const s = \"a string a line break ends\nfoo;\n"},
		{"template", head + "const t = `a template with no end"},
		{"template_substitution", head + "const t = `a ${foo"},
		{"open_bracket", head + "function f() { return foo;"},
	}
	line3Re := regexp.MustCompile(`(?i)\bline 3\b|:3\b`)
	for _, tc := range unscanned {
		t.Run("unscanned/"+tc.name, func(t *testing.T) {
			_, err := transform.ScanSpecifiers("src/bad.ts", []byte(tc.src))
			var refusal *refuse.Refusal
			if !errors.As(err, &refusal) {
				t.Fatalf("ScanSpecifiers = %v, want *refuse.Refusal", err)
			}
			if refusal.Kind != "unscanned-module" {
				t.Errorf("Kind = %q, want unscanned-module", refusal.Kind)
			}
			if refusal.Subject != refuse.Path("src/bad.ts") {
				t.Errorf("Subject = %q, want %q", refusal.Subject, refuse.Path("src/bad.ts"))
			}
			if !line3Re.MatchString(refusal.Reason) {
				t.Errorf("Reason %q does not name line 3", refusal.Reason)
			}
			if strings.TrimSpace(refusal.Next) == "" {
				t.Errorf("Next must be non-empty")
			}
		})
	}

	t.Run("decoded escapes", func(t *testing.T) {
		src := "import \"../shell/rov\\x69ng\";\n" +
			"import \"../shell/rov\\u0069ng\";\n" +
			"import \"../shell/rov\\u{69}ng\";\n" +
			"import \".\\\n/line-cont\";\n" +
			"const r = require(`../shell/roving`);\n"
		specs, err := transform.ScanSpecifiers("src/a.ts", []byte(src))
		if err != nil {
			t.Fatalf("ScanSpecifiers error: %v", err)
		}
		wantVals := []string{
			"../shell/roving",
			"../shell/roving",
			"../shell/roving",
			"./line-cont",
			"../shell/roving",
		}
		if len(specs) != len(wantVals) {
			t.Fatalf("got %d specs, want %d: %+v", len(specs), len(wantVals), specs)
		}
		for i, want := range wantVals {
			if specs[i].Value != want {
				t.Errorf("specs[%d].Value = %q, want %q", i, specs[i].Value, want)
			}
		}
		if specs[4].Quote != '`' || specs[4].Form != "require" {
			t.Errorf("specs[4] = %+v, want backtick require", specs[4])
		}
	})
}
