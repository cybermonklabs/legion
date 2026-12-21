package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sized(n int) string {
	head := "on: push\njobs:\n  build:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: 'true'\n#"
	return head + strings.Repeat("x", n-len(head)-1) + "\n"
}

func workflow(calls ...string) string {
	if len(calls) == 0 {
		return "on: workflow_call\njobs:\n  build:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: 'true'\n"
	}
	var b strings.Builder
	b.WriteString("on: workflow_call\njobs:\n")
	for i, uses := range calls {
		fmt.Fprintf(&b, "  call%d:\n    uses: %s\n", i, uses)
	}
	return b.String()
}

func local(name string) string { return "./.github/workflows/" + name + ".yaml" }

// Duplicate direct and nested calls must not inflate the unique-workflow count.
func calls(own, nested int, remote ...string) map[string]string {
	files := map[string]string{}
	var direct []string
	for i := range own {
		direct = append(direct, local(fmt.Sprintf("w%d", i)))
		files[fmt.Sprintf("w%d.yaml", i)] = workflow()
	}
	direct = append(direct, direct[0])
	files["caller.yaml"] = strings.Replace(workflow(append(direct, remote...)...), "workflow_call", "push", 1)
	if nested > 0 {
		files["w0.yaml"] = workflow(local("n0"))
		deeper := []string{local("w1")}
		for i := 1; i < nested; i++ {
			deeper = append(deeper, local(fmt.Sprintf("n%d", i)))
			files[fmt.Sprintf("n%d.yaml", i)] = workflow()
		}
		files["n0.yaml"] = workflow(deeper...)
	}
	return files
}

// throughAliases is a reusable workflow that calls uses with its jobs mapping, its one job and the
// job's uses: each written as an alias, which GitHub reads as the anchored value.
func throughAliases(uses string) string {
	return "on: workflow_call\nenv:\n  NEXT: &next " + uses + "\nx-job: &job\n  uses: *next\nx-jobs: &jobs\n  nested: *job\njobs: *jobs\n"
}

// withW0 is files with w0.yaml replaced by contents.
func withW0(files map[string]string, contents string) map[string]string {
	files["w0.yaml"] = contents
	return files
}

