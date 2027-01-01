package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/selection"
)

const matrixLean = `{"id":"lean","kind":"lean","dir":"model","code":[],"owner":"DEMO-1","protocol":"A proof.",
 "lean":{"exe":"proof","proofs":"Proofs.lean","axioms_script":"model/lock.qnt","exe_env":"MODEL_EXE"},
 "properties":[{"name":"verified","kind":"hold","theorem":"Proofs.verified"},{"name":"agrees","kind":"hold","go_test":"compare"}],
 "go_tests":[{"name":"compare","module":"tools","package":".","run":"^TestCompare$","fuzz":"FuzzCompare","postgres":true}],
 "faults":[],"inputs":[],"depths":{"ci":{"limit":"1m","fuzz":"10s"},"deep":{"fuzz":"10s"}}}`

func ciCatalog() string {
	catalog := strings.Replace(lockCatalog, `"steps":1}},`, `"steps":1},"exhaustive":{"workers":1,"heap":"1G"}},`, 1)
	return strings.TrimSuffix(catalog, `]}`) + "," + matrixLean + `]}`
}

func ciRepo(t *testing.T, catalog string) string {
	t.Helper()
	root := runRepo(t, catalog)
	if err := os.WriteFile(filepath.Join(root, "model/Proofs.lean"), []byte("theorem verified : True := by trivial\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestSelectEmitsMatrixInManifestOrder(t *testing.T) {
	root := ciRepo(t, ciCatalog())
	for _, depth := range []string{"ci", "deep"} {
		quint := `{"id":"lock","model":"lock","leg":"","kind":"quint","java":false,"lean":false,"fuzz":false,"postgres":false,"bun":false}`
		if depth == "ci" {
			quint = strings.Replace(quint, `"java":false`, `"java":true`, 1)
		}
		const lean = `{"id":"lean","model":"lean","leg":"","kind":"lean","java":false,"lean":true,"fuzz":true,"postgres":true,"bun":false}`
		out := "[" + quint + "," + lean + "]\n"
		command(t, root, []string{"select", "--depth", depth, "--model", "lean", "--model", "lock"}, 0, out, "")
		command(t, root, []string{"select", "--depth", depth, "--all"}, 0, out, "")
	}
	command(t, root, []string{"select", "--depth", "ci", "--model", "nope"}, 2, "", "select: unknown model nope\n")
}

func TestACommandChecksTheModelsItIsGiven(t *testing.T) {
	root := ciRepo(t, strings.Replace(ciCatalog(), `"proofs":"Proofs.lean"`, `"proofs":"absent.lean"`, 1))
	const refusal = "manifest: models[1] (lean).lean.proofs: file does not exist: absent.lean\n"
	const lock = `[{"id":"lock","model":"lock","leg":"","kind":"quint","java":true,"lean":false,"fuzz":false,"postgres":false,"bun":false}]` + "\n"
	for _, row := range []struct {
		args     string
		code     int
		out, err string
	}{
		{"select --depth ci --model lock", 0, lock, ""},
		{"run --depth ci --jobs 0 lock", 2, "", "run: --jobs must be a positive integer\n"},
		{"build-go lock", 0, "", ""},
		{"select --depth ci --model lean", 2, "", refusal},
		{"select --depth ci", 2, "", refusal},
		{"select --depth deep --lists --model lock", 2, "", refusal},
		{"run --depth ci --all", 2, "", refusal},
		{"build-go", 2, "", refusal},
		{"validate", 2, "", refusal},
	} {
		t.Run(row.args, func(t *testing.T) {
			command(t, root, strings.Fields(row.args), row.code, row.out, row.err)
		})
	}
}

func stubGit(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestSelectAppliesRunChangeFilter(t *testing.T) {
	root := ciRepo(t, strings.Replace(ciCatalog(), `"code":[]`, `"code":["lock.go"]`, 1))
	if err := os.WriteFile(filepath.Join(root, "lock.go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stubGit(t, `case "$1" in
rev-parse) [ "$4" = 'base^{commit}' ] && printf 'hash\n';;
diff) [ "$*" = 'diff --name-only -z --no-renames hash HEAD --' ] || exit 2
      if [ "$MATCH" = yes ]; then printf 'lock.go\0'; fi;;
*) exit 3;;
esac
`)
	args := []string{"select", "--depth", "ci", "--changed-since", "base"}
	t.Setenv("MATCH", "yes")
	command(t, root, args, 0, "[{\"id\":\"lock\",\"model\":\"lock\",\"leg\":\"\",\"kind\":\"quint\",\"java\":true,\"lean\":false,\"fuzz\":false,\"postgres\":false,\"bun\":false}]\n", "")
	t.Setenv("MATCH", "no")
	command(t, root, args, 0, "[]\n", "")
}

// The runner flags describe the machine a deep leg landed on, so they come together, and only
// with --lists at deep, where they route each leg; each refusal comes before the catalog loads.
func TestSelectRouteFlagsTogether(t *testing.T) {
	runner := []string{"--runner-memory-gib", "15", "--runner-cpus", "4", "--runner-minutes", "360"}
	deep := []string{"select", "--depth", "deep", "--lists"}
	together := "select: give --runner-memory-gib, --runner-cpus and --runner-minutes together, or none\n"
	for _, tc := range []struct {
		args []string
		want string
	}{
		{append(slices.Clone(deep), runner[:2]...), together},
		{append(slices.Clone(deep), runner[2:]...), together},
		{[]string{"select", "--depth", "ci", "--lists"}, "select: --lists needs --depth deep\n"},
		{append([]string{"select", "--depth", "ci"}, runner...), "select: the runner flags need --lists, at --depth deep\n"},
		{append([]string{"select", "--depth", "deep"}, runner...), "select: the runner flags need --lists, at --depth deep\n"},
		{append(slices.Clone(deep), "--runner-memory-gib", "0", "--runner-cpus", "4", "--runner-minutes", "360"), "select: --runner-memory-gib, --runner-cpus and --runner-minutes must be positive\n"},
	} {
		command(t, t.TempDir(), tc.args, 2, "", tc.want)
	}
	root := ciRepo(t, ciCatalog())
	reason := "needs PostgreSQL, which the hosted runner profile does not supply; use a Bazel target that declares those dependencies"
	leg := `[{"id":"lean","model":"lean","leg":"","route":"job","jobs":0,"java":false,"lean":true,` +
		`"properties":[{"name":"verified","check":"lean-deep-verified"},{"name":"agrees","check":"lean-deep-agrees"}],"reason":"` + reason + `"}]` + "\n"
	command(t, root, append(slices.Clone(deep), "--model", "lean"), 0, leg, "")
	command(t, root, append(append(slices.Clone(deep), runner...), "--model", "lean"), 0, leg, "")
}

func repositoryFile(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type specNode struct {
	Type           string   `yaml:"type"`
	ID             string   `yaml:"id"`
	Kind           string   `yaml:"kind"`
	Text           []string `yaml:"text"`
	Serves         string   `yaml:"serves"`
	Subject        string   `yaml:"subject"`
	Procedure      string   `yaml:"procedure"`
	TimeLimit      string   `yaml:"time_limit"`
	Claim          string   `yaml:"claim"`
	ProcedureText  []string `yaml:"procedure_text"`
	FailingExample []string `yaml:"failing_example"`
	Test           *struct {
		Runner   string `yaml:"runner"`
		Selector string `yaml:"selector"`
		Job      string `yaml:"job"`
	} `yaml:"test"`
}

var faultPhrase = regexp.MustCompile(`(?i)\b(?:planted faults are|planted faults?|faults are)\b:?`)

func citedFaults(lines []string) []string {
	var names []string
	for _, line := range lines {
		for _, at := range faultPhrase.FindAllStringIndex(line, -1) {
			names = append(names, faultsAt(line[at[1]:])...)
		}
	}
	return names
}

func faultsAt(rest string) []string {
	var names []string
	for {
		rest = strings.TrimLeft(rest, " \t")
		var name string
		if quoted, ok := strings.CutPrefix(rest, "`"); ok {
			end := strings.IndexByte(quoted, '`')
			if end < 0 {
				end = len(quoted)
			}
			name, rest = quoted[:end], strings.TrimPrefix(quoted[end:], "`")
		} else {
			end := strings.IndexAny(rest, " \t,")
			if end < 0 {
				end = len(rest)
			}
			name, rest = strings.TrimRight(rest[:end], ".:;)"), rest[end:]
			if !strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsLetter(r) }) {
				return names
			}
		}
		names = append(names, name)
		rest = strings.TrimLeft(rest, " \t")
		if after, ok := strings.CutPrefix(rest, ","); ok {
			rest = strings.TrimPrefix(strings.TrimLeft(after, " \t"), "and ")
		} else if after, ok := strings.CutPrefix(rest, "and "); ok {
			rest = after
		} else {
			return names
		}
	}
}

