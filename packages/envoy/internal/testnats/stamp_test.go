package testnats

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/testcheckout"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

var stampLine = regexp.MustCompile(`(?m)^NATS_SERVER_GIT_COMMIT = "([0-9a-f]{7,40})"$`)

func stampValueOf(text string) (string, error) {
	lines := stampLine.FindAllStringSubmatch(text, -1)
	if len(lines) != 1 {
		return "", fmt.Errorf("%s holds %d lines NATS_SERVER_GIT_COMMIT = \"<hex commit>\", not one", stampValueFile, len(lines))
	}
	return lines[0][1], nil
}

func stampProblems(stampFile, linked string, goMods map[string]string) []string {
	value, err := stampValueOf(stampFile)
	if err != nil {
		return []string{err.Error()}
	}
	releases, err := linkedReleasesOf(goMods, stampFile)
	if err != nil {
		return []string{err.Error()}
	}
	var problems []string
	for _, name := range stampModules {
		if commit := releases[name].commit; value != commit[:7] {
			problems = append(problems, fmt.Sprintf("the stamp's value %s (%s) is not %s, the start of the commit %s that %s links nats-server at", value, stampValueFile, commit[:7], commit, name))
		}
	}
	if version := releases[envoyGoMod].version; linked != version {
		problems = append(problems, fmt.Sprintf("the linked nats-server is %s, and %s requires v%s", linked, envoyGoMod, version))
	}
	return problems
}

