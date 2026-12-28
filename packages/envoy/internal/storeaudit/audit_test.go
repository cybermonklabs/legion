package storeaudit_test

import (
	"bytes"
	"flag"
	"fmt"
	"go/format"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int { return storetest.Run(func() int { return testwait.Run(m) }) }))
}

func runName(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(part string) bool { return part == "" }), "/")
}

func (c *cluster) fullRun(t testing.TB, p process, hub string) *report {
	t.Helper()
	full := c.execute(t, run{name: runName(hub, p.name, "full"), process: p, hub: hub, starts: 1, window: window})
	problems := judgeServed(*full)
	full.finish(t, problems)
	if len(problems) > 0 {
		t.Fatalf("the full run of %s on the %s hub, whose stores the next run takes, did not serve for its window", p.name, hub)
	}
	return full
}

func writesNoStoreOnAFilledHub(t *testing.T, name, hub string) {
	p, c := processNamed(t, name), startCluster(t)
	r := run{name: runName(hub, name), process: p, hub: hub, starts: 2, window: window}
	if hub == hubFirst {
		r.fill = c.fillFirst(t)
	} else {
		r.fill = c.fillApplied(t)
	}
	rep := c.execute(t, r)
	rep.finish(t, judgeFilled(p, *rep, true))
}

func servesOnTheStartHub(t *testing.T, name, grant string) {
	p, c := processNamed(t, name), startCluster(t)
	r := run{name: runName(hubStart, name, grant), process: p, hub: hubStart, starts: 2, window: startWindow, fill: c.fillStart(t)}
	if grant == grantReduced {
		r.kept = startStores
	}
	rep := c.execute(t, r)
	rep.finish(t, judgeStart(p, *rep))
}

func namesAStoreOnTheEmptyHub(t *testing.T, name string) {
	p, c := processNamed(t, name), startCluster(t)
	rep := c.execute(t, run{name: runName(hubEmpty, name), process: p, hub: hubEmpty, starts: 1, window: window})
	rep.finish(t, judgeEmpty(*rep))
}

func writesAStoreWithTheVariableUnset(t *testing.T, name string) {
	p, c := processNamed(t, name), startCluster(t)
	fill := append(c.fillApplied(t), c.remove(t, p.makes))
	rep := c.execute(t, run{name: runName("control", name), process: p.withoutSwitch(), hub: hubApplied + " less " + p.makes, starts: 1, window: window, fill: fill})
	rep.finish(t, judgeControl(*rep))
}

func namesItsMissingStore(t *testing.T, name string, place int) {
	p, c := processNamed(t, name), startCluster(t)
	fill := c.fillApplied(t)
	store, err := storeAt(c.fullRun(t, p, hubApplied).Counted, place, p.stores)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	fill = append(fill, fmt.Sprintf("a full run, whose store %d of %d this hub lacks", place, p.stores), c.remove(t, store))
	rep := c.execute(t, run{name: runName("missing", name, store), process: p, hub: hubApplied + " less " + store, starts: 1, window: window, lacks: store, fill: fill})
	rep.finish(t, judgeMissing(p, *rep))
}

func hidesNoStoreByItsTestSettings(t *testing.T, name string) {
	p, c := processNamed(t, name), startCluster(t)
	r := run{name: runName(hubFirst, name, "without-test-settings"), process: p, hub: hubFirst, starts: 2, window: window, plain: true, fill: c.fillFirst(t)}
	without := c.execute(t, r)
	with := c.execute(t, run{name: runName(hubFirst, name, "with-test-settings"), process: p, hub: hubFirst, starts: 1, window: window})
	with.finish(t, judgeFilled(p, *with, true))
	without.finish(t, append(judgeFilled(p, *without, false), hiddenStores(*with, *without)...))
}

type target struct {
	test, call string
	limit      time.Duration
	database   bool
}

const (
	ownTime    = 90 * time.Second
	startTime  = 15 * time.Second
	lateNaming = 30 * time.Second
	setUpTime  = 60 * time.Second
)

func watched(starts int, window time.Duration) time.Duration {
	return ownTime + time.Duration(starts)*(window+startTime)
}

