package lastseqfault

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/mod/module"

	"github.com/sjawhar/envoy/internal/lastseqfault/asks"
	"github.com/sjawhar/envoy/internal/lastseqfault/window"
	"github.com/sjawhar/envoy/natsversion"
)

// The head this test reads: the repository's root, from this package's directory.
const headRoot = "../../../.."

// The head's own files break no rule of the head judge: the module files' nats-server lines, the
// cut record of the cut the replace names against its line's shipped-fix record, the second
// build's declaration inside the window, and the hold and the record's services from the first
// listing of a cut that carries the fix on. The judge reads only those files and the linked
// module's server/const.go, so it decides at each head with no build.
func TestLastSeqFaultTheHead(t *testing.T) {
	head, err := window.ReadHead(headRoot, window.LinkedConstGo)
	if err != nil {
		t.Fatalf("read the head: %v", err)
	}
	placement, err := window.ReadPlacement(headRoot)
	if err != nil {
		t.Fatalf("read the second build's declaration: %v", err)
	}
	records := window.CurrentRecords()
	for _, f := range head.Judge(records, placement) {
		t.Errorf("%s: %s", f.Rule, f.Text)
	}
	plan, err := head.Plan(records)
	if err != nil {
		t.Fatalf("plan the head's builds: %v", err)
	}
	t.Logf("the head's plan:\n%s", plan)
}

// The pseudo-versions of the planted heads' cuts: the first cut, 9e6ca93, a later one, abc1234,
// and one no record names, def5678.
const (
	plantedFirstCut = "v2.0.0-20261221025907-9e6ca93e0c1f"
	plantedLaterCut = "v2.0.0-20261224093000-abc1234def56"
	plantedNoRecord = "v2.0.0-20261224094500-def5678abc12"
)

// A plantedHead is a head the judge reads from files: its go.work, which uses packages/daemon,
// packages/envoy and tools and adds work's lines, the nats-server lines of Envoy's and the
// daemon's go.mod, the cut records by commit, the VERSION of the module a replace names, the
// records of asks and their declarations, the hub's rule, and the second build's declaration.
type plantedHead struct {
	work          string
	envoy, daemon []string
	cuts          map[string]string
	release       string
	records       map[string]asks.Ask
	declared      []asks.Declaration
	hub           natsversion.HubRule
	placement     string
}

const (
	bothBuilds     = "FAULT_CASE_PACKAGES = [\"./cmd/listener/\", \"./internal/lastseqfault/\"]\n\nSECOND_BUILD_PACKAGES = [\"./cmd/listener/\", \"./internal/lastseqfault/\"]\n"
	plantedPatch   = "dispatch://EXAMPLE-1/ask/patch"
	plantedDecline = "dispatch://EXAMPLE-1/ask/decline"
)

func plantedRequire(version string) string {
	return "require github.com/nats-io/nats-server/v2 " + version
}

func plantedReplace(version string) string {
	return "replace github.com/nats-io/nats-server/v2 => github.com/sjawhar/nats-server/v2 " + version
}

// plantedRecords are the records of an answered patch ask whose Services are services, of an
// answered decline, and a shipped-fix record of each line firstFixed names, with its FirstFixed.
func plantedRecords(services []natsversion.Service, firstFixed map[string]string) map[string]asks.Ask {
	all := []string{"two_holders", "skipped", "lost"}
	records := map[string]asks.Ask{
		plantedPatch:   {Answer: asks.AnswerPatch, Kinds: all, Services: services},
		plantedDecline: {Answer: asks.AnswerDecline, Kinds: all},
	}
	for line, release := range firstFixed {
		records[asks.ReleasePage(release)] = asks.Ask{Answer: asks.AnswerMinimum, Kinds: all, Build: natsversion.HubBuild{Version: release}, Line: line, FirstFixed: release}
	}
	return records
}

// thisHead is a head shaped as this one: Envoy's go.mod and the daemon's replace nats-server with
// the first cut, a 2.15.4 cut whose record states neither the member nor a fixed base, no line has
// a shipped-fix record, the hub's rule is unset and both lists are declared.
func thisHead() plantedHead {
	return plantedHead{
		envoy:     []string{plantedRequire("v2.15.4"), plantedReplace(plantedFirstCut)},
		daemon:    []string{plantedRequire("v2.15.4"), plantedReplace(plantedFirstCut)},
		cuts:      map[string]string{"9e6ca93": "member: no\nbase: no\n"},
		release:   "2.15.4",
		records:   plantedRecords(nil, nil),
		placement: bothBuilds,
	}
}

