package window

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/mod/module"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lastseqfault/asks"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

const (
	firstCut = "v2.0.0-20261221025907-9e6ca93e0c1f"
	laterCut = "v2.0.0-20261224093000-abc1234def56"
	thirdCut = "v2.0.0-20261224094500-def5678abc12"
)

type fixture struct {
	files    map[string]string
	releases map[string]string
}

func headOf(envoy, daemon []string, records map[string]string) fixture {
	f := fixture{files: map[string]string{
		"go.work":                "go 1.27.3\n\nuse (\n\t./packages/daemon\n\t./packages/envoy\n\t./tools\n)\n",
		"packages/envoy/go.mod":  goMod("github.com/sjawhar/envoy", envoy...),
		"packages/daemon/go.mod": goMod("github.com/sjawhar/legion/daemon", daemon...),
		"tools/go.mod":           goMod("github.com/sjawhar/legion/tools"),
	}, releases: map[string]string{}}
	for commit, text := range records {
		f.files[CutRecords+"/"+commit] = text
	}
	return f
}

func goMod(path string, lines ...string) string {
	text := "module " + path + "\n\ngo 1.27.3\n"
	for _, line := range lines {
		text += "\n" + line + "\n"
	}
	return text
}

func requires(version string) string {
	return "require github.com/nats-io/nats-server/v2 " + version
}

func forkAt(version string) string {
	return "replace github.com/nats-io/nats-server/v2 => github.com/sjawhar/nats-server/v2 " + version
}

func (f fixture) at(version, release string) fixture {
	f.releases[version] = release
	return f
}