// The one value the stamp rule stamps as nats-server's gitCommit is the start of the commit that
// each of the three modules links nats-server at, the git_commit testnats.HubImage announces: the
// commit that its replace names or, where none of the three has a replace, the commit of the stock
// release that it requires. The nats-server the build links is the release that Envoy's go.mod
// requires. The fixtures are the heads a move of a go.mod or of the value alone would make, and
// the head of a whole move to a stock release.
func TestTheStampValueIsTheReplacedCommit(t *testing.T) {
	stampFile := repositoryFile(t, stampValueFile)
	t.Run("this checkout", func(t *testing.T) {
		for _, problem := range stampProblems(stampFile, server.VERSION, repositoryGoMods(t)) {
			t.Error(problem)
		}
	})

	const cut = "replace github.com/nats-io/nats-server/v2 => github.com/sjawhar/nats-server/v2 v2.0.0-20261221025907-9e6ca93e0c1f"
	const moved = "replace github.com/nats-io/nats-server/v2 => github.com/sjawhar/nats-server/v2 v2.0.0-20261230120000-1234567890ab"
	const stockByFork = "replace github.com/nats-io/nats-server/v2 => github.com/sjawhar/nats-server/v2 v2.0.0-20261215131837-0045630c9d65"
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
	unrecorded := all("")
	for name, text := range unrecorded {
		unrecorded[name] = strings.ReplaceAll(text, "v2.15.4", "v2.99.0")
	}
	for _, fixture := range []struct {
		name   string
		value  string
		linked string
		goMods map[string]string
		commit string
		fails  bool
	}{
		{name: "the first cut: the three replaces at 9e6ca93e0c1f and the value 9e6ca93",
			value: "9e6ca93", linked: "2.15.4", goMods: all(cut), commit: "9e6ca93e0c1f"},
		{name: "a replace in a replace block",
			value: "9e6ca93", linked: "2.15.4", goMods: map[string]string{
				"packages/envoy/go.mod":       goMod(cut),
				"packages/daemon/go.mod":      goMod("replace (\n\tgithub.com/gorilla/websocket => github.com/gorilla/websocket v1.5.4\n\t" + strings.TrimPrefix(cut, "replace ") + "\n)"),
				"packages/envoy/infra/go.mod": goMod(cut),
			}, commit: "9e6ca93e0c1f"},
		{name: "stock 2.15.4: no replace in any of the three and the value at the release's commit",
			value: "0045630", linked: "2.15.4", goMods: all(""), commit: "0045630c9d65e23d6173642b071d4c5d78d0de87"},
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
		{name: "packages/daemon/go.mod's replace at another commit than the other two",
			value: "9e6ca93", linked: "2.15.4", goMods: map[string]string{
				"packages/envoy/go.mod":       goMod(cut),
				"packages/daemon/go.mod":      goMod(moved),
				"packages/envoy/infra/go.mod": goMod(cut),
			}, fails: true},
		{name: "only packages/daemon/go.mod's replace kept, at the stock release's own commit",
			value: "0045630", linked: "2.15.4", goMods: map[string]string{
				"packages/envoy/go.mod":       goMod(""),
				"packages/daemon/go.mod":      goMod(stockByFork),
				"packages/envoy/infra/go.mod": goMod(""),
			}, fails: true},
		{name: "a replace of the required version alone",
			value: "9e6ca93", linked: "2.15.4", goMods: all(strings.Replace(cut, " =>", " v2.15.4 =>", 1)), fails: true},
		{name: "a stock release whose commit is not recorded",
			value: "0045630", linked: "2.99.0", goMods: unrecorded, fails: true},
		{name: "a linked nats-server whose version is not the one Envoy's go.mod requires",
			value: "9e6ca93", linked: "2.15.5", goMods: all(cut), fails: true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			stamped := stampLine.ReplaceAllString(stampFile, `NATS_SERVER_GIT_COMMIT = "`+fixture.value+`"`)
			problems := stampProblems(stamped, fixture.linked, fixture.goMods)
			if fixture.fails {
				if len(problems) == 0 {
					t.Errorf("the rule passes this head")
				}
				return
			}
			for _, problem := range problems {
				t.Errorf("the rule fails this head: %s", problem)
			}
			releases, err := linkedReleasesOf(fixture.goMods, stamped)
			if err != nil {
				t.Fatal(err)
			}
			if envoy := releases[envoyGoMod]; envoy.version != "2.15.4" || envoy.commit != fixture.commit {
				t.Errorf("the servers' version tests would hold them to %s at %s, not to 2.15.4 at %s", envoy.version, envoy.commit, fixture.commit)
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
// and the start of the commit that its replace names or, with no replace, of that release's own, as
// testnats.HubImage does: an in-process server of this test binary, and natsd. Each is held to that
// commit, never to the stamp's value, so a value that drifts from go.mod fails here as well.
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
			t.Error(UnstampedRefusal(built.name, version, "packages/envoy/internal/testnats", t.Name()))
		case version != wantVersion || commit != wantCommit[:7]:
			t.Errorf("%s announces version %s and git_commit %s, and %s links nats-server v%s at %s",
				built.name, version, commit, envoyGoMod, wantVersion, wantCommit)
		}
	}
}

// A stand-in go prints the arguments that the shell gives it for the refusal's command at the
// repository's root, so the command fails here once the script moves or prints other flags.
func TestTheRefusalOfAnUnstampedServerPrintsTheCommandThatStampsIt(t *testing.T) {
	value, err := stampValueOf(repositoryFile(t, stampValueFile))
	if err != nil {
		t.Fatal(err)
	}
	refusal := UnstampedRefusal("the in-process server", "2.15.4", "packages/envoy/internal/testnats", "TestX")
	_, command, found := strings.Cut(refusal, "run: ")
	if !found {
		t.Fatalf("the refusal prints no command: %s", refusal)
	}
	shell := exec.Command("bash", "-c", "go() { printf '%s\\n' \"$@\"; }\n"+command)
	shell.Dir = testcheckout.RepositoryRoot(t)
	out, err := shell.Output()
	if err != nil {
		t.Fatalf("%s: %v", command, err)
	}
	want := strings.Join([]string{
		"test", "-buildvcs=false", "-ldflags=-X=" + natsServerModule + "/server.gitCommit=" + value,
		"-tags", "testhooks", "-count=1", "-run", "^TestX$", "./packages/envoy/internal/testnats",
	}, "\n") + "\n"
	if string(out) != want {
		t.Errorf("%s gives go the arguments\n%swant\n%s", command, out, want)
	}
}