func targets() []target {
	words := map[string]string{webhookListener: "TheWebhookListener", dispatchListener: "TheListenerBesideDispatch", dispatchWorker: "DispatchsWorker", dispatchAPI: "DispatchsAPI"}
	grants := map[string]string{grantRelease: "", grantReduced: "UnderTheReducedGrant"}
	var all []target
	for _, p := range processes() {
		database := p.program == dispatchProgram
		add := func(name, call string, limit time.Duration, database bool) {
			all = append(all, target{test: "Test" + words[p.name] + name, call: call, limit: limit, database: database})
		}
		for _, hub := range []string{hubFirst, hubApplied} {
			add("WritesNoStoreOnThe"+strings.ToUpper(hub[:1])+hub[1:]+"Hub", fmt.Sprintf("writesNoStoreOnAFilledHub(t, %q, %q)", p.name, hub), watched(2, window), database || hub == hubFirst)
		}
		add("NamesAStoreOnTheEmptyHub", fmt.Sprintf("namesAStoreOnTheEmptyHub(t, %q)", p.name), watched(1, servingWait), database)
		if p.makes != "" {
			add("WritesAStoreWithTheVariableUnset", fmt.Sprintf("writesAStoreWithTheVariableUnset(t, %q)", p.name), watched(1, window), database)
		}
		if len(p.testSettings) > 0 {
			add("HidesNoStoreByItsTestSettings", fmt.Sprintf("hidesNoStoreByItsTestSettings(t, %q)", p.name), watched(3, window), database)
		}
		for _, grant := range []string{grantRelease, grantReduced} {
			add("ServesOnTheStartHub"+grants[grant], fmt.Sprintf("servesOnTheStartHub(t, %q, %q)", p.name, grant), watched(2, startWindow), database)
		}
		for place := range p.stores {
			add(fmt.Sprintf("NamesItsMissingStore%02d", place+1), fmt.Sprintf("namesItsMissingStore(t, %q, %d)", p.name, place+1), watched(2, window)+lateNaming, database)
		}
	}
	return all
}

func seconds(d time.Duration) int { return int(d / time.Second) }

func renderTests(t testing.TB) []byte {
	t.Helper()
	var src bytes.Buffer
	src.WriteString("// Code generated by TestEachRunHasATestAndATargetOfItsOwn with -update. DO NOT EDIT.\n\npackage storeaudit_test\n\nimport \"testing\"\n")
	for _, target := range targets() {
		fmt.Fprintf(&src, "\nfunc %s(t *testing.T) {\n\t%s\n}\n", target.test, target.call)
	}
	formatted, err := format.Source(src.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return formatted
}

func renderTargets() []byte {
	var src bytes.Buffer
	src.WriteString("\"\"\"Generated by TestEachRunHasATestAndATargetOfItsOwn with -update. DO NOT EDIT.\"\"\"\n\nTESTS = [\n")
	for _, target := range targets() {
		database := "False"
		if target.database {
			database = "True"
		}
		fmt.Fprintf(&src, "    (%q, %d, %s),\n", target.test, seconds(target.limit+setUpTime), database)
	}
	src.WriteString("]\n")
	return src.Bytes()
}

func renderCaps() []byte {
	var rows []string
	for _, target := range targets() {
		rows = append(rows, fmt.Sprintf("[%q]\t%d\n", target.test, seconds(target.limit)))
	}
	slices.Sort(rows)
	return []byte(strings.Join(rows, ""))
}

var update = flag.Bool("update", false, "write the tests, the targets and the case caps of the audit's runs")

func TestEachRunHasATestAndATargetOfItsOwn(t *testing.T) {
	seen := map[string]bool{}
	for _, target := range targets() {
		if seen[target.test] || seen[target.call] {
			t.Errorf("two runs share the test %s or the call %s", target.test, target.call)
		}
		seen[target.test], seen[target.call] = true, true
	}
	for path, want := range map[string][]byte{
		"toplevel_test.go": renderTests(t),
		"targets.bzl":      renderTargets(),
		filepath.Join(moduleRoot, "..", "..", "bazel", "casecap", "fragments", "packages", "envoy", "internal", "storeaudit", "storeaudit_test.tsv"): renderCaps(),
	} {
		if *update {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, want, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if got, err := os.ReadFile(path); err != nil {
			t.Error(err)
		} else if !bytes.Equal(got, want) {
			t.Errorf("%s is not the file that the runs give: go test -run '^TestEachRunHasATestAndATargetOfItsOwn$' ./internal/storeaudit -update writes it", path)
		}
	}
}
