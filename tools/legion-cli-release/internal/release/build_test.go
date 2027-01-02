package release

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func buildRepo(t *testing.T, binaries string) string {
	t.Helper()
	repo := fixtureRepo(t, binaries)
	for _, program := range []struct{ module, name string }{{"first", "alpha"}, {"second", "beta"}} {
		module := filepath.Join(repo, "packages", program.module)
		put(t, filepath.Join(module, "go.mod"), "module example.com/"+program.module+"\n\ngo 1.22\n")
		put(t, filepath.Join(module, "cmd", program.name, "main.go"), "package main\nfunc main() {}\n")
	}
	put(t, filepath.Join(repo, "LICENSE"), "fixture license\n")
	return repo
}

func fixtureBuilder(t *testing.T, repo string) fakeRunner {
	t.Helper()
	real := processRunner{os.Stderr}
	bunVersion, err := real.Run(t.Context(), "", nil, "bun", "--version")
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(repo, ".bun-version"), string(bunVersion))
	return func(dir string, env []string, command string, args ...string) ([]byte, error) {
		if command == "bun" {
			return real.Run(t.Context(), dir, nil, command, args...)
		}
		if len(env) != 4 || env[3] != "GOWORK=off" {
			t.Fatalf("%s: environment %q", command, env)
		}
		target := strings.TrimPrefix(env[1], "GOOS=") + "/" + strings.TrimPrefix(env[2], "GOARCH=")
		workingModule := filepath.Base(dir)
		if workingModule != "first" && workingModule != "second" {
			t.Fatalf("wrong module %s", dir)
		}
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
			t.Fatal(err)
		}
		if command == filepath.Join(repo, "scripts/go-third-party-notices.sh") {
			if len(args) != 2 {
				t.Fatalf("notices arguments %q", args)
			}
			put(t, args[0], fmt.Sprintf("%s %s %s %s\n", workingModule, strings.TrimPrefix(env[0], "CGO_ENABLED="), target, args[1]))
			return nil, nil
		}
		same(t, command, "go")
		if len(args) < 6 {
			t.Fatalf("go arguments %q", args)
		}
		same(t, args[:3], []string{"build", "-trimpath", "-buildvcs=false"})
		args = args[3:]
		flags := ""
		if args[0] == "-ldflags" {
			flags, args = args[1], args[2:]
		}
		if len(args) != 3 || args[0] != "-o" {
			t.Fatalf("go arguments %q", args)
		}
		if _, err := os.Stat(filepath.Join(dir, args[2], "main.go")); err != nil {
			t.Fatal(err)
		}
		put(t, args[1], fmt.Sprintf("%s %s %s %s %s\n", strings.TrimPrefix(env[0], "CGO_ENABLED="), target, workingModule, args[2], flags))
		return nil, nil
	}
}