func TestCitedFaultsReadsEachFormTheSpecWrites(t *testing.T) {
	for _, c := range []struct {
		line string
		want []string
	}{
		{"The planted fault ack-before-commit, in which the gateway acknowledges an input.", []string{"ack-before-commit"}},
		{"The planted fault end-after-first-result ends the turn.", []string{"end-after-first-result"}},
		{"The planted faults a-b, c-d and e-f-g, each a change of the model.", []string{"a-b", "c-d", "e-f-g"}},
		{"The planted faults a-b and c-d, each a change.", []string{"a-b", "c-d"}},
		{"The faults are a-b, c-d, and e-f.", []string{"a-b", "c-d", "e-f"}},
		{"The planted faults are go-any-port and go-backslash.", []string{"go-any-port", "go-backslash"}},
		{"Planted Faults Are: a-b, c-d.", []string{"a-b", "c-d"}},
		{"The planted faults are each a change of the Go code.", nil},
		{"The planted fault m-r-after, in which a driver marks may-have-run each call.", []string{"m-r-after"}},
		{"Each planted fault of this property changes the Go code.", nil},
		{"A rewrite that forwards the Cipher-Repository header.", nil},
		{"Planted faults: `a-b` and `c-d`, each a change.", []string{"a-b", "c-d"}},
		{"The planted fault a-b_v2, in which a driver stops.", []string{"a-b_v2"}},
		{"The planted fault `ack-before-commit.v2` breaks it.", []string{"ack-before-commit.v2"}},
		{"The planted fault ack-before-commit.v2 breaks it.", []string{"ack-before-commit.v2"}},
		{"The planted fault ack-before-commit--v2 breaks it.", []string{"ack-before-commit--v2"}},
		{"The planted fault ack-before-commit/v2 breaks it.", []string{"ack-before-commit/v2"}},
		{"The planted fault no_guard, in which nothing guards the start.", []string{"no_guard"}},
		{"The planted fault `drift` breaks it.", []string{"drift"}},
		{"The planted fault drift breaks it.", nil},
		{"Each planted fault must break the invariant and refute the property.", nil},
		{"Run the case against each planted fault.", nil},
		{"The planted fault checkpoint-splits-pair. In it a compaction covers the whole log.", []string{"checkpoint-splits-pair"}},
	} {
		if got := citedFaults([]string{c.line}); !slices.Equal(got, c.want) {
			t.Errorf("citedFaults(%q) = %q, want %q", c.line, got, c.want)
		}
	}
}

