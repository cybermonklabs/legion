package release

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type tarMember struct {
	data string
	mode int64
}

func fixtureTar(t *testing.T, filename string, files map[string]tarMember) {
	t.Helper()
	f, err := os.Create(filename)
	if err != nil {
		t.Fatal(err)
	}
	zip := gzip.NewWriter(f)
	archive := tar.NewWriter(zip)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		file := files[name]
		if err := archive.WriteHeader(&tar.Header{Name: name, Mode: file.mode, Size: int64(len(file.data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write([]byte(file.data)); err != nil {
			t.Fatal(err)
		}
	}
	for _, close := range []func() error{archive.Close, zip.Close, f.Close} {
		if err := close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCheckPackedCarryAndRefusals(t *testing.T) {
	for _, tc := range []struct{ name, message string }{
		{"reserved good", ""}, {"skipped good", ""}, {"floating good", ""},
		{"checksum", "does not name legion-cli-linux-amd64.tar.gz"}, {"url", "does not name legion-cli-linux-amd64.tar.gz"},
		{"pin", "does not pin @sjawhar/legion-cli-darwin-arm64 at 1.2.3"}, {"tag", "wrong npm dist-tag (held is true)"},
		{"bytes", "bin/alpha is not packages/legion-cli/launcher.js"}, {"mode", "bin/alpha is not a regular file with mode 0755"},
		{"bin entry", "does not name bin/alpha as its alpha bin"}, {"bin type", "does not name bin/alpha as its alpha bin"},
		{"extra launcher", "holds packages/legion-cli/launcher.js at package/bin/beta"},
		{"extra pin", "@sjawhar/legion-cli-win32-x64"},
		{"extra asset", "win32-x64"},
		{"missing bin record", "the carry step did not record the package's bin"}, {"missing carry", "the carry step did not run"},
		{"no resolved version", "the plan resolves no Legion CLI version"}, {"missing stamp", "the packed tarball holds no bin/legion-cli.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binary := alpha
			if tc.name == "floating good" {
				binary = strings.ReplaceAll(alpha, `"floating":false`, `"floating":true`)
			}
			repo, dir, temp := fixtureRepo(t, `{"alpha":`+binary+`}`), t.TempDir(), t.TempDir()
			t.Setenv("RUNNER_TEMP", temp)
			t.Setenv("GITHUB_REPOSITORY", "example/legion")
			version := "1.2.3"
			state := "reserved"
			if tc.name == "skipped good" {
				version, state = "1.2.2", "skipped"
			}
			t.Setenv("PLAN", plan(state, version, fixtureSums()))
			t.Setenv("SUMS", jsonString(fixtureSums()))
			manifest := `{"name":"@sjawhar/sample","version":"9.9.9","bin":{"dispatch":"bin/dispatch"}}`
			if tc.name == "floating good" {
				manifest = `{"name":"@sjawhar/sample","version":"9.9.9"}`
			}
			put(t, filepath.Join(dir, "package.json"), manifest)
			runCommand(t, repo, nil, 0, "", "release-carry", "pi-envoy", dir)
			stamp := get(t, filepath.Join(dir, "bin/legion-cli.json"))
			manifest = get(t, filepath.Join(dir, "package.json"))
			info, err := os.Stat(filepath.Join(dir, "bin/alpha"))
			if err != nil {
				t.Fatal(err)
			}
			launcher := tarMember{get(t, filepath.Join(dir, "bin/alpha")), int64(info.Mode().Perm())}
			entries := map[string]tarMember{}
			expectation := filepath.Join(temp, "legion-cli-carry/pi-envoy")
			switch tc.name {
			case "floating good":
				if strings.Contains(manifest, "publishConfig") {
					t.Fatal(manifest)
				}
			case "checksum":
				stamp = strings.Replace(stamp, strings.Repeat("a", 64), strings.Repeat("0", 64), 1)
			case "url":
				original := "https://github.com/example/legion/releases/download/legion-cli-v1.2.3/legion-cli-linux-amd64.tar.gz"
				if !strings.Contains(stamp, original) {
					t.Fatal("fixture lacks the Linux x64 URL")
				}
				stamp = strings.Replace(stamp, original, "https://example.invalid/linux.tgz", 1)
			case "pin":
				manifest = strings.Replace(manifest, `"@sjawhar/legion-cli-darwin-arm64": "1.2.3"`, `"@sjawhar/legion-cli-darwin-arm64": "1.2.2"`, 1)
			case "tag":
				manifest = strings.Replace(manifest, `"tag": "held"`, `"tag": "latest"`, 1)
			case "bytes":
				launcher.data += "\n"
			case "mode":
				launcher.mode = 0o644
			case "bin entry":
				manifest = strings.Replace(manifest, `"alpha": "bin/alpha"`, `"alpha": "bin/beta"`, 1)
			case "bin type":
				manifest = strings.Replace(manifest, `"bin": {`+"\n"+`    "alpha": "bin/alpha",`+"\n"+`    "dispatch": "bin/dispatch"`+"\n"+`  }`, `"bin": "bin/dispatch"`, 1)
			case "extra launcher":
				entries["package/bin/beta"] = launcher
			case "extra pin":
				manifest = strings.Replace(manifest, `"optionalDependencies": {`, `"optionalDependencies": {"@sjawhar/legion-cli-win32-x64":"1.2.3",`, 1)
			case "extra asset":
				var stamped struct {
					Version string                     `json:"version"`
					Assets  map[string]json.RawMessage `json:"assets"`
				}
				if err := json.Unmarshal([]byte(stamp), &stamped); err != nil {
					t.Fatal(err)
				}
				stamped.Assets["win32-x64"] = json.RawMessage(`{"url":"https://example.invalid","sha256":"0"}`)
				edited, err := json.Marshal(stamped)
				if err != nil {
					t.Fatal(err)
				}
				stamp = string(edited)
			case "missing bin record":
				if err := os.Remove(filepath.Join(expectation, "bin-type")); err != nil {
					t.Fatal(err)
				}
			case "missing carry":
				t.Setenv("RUNNER_TEMP", t.TempDir())
			case "no resolved version":
				put(t, filepath.Join(expectation, "version"), "\n")
			}
			entries["package/package.json"] = tarMember{manifest, 0o644}
			entries["package/bin/alpha"] = launcher
			if tc.name != "missing stamp" {
				entries["package/bin/legion-cli.json"] = tarMember{stamp, 0o644}
			}
			packed := filepath.Join(t.TempDir(), "plugin.tgz")
			if strings.HasSuffix(tc.name, " good") {
				destination := t.TempDir()
				if _, err := (processRunner{os.Stderr}).Run(t.Context(), dir, nil, "bun", "pm", "pack", "--destination", destination); err != nil {
					t.Fatal(err)
				}
				packed = filepath.Join(destination, npmTarball("@sjawhar/sample", "9.9.9"))
			} else {
				fixtureTar(t, packed, entries)
			}
			code := 0
			if tc.message != "" {
				code = 1
			}
			out := runCommand(t, repo, nil, code, tc.message, "check-packed", "pi-envoy", packed)
			if code == 0 && (!strings.Contains(out, " "+version+":") || !strings.Contains(out, "alpha")) {
				t.Errorf("check-packed names no version %s and binary alpha: %q", version, out)
			}
		})
	}
}

func TestPlatformDistributionCarriesAndChecksPins(t *testing.T) {
	for _, tc := range []struct {
		name, packages, dependencies, invalidDependencies, message string
	}{
		{"release assets", `[]`, `"example":"9.9.9"`, `"example":"9.9.9","@sjawhar/legion-cli-linux-x64":"1.2.3"`, "pins unexpected platform package @sjawhar/legion-cli-linux-x64"},
		{"npm", fixturePlatformPackages, `"example":"9.9.9",` + pins, `"example":"9.9.9"`, "does not pin @sjawhar/legion-cli-"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, dir := fixtureRepo(t, `{"alpha":`+alpha+`}`), t.TempDir()
			put(t, filepath.Join(repo, ".github/release-version-args.json"), `{"legion_cli":{"npm":`+tc.packages+`}}`)
			t.Setenv("RUNNER_TEMP", t.TempDir())
			t.Setenv("PLAN", plan("skipped", "1.2.3", fixtureSums()))
			put(t, filepath.Join(dir, "package.json"), `{"optionalDependencies":{"example":"9.9.9","@sjawhar/legion-cli-linux-x64":"0.0.1"}}`)

			runCommand(t, repo, nil, 0, "", "release-carry", "pi-envoy", dir)
			manifest := get(t, filepath.Join(dir, "package.json"))
			sameJSON(t, manifest, `{"optionalDependencies":{`+tc.dependencies+`},"publishConfig":{"tag":"held"}}`)
			stamp := get(t, filepath.Join(dir, "bin/legion-cli.json"))
			if !strings.Contains(stamp, `"version": "1.2.3"`) || !strings.Contains(stamp, "legion-cli-linux-amd64.tar.gz") {
				t.Fatal(stamp)
			}
			files := map[string]tarMember{
				"package/package.json":        {manifest, 0o644},
				"package/bin/alpha":           {get(t, filepath.Join(dir, "bin/alpha")), 0o755},
				"package/bin/legion-cli.json": {stamp, 0o644},
			}
			archive := filepath.Join(dir, "carried.tgz")
			fixtureTar(t, archive, files)
			runCommand(t, repo, nil, 0, "", "check-packed", "pi-envoy", archive)

			files["package/package.json"] = tarMember{`{"optionalDependencies":{` + tc.invalidDependencies + `},"publishConfig":{"tag":"held"}}`, 0o644}
			fixtureTar(t, archive, files)
			runCommand(t, repo, nil, 1, tc.message, "check-packed", "pi-envoy", archive)
		})
	}
}

func TestCheckPackedUnlistedPluginOrEmptyList(t *testing.T) {
	for _, tc := range []struct{ name, binaries, member, body, message string }{
		{"unlisted clean", `{"alpha":` + alpha + `}`, "", "", ""},
		{"unlisted carried", `{"alpha":` + alpha + `}`, "package/bin/alpha", fixtureLauncher, "which .github/legion-cli.json does not name for it"},
		{"unlisted stamp", `{"alpha":` + alpha + `}`, "package/bin/legion-cli.json", `{}`, "the packed tarball carries the Legion CLI, which"},
		{"unlisted stray", `{"alpha":` + alpha + `}`, "package/bin/envoy", fixtureLauncher, "launcher.js at package/bin/envoy"},
		{"empty stray", `{}`, "package/bin/envoy", fixtureLauncher, "launcher.js at package/bin/envoy"},
		{"empty clean", `{}`, "", "", ""},
		{"archive escapes package", `{}`, "../../escaped", fixtureLauncher, "invalid archive path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, dir := fixtureRepo(t, tc.binaries), t.TempDir()
			t.Setenv("RUNNER_TEMP", t.TempDir())
			packed := filepath.Join(dir, "plugin.tgz")
			files := map[string]tarMember{"package/package.json": {`{}`, 0o644}}
			if tc.member != "" {
				files[tc.member] = tarMember{tc.body, 0o755}
			}
			fixtureTar(t, packed, files)
			status := 0
			if tc.message != "" {
				status = 1
			}
			runCommand(t, repo, nil, status, tc.message, "check-packed", "unlisted", packed)
		})
	}
}
