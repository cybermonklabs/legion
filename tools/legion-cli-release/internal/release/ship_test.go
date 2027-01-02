package release

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func writeAssetSums(t *testing.T, dir string) {
	t.Helper()
	var sums strings.Builder
	for _, name := range directoryFiles(t, dir) {
		if name == "SHA256SUMS" {
			continue
		}
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256([]byte(get(t, filepath.Join(dir, name)))), name)
	}
	put(t, filepath.Join(dir, "SHA256SUMS"), sums.String())
}

func archiveRun(name string, args []string) string {
	parts := strings.Split(filepath.ToSlash(name), "/")
	return strings.Join(append([]string{strings.Join(parts[max(0, len(parts)-3):], "/")}, args...), " ")
}

func eachCopyRan(t *testing.T, runs []string, binaries ...string) {
	t.Helper()
	var want []string
	for _, binary := range binaries {
		for _, member := range []string{"legion-cli/bin/", "package/bin/"} {
			want = append(want, member+binary+" --version", member+binary+" --help")
		}
	}
	same(t, slices.Sorted(slices.Values(runs)), slices.Sorted(slices.Values(want)))
}

const linuxX64Manifest = `{"name":"@sjawhar/legion-cli-linux-x64","version":"1.2.3","os":["linux"],"cpu":["x64"]}`

func TestShipCheck(t *testing.T) {
	fixture := os.Getenv("LEGION_SHIP_FIXTURE")
	if !filepath.IsAbs(fixture) {
		fixture = filepath.Join(os.Getenv("TEST_SRCDIR"), fixture)
	}
	program := get(t, fixture)
	for _, tc := range []struct{ name, message string }{
		{"two binaries", ""}, {"one binary", ""}, {"different copies", "copies differ"},
		{"wrong version", "version output should be 'beta 1.2.3'"}, {"extra version line", "version output should be 'beta 1.2.3'"},
		{"version fails", "--version failed"}, {"help fails", "--help failed"}, {"not executable", "expected an executable file"},
		{"missing binary", "npm/package/bin/beta"}, {"wrong manifest", "unexpected package.json"},
		{"bad checksum", "SHA256SUMS does not match the asset files"}, {"unlisted asset", "SHA256SUMS does not match the asset files"},
		{"missing host archive", "legion-cli-linux-amd64.tar.gz"}, {"unlisted host target", "does not list target linux/amd64"},
		{"empty list", "lists no binaries"}, {"runner mismatch", "legion-cli-release ship-check: runner is linux/amd64, expected linux/arm64"},
		{"unlisted npm binary", "sjawhar-legion-cli-linux-x64-1.2.3.tgz holds bin/gamma, which .github/legion-cli.json does not list"},
		{"unlisted github binary", "legion-cli-linux-amd64.tar.gz holds bin/gamma, which .github/legion-cli.json does not list"},
		{"mis-cased manifest", "unexpected package.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, dir := fixtureRepo(t, `{"alpha":`+alpha+`,"beta":`+beta+`}`), t.TempDir()
			gh := map[string]tarMember{"legion-cli/bin/alpha": {program, 0o755}, "legion-cli/bin/beta": {program, 0o755}}
			npm := map[string]tarMember{"package/bin/alpha": {program, 0o755}, "package/bin/beta": {program, 0o755}, "package/package.json": {linuxX64Manifest, 0o644}}
			githubFile := "legion-cli-linux-amd64.tar.gz"
			npmFile := "sjawhar-legion-cli-linux-x64-1.2.3.tgz"
			requested := "linux/amd64"
			t.Setenv("LEGION_TEST_SHIP_FAILURE", tc.name)
			switch tc.name {
			case "one binary":
				putList(t, repo, `{"alpha":`+alpha+`}`, fourTargets)
				delete(gh, "legion-cli/bin/beta")
				delete(npm, "package/bin/beta")
			case "different copies":
				npm["package/bin/beta"] = tarMember{program + "#", 0o755}
			case "not executable":
				npm["package/bin/beta"] = tarMember{program, 0o644}
			case "missing binary":
				delete(npm, "package/bin/beta")
			case "wrong manifest":
				npm["package/package.json"] = tarMember{strings.Replace(linuxX64Manifest, `["x64"]`, `["invalid"]`, 1), 0o644}
			case "mis-cased manifest":
				npm["package/package.json"] = tarMember{strings.Replace(linuxX64Manifest, `"name"`, `"Name"`, 1), 0o644}
			case "unlisted npm binary":
				npm["package/bin/gamma"] = tarMember{program, 0o755}
			case "unlisted github binary":
				gh["legion-cli/bin/gamma"] = tarMember{program, 0o755}
			case "unlisted host target":
				putList(t, repo, `{"alpha":`+alpha+`}`, `{"linux/arm64":"runner"}`)
			case "empty list":
				putList(t, repo, `{}`, fourTargets)
			case "runner mismatch":
				requested = "linux/arm64"
			}
			if tc.name != "missing host archive" {
				fixtureTar(t, filepath.Join(dir, githubFile), gh)
			}
			fixtureTar(t, filepath.Join(dir, npmFile), npm)
			writeAssetSums(t, dir)
			if tc.name == "bad checksum" {
				put(t, filepath.Join(dir, githubFile), get(t, filepath.Join(dir, githubFile))+"#")
			}
			if tc.name == "unlisted asset" {
				put(t, filepath.Join(dir, "other.tgz"), "unlisted")
			}
			var runs []string
			runner := fakeRunner(func(work string, env []string, name string, args ...string) ([]byte, error) {
				if name == "uname" {
					if len(args) == 1 && args[0] == "-s" {
						return []byte("Linux\n"), nil
					}
					same(t, args, []string{"-m"})
					return []byte("x86_64\n"), nil
				}
				if name == "sysctl" {
					t.Fatal("ship-check queried the Darwin translation flag on Linux")
				}
				if tc.name == "runner mismatch" {
					t.Fatalf("mismatched runner executed %s", name)
				}
				runs = append(runs, archiveRun(name, args))
				return (processRunner{os.Stderr}).Run(t.Context(), work, env, name, args...)
			})
			status := 1
			if tc.message == "" {
				status = 0
			}
			if tc.name == "unlisted host target" || tc.name == "empty list" {
				status = 2
			}
			runCommand(t, repo, runner, status, tc.message, "ship-check", "--target", requested, dir, "1.2.3")
			if status == 0 {
				binaries := []string{"alpha"}
				if tc.name == "two binaries" {
					binaries = append(binaries, "beta")
				}
				eachCopyRan(t, runs, binaries...)
			}
		})
	}
	runCommand(t, fixtureRepo(t, `{}`), nil, 2, "--target", "ship-check", t.TempDir(), "1.2.3")
}

