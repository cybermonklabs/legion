package release

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const imageVersion = "1.2.3"
const imageAMD64 = "sjawhar-legion-cli-linux-x64-1.2.3.tgz"
const imageARM64 = "sjawhar-legion-cli-linux-arm64-1.2.3.tgz"

func imagePackage(cpu, version string) map[string]tarMember {
	return map[string]tarMember{
		"package/package.json":        {`{"name":"@sjawhar/legion-cli-linux-` + cpu + `","version":"` + version + `","os":["linux"],"cpu":["` + cpu + `"]}`, 0o644},
		"package/bin/alpha":           {"alpha " + version + " " + cpu + "\n", 0o755},
		"package/bin/beta":            {"beta " + version + " " + cpu + "\n", 0o755},
		"package/THIRD_PARTY_NOTICES": {"notices for " + cpu + "\n", 0o644},
	}
}

func TestImageInstallReleasedBytes(t *testing.T) {
	for _, tc := range []struct{ arch, cpu, file string }{{"amd64", "x64", imageAMD64}, {"arm64", "arm64", imageARM64}} {
		t.Run(tc.arch, func(t *testing.T) {
			repo, assets, out := fixtureRepo(t, `{"alpha":`+alpha+`,"beta":`+beta+`}`), t.TempDir(), t.TempDir()
			fixtureTar(t, filepath.Join(assets, imageAMD64), imagePackage("x64", imageVersion))
			fixtureTar(t, filepath.Join(assets, imageARM64), imagePackage("arm64", imageVersion))
			put(t, filepath.Join(assets, "sjawhar-legion-cli-darwin-arm64-1.2.3.tgz"), "darwin")
			writeAssetSums(t, assets)
			t.Setenv("TARGETARCH", tc.arch)
			t.Setenv("LEGION_CLI_VERSION", imageVersion)
			runCommand(t, repo, nil, 0, "", "image-install", assets, out)
			_, packed, _ := inspectTar(t, filepath.Join(assets, tc.file))
			installed := filepath.Join(out, "node_modules/@sjawhar/legion-cli-linux-"+tc.cpu)
			same(t, directoryFiles(t, installed), []string{"THIRD_PARTY_NOTICES", "bin/alpha", "bin/beta", "package.json"})
			for member, entry := range packed {
				path := filepath.Join(installed, strings.TrimPrefix(member, "package/"))
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				same(t, tarMember{get(t, path), int64(info.Mode().Perm())}, entry)
			}
			same(t, get(t, filepath.Join(out, "bin/alpha")), get(t, filepath.Join(installed, "bin/alpha")))
			absent(t, filepath.Join(out, "bin/beta"))
			entries, err := os.ReadDir(filepath.Dir(installed))
			if err != nil {
				t.Fatal(err)
			}
			same(t, len(entries), 1)
		})
	}
}