func directoryFiles(t *testing.T, dir string) []string {
	t.Helper()
	var names []string
	err := filepath.WalkDir(dir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, name)
		if err == nil {
			names = append(names, rel)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func inspectTar(t *testing.T, file string) ([]tar.Header, map[string]tarMember, gzip.Header) {
	t.Helper()
	input, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	zip, err := gzip.NewReader(input)
	if err != nil {
		t.Fatal(err)
	}
	defer zip.Close()
	tr := tar.NewReader(zip)
	var headers []tar.Header
	data := make(map[string]tarMember)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		headers = append(headers, *h)
		data[h.Name] = tarMember{string(body), h.Mode}
	}
	return headers, data, zip.Header
}

func TestBuildArchivesAndManifests(t *testing.T) {
	repo := buildRepo(t, `{"alpha":`+alpha+`,"beta":`+beta+`}`)
	builder := fixtureBuilder(t, repo)
	t.Setenv("GITHUB_REPOSITORY", "example/legion")
	out := filepath.Join(t.TempDir(), "out with space")
	runCommand(t, repo, builder, 0, "", "build", "--version", "1.2.3", "--out", out)
	assets := filepath.Join(out, "assets")
	wantAssets := []string{"SHA256SUMS", "legion-cli-darwin-amd64.tar.gz", "legion-cli-darwin-arm64.tar.gz", "legion-cli-linux-amd64.tar.gz", "legion-cli-linux-arm64.tar.gz", "sjawhar-legion-cli-darwin-arm64-1.2.3.tgz", "sjawhar-legion-cli-darwin-x64-1.2.3.tgz", "sjawhar-legion-cli-linux-arm64-1.2.3.tgz", "sjawhar-legion-cli-linux-x64-1.2.3.tgz"}
	same(t, directoryFiles(t, assets), wantAssets)
	var sums strings.Builder
	for _, name := range wantAssets[1:] {
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256([]byte(get(t, filepath.Join(assets, name)))), name)
	}
	same(t, get(t, filepath.Join(assets, "SHA256SUMS")), sums.String())
	for _, tc := range []struct{ os, arch, cpu string }{{"darwin", "amd64", "x64"}, {"darwin", "arm64", "arm64"}, {"linux", "amd64", "x64"}, {"linux", "arm64", "arm64"}} {
		platform := tc.os + "-" + tc.cpu
		dir := filepath.Join(out, "npm", "legion-cli-"+platform)
		same(t, directoryFiles(t, dir), []string{"LICENSE", "README.md", "THIRD_PARTY_NOTICES", "bin/alpha", "bin/beta", "package.json"})
		gh := filepath.Join(assets, "legion-cli-"+tc.os+"-"+tc.arch+".tar.gz")
		npm := filepath.Join(assets, "sjawhar-legion-cli-"+platform+"-1.2.3.tgz")
		headers, githubFiles, zip := inspectTar(t, gh)
		var names []string
		for _, h := range headers {
			names = append(names, h.Name)
			same(t, h.Format, tar.FormatUSTAR)
			same(t, []any{h.Uid, h.Gid, h.Uname, h.Gname, h.ModTime}, []any{0, 0, "", "", time.Unix(0, 0)})
		}
		same(t, zip.ModTime, time.Time{})
		same(t, zip.Name, "")
		same(t, names, []string{"legion-cli/", "legion-cli/THIRD_PARTY_NOTICES", "legion-cli/bin/", "legion-cli/bin/alpha", "legion-cli/bin/beta"})
		_, npmFiles, _ := inspectTar(t, npm)
		npmNames := make([]string, 0, len(npmFiles))
		for name := range npmFiles {
			npmNames = append(npmNames, name)
		}
		slices.Sort(npmNames)
		same(t, npmNames, []string{"package/LICENSE", "package/README.md", "package/THIRD_PARTY_NOTICES", "package/bin/alpha", "package/bin/beta", "package/package.json"})
		var manifest map[string]any
		if err := json.Unmarshal([]byte(npmFiles["package/package.json"].data), &manifest); err != nil {
			t.Fatal(err)
		}
		description, _ := manifest["description"].(string)
		for _, word := range []string{tc.os, tc.cpu, "alpha", "beta"} {
			if !strings.Contains(description, word) {
				t.Errorf("the %s package description %q does not name %s", platform, description, word)
			}
		}
		delete(manifest, "description")
		encoded, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		sameJSON(t, string(encoded), fmt.Sprintf(`{"name":"@sjawhar/legion-cli-%s","version":"1.2.3","license":"Apache-2.0","repository":{"type":"git","url":"https://github.com/example/legion"},"os":[%q],"cpu":[%q],"files":["bin","THIRD_PARTY_NOTICES"]}`, platform, tc.os, tc.cpu))
		same(t, npmFiles["package/LICENSE"].data, "fixture license\n")
		goTarget := tc.os + "/" + tc.arch
		notices := fmt.Sprintf("first 0 %s ./cmd/alpha\nsecond 0 %s ./cmd/beta\n", goTarget, goTarget)
		same(t, npmFiles["package/THIRD_PARTY_NOTICES"].data, notices)
		same(t, githubFiles["legion-cli/THIRD_PARTY_NOTICES"].data, notices)
		for _, program := range []struct{ module, name string }{{"first", "alpha"}, {"second", "beta"}} {
			bin := "bin/" + program.name
			want := fmt.Sprintf("0 %s %s ./cmd/%s -X main.version=1.2.3\n", goTarget, program.module, program.name)
			same(t, get(t, filepath.Join(dir, bin)), want)
			info, err := os.Stat(filepath.Join(dir, bin))
			if err != nil {
				t.Fatal(err)
			}
			same(t, info.Mode().Perm(), fs.FileMode(0o755))
			same(t, githubFiles["legion-cli/"+bin], tarMember{want, 0o755})
			same(t, npmFiles["package/"+bin], tarMember{want, 0o755})
		}
	}
	second := filepath.Join(t.TempDir(), "again")
	runCommand(t, repo, builder, 0, "", "build", "--version", "1.2.3", "--out", second, "--target", "linux/amd64")
	for _, name := range []string{"legion-cli-linux-amd64.tar.gz", "sjawhar-legion-cli-linux-x64-1.2.3.tgz"} {
		same(t, get(t, filepath.Join(second, "assets", name)), get(t, filepath.Join(assets, name)))
	}
}