func TestShipCheckDarwinTranslation(t *testing.T) {
	fixture := os.Getenv("LEGION_SHIP_FIXTURE")
	if !filepath.IsAbs(fixture) {
		fixture = filepath.Join(os.Getenv("TEST_SRCDIR"), fixture)
	}
	program := get(t, fixture)
	repo, dir := fixtureRepo(t, `{"alpha":`+alpha+`}`), t.TempDir()
	fixtureTar(t, filepath.Join(dir, "legion-cli-darwin-amd64.tar.gz"),
		map[string]tarMember{"legion-cli/bin/alpha": {program, 0o755}})
	fixtureTar(t, filepath.Join(dir, "sjawhar-legion-cli-darwin-x64-1.2.3.tgz"), map[string]tarMember{
		"package/bin/alpha":    {program, 0o755},
		"package/package.json": {`{"name":"@sjawhar/legion-cli-darwin-x64","version":"1.2.3","os":["darwin"],"cpu":["x64"]}`, 0o644},
	})
	writeAssetSums(t, dir)
	for _, tc := range []struct {
		name, sysctl, message string
		code                  int
	}{
		{"translated", "1\n", "runs under Rosetta translation, not natively", 1},
		{"native zero", "0\n", "", 0},
		{"native unknown OID", "", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checked := false
			var runs []string
			runner := fakeRunner(func(work string, env []string, name string, args ...string) ([]byte, error) {
				switch name {
				case "uname":
					if len(args) == 1 && args[0] == "-s" {
						return []byte("Darwin\n"), nil
					}
					same(t, args, []string{"-m"})
					return []byte("x86_64\n"), nil
				case "sysctl":
					same(t, args, []string{"-in", "sysctl.proc_translated"})
					checked = true
					return []byte(tc.sysctl), nil
				default:
					if tc.code != 0 {
						t.Fatalf("translated runner executed %s", name)
					}
					runs = append(runs, archiveRun(name, args))
					return (processRunner{os.Stderr}).Run(t.Context(), work, env, name, args...)
				}
			})
			runCommand(t, repo, runner, tc.code, tc.message, "ship-check", "--target", "darwin/amd64", dir, "1.2.3")
			same(t, checked, true)
			if tc.code == 0 {
				eachCopyRan(t, runs, "alpha")
			}
		})
	}
}