func (f fixture) write(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for path, text := range f.files {
		path = filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func (f fixture) constGo(m module.Version) ([]byte, error) {
	release, ok := f.releases[m.Version]
	if !ok {
		return nil, fmt.Errorf("no source of %s: %w", m, fs.ErrNotExist)
	}
	return []byte("package server\n\nconst (\n\t// VERSION is the current version for the server.\n\tVERSION = \"" + release + "\"\n\n\tPROTO = 1\n)\n"), nil
}

func (f fixture) head(t *testing.T) Head {
	t.Helper()
	h, err := ReadHead(f.write(t), f.constGo)
	if err != nil {
		t.Fatalf("read the head: %v", err)
	}
	return h
}

func shippedFix(firstFixed map[string]string) map[string]asks.Ask {
	all := []string{"two_holders", "skipped", "lost"}
	records := map[string]asks.Ask{"dispatch://EXAMPLE-1/ask/patch": {Answer: asks.AnswerPatch, Kinds: all}}
	for line, release := range firstFixed {
		records[asks.ReleasePage(release)] = asks.Ask{Answer: asks.AnswerMinimum, Kinds: all, Build: natsversion.HubBuild{Version: release}, Line: line, FirstFixed: release}
	}
	return records
}

// laterShippedFix holds the shipped-fix record of a head that links a later release, 2.15.7, than
// its line's first fixed one, 2.15.5.
func laterShippedFix() map[string]asks.Ask {
	records := shippedFix(nil)
	records[asks.ReleasePage("2.15.7")] = asks.Ask{Answer: asks.AnswerMinimum, Kinds: []string{"two_holders", "skipped", "lost"}, Build: natsversion.HubBuild{Version: "2.15.7"}, Line: "2.15", FirstFixed: "2.15.5"}
	return records
}

func withoutWhy(t *testing.T, p Plan) string {
	t.Helper()
	var kept []string
	why := false
	for line := range strings.Lines(p.String()) {
		if strings.HasPrefix(line, "why: ") {
			why = len(strings.TrimSpace(strings.TrimPrefix(line, "why: "))) > 0
			continue
		}
		kept = append(kept, line)
	}
	if !why {
		t.Errorf("the plan says no why:\n%s", p)
	}
	return strings.Join(kept, "")
}

// The window is open, by the head's files alone, where the replace names a cut whose record says
// that it carries the fix's member, or where the release Envoy links, the cut's VERSION under a
// replace and otherwise the required release, is at or above the first fixed release that its own
// line's shipped-fix record names, whatever a cut's record says; General or the minimum closes it
// whatever the records say. Inside it, build (2) is the linked cut with the member reverted, or,
// on a fixed release, NATS's release before the line's first fixed one, or that first fixed
// release reverted where the line has none before it, never computed from go.mod's release. The
// source read of a cut's member applies to every cut below its line's first fixed release.
func TestThePlanOfAHead(t *testing.T) {
	t.Parallel()
	member := map[string]string{"9e6ca93": "member: no\nbase: no\n", "abc1234": "member: yes\nbase: no\n"}
	fixedBase := map[string]string{"abc1234": "member: no\nbase: yes\n"}
	held := natsversion.HubRule{Hold: []natsversion.Service{natsversion.ServiceRoleService}, Patched: []natsversion.HubBuild{{Version: "2.15.4", GitCommit: "abc1234"}}}
	for _, row := range []struct {
		name string
		f    fixture
		r    Records
		want string
	}{
		{"the first cut, which records no member, with no shipped-fix record: one build",
			headOf([]string{requires("v2.15.4"), forkAt(firstCut)}, nil, member).at(firstCut, "2.15.4"),
			Records{Asks: shippedFix(nil)}, `window: closed
linked: github.com/sjawhar/nats-server/v2@v2.0.0-20261221025907-9e6ca93e0c1f
release: 2.15.4
line: 2.15
cut: 9e6ca93
member: no
first-fixed: none
source-read: yes
without-fix: none
without-fix-module: none
`},
		{"a cut whose record says that it carries the member, listed or not: two builds, the second the cut with the member reverted",
			headOf([]string{requires("v2.15.4"), forkAt(laterCut)}, nil, member).at(laterCut, "2.15.4"),
			Records{Asks: shippedFix(nil)}, `window: open
linked: github.com/sjawhar/nats-server/v2@v2.0.0-20261224093000-abc1234def56
release: 2.15.4
line: 2.15
cut: abc1234
member: yes
first-fixed: none
source-read: yes
without-fix: reverse-member
without-fix-module: github.com/sjawhar/nats-server/v2@v2.0.0-20261224093000-abc1234def56
`},
		{"that cut once the minimum is set: one build",
			headOf([]string{requires("v2.15.4"), forkAt(laterCut)}, nil, member).at(laterCut, "2.15.4"),
			Records{Asks: shippedFix(map[string]string{"2.15": "2.15.5"}), Hub: natsversion.HubRule{Minimum: "2.15.5"}}, `window: closed
linked: github.com/sjawhar/nats-server/v2@v2.0.0-20261224093000-abc1234def56
release: 2.15.4
line: 2.15
cut: abc1234
member: yes
first-fixed: 2.15.5
source-read: yes
without-fix: none
without-fix-module: none
`},
		{"that cut once the list's general value is set: one build",
			headOf([]string{requires("v2.15.4"), forkAt(laterCut)}, nil, member).at(laterCut, "2.15.4"),
			Records{Asks: shippedFix(nil), Hub: natsversion.HubRule{General: true, Patched: held.Patched}}, `window: closed
linked: github.com/sjawhar/nats-server/v2@v2.0.0-20261224093000-abc1234def56
release: 2.15.4
line: 2.15
cut: abc1234
member: yes
first-fixed: none
source-read: yes
without-fix: none
without-fix-module: none
`},
		{"that cut listed under a hold, with neither value set: two builds",
			headOf([]string{requires("v2.15.4"), forkAt(laterCut)}, nil, member).at(laterCut, "2.15.4"),
			Records{Asks: shippedFix(nil), Hub: held}, `window: open
linked: github.com/sjawhar/nats-server/v2@v2.0.0-20261224093000-abc1234def56
release: 2.15.4
line: 2.15
cut: abc1234
member: yes
first-fixed: none
source-read: yes
without-fix: reverse-member
without-fix-module: github.com/sjawhar/nats-server/v2@v2.0.0-20261224093000-abc1234def56
`},
		{"go.mod on NATS's first fixed release: build (2) is the release before it, stock",
			headOf([]string{requires("v2.15.5")}, nil, nil),
			Records{Asks: shippedFix(map[string]string{"2.15": "2.15.5"})}, `window: open
linked: github.com/nats-io/nats-server/v2@v2.15.5
release: 2.15.5
line: 2.15
cut: none
member: none
first-fixed: 2.15.5
source-read: no
without-fix: last-release
without-fix-module: github.com/nats-io/nats-server/v2@v2.15.4
`},
		{"go.mod on a later fixed release than the record's first: build (2) is still the release before the first fixed one",
			headOf([]string{requires("v2.15.7")}, nil, nil),
			Records{Asks: laterShippedFix()}, `window: open
linked: github.com/nats-io/nats-server/v2@v2.15.7
release: 2.15.7
line: 2.15
cut: none
member: none
first-fixed: 2.15.5
source-read: no
without-fix: last-release
without-fix-module: github.com/nats-io/nats-server/v2@v2.15.4
`},
		{"General closes the window of NATS's first fixed release: one build",
			headOf([]string{requires("v2.15.5")}, nil, nil),
			Records{Asks: shippedFix(map[string]string{"2.15": "2.15.5"}), Hub: natsversion.HubRule{General: true, Patched: held.Patched}}, `window: closed
linked: github.com/nats-io/nats-server/v2@v2.15.5
release: 2.15.5
line: 2.15
cut: none
member: none
first-fixed: 2.15.5
source-read: no
without-fix: none
without-fix-module: none
`},
		{"the minimum closes the window of NATS's first fixed release: one build",
			headOf([]string{requires("v2.15.5")}, nil, nil),
			Records{Asks: shippedFix(map[string]string{"2.15": "2.15.5"}), Hub: natsversion.HubRule{Minimum: "2.15.5"}}, `window: closed
linked: github.com/nats-io/nats-server/v2@v2.15.5
release: 2.15.5
line: 2.15
cut: none
member: none
first-fixed: 2.15.5
source-read: no
without-fix: none
without-fix-module: none
`},
		{"General closes the window of a later fixed release than the record's first: one build",
			headOf([]string{requires("v2.15.7")}, nil, nil),
			Records{Asks: laterShippedFix(), Hub: natsversion.HubRule{General: true, Patched: held.Patched}}, `window: closed
linked: github.com/nats-io/nats-server/v2@v2.15.7
release: 2.15.7
line: 2.15
cut: none
member: none
first-fixed: 2.15.5
source-read: no
without-fix: none
without-fix-module: none
`},
		{"the minimum closes the window of a later fixed release than the record's first: one build",
			headOf([]string{requires("v2.15.7")}, nil, nil),
			Records{Asks: laterShippedFix(), Hub: natsversion.HubRule{Minimum: "2.15.5"}}, `window: closed
linked: github.com/nats-io/nats-server/v2@v2.15.7
release: 2.15.7
line: 2.15
cut: none
member: none
first-fixed: 2.15.5
source-read: no
without-fix: none
without-fix-module: none
`},
		{"go.mod below its line's first fixed release: one build",
			headOf([]string{requires("v2.15.4")}, nil, nil),
			Records{Asks: shippedFix(map[string]string{"2.15": "2.15.5"})}, `window: closed
linked: github.com/nats-io/nats-server/v2@v2.15.4
release: 2.15.4
line: 2.15
cut: none
member: none
first-fixed: 2.15.5
source-read: no
without-fix: none
without-fix-module: none
`},
		{"a pre-release of the first fixed release is no fixed release: one build",
			headOf([]string{requires("v2.15.5-RC.1")}, nil, nil),
			Records{Asks: shippedFix(map[string]string{"2.15": "2.15.5"})}, `window: closed
linked: github.com/nats-io/nats-server/v2@v2.15.5-RC.1
release: 2.15.5-RC.1
line: 2.15
cut: none
member: none
first-fixed: 2.15.5
source-read: no
without-fix: none
without-fix-module: none
`},
		{"a cut on the fixed base, whose record says no member: two builds, the second the release before the first fixed one, and no source read",
			headOf([]string{requires("v2.15.4"), forkAt(laterCut)}, nil, fixedBase).at(laterCut, "2.15.5"),
			Records{Asks: shippedFix(map[string]string{"2.15": "2.15.5"})}, `window: open
linked: github.com/sjawhar/nats-server/v2@v2.0.0-20261224093000-abc1234def56
release: 2.15.5
line: 2.15
cut: abc1234
member: no
first-fixed: 2.15.5
source-read: no
without-fix: last-release
without-fix-module: github.com/nats-io/nats-server/v2@v2.15.4
`},
		{"a cut on a later fixed release than the record's first, its record saying no member: the same build (2)",
			headOf([]string{requires("v2.15.4"), forkAt(laterCut)}, nil, fixedBase).at(laterCut, "2.15.6"),
			Records{Asks: shippedFix(map[string]string{"2.15": "2.15.5"})}, `window: open
linked: github.com/sjawhar/nats-server/v2@v2.0.0-20261224093000-abc1234def56
release: 2.15.6
line: 2.15
cut: abc1234
member: no
first-fixed: 2.15.5
source-read: no
without-fix: last-release
without-fix-module: github.com/nats-io/nats-server/v2@v2.15.4
`},
		{"a cut whose VERSION names a fixed base is on that base whatever its record and the require say",
			headOf([]string{requires("v2.15.4"), forkAt(laterCut)}, nil, member).at(laterCut, "2.15.5"),
			Records{Asks: shippedFix(map[string]string{"2.15": "2.15.5"})}, `window: open
linked: github.com/sjawhar/nats-server/v2@v2.0.0-20261224093000-abc1234def56
release: 2.15.5
line: 2.15
cut: abc1234
member: yes
first-fixed: 2.15.5
source-read: no
without-fix: last-release
without-fix-module: github.com/nats-io/nats-server/v2@v2.15.4
`},
		{"a cut on a 2.16 base while the require stays on 2.15 takes line 2.16's record",
			headOf([]string{requires("v2.15.4"), forkAt(firstCut)}, nil, member).at(firstCut, "2.16.1"),
			Records{Asks: shippedFix(map[string]string{"2.15": "2.15.5", "2.16": "2.16.2"})}, `window: closed
linked: github.com/sjawhar/nats-server/v2@v2.0.0-20261221025907-9e6ca93e0c1f
release: 2.16.1
line: 2.16
cut: 9e6ca93
member: no
first-fixed: 2.16.2
source-read: yes
without-fix: none
without-fix-module: none
`},
		{"a line whose first fixed release has none before it: build (2) is that release with the fix's commits reverted",
			headOf([]string{requires("v2.16.0")}, nil, nil),
			Records{Asks: shippedFix(map[string]string{"2.16": "2.16.0"})}, `window: open
linked: github.com/nats-io/nats-server/v2@v2.16.0
release: 2.16.0
line: 2.16
cut: none
member: none
first-fixed: 2.16.0
source-read: no
without-fix: reverted-release
without-fix-module: github.com/nats-io/nats-server/v2@v2.16.0
`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p, err := row.f.head(t).Plan(row.r)
			if err != nil {
				t.Fatalf("plan: %v", err)
			}
			if got := withoutWhy(t, p); got != row.want {
				t.Errorf("the plan is\n%s\nwant\n%s", got, row.want)
			}
		})
	}
}

// No plan is made where the head's files cannot decide one: records out of asks' form, a
// FirstFixed that names an -RC build among them; a hub rule no release may carry, whose minimum
// would otherwise close the window; a replace that names no cut, as a directory does; a cut with no
// record, or a record that lacks a statement.
func TestAHeadWhoseFilesDecideNoPlanIsRefused(t *testing.T) {
	t.Parallel()
	rc := shippedFix(nil)
	rc[asks.ReleasePage("2.15.5-RC.1")] = asks.Ask{Answer: asks.AnswerMinimum, Kinds: []string{"lost"}, Line: "2.15", FirstFixed: "2.15.5-RC.1"}
	for _, row := range []struct {
		name  string
		f     fixture
		r     Records
		fails string
	}{
		{"a FirstFixed that names an -RC build",
			headOf([]string{requires("v2.15.5")}, nil, nil), Records{Asks: rc}, "pre-release"},
		{"a minimum whose patch is no number, over a cut that carries the member",
			headOf([]string{requires("v2.15.4"), forkAt(laterCut)}, nil, map[string]string{"abc1234": "member: yes\nbase: no\n"}).at(laterCut, "2.15.4"), Records{Asks: shippedFix(nil), Hub: natsversion.HubRule{Minimum: "2.15.x"}}, `the minimum "2.15.x" is no NATS release`},
		{"a minimum that is a pre-release, over a fixed release",
			headOf([]string{requires("v2.15.5")}, nil, nil), Records{Asks: shippedFix(map[string]string{"2.15": "2.15.5"}), Hub: natsversion.HubRule{Minimum: "2.15.5-RC.1"}}, `the minimum "2.15.5-RC.1" is no NATS release`},
		{"a general value on no patched build, over a fixed release",
			headOf([]string{requires("v2.15.5")}, nil, nil), Records{Asks: shippedFix(map[string]string{"2.15": "2.15.5"}), Hub: natsversion.HubRule{General: true}}, "rests on no patched build"},
		{"a cut with no record",
			headOf([]string{requires("v2.15.4"), forkAt(thirdCut)}, nil, nil).at(thirdCut, "2.15.4"), Records{Asks: shippedFix(nil)}, "no record of the cut def5678"},
		{"a cut record that lacks its base statement",
			headOf([]string{requires("v2.15.4"), forkAt(laterCut)}, nil, map[string]string{"abc1234": "member: yes\n"}).at(laterCut, "2.15.4"), Records{Asks: shippedFix(nil)}, "whether its base carries the fix"},
		{"a replace by a directory",
			headOf([]string{requires("v2.15.4"), "replace github.com/nats-io/nats-server/v2 => ../nats-server"}, nil, nil), Records{Asks: shippedFix(nil)}, "names no cut"},
		{"a replace by a release tag, which names no commit",
			headOf([]string{requires("v2.15.4"), forkAt("v2.15.4-envoy.1")}, nil, nil).at("v2.15.4-envoy.1", "2.15.4"), Records{Asks: shippedFix(nil)}, "names no cut"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, err := row.f.head(t).Plan(row.r)
			if err == nil || !strings.Contains(err.Error(), row.fails) {
				t.Errorf("plan answered %v, want an error naming %q", err, row.fails)
			}
		})
	}
}

