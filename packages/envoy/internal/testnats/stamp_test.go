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

func stampProblems(value, linked string, envoy []byte, replaces map[string]moduleReplace) []string {
	version, commit, err := replacedReleaseOf(envoy)
	if err != nil {
		return []string{err.Error()}
	}
	var problems []string
	if value != commit[:7] {
		problems = append(problems, fmt.Sprintf("the stamp's value %s (%s) is not %s, the start of the commit %s that %s replaces nats-server with", value, stampValueFile, commit[:7], commit, envoyGoMod))
	}
	if linked != version {
		problems = append(problems, fmt.Sprintf("the linked nats-server is %s, and %s requires v%s", linked, envoyGoMod, version))
	}
	for _, module := range stampModules {
		replace := replaces[module]
		switch c := replace.commit(); {
		case c == "":
			problems = append(problems, fmt.Sprintf("%s names no commit in a replace of nats-server, and the stamp's value is %s", module, value))
		case !strings.HasPrefix(c, value):
			problems = append(problems, fmt.Sprintf("%s replaces nats-server with %s %s, whose commit %s does not start with the stamp's value %s", module, replace.Path, replace.Version, c, value))
		}
	}
	return problems
}

func stampProblemsOf(t *testing.T, value, linked string, goMods map[string]string) []string {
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
	return stampProblems(value, linked, []byte(goMods["packages/envoy/go.mod"]), replaces)
}

// The one value the stamp rule stamps as nats-server's gitCommit is the start of the commit that
// Envoy's go.mod replaces nats-server with, the git_commit testnats.HubImage announces; the
// nats-server the build links is the release that go.mod requires; and each of the three modules'
// replace of nats-server names a commit that starts with the value, as a cut's release build
// stamps it. The fixtures are the heads a move of a go.mod or of the value alone would make.
func TestTheStampValueIsTheReplacedCommit(t *testing.T) {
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
		for _, problem := range stampProblemsOf(t, value, server.VERSION, goMods) {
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
	for _, fixture := range []struct {
		name   string
		value  string
		linked string
		goMods map[string]string
		fails  bool
	}{
		{name: "the first cut: the three replaces at 9e6ca93e0c1f and the value 9e6ca93",
			value: "9e6ca93", linked: "2.15.4", goMods: all(cut)},
		{name: "a replace in a replace block",
			value: "9e6ca93", linked: "2.15.4", goMods: map[string]string{
				"packages/envoy/go.mod":       goMod(cut),
				"packages/daemon/go.mod":      goMod("replace (\n\tgithub.com/gorilla/websocket => github.com/gorilla/websocket v1.5.4\n\t" + strings.TrimPrefix(cut, "replace ") + "\n)"),
				"packages/envoy/infra/go.mod": goMod(cut),
			}},
		{name: "the value one digit off",
			value: "9e6ca94", linked: "2.15.4", goMods: all(cut), fails: true},
		{name: "the three replaces moved to another commit without the value",
			value: "9e6ca93", linked: "2.15.4", goMods: all(moved), fails: true},
		{name: "the three replaces removed, the value kept",
			value: "9e6ca93", linked: "2.15.4", goMods: all(""), fails: true},
		{name: "only packages/daemon/go.mod's replace removed",
			value: "9e6ca93", linked: "2.15.4", goMods: map[string]string{
				"packages/envoy/go.mod":       goMod(cut),
				"packages/daemon/go.mod":      goMod(""),
				"packages/envoy/infra/go.mod": goMod(cut),
			}, fails: true},
		{name: "a linked nats-server whose version is not the one Envoy's go.mod requires",
			value: "9e6ca93", linked: "2.15.5", goMods: all(cut), fails: true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			problems := stampProblemsOf(t, fixture.value, fixture.linked, fixture.goMods)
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

// The servers this module builds announce the release Envoy's go.mod links, its required version
// and the start of its replace's commit, as testnats.HubImage does: an in-process server of this
// test binary, and natsd. Each is held to go.mod, never to the stamp's value, so a value that
// drifts from go.mod fails here as well.
func TestTheRuleStampsTheModuleBuiltServers(t *testing.T) {
	wantVersion, wantCommit := replacedRelease(t)
	_, inProcess := Start(t)
	for _, built := range []struct{ name, url string }{
		{"the in-process server", inProcess},
		{"natsd", natsdURL(t)},
	} {
		version, commit := serverAnnounces(t, built.url)
		switch {
		case commit == "":
			t.Errorf("%s announces version %s and no git_commit, so the stamp rule did not build it: under go, build it and run go test with the flags %s prints", built.name, version, stampHelper)
		case version != wantVersion || commit != wantCommit[:7]:
			t.Errorf("%s announces version %s and git_commit %s, and %s requires nats-server v%s and replaces it with the fork at %s",
				built.name, version, commit, envoyGoMod, wantVersion, wantCommit)
		}
	}
}