func TestLimits(t *testing.T) {
	const remote = "octo-org/shared/.github/workflows/build.yaml@0123456789abcdef0123456789abcdef01234567"
	cases := []struct {
		name  string
		files map[string]string
		code  int
		want  []string
	}{
		{"64000-bytes", map[string]string{"big.yaml": sized(64_000)}, 0, nil},
		{"64001-bytes", map[string]string{"big.yaml": sized(64_001)}, 1,
			[]string{"big.yaml: 64001 bytes, above this check's limit of 64000 bytes"}},
		{"500001-bytes", map[string]string{"big.yaml": sized(500_001)}, 1,
			[]string{"big.yaml: 500001 bytes, above GitHub's limit of 500000 bytes"}},
		{"invalid-yaml", map[string]string{"bad.yaml": "on: push\njobs:\n  build: [unclosed\n"}, 1,
			[]string{"bad.yaml: not valid YAML"}},
		{"invalid-second-document", map[string]string{"bad.yaml": sized(200) + "---\njobs: [unclosed\n"}, 1,
			[]string{"bad.yaml: not valid YAML"}},
		{"two-documents", map[string]string{"two.yaml": sized(200) + "---\n" + sized(200)}, 1,
			[]string{"two.yaml: holds a second YAML document, and GitHub reads a workflow file as one document"}},
		{"recursive-anchor", map[string]string{"loop.yaml": "on: push\njobs: &jobs\n  call:\n    uses: ./.github/workflows/w0.yaml\n  again: *jobs\n", "w0.yaml": workflow()}, 0, nil},
		{"env-keys-FOO-and-foo", map[string]string{"keys.yaml": "on: push\nenv:\n  FOO: a\n  foo: b\njobs:\n  build:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: 'true'\n"}, 1,
			[]string{`keys.yaml: line 4: the key "foo" is the key "FOO" of line 3 when upper-cased`}},
		{"alias-key", map[string]string{"alias.yaml": "on: push\nenv:\n  &key FOO: a\njobs:\n  build:\n    runs-on: ubuntu-24.04\n    env:\n      *key: b\n    steps:\n      - run: 'true'\n"}, 1,
			[]string{"alias.yaml: line 8: the key *key is an alias, and GitHub cannot read a mapping key written as an alias"}},
		{"alias-value", map[string]string{"alias.yaml": "on: push\nenv:\n  NAME: &name value\njobs:\n  build:\n    runs-on: ubuntu-24.04\n    env:\n      OTHER: *name\n    steps:\n      - run: 'true'\n"}, 0, nil},
		{"45-calls", calls(40, 5), 0, nil},
		{"46-calls", calls(46, 0), 1,
			[]string{"caller.yaml: calls 46 unique reusable workflows, above this check's limit of 45"}},
		{"40-own-and-6-nested-calls", calls(40, 6), 1,
			[]string{"caller.yaml: calls 46 unique reusable workflows, above this check's limit of 45"}},
		{"45-calls-through-aliases", withW0(calls(40, 5), throughAliases(local("n0"))), 0, nil},
		{"40-own-and-6-nested-calls-through-aliases", withW0(calls(40, 6), throughAliases(local("n0"))), 1,
			[]string{"caller.yaml: calls 46 unique reusable workflows, above this check's limit of 45"}},
		{"40-own-and-6-nested-calls-through-an-aliased-uses", withW0(calls(40, 6), "on: workflow_call\nenv:\n  NEXT: &next "+local("n0")+"\njobs:\n  nested:\n    uses: *next\n"), 1,
			[]string{"caller.yaml: calls 46 unique reusable workflows, above this check's limit of 45"}},
		{"51-calls", calls(50, 0, remote), 1,
			[]string{"caller.yaml: calls 51 unique reusable workflows, above GitHub's limit of 50"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, ".github", "workflows")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			for name, contents := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var stdout, stderr bytes.Buffer
			code := run([]string{dir}, &stdout, &stderr)
			if code != tc.code || stderr.Len() != 0 {
				t.Fatalf("exit %d, stderr %q, stdout:\n%s\nwant exit %d", code, &stderr, &stdout, tc.code)
			}
			if tc.code == 1 && strings.Count(stdout.String(), "\n") != len(tc.want) {
				t.Errorf("stdout holds other refusals than %q:\n%s", tc.want, &stdout)
			}
			for _, want := range tc.want {
				if !strings.Contains(stdout.String(), dir+"/"+want) {
					t.Errorf("stdout lacks %q:\n%s", dir+"/"+want, &stdout)
				}
			}
		})
	}
}

func TestUsage(t *testing.T) {
	empty := t.TempDir()
	for name, args := range map[string][]string{
		"no-directory":      nil,
		"two-directories":   {empty, empty},
		"missing-directory": {filepath.Join(empty, "missing")},
		"no-workflow-files": {empty},
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := run(args, &stdout, &stderr); code != 2 || stdout.Len() != 0 || stderr.Len() == 0 {
				t.Fatalf("exit %d, stdout %q, stderr %q; want exit 2 and an error", code, &stdout, &stderr)
			}
		})
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("output closed") }

func TestOutputFailure(t *testing.T) {
	for name, contents := range map[string]string{"within": sized(64_000), "refused": sized(64_001)} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "w.yaml"), []byte(contents), 0o644); err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			if code := run([]string{dir}, failingWriter{}, &stderr); code != 2 || !strings.Contains(stderr.String(), "output closed") {
				t.Errorf("exit %d, stderr %q; want exit 2 and the write's error", code, &stderr)
			}
		})
	}
}