// The head judge fails a head whose hub rule no release may carry, since the head has no plan, and
// so no window whose second build the judge could ask for.
func TestTheHeadJudgeFailsAHubRuleNoReleaseMayCarry(t *testing.T) {
	t.Parallel()
	h := headOf([]string{requires("v2.15.5")}, nil, nil).head(t)
	for _, row := range []struct {
		name string
		hub  natsversion.HubRule
		want string
	}{
		{"a minimum whose patch is no number", natsversion.HubRule{Minimum: "2.15.x"}, "[hub-rule-invalid]"},
		{"a minimum that is a pre-release", natsversion.HubRule{Minimum: "2.15.5-RC.1"}, "[hub-rule-invalid]"},
		{"a minimum that is a release", natsversion.HubRule{Minimum: "2.15.5"}, "[]"},
	} {
		var broken []Rule
		for _, f := range h.Judge(Records{Asks: shippedFix(map[string]string{"2.15": "2.15.5"}), Hub: row.hub}, Placement{}) {
			broken = append(broken, f.Rule)
		}
		if got := fmt.Sprint(broken); got != row.want {
			t.Errorf("%s: the judge found %s, want %s", row.name, got, row.want)
		}
	}
}

// A release is fixed where it is at or above the first fixed release that its own line's
// shipped-fix record names: a record of another line, and the release a record's Build names,
// decide nothing.
func TestAReleaseIsFixedByItsOwnLinesRecord(t *testing.T) {
	t.Parallel()
	line215 := shippedFix(map[string]string{"2.15": "2.15.5"})
	laterBuild := laterShippedFix()
	for _, row := range []struct {
		name, release string
		records       map[string]asks.Ask
		want          string
	}{
		{"the first fixed release", "2.15.5", line215, "2.15.5"},
		{"a later release of the line", "2.15.7", line215, "2.15.5"},
		{"the release before the first fixed one", "2.15.4", line215, ""},
		{"a pre-release of the first fixed release", "2.15.5-RC.1", line215, ""},
		{"a release between the first fixed one and the record's build", "2.15.6", laterBuild, "2.15.5"},
		{"a release of a line with no record", "2.16.0", line215, ""},
		{"a release of a line whose own record names a later release", "2.16.1", shippedFix(map[string]string{"2.15": "2.15.5", "2.16": "2.16.2"}), ""},
		{"no release, against a record that names no line", "", map[string]asks.Ask{"no line": {Answer: asks.AnswerMinimum, FirstFixed: "2.15.5"}}, ""},
		{"no record", "2.15.7", nil, ""},
	} {
		if got := FixedRelease(row.release, row.records); got != row.want {
			t.Errorf("%s: FixedRelease(%q) = %q, want %q", row.name, row.release, got, row.want)
		}
	}
}