// listedHead is a head at T, the pull request that first lists a cut that carries the fix: the
// replace names that cut, abc1234, the rule lists it with a hold of hold, the answered patch
// ask's record names services, and declared are the declarations.
func listedHead(hold, services []natsversion.Service, declared ...asks.Declaration) plantedHead {
	p := thisHead()
	p.envoy = []string{plantedRequire("v2.15.4"), plantedReplace(plantedLaterCut)}
	p.daemon = []string{plantedRequire("v2.15.4")}
	p.cuts = map[string]string{"abc1234": "member: yes\nbase: no\n"}
	p.hub = natsversion.HubRule{Hold: hold, Patched: []natsversion.HubBuild{{Version: "2.15.4", GitCommit: "abc1234"}}}
	p.records = plantedRecords(services, nil)
	p.declared = declared
	return p
}

// declares is a declaration of a row that writer writes, against the record at link.
func declares(writer, link string) asks.Declaration {
	return asks.Declaration{Row: "L1", Owner: "EXAMPLE-2", Writer: writer, Shape: "after-landing", Fault: "leader-copy", Placement: "before-reads", Harms: []string{"lost"}, Ask: link}
}

// judged is the rules the head judge finds p breaks, in its order.
func (p plantedHead) judged(t *testing.T) []window.Rule {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"go.work":                "go 1.27.3\n\nuse (\n\t./packages/daemon\n\t./packages/envoy\n\t./tools\n)\n" + p.work,
		"packages/envoy/go.mod":  plantedModFile("github.com/sjawhar/envoy", p.envoy),
		"packages/daemon/go.mod": plantedModFile("github.com/sjawhar/legion/daemon", p.daemon),
		"tools/go.mod":           plantedModFile("github.com/sjawhar/legion/tools", nil),
		window.Declaration:       p.placement,
	}
	for commit, text := range p.cuts {
		files[window.CutRecords+"/"+commit] = text
	}
	for path, text := range files {
		path = filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	head, err := window.ReadHead(root, func(module.Version) ([]byte, error) {
		return []byte("package server\n\nconst (\n\tVERSION = \"" + p.release + "\"\n)\n"), nil
	})
	if err != nil {
		t.Fatalf("read the planted head: %v", err)
	}
	placement, err := window.ReadPlacement(root)
	if err != nil {
		t.Fatalf("read the planted declaration: %v", err)
	}
	var broken []window.Rule
	for _, f := range head.Judge(window.Records{Asks: p.records, Declared: p.declared, Hub: p.hub}, placement) {
		t.Logf("%s: %s", f.Rule, f.Text)
		broken = append(broken, f.Rule)
	}
	return broken
}

func plantedModFile(path string, lines []string) string {
	text := "module " + path + "\n\ngo 1.27.3\n"
	for _, line := range lines {
		text += "\n" + line + "\n"
	}
	return text
}

