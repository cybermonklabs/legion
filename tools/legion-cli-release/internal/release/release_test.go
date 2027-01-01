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