// A head is read from go.work, the go.mod of each module it uses and, under a replace by a module
// version, the replacement's server/const.go; a head whose go.work does not use Envoy's module,
// whose Envoy go.mod requires no nats-server, or whose replacement's const.go names no VERSION is
// refused.
func TestAHeadIsReadFromItsModuleFiles(t *testing.T) {
	t.Parallel()
	f := headOf([]string{requires("v2.15.4"), forkAt(firstCut)}, []string{requires("v2.15.4"), forkAt(firstCut)}, nil).at(firstCut, "2.15.4")
	f.files["go.work"] += "\nreplace github.com/nats-io/nats-server/v2 => github.com/sjawhar/nats-server/v2 " + firstCut + "\n"
	h := f.head(t)
	fork := module.Version{Path: "github.com/sjawhar/nats-server/v2", Version: firstCut}
	if h.Require != "v2.15.4" || h.Replace == nil || h.Replace.New != fork || h.Replace.Old != "" || h.Release != "2.15.4" {
		t.Errorf("Envoy links require %q, replace %+v, release %q; want v2.15.4, %v and 2.15.4", h.Require, h.Replace, h.Release, fork)
	}
	var paths []string
	for _, file := range h.Files {
		paths = append(paths, fmt.Sprintf("%s require=%q replaces=%d", file.Path, file.Require, len(file.Replaces)))
	}
	if got, want := strings.Join(paths, "\n"), "go.work require=\"\" replaces=1\npackages/daemon/go.mod require=\"v2.15.4\" replaces=1\npackages/envoy/go.mod require=\"v2.15.4\" replaces=1\ntools/go.mod require=\"\" replaces=0"; got != want {
		t.Errorf("the head's module files are\n%s\nwant\n%s", got, want)
	}

	noEnvoy := headOf([]string{requires("v2.15.4")}, nil, nil)
	noEnvoy.files["go.work"] = "go 1.27.3\n\nuse ./packages/daemon\n"
	noVersion := headOf([]string{requires("v2.15.4"), forkAt(firstCut)}, nil, nil)
	for _, row := range []struct {
		name    string
		f       fixture
		constGo func(module.Version) ([]byte, error)
		fails   string
	}{
		{"a go.work that does not use Envoy's module", noEnvoy, noEnvoy.constGo, "uses no packages/envoy"},
		{"an Envoy go.mod that requires no nats-server", headOf(nil, nil, nil), nil, "requires no github.com/nats-io/nats-server/v2"},
		{"a replacement whose source is missing", noVersion, noVersion.constGo, "no source of"},
		{"a replacement whose const.go names no VERSION", noVersion, func(module.Version) ([]byte, error) { return []byte("package server\n\nconst PROTO = 1\n"), nil }, "declares no VERSION"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, err := ReadHead(row.f.write(t), row.constGo)
			if err == nil || !strings.Contains(err.Error(), row.fails) {
				t.Errorf("ReadHead answered %v, want an error naming %q", err, row.fails)
			}
		})
	}
}