func TestImageInstallRefusesWithoutInstalling(t *testing.T) {
	for _, tc := range []struct{ name, message string }{
		{"tampered", "sjawhar-legion-cli-linux-x64-1.2.3.tgz has sha256"},
		{"missing checksum", "gives no single sha256 for sjawhar-legion-cli-linux-x64-1.2.3.tgz"},
		{"duplicate checksum", "gives no single sha256 for sjawhar-legion-cli-linux-x64-1.2.3.tgz"},
		{"missing archive", "holds no sjawhar-legion-cli-linux-x64-1.2.3.tgz"},
		{"wrong version", "not @sjawhar/legion-cli-linux-x64 1.2.3"}, {"wrong platform", "not @sjawhar/legion-cli-linux-x64 1.2.3"},
		{"missing binary", "holds no executable bin/beta"}, {"versionless assets", "so LEGION_CLI_VERSION must name their version"},
		{"stamped source", "builds the Legion CLI from source only unstamped"}, {"archive traversal", "invalid archive path"},
		{"unlisted binary", "legion-cli-linux-x64 holds bin/gamma, which .github/legion-cli.json does not list"},
		{"mis-cased manifest", `key "Name" must be spelled "name"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, assets, out := buildRepo(t, `{"alpha":`+alpha+`,"beta":`+beta+`}`), t.TempDir(), t.TempDir()
			payload := imagePackage("x64", imageVersion)
			version := imageVersion
			switch tc.name {
			case "wrong version":
				payload = imagePackage("x64", "9.9.9")
			case "wrong platform":
				payload = imagePackage("arm64", imageVersion)
			case "missing binary":
				delete(payload, "package/bin/beta")
			case "versionless assets":
				version = ""
			case "unlisted binary":
				payload["package/bin/gamma"] = tarMember{"gamma\n", 0o755}
			case "mis-cased manifest":
				manifest := payload["package/package.json"]
				manifest.data = strings.Replace(manifest.data, `"name"`, `"Name"`, 1)
				payload["package/package.json"] = manifest
			case "archive traversal":
				payload["package/../../escape"] = tarMember{"unexpected", 0o644}
			}
			tgz, sums := filepath.Join(assets, imageAMD64), filepath.Join(assets, "SHA256SUMS")
			if tc.name != "stamped source" {
				fixtureTar(t, tgz, payload)
				writeAssetSums(t, assets)
			}
			switch tc.name {
			case "tampered":
				put(t, tgz, get(t, tgz)+"#")
			case "missing checksum":
				put(t, sums, "")
			case "duplicate checksum":
				row := get(t, sums)
				put(t, sums, row+row)
			case "missing archive":
				if err := os.Remove(tgz); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("TARGETARCH", "amd64")
			t.Setenv("LEGION_CLI_VERSION", version)
			runCommand(t, repo, nil, 1, tc.message, "image-install", assets, out)
			absent(t, filepath.Join(out, "node_modules"))
			absent(t, filepath.Join(out, "bin"))
		})
	}
}

func TestImageInstallWithoutContext(t *testing.T) {
	assets, out := t.TempDir(), filepath.Join(t.TempDir(), "out")
	repo := buildRepo(t, `{}`)
	t.Setenv("TARGETARCH", "")
	t.Setenv("LEGION_CLI_VERSION", "")
	runCommand(t, repo, nil, 0, "", "image-install", assets, out)
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	same(t, len(entries), 0)
	putList(t, repo, `{"alpha":`+alpha+`,"beta":`+beta+`}`, fourTargets)
	t.Setenv("TARGETARCH", "amd64")
	builder := fixtureBuilder(t, repo)
	noPack := fakeRunner(func(dir string, env []string, name string, args ...string) ([]byte, error) {
		same(t, name, "go")
		return builder(dir, env, name, args...)
	})
	runCommand(t, repo, noPack, 0, "", "image-install", assets, out)
	installed := filepath.Join(out, "node_modules/@sjawhar/legion-cli-linux-x64")
	if !strings.Contains(get(t, filepath.Join(installed, "package.json")), `"version": "0.0.0-dev"`) {
		t.Fatal("source build stamped its version")
	}
	same(t, get(t, filepath.Join(installed, "bin/alpha")), "0 linux/amd64 first ./cmd/alpha \n")
	same(t, get(t, filepath.Join(out, "bin/alpha")), get(t, filepath.Join(installed, "bin/alpha")))
	absent(t, filepath.Join(installed, "THIRD_PARTY_NOTICES"))
	absent(t, filepath.Join(out, "bin/beta"))
}

func TestImageInstallCommandNamedNPM(t *testing.T) {
	repo, assets, out := buildRepo(t, `{"npm":`+alpha+`}`), t.TempDir(), t.TempDir()
	t.Setenv("TARGETARCH", "amd64")
	t.Setenv("LEGION_CLI_VERSION", "")
	runCommand(t, repo, fixtureBuilder(t, repo), 0, "", "image-install", assets, out)
	same(t, get(t, filepath.Join(out, "bin/npm")), "0 linux/amd64 first ./cmd/alpha \n")
}

func TestImageStagedReleaseInstalls(t *testing.T) {
	repo, dir := fixtureRepo(t, `{"alpha":`+alpha+`,"beta":`+beta+`}`), t.TempDir()
	source := filepath.Join(dir, "source")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	fixtureTar(t, filepath.Join(source, imageAMD64), imagePackage("x64", imageVersion))
	writeAssetSums(t, source)
	staged := filepath.Join(dir, "stage")
	t.Setenv("RELEASE_PLAN", plan("skipped", imageVersion, get(t, filepath.Join(source, "SHA256SUMS"))))
	t.Setenv("GITHUB_REPOSITORY", "example/legion")
	t.Setenv("GITHUB_OUTPUT", filepath.Join(dir, "output"))
	gh := fakeRunner(func(_ string, _ []string, name string, args ...string) ([]byte, error) {
		same(t, name, "gh")
		if args[0] == "release" {
			put(t, filepath.Join(staged, imageAMD64), get(t, filepath.Join(source, imageAMD64)))
		}
		return nil, nil
	})
	runCommand(t, repo, gh, 0, "", "image-assets", staged)
	t.Setenv("TARGETARCH", "amd64")
	t.Setenv("LEGION_CLI_VERSION", imageVersion)
	out := filepath.Join(dir, "out")
	runCommand(t, repo, nil, 0, "", "image-install", staged, out)
	same(t, get(t, filepath.Join(out, "bin/alpha")), "alpha 1.2.3 x64\n")
}

func TestWorkerDockerfileInstallsLegionCLI(t *testing.T) {
	file := os.Getenv("LEGION_WORKER_DOCKERFILE")
	if !filepath.IsAbs(file) {
		file = filepath.Join(os.Getenv("TEST_SRCDIR"), file)
	}
	dockerfile := get(t, file)
	stages := strings.Split("\n"+dockerfile, "\nFROM ")
	var build, install, plugin string
	buildAt, pluginAt := -1, -1
	for i, stage := range stages {
		header, _, _ := strings.Cut(stage, "\n")
		switch {
		case strings.HasSuffix(header, " AS legion-cli-release-build"):
			build, buildAt = stage, i
		case header == "go-source AS legion-cli":
			install = stage
		case strings.HasSuffix(header, " AS plugin"):
			plugin, pluginAt = stage, i
		}
	}
	// BuildKit refuses COPY --from a stage that is defined later in the file.
	if buildAt < 0 || pluginAt < 0 || buildAt > pluginAt {
		t.Errorf("stage legion-cli-release-build (index %d) must be defined before stage plugin (index %d)", buildAt, pluginAt)
	}
	for _, check := range []struct{ stage, part string }{
		{dockerfile, "FROM scratch AS legion-cli-assets\n"},
		{build, "GOPROXY=off GOSUMDB=off go -C /src/tools build"},
		{build, "./legion-cli-release/cmd/legion-cli-release"},
		{install, "--mount=type=bind,from=legion-cli-assets,target=/legion-cli-assets"},
		{install, "legion-cli-release --repo /src image-install /legion-cli-assets /out"},
		{plugin, "COPY --from=legion-cli-release-build /out/legion-cli-release /usr/local/bin/"},
		{plugin, "legion-cli-release --repo /repo carry pi-envoy"},
		{plugin, "legion-cli-release --repo /repo carry claude-envoy"},
		{plugin, "legion-cli-release --repo /repo carry codex-envoy"},
		{dockerfile, "\nCOPY --from=legion-cli /out/ /opt/legion/\n"},
		{dockerfile, "\nCOPY --from=legion-cli /out/ /rootfs/opt/legion/\n"},
		{dockerfile, `test "$(command -v "$name" || true)" != "/opt/legion/bin/$name"`},
	} {
		if !strings.Contains(check.stage, check.part) {
			t.Errorf("worker image does not use %q", check.part)
		}
	}
	if strings.Contains(dockerfile, "go-legion-cli") || strings.Contains(dockerfile, "legion-cli.sh") || strings.Contains(dockerfile, "legion-cli/carry.ts") {
		t.Error("worker image uses a retired release helper")
	}
}