// The spec lists the deep checks of Airlock and AgentSession. Each check names a real selector and
// each planted fault of that property.
func TestDeepSpecChecksMatchManifest(t *testing.T) {
	const requirement = "formal-models-deep-checks-pass"
	var raw struct {
		Models []json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(repositoryFile(t, manifest.Path), &raw); err != nil {
		t.Fatal(err)
	}
	type wanted struct{ selector, model, property string }
	want := map[string]wanted{}
	planted := map[string][]string{}
	covered := map[string]bool{"airlock": false, "agentsession": false}
	for _, entry := range raw.Models {
		m, err := manifest.ModelOf(entry)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := covered[m.ID]; !ok {
			continue
		}
		covered[m.ID] = true
		for _, c := range selection.DeepChecks([]manifest.Model{m}) {
			want[c.Check] = wanted{m.ID + " " + c.Name, m.ID, c.Name}
			for _, f := range m.Faults {
				if f.Violates == c.Name {
					planted[c.Check] = append(planted[c.Check], f.Name)
				}
			}
		}
	}
	for model, found := range covered {
		if !found {
			t.Errorf("the spec's model %s is missing from the manifest", model)
		}
	}
	if len(want) == 0 {
		t.Fatal("the manifest gives no deep property: the test would compare nothing")
	}
	decoder := yaml.NewDecoder(bytes.NewReader(repositoryFile(t, ".dispatch/spec/models.yaml")))
	var requirements []string
	seen := map[string]bool{}
	for {
		var node specNode
		if err := decoder.Decode(&node); err != nil {
			if !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}
			break
		}
		switch node.Type {
		case "requirement":
			requirements = append(requirements, node.ID)
		case "check":
			w, ok := want[node.ID]
			if !ok || seen[node.ID] {
				t.Errorf("check %s: no deep property of the manifest, or a second check of one", node.ID)
				continue
			}
			seen[node.ID] = true
			if node.Serves != requirement || node.Subject != "code" || node.Procedure != "program" || node.TimeLimit != "48h0m0s" ||
				node.Test == nil || node.Test.Runner != "models" || node.Test.Selector != w.selector || node.Test.Job != "formal-models-deep / formal-models-deep" {
				t.Errorf("check %s: %+v, want it to serve %s, a program over code, models selector %q, job %q and a 48h0m0s limit",
					node.ID, node, requirement, w.selector, "formal-models-deep / formal-models-deep")
			}
			if node.Claim == "" || len(node.ProcedureText) == 0 || len(node.FailingExample) == 0 {
				t.Errorf("check %s: no claim, procedure or failing example", node.ID)
			}
			for _, fault := range planted[node.ID] {
				if !strings.Contains(strings.Join(node.FailingExample, "\n"), fault) {
					t.Errorf("check %s: the failing example does not name the planted fault %s", node.ID, fault)
				}
			}
			for _, fault := range citedFaults(append(append([]string{node.Claim}, node.ProcedureText...), node.FailingExample...)) {
				if !slices.Contains(planted[node.ID], fault) {
					t.Errorf("check %s: the spec names the planted fault %s, and the manifest gives %s no such fault", node.ID, fault, w.selector)
				}
			}
		default:
			t.Errorf("a %s node %s: the file holds the deep requirement and its checks", node.Type, node.ID)
		}
	}
	if !slices.Equal(requirements, []string{requirement}) {
		t.Errorf("requirements %v, want %s alone", requirements, requirement)
	}
	for id, w := range want {
		if !seen[id] {
			t.Errorf("no check %s for %s's deep property %s", id, w.model, w.property)
		}
	}
}
