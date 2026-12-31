package textcheck

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testgo"
)

const (
	agentSecretsModule          = "github.com/sjawhar/envoy"
	agentSecretsInventoryHeader = "# Checked by TestTheAgentSecretsClientEnvironmentReadsAreListed."
)

func TestTheAgentSecretsClientEnvironmentReadsAreListed(t *testing.T) {
	t.Parallel()
	probe := "cmd/cipher/probe.go"
	const callProbe = `package main
import "os"
func use(...[]string) {}
`
	const dynamicProbe = `package main
import "os"
func diagnosticKeys() []string { return nil }
func probe() {
`
	const diagnosticLoop = `	for _, name := range diagnosticKeys() {
		if os.Getenv(name) != "" && name != "" {}
	}
`
	callException := []agentSecretsEnvReadSite{{file: probe, function: "probe", recipient: "use", arg: 0}}
	assignmentException := []agentSecretsEnvReadSite{{file: probe, function: "probe", variable: "environ"}}
	dynamicException := []agentSecretsEnvReadSite{{
		file: probe, function: "probe", rangeValue: "name", rangeExpr: "diagnosticKeys()",
	}}
	staleCall := probe + ": stale os.Environ exception for probe (use argument 0)"
	const unexpected = "unexpected whole-environment reader os.Environ"
	for _, row := range []struct {
		name       string
		source     string
		files      map[string]string
		deps       []string
		listed     []string
		exceptions []agentSecretsEnvReadSite
		want       []string
	}{
		{
			name: "a new literal must be listed and a stale name removed",
			source: `package main
import env "os"
func probe() string { return env.Getenv("NEW_NAME") }
`,
			listed: []string{"OLD_NAME"},
			want:   []string{`add ["NEW_NAME"]`, `remove ["OLD_NAME"]`},
		},
		{
			name: "a dot import of os fails",
			source: `package main
import . "os"
func probe() string { return Getenv("NEW_NAME") }
`,
			want: []string{probe + ":2: dot import of os obscures environment reads"},
		},
		{
			name: "a dot import of another package hides no environment read",
			source: `package main
import . "strings"
import "os"
func probe() string { return ToLower(os.Getenv("NEW_NAME")) }
`,
			listed: []string{"NEW_NAME"},
		},
		{
			name: "a constant from an imported scope package resolves",
			source: `package main
import "os"
import client "` + agentSecretsModule + `/internal/cipherclient"
func probe() string { return os.Getenv(client.SharedKey) }
`,
			listed: []string{"SHARED_NAME"},
		},
		{
			name: "dependency scope follows a module package imported through another",
			source: `package main
import "` + agentSecretsModule + `/internal/outer"
func probe() string { return outer.Read() }
`,
			files: map[string]string{
				"internal/outer/env.go": `package outer
import "` + agentSecretsModule + `/internal/inner"
func Read() string { return inner.Read() }
`,
				"internal/inner/env.go": `package inner
import "os"
func Read() string { return os.Getenv("TRANSITIVE_NAME") }
`,
				"internal/inner/env_test.go": `package inner
import "os"
func ignored() string { return os.Getenv("TEST_NAME") }
`,
				"internal/unrelated/env.go": `package unrelated
import "os"
func Read() []string { return os.Environ() }
`,
			},
			deps:   []string{"internal/inner", "internal/outer"},
			listed: []string{"TRANSITIVE_NAME"},
		},
		{
			name: "dependency constant from another module package resolves",
			source: `package main
import "os"
import keys "` + agentSecretsModule + `/internal/envkeys"
func probe() string { return os.Getenv(keys.Name) }
`,
			files:  map[string]string{"internal/envkeys/key.go": "package envkeys\nconst Name = \"IMPORTED_\" + \"NAME\"\n"},
			deps:   []string{"internal/envkeys"},
			listed: []string{"IMPORTED_NAME"},
		},
		{
			name: "a file that only a build with a tag of its own compiles is no read of agent-secrets",
			source: `package main
import "os"
func probe() string { return os.Getenv("PLAIN_NAME") }
`,
			files: map[string]string{"cmd/cipher/hook.go": `//go:build cipher_test_hook

package main
import "os"
func hook() string { return os.Getenv("HOOK_NAME") }
`},
			listed: []string{"PLAIN_NAME"},
		},
		{
			name: "the control: a file that one platform's plain build compiles is a read",
			source: `package main
import "os"
func probe() string { return os.Getenv("PLAIN_NAME") }
`,
			files: map[string]string{"cmd/cipher/darwin.go": `//go:build darwin && !cgo

package main
import "os"
func darwinOnly() string { return os.Getenv("DARWIN_NAME") }
`},
			listed: []string{"PLAIN_NAME"},
			want:   []string{`add ["DARWIN_NAME"]`},
		},
		{
			name: "forwarded names propagate through multiple levels and a variadic range",
			source: `package main
import "os"
func read(name string) string { return os.Getenv(name) }
func first(names ...string) string {
	for _, name := range names {
		if value := read(name); value != "" { return value }
	}
	return ""
}
func pass(names ...string) string { return first(names...) }
const last = "LAST"
func probe() string {
	keys := []string{"LINKED"}
	return pass("FIRST", last) + pass(keys...)
}
`,
			listed: []string{"FIRST", "LAST", "LINKED"},
		},
		{
			name: "forwarded unknown argument fails at its call site",
			source: `package main
import "os"
func read(name string) string { return os.Getenv(name) }
func pass(name string) string { return read(name) }
func probe() string {
	return pass(os.Getenv("SOURCE_KEY"))
}
`,
			want: []string{probe + ":6: pass: unresolved environment name"},
		},
		{
			name: "inline and local literal slice ranges contribute each name",
			source: `package main
import "os"
const second = "SECOND"
func probe() {
	for _, key := range []string{"FIRST", second} { os.Getenv(key) }
	keys := []string{"LOCAL"}
	for _, key := range keys { os.Getenv(key) }
}
`,
			listed: []string{"FIRST", "LOCAL", "SECOND"},
		},
		{
			name: "package-level literal slice range contributes each name",
			source: `package main
import "os"
const second = "SECOND"
var keys = []string{"FIRST", second}
func probe() {
	_ = append([]string{}, keys...)
	for _, key := range keys { os.Getenv(key) }
}
`,
			listed: []string{"FIRST", "SECOND"},
		},
		{
			name: "mutable literal slice used as a copy destination fails",
			source: `package main
import "os"
func probe() {
	keys := []string{"OLD_NAME"}
	copy(keys, []string{"NEW_NAME"})
	for _, key := range keys { os.Getenv(key) }
}
`,
			listed: []string{"OLD_NAME"},
			want:   []string{probe + ":6: os.Getenv: unresolved environment name"},
		},
		{
			name: "mutable literal slice used as a clear destination fails",
			source: `package main
import "os"
func probe() {
	keys := []string{"OLD_NAME"}
	clear(keys)
	for _, key := range keys { os.Getenv(key) }
}
`,
			listed: []string{"OLD_NAME"},
			want:   []string{probe + ":6: os.Getenv: unresolved environment name"},
		},
		{
			name: "an aliased package slice written through a slice view fails",
			source: `package main
import "os"
var keys = []string{"OLD_NAME"}
func probe() {
	rewrite()
	for _, key := range keys { os.Getenv(key) }
}
`,
			files: map[string]string{"cmd/cipher/rewrite.go": `package main
func rewrite() {
	view := keys[:]
	view[0] = "NEW_NAME"
}
`},
			listed: []string{"OLD_NAME"},
			want:   []string{probe + ":6: os.Getenv: unresolved environment name"},
		},
		{
			name: "a slice escaped to an untracked function fails",
			source: `package main
import "os"
import "sort"
func probe() {
	keys := []string{"OLD_NAME"}
	sort.Strings(keys)
	for _, key := range keys { os.Getenv(key) }
}
`,
			listed: []string{"OLD_NAME"},
			want:   []string{probe + ":7: os.Getenv: unresolved environment name"},
		},
		{
			name: "mutable literal slice forwarded to a tracked writer fails in its caller",
			source: `package main
import "os"
func rewrite(keys []string) { keys[0] = "NEW_NAME" }
func pass(keys ...string) { rewrite(keys) }
func probe() {
	keys := []string{"OLD_NAME"}
	pass(keys...)
	for _, key := range keys { os.Getenv(key) }
}
`,
			listed: []string{"OLD_NAME"},
			want:   []string{probe + ":8: os.Getenv: unresolved environment name"},
		},
		{
			name: "dependency reader passed as a function value outside module",
			source: `package main
import "` + agentSecretsModule + `/internal/outer"
func probe() { outer.Read() }
`,
			files: map[string]string{"internal/outer/env.go": `package outer
import "os"
import "reflect"
func forward(name string) string { return os.Getenv(name) }
func Read() { reflect.ValueOf(forward) }
`},
			deps: []string{"internal/outer"},
			want: []string{"internal/outer/env.go:5: forward reader passed outside scan scope"},
		},
		{
			name: "dependency whole-environment reader without an exception",
			source: `package main
import "` + agentSecretsModule + `/internal/outer"
func probe() []string { return outer.Read() }
`,
			files: map[string]string{"internal/outer/env.go": `package outer
import "os"
func Read() []string { return os.Environ() }
`},
			deps: []string{"internal/outer"},
			want: []string{"internal/outer/env.go:3: " + unexpected},
		},
		{
			name: "a renamed getter with a dynamic argument fails",
			source: `package main
func probe(read func(key string) string, name string) string {
	return read(name)
}
`,
			want: []string{probe + ":3:", "unresolved environment name"},
		},
		{
			name: "a local variable cannot take its value from a shadowed constant",
			source: `package main
import "os"
const key = "SHADOWED_NAME"
func probe(key string) string { return os.Getenv(key) }
`,
			want: []string{probe + ":4:", "unresolved environment name"},
		},
		{
			name: "a reader handed outside scope fails",
			source: `package main
import "os"
import "reflect"
func probe() reflect.Value { return reflect.ValueOf(os.Getenv) }
`,
			want: []string{probe + ":4:", "reader passed outside scan scope"},
		},
		{
			name: "a new whole-environment read fails",
			source: `package main
import "os"
func probe() []string { return os.Environ() }
`,
			want: []string{probe + ":3:", "unexpected whole-environment reader os.Environ"},
		},
		{
			name:   "a diagnostic loop's dynamic read requires its own exception",
			source: dynamicProbe + diagnosticLoop + "}\n",
			want:   []string{probe + ":6: os.Getenv: unresolved environment name"},
		},
		{
			name:       "the exact diagnostic loop may read its dynamic key",
			source:     dynamicProbe + diagnosticLoop + "}\n",
			exceptions: dynamicException,
		},
		{
			name:       "a second diagnostic loop cannot reuse the exception",
			source:     dynamicProbe + diagnosticLoop + diagnosticLoop + "}\n",
			exceptions: dynamicException,
			want:       []string{probe + ":9: os.Getenv: unresolved environment name"},
		},
		{
			name:       "a different range expression leaves the dynamic exception stale",
			source:     dynamicProbe + strings.Replace(diagnosticLoop, "diagnosticKeys()", "append(diagnosticKeys(), \"KEY\")", 1) + "}\n",
			exceptions: dynamicException,
			want: []string{
				probe + ":6: os.Getenv: unresolved environment name",
				probe + ": stale dynamic os.Getenv exception for probe (range diagnosticKeys())",
			},
		},
		{
			name: "lines inserted above the same call preserve the exception",
			source: callProbe + `func probe() {

	// The same call is now two lines lower.
	use(os.Environ())
}
`,
			exceptions: callException,
		},
		{
			name: "a duplicate call cannot reuse an exception",
			source: callProbe + `func probe() {
	use(os.Environ())
	use(os.Environ())
}
`,
			exceptions: callException,
			want:       []string{probe + ":6: " + unexpected},
		},
		{
			name: "a different function leaves the call exception stale",
			source: callProbe + `func other() {
	use(os.Environ())
}
`,
			exceptions: callException,
			want: []string{
				staleCall,
				probe + ":5: " + unexpected,
			},
		},
		{
			name: "a different call or argument leaves the call exception stale",
			source: callProbe + `func probe() {
	use(nil, os.Environ())
	other(os.Environ())
}
func other([]string) {}
`,
			exceptions: callException,
			want: []string{
				staleCall,
				probe + ":5: " + unexpected,
				probe + ":6: " + unexpected,
			},
		},
		{
			name: "an anonymous function cannot use its enclosing function's exception",
			source: callProbe + `func probe() {
	func() { use(os.Environ()) }()
}
`,
			exceptions: callException,
			want: []string{
				staleCall,
				probe + ":5: " + unexpected,
			},
		},
		{
			name: "a direct short variable declaration can use its exception",
			source: `package main
import "os"
func probe() []string {
	environ := os.Environ()
	return environ
}
`,
			exceptions: assignmentException,
		},
		{
			name: "a changed assignment leaves the declaration exception stale",
			source: `package main
import "os"
func probe() {
	var environ []string
	environ = os.Environ()
	snapshot := os.Environ()
	_ = snapshot
	{
		environ, other := os.Environ(), 0
		_, _ = environ, other
	}
	_ = environ
}
`,
			exceptions: assignmentException,
			want: []string{
				probe + ": stale os.Environ exception for probe (environ := os.Environ())",
				probe + ":5: " + unexpected,
				probe + ":6: " + unexpected,
				probe + ":9: " + unexpected,
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := t.TempDir()
			plant := func(path, text string) {
				t.Helper()
				path = filepath.Join(root, path)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			plant(probe, row.source)
			plant("internal/cipherclient/names.go", "package cipherclient\n\nconst SharedKey = \"SHARED_\" + \"NAME\"\n")
			for path, source := range row.files {
				plant(path, source)
			}
			plant("inventory.txt", agentSecretsInventoryText(row.listed))
			listing := agentSecretsModule + "/cmd/cipher\n" + agentSecretsModule + "/internal/cipherclient\n"
			for _, dep := range row.deps {
				listing += agentSecretsModule + "/" + dep + "\n"
			}
			err := checkAgentSecretsEnvReads(root, filepath.Join(root, "inventory.txt"), listing, row.exceptions)
			if len(row.want) == 0 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			for _, want := range row.want {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("want %q in inventory error, got %v", want, err)
				}
			}
		})
	}

	t.Run("client source matches the fixture", func(t *testing.T) {
		const root = "../.."
		form := `{{with .Module}}{{if and .Main (eq .Path "` + agentSecretsModule + `")}}{{$.ImportPath}}{{end}}{{end}}`
		list := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f", form, "./cmd/cipher")
		list.Dir = root
		out, err := testgo.Output(list)
		if err != nil {
			t.Fatalf("go list -deps ./cmd/cipher: %v", err)
		}
		inventory := "../../../pi-legion/scripts/skill-scenarios/testdata/agent-secrets-env-reads.txt"
		if err := checkAgentSecretsEnvReads(root, inventory, string(out), agentSecretsEnvReadExceptions); err != nil {
			t.Fatal(err)
		}
	})
}
