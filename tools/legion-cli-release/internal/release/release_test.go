package release

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestUsageAndInvalidList(t *testing.T) {
	repo := fixtureRepo(t, `{"alpha":`+alpha+`}`)
	runCommand(t, repo, nil, 2, "unknown command", "unknown")
	runCommand(t, repo, nil, 2, "usage:", "carry", "sample")
	runCommand(t, repo, nil, 2, "unknown flag", "carry", "sample", t.TempDir(), "--unknown")
	for _, bad := range []string{
		`null`, `[]`, `{"package":"p","stamp":"v","plugins":[null],"image":false,"floating":true}`,
		strings.Replace(alpha, `,"image":true`, "", 1), strings.Replace(alpha, `,"floating":false`, "", 1),
		strings.Replace(alpha, `"image"`, `"Image"`, 1), strings.Replace(alpha, `"floating":false`, `"floating":false,"Floating":true`, 1),
	} {
		putList(t, repo, `{"alpha":`+bad+`}`, fourTargets)
		dir := t.TempDir()
		runCommand(t, repo, nil, 2, "alpha needs a package, a stamp, a plugins list, and image and floating booleans", "carry", "sample", dir)
		absent(t, filepath.Join(dir, "bin"))
	}
	putList(t, repo, `{"../escape":`+alpha+`}`, fourTargets)
	runCommand(t, repo, nil, 2, "invalid binary name", "carry", "sample", t.TempDir())
	putList(t, repo, `{"alpha":`+alpha+`}`, `{"linux/../../out":"runner"}`)
	runCommand(t, repo, nil, 2, "invalid target", "carry", "sample", t.TempDir())
	put(t, filepath.Join(repo, ".github/legion-cli.json"), `{"binaries":{"alpha":`+alpha+`},"Targets":`+fourTargets+`}`)
	runCommand(t, repo, nil, 2, `key "Targets" must be spelled "targets"`, "carry", "sample", t.TempDir())
	// encoding/json merges a repeated object into the one it decoded, where jq keeps the last one:
	// the planner would read no binary while carry read alpha.
	for key, list := range map[string]string{
		"binaries":    `{"binaries":{"alpha":` + alpha + `},"binaries":{},"targets":` + fourTargets + `}`,
		"floating":    `{"binaries":{"alpha":` + strings.Replace(alpha, `"floating":false`, `"floating":false,"floating":true`, 1) + `},"targets":` + fourTargets + `}`,
		"linux/amd64": `{"binaries":{"alpha":` + alpha + `},"targets":{"linux/amd64":"a","linux/amd64":"b"}}`,
	} {
		put(t, filepath.Join(repo, ".github/legion-cli.json"), list)
		dir := t.TempDir()
		runCommand(t, repo, nil, 2, fmt.Sprintf("key %q appears twice in one object", key), "carry", "sample", dir)
		absent(t, filepath.Join(dir, "bin"))
	}
}

// TestCheckList: check-list loads the list as every subcommand does. Every command refuses a key
// that loadList does not read and a string outside printable ASCII: on such a list the jq steps of
// the workflows and the worker Dockerfile, the Python and Bun test readers and loadList do not all
// read the same values (an invalid byte or a lone surrogate fails some readers and not others, a
// shell drops a NUL and trailing newlines from what jq prints, and jq 1.7 refuses nesting that Go
// accepts).
func TestCheckList(t *testing.T) {
	repo := fixtureRepo(t, `{"alpha":`+alpha+`,"beta":`+beta+`}`)
	runCommand(t, repo, nil, 0, "", "check-list")
	putList(t, repo, `{}`, fourTargets)
	runCommand(t, repo, nil, 0, "", "check-list")
	runCommand(t, repo, nil, 2, "usage:", "check-list", "extra")
	deep := strings.Repeat("[", 2000) + strings.Repeat("]", 2000)
	entry := func(old, new string) string {
		return `{"binaries":{"alpha":` + strings.Replace(alpha, old, new, 1) + `},"targets":` + fourTargets + `}`
	}
	for _, tc := range []struct{ list, message string }{
		{`{"binaries":{},"targets":` + fourTargets + `,"extra":` + deep + `}`, `key "extra" is not one of binaries, targets`},
		{entry(`"stamp"`, `"stmap":"v","stamp"`), `alpha: key "stmap" is not one of package, stamp, plugins, image, floating`},
		{`{"binaries":{},"targets":{"linux/amd64":"runner` + "\xff" + `"}}`, `"runner\ufffd" holds a character outside printable ASCII`},
		{`{"binaries":{},"targets":{"linux/amd64":"runner\ud800"}}`, `"runner\ufffd" holds a character outside printable ASCII`},
		{`{"binaries":{},"targets":{"linux/amd64":"runner\u00e9"}}`, `"runner\u00e9" holds a character outside printable ASCII`},
		{entry(`cmd/alpha"`, `cmd/alpha\n"`), `"packages/first/cmd/alpha\n" holds a character outside printable ASCII`},
		{entry(`cmd/alpha"`, `cmd/al\u0000pha"`), `"packages/first/cmd/al\x00pha" holds a character outside printable ASCII`},
		{`{"binaries":{},"binaries\u0000":{},"targets":` + fourTargets + `}`, `"binaries\x00" holds a character outside printable ASCII`},
	} {
		put(t, filepath.Join(repo, ".github/legion-cli.json"), tc.list)
		runCommand(t, repo, nil, 2, tc.message, "check-list")
		dir := t.TempDir()
		runCommand(t, repo, nil, 2, tc.message, "carry", "pi-envoy", dir)
		absent(t, filepath.Join(dir, "bin"))
	}
}