// forced-order.sh hands the plan each build (2) it would copy, and the plan refuses any but its
// own: a release at or above the line's first fixed release, other than the reverted first fixed
// release of a line with none before it, an -RC build, and any build outside the window.
func TestThePlanRefusesEveryBuildWithoutTheFixButItsOwn(t *testing.T) {
	t.Parallel()
	nats := func(version string) module.Version { return module.Version{Path: NATSServer, Version: version} }
	fixed := headOf([]string{requires("v2.15.7")}, nil, nil)
	reverted := headOf([]string{requires("v2.16.0")}, nil, nil)
	cut := headOf([]string{requires("v2.15.4"), forkAt(laterCut)}, nil, map[string]string{"abc1234": "member: yes\nbase: no\n"}).at(laterCut, "2.15.4")
	closed := headOf([]string{requires("v2.15.4")}, nil, nil)
	for _, row := range []struct {
		name      string
		f         fixture
		firstFix  map[string]string
		candidate module.Version
		fails     string
	}{
		{"the release before the first fixed one", fixed, map[string]string{"2.15": "2.15.5"}, nats("v2.15.4"), ""},
		{"the first fixed release", fixed, map[string]string{"2.15": "2.15.5"}, nats("v2.15.5"), "at or above"},
		{"the release just before go.mod's", fixed, map[string]string{"2.15": "2.15.5"}, nats("v2.15.6"), "at or above"},
		{"an -RC build", fixed, map[string]string{"2.15": "2.15.5"}, nats("v2.15.5-RC.1"), "pre-release"},
		{"an earlier release than the one before the first fixed one", fixed, map[string]string{"2.15": "2.15.5"}, nats("v2.15.3"), "not the plan's"},
		{"the reverted first fixed release of a line with none before it", reverted, map[string]string{"2.16": "2.16.0"}, nats("v2.16.0"), ""},
		{"the linked cut, for the cut with the member", cut, nil, module.Version{Path: "github.com/sjawhar/nats-server/v2", Version: laterCut}, ""},
		{"stock 2.15.4, for the cut with the member", cut, nil, nats("v2.15.4"), "not the plan's"},
		{"any build outside the window", closed, nil, nats("v2.15.3"), "outside the two-build window"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p, err := row.f.head(t).Plan(Records{Asks: shippedFix(row.firstFix)})
			if err != nil {
				t.Fatalf("plan: %v", err)
			}
			err = p.RefuseWithoutFix(row.candidate)
			switch {
			case row.fails == "" && err != nil:
				t.Errorf("the plan refuses %s: %v", row.candidate, err)
			case row.fails != "" && (err == nil || !strings.Contains(err.Error(), row.fails)):
				t.Errorf("the plan answered %v for %s, want a refusal naming %q", err, row.candidate, row.fails)
			}
		})
	}
}