var envoyDetectionVariables = []string{
	"ENVOY_AGENT_SOCKET", "ENVOY_AGENT_SOCKET_KIND", "ENVOY_SESSION_ID", "OMP_SESSION_ID", "AGENT_SESSION_OMP_ID",
	"CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID", "DISPATCH_SESSION_ID", "OMPCODE", "CLAUDECODE",
}

func TestShipCheckEnvoySession(t *testing.T) {
	platform := target{runtime.GOOS, runtime.GOARCH}
	if (platform.OS != "linux" && platform.OS != "darwin") || (platform.Arch != "amd64" && platform.Arch != "arm64") {
		t.Skip("ship-check runs only on the release targets")
	}
	fixture := os.Getenv("LEGION_SHIP_FIXTURE")
	if !filepath.IsAbs(fixture) {
		fixture = filepath.Join(os.Getenv("TEST_SRCDIR"), fixture)
	}
	program := get(t, fixture)
	manifest := fmt.Sprintf(`{"name":"@sjawhar/%s","version":"1.2.3","os":[%q],"cpu":[%q]}`, platform.pkg(), platform.OS, platform.cpu())
	verified := "Verified that both envoy copies report UNKNOWN_IDENTITY under a stub omp host and NO_SESSION under a plain shell on " + platform.String()
	for _, tc := range []struct {
		name, binary, message string
		status                int
	}{
		{name: "both copies", binary: "envoy"},
		{name: "envoy unlisted", binary: "alpha"},
		{name: "host ignored", binary: "envoy", status: 1, message: "github/legion-cli/bin/envoy session view --self --json under a stub host named omp should exit 1 with UNKNOWN_IDENTITY"},
		{name: "missing socket", binary: "envoy", status: 1, message: "under a stub host named omp should leave stdout empty and name ENVOY_AGENT_SOCKET on stderr"},
		{name: "host stdout", binary: "envoy", status: 1, message: `stdout "unexpected output\n"`},
		{name: "host exits 0", binary: "envoy", status: 1, message: "under a stub host named omp should exit 1 with UNKNOWN_IDENTITY"},
		{name: "plain seen as host", binary: "envoy", status: 1, message: "github/legion-cli/bin/envoy session view --self --json under a plain shell should exit 1 with NO_SESSION"},
		{name: "unstripped variable", binary: "envoy", status: 1, message: "fixture inherited LEGION_TEST_UNSTRIPPED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, dir, seen := fixtureRepo(t, fmt.Sprintf(`{%q:%s}`, tc.binary, alpha)), t.TempDir(), t.TempDir()
			t.Setenv("LEGION_TEST_SHIP_FAILURE", tc.name)
			t.Setenv("LEGION_TEST_SHIP_SESSIONS", seen)
			for _, name := range envoyDetectionVariables {
				t.Setenv(name, "inherited")
			}
			if tc.name == "unstripped variable" {
				t.Setenv("LEGION_TEST_UNSTRIPPED", "inherited")
			}
			fixtureTar(t, filepath.Join(dir, platform.archive()), map[string]tarMember{
				"legion-cli/bin/" + tc.binary: {program, 0o755},
			})
			fixtureTar(t, filepath.Join(dir, platform.npmArchive("1.2.3")), map[string]tarMember{
				"package/bin/" + tc.binary: {program, 0o755},
				"package/package.json":     {manifest, 0o644},
			})
			writeAssetSums(t, dir)
			out := runCommand(t, repo, processRunner{os.Stderr}, tc.status, tc.message,
				"ship-check", "--target", platform.String(), dir, "1.2.3")
			if tc.status != 0 {
				return
			}
			want := map[string]string{}
			if tc.binary == "envoy" {
				want = map[string]string{"legion-cli-host": "omp\n", "legion-cli-plain": "bash\n", "package-host": "omp\n", "package-plain": "bash\n"}
			}
			got := map[string]string{}
			for _, name := range directoryFiles(t, seen) {
				got[name] = get(t, filepath.Join(seen, name))
			}
			same(t, got, want)
			same(t, strings.Contains(out, verified), tc.binary == "envoy")
		})
	}
}
