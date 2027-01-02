package release

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestNotesRequiresEveryListedBinaryInEveryArchive(t *testing.T) {
	platforms := []string{"darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64"}
	type notesCase struct {
		name, platform, message string
		code                    int
	}
	cases := []notesCase{
		{"good", "", "", 0},
		{"missing in list", "", "and .github/legion-cli.json lists alpha", 1}, {"no archives", "", "holds 0 of the 4 archives", 1},
		{"empty list", "", "lists no binary", 2},
	}
	for _, platform := range platforms {
		archive := "legion-cli-" + platform + ".tar.gz"
		cases = append(cases, notesCase{"missing binary", platform, archive + " ships alpha", 1},
			notesCase{"extra binary", platform, archive + " ships alpha beta envoy-send", 1},
			notesCase{"missing archive", platform, "holds 3 of the 4 archives", 1})
	}
	for _, tc := range cases {
		t.Run(strings.TrimSpace(tc.name+" "+tc.platform), func(t *testing.T) {
			repo, dir := fixtureRepo(t, `{"alpha":`+alpha+`,"beta":`+beta+`}`), t.TempDir()
			if tc.name == "empty list" {
				putList(t, repo, `{}`, fourTargets)
			}
			if tc.name == "missing in list" {
				putList(t, repo, `{"alpha":`+alpha+`}`, fourTargets)
			}
			for _, platform := range platforms {
				if tc.name == "no archives" || (tc.name == "missing archive" && platform == tc.platform) {
					continue
				}
				files := map[string]tarMember{"legion-cli/bin/alpha": {"alpha", 0o755}, "legion-cli/bin/beta": {"beta", 0o755}, "legion-cli/THIRD_PARTY_NOTICES": {"notices", 0o644}}
				if tc.name == "missing binary" && platform == tc.platform {
					delete(files, "legion-cli/bin/beta")
				}
				if tc.name == "extra binary" && platform == tc.platform {
					files["legion-cli/bin/envoy-send"] = tarMember{"envoy-send", 0o755}
				}
				fixtureTar(t, filepath.Join(dir, "legion-cli-"+platform+".tar.gz"), files)
			}
			put(t, filepath.Join(dir, "sjawhar-legion-cli-linux-x64-1.2.3.tgz"), "not an archive that notes reads")
			got := runCommand(t, repo, nil, tc.code, tc.message, "notes", dir)
			if tc.code != 0 {
				same(t, got, "")
				return
			}
			var listed []string
			for _, line := range strings.Split(got, "\n") {
				if name, ok := strings.CutPrefix(line, "- `"); ok {
					listed = append(listed, strings.TrimSuffix(name, "`"))
				}
			}
			same(t, listed, []string{"alpha", "beta"})
		})
	}
}