// The declaration file names its two lists as Starlark lists of strings, each once; a list of
// anything else, or a name given twice, is refused, and a name the file does not give is an empty
// list.
func TestThePlacementIsReadFromTheDeclarationFile(t *testing.T) {
	t.Parallel()
	const doc = "\"\"\"The packages; FAULT_CASE_PACKAGES = [\"./x/\"] in words.\"\"\"\n\n"
	for _, row := range []struct {
		name, text string
		want       Placement
		fails      string
	}{
		{"both lists", doc + "FAULT_CASE_PACKAGES = [\n    \"./cmd/listener/\",\n    \"./internal/lastseqfault/\",\n]\n\nSECOND_BUILD_PACKAGES = [\"./cmd/listener/\"]\n",
			Placement{FaultCases: []string{"./cmd/listener/", "./internal/lastseqfault/"}, SecondBuild: []string{"./cmd/listener/"}}, ""},
		{"no second build", doc + "FAULT_CASE_PACKAGES = [\"./cmd/listener/\"]\n",
			Placement{FaultCases: []string{"./cmd/listener/"}}, ""},
		{"an empty second build", doc + "FAULT_CASE_PACKAGES = [\"./cmd/listener/\"]\n\nSECOND_BUILD_PACKAGES = []\n",
			Placement{FaultCases: []string{"./cmd/listener/"}}, ""},
		{"a list made of other names", doc + "SECOND_BUILD_PACKAGES = FAULT_CASE_PACKAGES\n", Placement{}, "is not a list of strings"},
		{"a list that holds a name", doc + "SECOND_BUILD_PACKAGES = [\"./cmd/listener/\", OTHER]\n", Placement{}, "is not a list of strings"},
		{"a list that adds another", doc + "SECOND_BUILD_PACKAGES = [\"./cmd/listener/\"] + OTHER\n", Placement{}, "is not a list of strings"},
		{"a list given twice", doc + "SECOND_BUILD_PACKAGES = []\n\nSECOND_BUILD_PACKAGES = [\"./cmd/listener/\"]\n", Placement{}, "more than once"},
		{"an unended list", doc + "SECOND_BUILD_PACKAGES = [\n    \"./cmd/listener/\",\n", Placement{}, "does not end"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := fixture{files: map[string]string{Declaration: row.text}}.write(t)
			got, err := ReadPlacement(root)
			switch {
			case row.fails == "" && err != nil:
				t.Fatalf("read: %v", err)
			case row.fails != "":
				if err == nil || !strings.Contains(err.Error(), row.fails) {
					t.Errorf("read answered %+v, %v; want an error naming %q", got, err, row.fails)
				}
				return
			}
			if fmt.Sprint(got.FaultCases) != fmt.Sprint(row.want.FaultCases) || fmt.Sprint(got.SecondBuild) != fmt.Sprint(row.want.SecondBuild) {
				t.Errorf("read %+v, want %+v", got, row.want)
			}
		})
	}
}

