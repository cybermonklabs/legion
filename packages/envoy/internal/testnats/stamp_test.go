package testnats

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

const (
	stampValueFile   = "bazel/go/nats_server_stamp.bzl"
	stampHelper      = "packages/envoy/scripts/nats-server-stamp.sh"
	repositoryRoot   = "../../../../"
	natsServerModule = "github.com/nats-io/nats-server/v2"
)

// stampModules are the go.mod files whose nats-server replace the workspace's builds link.
var stampModules = []string{"packages/envoy/go.mod", "packages/daemon/go.mod", "packages/envoy/infra/go.mod"}

var stampLine = regexp.MustCompile(`(?m)^NATS_SERVER_GIT_COMMIT = "([0-9a-f]{7,40})"$`)

func stampValueOf(text string) (string, error) {
	lines := stampLine.FindAllStringSubmatch(text, -1)
	if len(lines) != 1 {
		return "", fmt.Errorf("%s holds %d lines NATS_SERVER_GIT_COMMIT = \"<hex commit>\", not one", stampValueFile, len(lines))
	}
	return lines[0][1], nil
}

// moduleReplace is the right side of a replace of nats-server: a module and its version, or a
// directory with no version.
type moduleReplace struct{ Path, Version string }

func natsServerReplaceOf(gomod string) (moduleReplace, bool, error) {
	var found []moduleReplace
	block := false
	for _, line := range strings.Split(gomod, "\n") {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		switch {
		case block && len(fields) == 1 && fields[0] == ")":
			block = false
			continue
		case block:
		case len(fields) == 2 && fields[0] == "replace" && fields[1] == "(":
			block = true
			continue
		case len(fields) > 1 && fields[0] == "replace":
			fields = fields[1:]
		default:
			continue
		}
		arrow := slices.Index(fields, "=>")
		if arrow < 1 || fields[0] != natsServerModule {
			continue
		}
		switch right := fields[arrow+1:]; len(right) {
		case 1:
			found = append(found, moduleReplace{Path: right[0]})
		case 2:
			found = append(found, moduleReplace{Path: right[0], Version: right[1]})
		default:
			return moduleReplace{}, false, fmt.Errorf("the replace of %s %q has %d words after =>", natsServerModule, line, len(right))
		}
	}
	if len(found) > 1 {
		return moduleReplace{}, false, fmt.Errorf("%d replace lines name %s", len(found), natsServerModule)
	}
	if len(found) == 0 {
		return moduleReplace{}, false, nil
	}
	return found[0], true, nil
}

var pseudoVersionCommit = regexp.MustCompile(`[-.][0-9]{14}-([0-9a-f]{12})$`)

func (r moduleReplace) commit() string {
	if m := pseudoVersionCommit.FindStringSubmatch(r.Version); m != nil {
		return m[1]
	}
	return ""
}

// stampProblems is each way the stamp's value, the linked nats-server's version and the replaces
// of stampModules disagree with testnats.HubImage's row.
func stampProblems(value, linked string, row imageRow, replaces map[string]moduleReplace) []string {
	if row.Version == "" || row.GitCommit == "" {
		return []string{fmt.Sprintf("testnats.HubImage's row records version %q and git_commit %q: record what its server announces", row.Version, row.GitCommit)}
	}
	var problems []string
	if value != row.GitCommit {
		problems = append(problems, fmt.Sprintf("the stamp's value %s (%s) is not the git_commit %s that testnats.HubImage's row records", value, stampValueFile, row.GitCommit))
	}
	if linked != row.Version {
		problems = append(problems, fmt.Sprintf("the linked nats-server is %s, and testnats.HubImage's row records version %s", linked, row.Version))
	}
	for _, module := range stampModules {
		replace := replaces[module]
		commit := replace.commit()
		switch {
		case commit != "" && !strings.HasPrefix(commit, row.GitCommit):
			problems = append(problems, fmt.Sprintf("%s replaces nats-server with %s %s, whose commit %s does not start with the row's git_commit %s", module, replace.Path, replace.Version, commit, row.GitCommit))
		case commit == "" && row.Built != "":
			problems = append(problems, fmt.Sprintf("testnats.HubImage's row is built: at git_commit %s, and %s names no commit in a replace of nats-server", row.GitCommit, module))
		}
	}
	return problems
}

func stampProblemsOf(t *testing.T, value, linked string, row imageRow, goMods map[string]string) []string {
	t.Helper()
	replaces := map[string]moduleReplace{}
	for _, module := range stampModules {
		replace, ok, err := natsServerReplaceOf(goMods[module])
		if err != nil {
			t.Fatalf("%s: %v", module, err)
		}
		if ok {
			replaces[module] = replace
		}
	}
	return stampProblems(value, linked, row, replaces)
}