// The head judge fails a head whose replace names a cut with no record; whose cut record says
// that its base carries the fix while its line has no shipped-fix record; whose base statement
// disagrees with the cut's VERSION against its own line's FirstFixed, the line being the cut's,
// not the require's; whose cut record lacks a statement; and whose records name an -RC build as
// FirstFixed. It fails a head at which go.work or a used module's go.mod names a nats-server
// replace that Envoy's go.mod does not, or, with no replace in Envoy's go.mod, another release,
// and any versioned replace. Inside the window it fails a head whose files declare no second
// build of each package that holds fault cases. From the first listing of a cut that carries the
// fix, while General and the minimum are unset, it fails a hold that names fewer services than
// the answered patch ask's record, and a record whose Services name fewer services than the
// declarations against that patch; a declaration against a decline needs neither. Each row is a
// planted head beside the rules it must break, none for a head that passes.
func TestLastSeqFaultTheHeadJudge(t *testing.T) {
	pair := []natsversion.Service{natsversion.ServiceCatchUp, natsversion.ServiceFanOut}
	all := []natsversion.Service{natsversion.ServiceCatchUp, natsversion.ServiceFanOut, natsversion.ServiceRoleService}
	for _, row := range []struct {
		name string
		head func(p *plantedHead)
		want []window.Rule
	}{
		{"a head shaped as this one passes", func(*plantedHead) {}, nil},

		{"a replace that names a cut with no record fails", func(p *plantedHead) {
			p.envoy = []string{plantedRequire("v2.15.4"), plantedReplace(plantedNoRecord)}
			p.daemon = nil
		}, []window.Rule{window.RuleCutUnrecorded}},
		{"a cut record that says its base carries the fix fails while its line has no shipped-fix record", func(p *plantedHead) {
			p.cuts["9e6ca93"] = "member: no\nbase: yes\n"
		}, []window.Rule{window.RuleBaseWithoutShippedFix}},
		{"a base statement of yes fails where the cut's VERSION is below its line's FirstFixed", func(p *plantedHead) {
			p.cuts["9e6ca93"] = "member: no\nbase: yes\n"
			p.records = plantedRecords(nil, map[string]string{"2.15": "2.15.5"})
		}, []window.Rule{window.RuleBaseDisagrees}},
		{"a base statement of no fails where the cut's VERSION is at its line's FirstFixed", func(p *plantedHead) {
			p.release = "2.15.5"
			p.records = plantedRecords(nil, map[string]string{"2.15": "2.15.5"})
		}, []window.Rule{window.RuleBaseDisagrees}},
		{"a base statement of yes passes where the cut's VERSION is above its line's FirstFixed", func(p *plantedHead) {
			p.release = "2.15.6"
			p.cuts["9e6ca93"] = "member: no\nbase: yes\n"
			p.records = plantedRecords(nil, map[string]string{"2.15": "2.15.5"})
		}, nil},
		{"a cut on a later base whose record says no passes while its line has no shipped-fix record", func(p *plantedHead) {
			p.release = "2.15.6"
		}, nil},
		{"a cut record that lacks its member statement fails", func(p *plantedHead) {
			p.cuts["9e6ca93"] = "base: no\n"
		}, []window.Rule{window.RuleCutRecordIncomplete}},
		{"a cut record that lacks its base statement fails", func(p *plantedHead) {
			p.cuts["9e6ca93"] = "member: no\n"
		}, []window.Rule{window.RuleCutRecordIncomplete}},
		{"a shipped-fix record whose FirstFixed names an -RC build is refused", func(p *plantedHead) {
			p.records = plantedRecords(nil, map[string]string{"2.15": "2.15.5-RC.1"})
		}, []window.Rule{window.RuleRecordsInvalid}},
		{"a cut on line 2.16 whose base statement says yes fails with only a 2.15 shipped-fix record", func(p *plantedHead) {
			p.release = "2.16.1"
			p.cuts["9e6ca93"] = "member: no\nbase: yes\n"
			p.records = plantedRecords(nil, map[string]string{"2.15": "2.15.5"})
		}, []window.Rule{window.RuleBaseWithoutShippedFix}},
		{"a cut on a 2.16 base under a 2.15 require is judged by line 2.16's record", func(p *plantedHead) {
			p.release = "2.16.1"
			p.records = plantedRecords(nil, map[string]string{"2.15": "2.15.5", "2.16": "2.16.2"})
		}, nil},

		{"with no replace in Envoy's go.mod, a daemon go.mod that raises nats-server fails", func(p *plantedHead) {
			p.envoy = []string{plantedRequire("v2.15.4")}
			p.daemon = []string{plantedRequire("v2.15.5")}
		}, []window.Rule{window.RuleReleaseElsewhere}},
		{"with no replace in Envoy's go.mod, a daemon go.mod that replaces nats-server fails", func(p *plantedHead) {
			p.envoy = []string{plantedRequire("v2.15.4")}
		}, []window.Rule{window.RuleReplaceElsewhere}},
		{"a daemon go.mod whose replace names another cut fails", func(p *plantedHead) {
			p.daemon = []string{plantedRequire("v2.15.4"), plantedReplace(plantedLaterCut)}
		}, []window.Rule{window.RuleReplaceElsewhere}},
		{"a go.work that names a replace Envoy's go.mod does not fails", func(p *plantedHead) {
			p.work = "\n" + plantedReplace(plantedLaterCut) + "\n"
		}, []window.Rule{window.RuleReplaceElsewhere}},
		{"a go.work that names Envoy's own replace passes", func(p *plantedHead) {
			p.work = "\n" + plantedReplace(plantedFirstCut) + "\n"
		}, nil},
		{"a daemon go.mod that keeps only its v2.15.4 require under Envoy's replace to a cut on a later base passes", func(p *plantedHead) {
			p.envoy = []string{plantedRequire("v2.15.4"), plantedReplace(plantedLaterCut)}
			p.daemon = []string{plantedRequire("v2.15.4")}
			p.cuts = map[string]string{"abc1234": "member: no\nbase: no\n"}
			p.release = "2.15.6"
		}, nil},
		{"an Envoy go.mod whose replace has a version on its left side fails", func(p *plantedHead) {
			p.envoy = []string{plantedRequire("v2.15.4"), "replace github.com/nats-io/nats-server/v2 v2.15.4 => github.com/sjawhar/nats-server/v2 " + plantedFirstCut}
			p.daemon = []string{plantedRequire("v2.15.4")}
		}, []window.Rule{window.RuleVersionedReplace}},

		{"inside the window, files that declare no second build fail", func(p *plantedHead) {
			p.envoy = []string{plantedRequire("v2.15.4"), plantedReplace(plantedLaterCut)}
			p.daemon = []string{plantedRequire("v2.15.4")}
			p.cuts = map[string]string{"abc1234": "member: yes\nbase: no\n"}
			p.placement = "FAULT_CASE_PACKAGES = [\"./cmd/listener/\", \"./internal/lastseqfault/\"]\n"
		}, []window.Rule{window.RuleNoSecondBuild}},
		{"inside the window, a second build that leaves out a package that holds fault cases fails", func(p *plantedHead) {
			p.envoy = []string{plantedRequire("v2.15.4"), plantedReplace(plantedLaterCut)}
			p.daemon = []string{plantedRequire("v2.15.4")}
			p.cuts = map[string]string{"abc1234": "member: yes\nbase: no\n"}
			p.placement = "FAULT_CASE_PACKAGES = [\"./cmd/listener/\", \"./internal/lastseqfault/\"]\n\nSECOND_BUILD_PACKAGES = [\"./cmd/listener/\"]\n"
		}, []window.Rule{window.RuleNoSecondBuild}},
		{"inside the window, files that declare the second build of each package pass", func(p *plantedHead) {
			p.envoy = []string{plantedRequire("v2.15.4"), plantedReplace(plantedLaterCut)}
			p.daemon = []string{plantedRequire("v2.15.4")}
			p.cuts = map[string]string{"abc1234": "member: yes\nbase: no\n"}
		}, nil},
		{"the minimum set closes the window, and a head that drops the second build then passes", func(p *plantedHead) {
			p.envoy = []string{plantedRequire("v2.15.4"), plantedReplace(plantedLaterCut)}
			p.daemon = []string{plantedRequire("v2.15.4")}
			p.cuts = map[string]string{"abc1234": "member: yes\nbase: no\n"}
			p.hub = natsversion.HubRule{Minimum: "2.15.5"}
			p.placement = "FAULT_CASE_PACKAGES = [\"./cmd/listener/\", \"./internal/lastseqfault/\"]\n"
		}, nil},
		{"outside the window, files that declare no second build pass", func(p *plantedHead) {
			p.placement = "FAULT_CASE_PACKAGES = [\"./cmd/listener/\", \"./internal/lastseqfault/\"]\n"
		}, nil},

		{"at T, a hold that names each recorded service, which names each service declaring against the patch, passes", func(p *plantedHead) {
			*p = listedHead(pair, pair, declares(asks.WriterCatchUp, plantedPatch), declares(asks.WriterFanOut, plantedPatch))
		}, nil},
		{"at T, a rule from which the hold has been removed fails", func(p *plantedHead) {
			*p = listedHead(nil, pair, declares(asks.WriterListener, plantedPatch))
		}, []window.Rule{window.RuleHoldShort}},
		{"at T, a hold that drops a service the record names fails", func(p *plantedHead) {
			*p = listedHead(pair, all, declares(asks.WriterCatchUp, plantedPatch))
		}, []window.Rule{window.RuleHoldShort}},
		{"at T, a late service that declares against the patch on build (2) but is not in the record fails", func(p *plantedHead) {
			*p = listedHead(pair, pair, declares(asks.WriterCatchUp, plantedPatch), declares(asks.WriterRoleService, plantedPatch))
		}, []window.Rule{window.RuleServicesShort}},
		{"at T, a late service in the record but not in the hold fails", func(p *plantedHead) {
			*p = listedHead(pair, all, declares(asks.WriterCatchUp, plantedPatch), declares(asks.WriterRoleService, plantedPatch))
		}, []window.Rule{window.RuleHoldShort}},
		{"at T, a late service's declaration against a decline needs neither the hold nor the record", func(p *plantedHead) {
			*p = listedHead(pair, pair, declares(asks.WriterCatchUp, plantedPatch), declares(asks.WriterRoleService, plantedDecline))
		}, nil},
		{"with the minimum set, a hold that drops a recorded service passes", func(p *plantedHead) {
			*p = listedHead(pair, all, declares(asks.WriterRoleService, plantedPatch))
			p.hub.Minimum = "2.15.5"
		}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := thisHead()
			row.head(&p)
			if got := p.judged(t); !slices.Equal(got, row.want) {
				t.Errorf("the judge found %v, want %v", got, row.want)
			}
		})
	}
}