// Under Bazel, the linked module's server/const.go is the file among SourcesEnv's runfiles of
// nats-server's server package that ends in server/const.go, in no repository of this one's own.
func TestTheLinkedConstGoIsTheRunfileOfTheServerPackage(t *testing.T) {
	srcdir := t.TempDir()
	for path, text := range map[string]string{
		"_main/packages/envoy/internal/testnats/server/const.go":              "package server\n\nconst VERSION = \"0.0.1\"\n",
		"gazelle++go_deps+com_github_nats_io_nats_server_v2/server/const.go":  "package server\n\nconst VERSION = \"2.15.4\"\n",
		"gazelle++go_deps+com_github_nats_io_nats_server_v2/server/server.go": "package server\n",
	} {
		path = filepath.Join(srcdir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("TEST_SRCDIR", srcdir)
	t.Setenv(SourcesEnv, "_main/packages/envoy/internal/testnats/server/const.go gazelle++go_deps+com_github_nats_io_nats_server_v2/server/server.go gazelle++go_deps+com_github_nats_io_nats_server_v2/server/const.go")
	data, err := LinkedConstGo(module.Version{Path: "github.com/sjawhar/nats-server/v2", Version: firstCut})
	if err != nil || !strings.Contains(string(data), `"2.15.4"`) {
		t.Errorf("LinkedConstGo answered %q, %v; want nats-server's const.go", data, err)
	}
	t.Setenv(SourcesEnv, "gazelle++go_deps+com_github_nats_io_nats_server_v2/server/server.go")
	if _, err := LinkedConstGo(module.Version{Path: "github.com/sjawhar/nats-server/v2", Version: firstCut}); err == nil || !strings.Contains(err.Error(), "server/const.go") {
		t.Errorf("LinkedConstGo with no const.go among the runfiles answered %v, want an error naming server/const.go", err)
	}
}