// The one value the stamp rule stamps as nats-server's gitCommit is the git_commit that
// testnats.HubImage's row records, the nats-server that the build links announces the row's
// version, and each of the three modules' replace of nats-server names a commit that starts with
// the row's git_commit, as a cut's release build stamps it. A built: row needs that replace in all
// three; an upstream: row of a stock release needs none. The fixtures are the heads a move of
// go.mod, the row or the value alone would make.
func TestTheStampValueIsTheRowsCommit(t *testing.T) {
	t.Run("this checkout", func(t *testing.T) {
		text, err := os.ReadFile(repositoryRoot + stampValueFile)
		if err != nil {
			t.Fatalf("read the stamp's value: %v", err)
		}
		value, err := stampValueOf(string(text))
		if err != nil {
			t.Fatal(err)
		}
		goMods := map[string]string{}
		for _, module := range stampModules {
			text, err := os.ReadFile(repositoryRoot + module)
			if err != nil {
				t.Fatalf("read %s: %v", module, err)
			}
			goMods[module] = string(text)
		}
		for _, problem := range stampProblemsOf(t, value, server.VERSION, hubImageRow(t), goMods) {
			t.Error(problem)
		}
	})

	const cut = "replace github.com/nats-io/nats-server/v2 => github.com/sjawhar/nats-server/v2 v2.0.0-20261221025907-9e6ca93e0c1f"
	const moved = "replace github.com/nats-io/nats-server/v2 => github.com/sjawhar/nats-server/v2 v2.0.0-20261230120000-1234567890ab"
	goMod := func(replace string) string {
		return "module example.com/m\n\ngo 1.27\n\nrequire github.com/nats-io/nats-server/v2 v2.15.4\n\n" + replace + "\n"
	}
	all := func(replace string) map[string]string {
		return map[string]string{
			"packages/envoy/go.mod":       goMod(replace),
			"packages/daemon/go.mod":      goMod(replace),
			"packages/envoy/infra/go.mod": goMod(replace),
		}
	}
	built := imageRow{Built: "bazel/images/nats-hub/BUILD.bazel", Version: "2.15.4", GitCommit: "9e6ca93"}
	stock := imageRow{Upstream: "docker.io/library/nats:2.15.4-alpine", Version: "2.15.4", GitCommit: "0045630"}
	for _, fixture := range []struct {
		name   string
		value  string
		linked string
		row    imageRow
		goMods map[string]string
		fails  bool
	}{
		{name: "the first cut: a built row at 9e6ca93, the three replaces at its commit and the value 9e6ca93",
			value: "9e6ca93", linked: "2.15.4", row: built, goMods: all(cut)},
		{name: "a replace in a replace block",
			value: "9e6ca93", linked: "2.15.4", row: built, goMods: map[string]string{
				"packages/envoy/go.mod":       goMod("replace (\n\tgithub.com/gorilla/websocket => github.com/gorilla/websocket v1.5.4\n\t" + strings.TrimPrefix(cut, "replace ") + "\n)"),
				"packages/daemon/go.mod":      goMod(cut),
				"packages/envoy/infra/go.mod": goMod(cut),
			}},
		{name: "stock 2.15.4: no replace, an upstream row at 0045630 and the value 0045630",
			value: "0045630", linked: "2.15.4", row: stock, goMods: all("")},
		{name: "the value one digit off",
			value: "9e6ca94", linked: "2.15.4", row: built, goMods: all(cut), fails: true},
		{name: "the three replaces moved to another commit without the row",
			value: "9e6ca93", linked: "2.15.4", row: built, goMods: all(moved), fails: true},
		{name: "the three replaces removed under the built row, the row and the value kept",
			value: "9e6ca93", linked: "2.15.4", row: built, goMods: all(""), fails: true},
		{name: "only packages/daemon/go.mod's replace removed",
			value: "9e6ca93", linked: "2.15.4", row: built, goMods: map[string]string{
				"packages/envoy/go.mod":       goMod(cut),
				"packages/daemon/go.mod":      goMod(""),
				"packages/envoy/infra/go.mod": goMod(cut),
			}, fails: true},
		{name: "a linked nats-server whose version is not the row's",
			value: "9e6ca93", linked: "2.15.5", row: built, goMods: all(cut), fails: true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			problems := stampProblemsOf(t, fixture.value, fixture.linked, fixture.row, fixture.goMods)
			if fixture.fails && len(problems) == 0 {
				t.Errorf("the rule passes this head")
			}
			if !fixture.fails {
				for _, problem := range problems {
					t.Errorf("the rule fails this head: %s", problem)
				}
			}
		})
	}
}

// natsdURL starts natsd as cmdtest builds it outside Bazel, with the stamp helper's flags, or as
// Bazel builds it (ENVOY_TEST_BINARIES), and returns its client URL.
func natsdURL(t *testing.T) string {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "natsd", Target: "./cmd/natsd"})
	proc := cmdtest.Start(t, "natsd", exec.Command(binary, "-p", "-1", "-sd", t.TempDir()))
	proc.WaitForOutput(t, "Server is ready")
	address := regexp.MustCompile(`Listening for client connections on (127\.[0-9]+\.[0-9]+\.[0-9]+:[0-9]+)`).FindStringSubmatch(proc.Output.String())
	if address == nil {
		t.Fatalf("natsd logged no client address:\n%s", proc.Output.String())
	}
	return "nats://" + address[1]
}

// The servers this module builds announce the version and git_commit that testnats.HubImage's row
// records: an in-process server of this test binary, and natsd. Each is held to the row, never to
// the stamp's value, so a value that drifts from the row fails here as well.
func TestTheRuleStampsTheModuleBuiltServers(t *testing.T) {
	row := hubImageRow(t)
	_, inProcess := Start(t)
	for _, built := range []struct{ name, url string }{
		{"the in-process server", inProcess},
		{"natsd", natsdURL(t)},
	} {
		version, commit := serverAnnounces(t, built.url)
		switch {
		case commit == "":
			t.Errorf("%s announces version %s and no git_commit, so the stamp rule did not build it: under go, build it and run go test with the flags %s prints", built.name, version, stampHelper)
		case version != row.Version || commit != row.GitCommit:
			t.Errorf("%s announces version %s and git_commit %s, and testnats.HubImage's row in %s records version %s and git_commit %s",
				built.name, version, commit, ciImagesFile, row.Version, row.GitCommit)
		}
	}
}