func TestBuildUnstampedOptions(t *testing.T) {
	repo := buildRepo(t, `{"alpha":`+alpha+`}`)
	builder := fixtureBuilder(t, repo)
	out := filepath.Join(t.TempDir(), "dev")
	runCommand(t, repo, builder, 0, "", "build", "--version", "", "--out", out, "--target", "linux/amd64", "--target", "darwin/arm64", "--target", "linux/amd64", "--no-notices")
	assets := filepath.Join(out, "assets")
	same(t, directoryFiles(t, assets), []string{"SHA256SUMS", "legion-cli-darwin-arm64.tar.gz", "legion-cli-linux-amd64.tar.gz", "sjawhar-legion-cli-darwin-arm64-0.0.0-dev.tgz", "sjawhar-legion-cli-linux-x64-0.0.0-dev.tgz"})
	_, gh, _ := inspectTar(t, filepath.Join(assets, "legion-cli-linux-amd64.tar.gz"))
	if len(gh) != 3 || gh["legion-cli/bin/alpha"].mode != 0o755 {
		t.Fatalf("unexpected GitHub archive: %v", gh)
	}
	_, npm, _ := inspectTar(t, filepath.Join(assets, "sjawhar-legion-cli-linux-x64-0.0.0-dev.tgz"))
	if len(npm) != 4 || npm["package/LICENSE"].data == "" || npm["package/README.md"].data == "" || npm["package/bin/alpha"].mode != 0o755 || npm["package/package.json"].data == "" {
		t.Fatalf("unexpected npm archive: %v", npm)
	}
	unpacked := filepath.Join(t.TempDir(), "unpacked")
	runCommand(t, repo, builder, 0, "", "build", "--version", "", "--out", unpacked, "--target", "linux/amd64", "--no-pack")
	absent(t, filepath.Join(unpacked, "assets"))
	dir := filepath.Join(unpacked, "npm/legion-cli-linux-x64")
	same(t, directoryFiles(t, dir), []string{"LICENSE", "README.md", "THIRD_PARTY_NOTICES", "bin/alpha", "package.json"})
	same(t, get(t, filepath.Join(dir, "bin/alpha")), "0 linux/amd64 first ./cmd/alpha \n")
	if !strings.Contains(get(t, filepath.Join(dir, "package.json")), `"version": "0.0.0-dev"`) {
		t.Fatal("missing development version")
	}
}

func TestBuildRejectsInvalidListBeforeWriting(t *testing.T) {
	for _, tc := range []struct {
		name, binaries, targets, message string
		flags                            []string
	}{
		{"empty", `{}`, fourTargets, "no binaries", nil},
		{"unlisted target", `{"alpha":` + alpha + `}`, fourTargets, "does not list target plan9/amd64", []string{"--target", "linux/amd64", "--target", "plan9/amd64"}},
		{"no target", `{"alpha":` + alpha + `}`, `{}`, "lists no targets", nil},
		{"missing image", `{"alpha":` + strings.Replace(alpha, `,"image":true`, "", 1) + `}`, fourTargets, "alpha needs a package, a stamp, a plugins list, and image and floating booleans", nil},
		{"missing floating", `{"alpha":` + strings.Replace(alpha, `,"floating":false`, "", 1) + `}`, fourTargets, "alpha needs a package, a stamp, a plugins list, and image and floating booleans", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := buildRepo(t, tc.binaries)
			putList(t, repo, tc.binaries, tc.targets)
			out := filepath.Join(t.TempDir(), "out")
			runCommand(t, repo, nil, 2, tc.message, append([]string{"build", "--out", out, "--version", "1.2.3"}, tc.flags...)...)
			absent(t, out)
		})
	}
}
