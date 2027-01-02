package release

import (
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestListRefusesUnknownCarrier: a list that names a plugin no release step carries, such as a
// misspelled pi-envoy, fails every command before it writes anything.
func TestListRefusesUnknownCarrier(t *testing.T) {
	sums := filepath.Join(t.TempDir(), "SHA256SUMS")
	put(t, sums, fixtureSums())
	for _, plugins := range []string{`["pi-enovy"]`, `["claude-envoy","pi-enovy"]`} {
		repo := fixtureRepo(t, `{"alpha":`+strings.Replace(alpha, `["pi-envoy","claude-envoy"]`, plugins, 1)+`}`)
		for _, plugin := range []string{"pi-envoy", "claude-envoy", "pi-enovy"} {
			dir := t.TempDir()
			manifest := filepath.Join(dir, "package.json")
			put(t, manifest, `{"files":["bin"]}`)
			runCommand(t, repo, nil, 2, `alpha lists the plugin "pi-enovy", which no release step carries; the carriers are `,
				"carry", plugin, dir, "--version", "1.2.3", "--sums", sums)
			same(t, get(t, manifest), `{"files":["bin"]}`)
			absent(t, filepath.Join(dir, "bin"))
		}
	}
}

// TestCarriersAreTheCallers holds carriers equal to the plugin names each caller passes: the
// planner's plan_plugin calls, release.yaml's release-carry steps and worker.Dockerfile's carry
// steps. A caller that drops, adds or misspells a plugin, or a carriers entry that no caller
// passes, fails it.
func TestCarriersAreTheCallers(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	for _, caller := range []struct {
		file    string
		pattern *regexp.Regexp
	}{
		{".github/workflows/dispatch-grant-backfill.yaml", regexp.MustCompile(`(?m)^[ \t]*plan_plugin \S+ \S+ \S+((?: [^ \n]+)+)[ \t]*$`)},
		{".github/workflows/release.yaml", regexp.MustCompile(`legion-cli-release (?:--repo \S+ )?release-carry (\S+)`)},
		{"packages/daemon/docker/worker.Dockerfile", regexp.MustCompile(`legion-cli-release (?:--repo \S+ )?carry (\S+)`)},
	} {
		var names []string
		for _, match := range caller.pattern.FindAllStringSubmatch(get(t, filepath.Join(root, caller.file)), -1) {
			names = append(names, strings.Fields(match[1])...)
		}
		slices.Sort(names)
		if names = slices.Compact(names); !slices.Equal(names, carriers) {
			t.Errorf("%s passes the plugins %q; carriers holds %q", caller.file, names, carriers)
		}
	}
}

// TestImageCommandsComeOnlyFromTheRelease: worker.Dockerfile copies nothing into /opt/legion/bin
// under the name of a command the list installs in the image, so the image runs the released
// binary that image-install writes there and no checked-in file that replaces it.
func TestImageCommandsComeOnlyFromTheRelease(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	var list struct {
		Binaries map[string]struct {
			Image bool `json:"image"`
		} `json:"binaries"`
	}
	if err := json.Unmarshal([]byte(get(t, filepath.Join(root, ".github", "legion-cli.json"))), &list); err != nil {
		t.Fatal(err)
	}
	imaged := map[string]bool{}
	for name, entry := range list.Binaries {
		imaged[name] = entry.Image
	}
	if !imaged["dispatch"] {
		t.Fatalf("the list installs no dispatch in the image: %v", imaged)
	}
	var copied []string
	for number, line := range strings.Split(get(t, filepath.Join(root, "packages", "daemon", "docker", "worker.Dockerfile")), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "COPY" {
			continue
		}
		var args []string
		for _, field := range fields[1:] {
			if !strings.HasPrefix(field, "--") {
				args = append(args, field)
			}
		}
		if len(args) < 2 {
			continue
		}
		destination := args[len(args)-1]
		var names []string
		switch {
		case strings.HasSuffix(destination, "/opt/legion/bin/"):
			for _, source := range args[:len(args)-1] {
				names = append(names, path.Base(source))
			}
		case strings.HasSuffix(path.Dir(destination), "/opt/legion/bin"):
			names = append(names, path.Base(destination))
		}
		for _, name := range names {
			if imaged[name] {
				copied = append(copied, fmt.Sprintf("line %d copies %s", number+1, name))
			}
		}
	}
	if len(copied) > 0 {
		t.Errorf("worker.Dockerfile puts a file at /opt/legion/bin under the name of a command the list installs in the image: %s", strings.Join(copied, "; "))
	}
}
