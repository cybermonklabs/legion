package api

import (
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

type callerPart struct {
	test        func(*testing.T)
	server      callerServer
	reads       bool
	lane, lanes int
}

func callerParts() []callerPart {
	return []callerPart{
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads1, callerServer{}, true, 1, 3},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads2, callerServer{}, true, 2, 3},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads3, callerServer{}, true, 3, 3},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads1, callerServer{public: true}, true, 1, 4},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads2, callerServer{public: true}, true, 2, 4},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads3, callerServer{public: true}, true, 3, 4},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads4, callerServer{public: true}, true, 4, 4},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookReads, callerServer{hooks: true}, true, 1, 1},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites1, callerServer{}, false, 1, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites2, callerServer{}, false, 2, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites3, callerServer{}, false, 3, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites4, callerServer{}, false, 4, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites5, callerServer{}, false, 5, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites6, callerServer{}, false, 6, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites7, callerServer{}, false, 7, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites8, callerServer{}, false, 8, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites1, callerServer{public: true}, false, 1, 12},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites2, callerServer{public: true}, false, 2, 12},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites3, callerServer{public: true}, false, 3, 12},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites4, callerServer{public: true}, false, 4, 12},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites5, callerServer{public: true}, false, 5, 12},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites6, callerServer{public: true}, false, 6, 12},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites7, callerServer{public: true}, false, 7, 12},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites8, callerServer{public: true}, false, 8, 12},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites9, callerServer{public: true}, false, 9, 12},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites10, callerServer{public: true}, false, 10, 12},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites11, callerServer{public: true}, false, 11, 12},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites12, callerServer{public: true}, false, 12, 12},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites1, callerServer{hooks: true}, false, 1, 2},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites2, callerServer{hooks: true}, false, 2, 2},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnIssueCreateScopeWrites, callerServer{issueCreateScope: true}, false, 1, 1},
	}
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads1(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads2(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads3(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads1(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads2(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads3(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads4(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookReads(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites1(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites2(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites3(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites4(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites5(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites6(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites7(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites8(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites1(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites2(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites3(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites4(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites5(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites6(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites7(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites8(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites9(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites10(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites11(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites12(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites1(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites2(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnIssueCreateScopeWrites(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func (part callerPart) name() string {
	name := runtime.FuncForPC(reflect.ValueOf(part.test).Pointer()).Name()
	return name[strings.LastIndex(name, ".")+1:]
}

func (part callerPart) sends(mounts []callerMount) []callerMount {
	var world, sent []callerMount
	for _, mount := range mounts {
		if part.server.sends(mount) && (mount.method == http.MethodGet) == part.reads {
			world = append(world, mount)
		}
	}
	for at := part.lane - 1; at < len(world); at += part.lanes {
		sent = append(sent, world[at])
	}
	return sent
}

type callerMounted struct {
	server callerServer
	mount  string
}

func (at callerMounted) String() string { return at.mount + " on a server with " + at.server.String() }

func (answer callerAnswer) mounted() callerMounted {
	return callerMounted{
		server: callerServer{
			hooks:            answer.Hooks == callerSetting(true),
			issueCreateScope: answer.IssueCreateScope == callerServer{issueCreateScope: true}.issueCreateScopeSetting(),
			public:           answer.Projects == callerServer{public: true}.projectsSetting(),
		},
		mount: answer.Method + " " + answer.Pattern,
	}
}

type callerReach struct {
	entry string
	at    callerMounted
}

type callerWitness struct {
	callerReach
	lists string
}

func (run *callerRun) reach(entry string, w *callerWorld, mount callerMount) {
	run.mu.Lock()
	defer run.mu.Unlock()
	run.reached[callerReach{entry, callerMounted{w.server, mount.name()}}] = true
}

type callerDealt struct {
	part   callerPart
	mounts []callerMount
}

func dealtCallerParts(mounts []callerMount) []callerDealt {
	var dealt []callerDealt
	for _, part := range callerParts() {
		dealt = append(dealt, callerDealt{part, part.sends(mounts)})
	}
	return dealt
}

func holdCallerPartition(t *testing.T, mounts []callerMount) {
	t.Helper()
	began := time.Now()
	table := readCallerAnswers(t)
	if table.BaseCommit != callerAnswersBaseCommit || table.Command != callerAnswersCommand {
		t.Errorf("%s names base %s and the command %q, and the table is captured at %s with %q", callerAnswersPath,
			table.BaseCommit, table.Command, callerAnswersBaseCommit, callerAnswersCommand)
	}
	if !slices.Equal(table.Callers, callerEntries()) {
		t.Errorf("%s names the callers %v, and the test sends %v", callerAnswersPath, table.Callers, callerEntries())
	}
	want := table.byRow(t)
	var witnesses []callerWitness
	if callerRuleChecks != nil {
		witnesses = callerRuleChecks.witnesses()
	}
	dealt := dealtCallerParts(mounts)
	for _, problem := range callerPartitionProblems(t.Name(), dealt, mounts, want, witnesses) {
		t.Error(problem)
	}
	rows := slices.Collect(maps.Values(want))
	for _, problem := range callerUnadmittedProblems(rows, mounts) {
		t.Error(problem)
	}
	t.Logf("%d parts and %d witnesses; %s", len(dealt), len(witnesses), callerTally(rows, mounts, time.Since(began)))
}

func callerPartitionProblems(root string, dealt []callerDealt, mounts []callerMount, want map[callerRow]callerAnswer, witnesses []callerWitness) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	listed := map[string]bool{}
	senders := map[callerMounted][]string{}
	for _, held := range dealt {
		name := held.part.name()
		if suffix, ok := strings.CutPrefix(name, root); !ok || suffix == "" {
			add("callerParts lists %s, and a part is a test whose name goes on from %s, which the check of the router selects by", name, root)
		}
		if listed[name] {
			add("callerParts lists %s twice, and it runs the first alone", name)
		}
		listed[name] = true
		if server := held.part.server; !held.part.reads && !server.hooks && !server.issueCreateScope && held.part.lanes%callerWriteLanes != 0 {
			add("%s is one of %d lanes of writes, want a multiple of the capture's %d: two mounts would share a world that shared none when the table was captured",
				name, held.part.lanes, callerWriteLanes)
		}
		if len(held.mounts) == 0 {
			add("%s, lane %d of %d, sends no mount", name, held.part.lane, held.part.lanes)
		}
		for _, mount := range held.mounts {
			at := callerMounted{held.part.server, mount.name()}
			senders[at] = append(senders[at], name)
		}
	}
	owed := map[callerRow]bool{}
	served := map[callerMounted]bool{}
	for _, server := range callerServers {
		for _, mount := range mounts {
			if !server.sends(mount) {
				continue
			}
			at := callerMounted{server, mount.name()}
			served[at] = true
			switch parts := senders[at]; len(parts) {
			case 0:
				add("no part sends %s", at)
			case 1:
			default:
				add("%s is sent by %s, want one part", at, strings.Join(parts, " and "))
			}
			for _, kind := range capturedCallers {
				if kind.only != nil && !slices.Contains(kind.only, mount.name()) {
					continue
				}
				row := callerRow{mount.pattern, mount.method, callerSetting(server.hooks), server.issueCreateScopeSetting(), server.projectsSetting(), kind.id}
				owed[row] = true
				if _, ok := want[row]; !ok {
					add("%s holds no row for %s as %s: a mount or a caller the table was not captured with", callerAnswersPath, at, kind.id)
				}
			}
		}
	}
	for at, parts := range senders {
		if !served[at] {
			add("%s sends %s, which mounts none", strings.Join(parts, " and "), at)
		}
	}
	for row, answer := range want {
		if !owed[row] {
			add("%s holds a row that no part sends, %s", callerAnswersPath, answer.where())
		}
	}
	for _, witness := range witnesses {
		if !served[witness.at] {
			add("the witness of %s (%s) is %s, which no part sends", witness.entry, witness.lists, witness.at)
		}
	}
	slices.Sort(problems)
	return problems
}

func TestCallerPartitionNamesWhatItsPartsMissOrRepeat(t *testing.T) {
	t.Parallel()
	mounts := callerMounts(t)
	want := readCallerAnswers(t).byRow(t)
	dealt := dealtCallerParts(mounts)
	first, second := dealt[0], dealt[1]
	missed := "no part sends " + callerMounted{first.part.server, first.mounts[0].name()}.String()
	for _, row := range []struct {
		name  string
		spoil func(dealt []callerDealt)
		says  []string
	}{
		{"one mount left out of a part", func(dealt []callerDealt) { dealt[0].mounts = first.mounts[1:] }, []string{missed}},
		{"two parts of one lane", func(dealt []callerDealt) { dealt[1].part.lane, dealt[1].mounts = first.part.lane, first.mounts }, []string{
			fmt.Sprintf("%s is sent by %s and %s, want one part", callerMounted{first.part.server, first.mounts[0].name()}, first.part.name(), second.part.name()),
			"no part sends " + callerMounted{second.part.server, second.mounts[0].name()}.String(),
		}},
		{"one test listed for two lanes", func(dealt []callerDealt) { dealt[1].part.test = first.part.test },
			[]string{"callerParts lists " + first.part.name() + " twice"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			spoiled := slices.Clone(dealt)
			row.spoil(spoiled)
			problems := callerPartitionProblems("TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit", spoiled, mounts, want, nil)
			for _, says := range row.says {
				if !slices.ContainsFunc(problems, func(problem string) bool { return strings.HasPrefix(problem, says) }) {
					t.Errorf("the check of the partition says %q, want a problem that opens %q", problems, says)
				}
			}
		})
	}
}

func compareCallerPart(t *testing.T) {
	t.Helper()
	if *captureCallerAnswers {
		t.Skip("a capture is the walk of the test this one is a part of")
	}
	parts := callerParts()
	at := slices.IndexFunc(parts, func(part callerPart) bool { return part.name() == t.Name() })
	if at < 0 {
		t.Fatalf("callerParts does not list %s, so nothing says which mounts it sends", t.Name())
	}
	part := parts[at]
	began := time.Now()
	mounts := callerMounts(t)
	requests := callerRequests(t, mounts)
	run := &callerRun{want: readCallerAnswers(t).byRow(t), held: map[callerRow]bool{},
		failures: map[string][]string{}, counts: map[string]map[string]int{}, reached: map[callerReach]bool{}}
	open := newCallerWrites
	if part.reads {
		open = newCallerReads
	}
	world := open(t, part.server, newServiceTokenIssuer(t), newCallerIAP(t))
	sent := map[callerMounted]bool{}
	for _, mount := range part.sends(mounts) {
		sent[callerMounted{part.server, mount.name()}] = true
		t.Run(mount.name(), func(t *testing.T) {
			run.answers(t, world, mount, requests[mount.name()](t, world, mount))
		})
	}
	passes := []string{passBase}
	if callerRuleChecks != nil {
		passes = append(passes, callerRuleChecks.passes...)
	}
	if !t.Failed() {
		for row, answer := range run.want {
			if sent[answer.mounted()] && !run.held[row] {
				run.fail(passBase, "%s holds a row that no answer was held to, %s: no caller is of the kind", callerAnswersPath, answer.where())
			}
		}
		if callerRuleChecks != nil {
			for _, witness := range callerRuleChecks.witnesses() {
				if sent[witness.at] && !run.reached[witness.callerReach] {
					callerRuleChecks.unreached(run, witness)
				}
			}
		}
	}
	t.Logf("%d rows of %d mounts held in %s", len(run.held), len(sent), time.Since(began).Round(time.Millisecond))
	for _, pass := range passes {
		t.Run(pass, func(t *testing.T) {
			failures := slices.Sorted(slices.Values(run.failures[pass]))
			for _, failure := range failures {
				t.Error(failure)
			}
			counts := run.counts[pass]
			judged := 0
			var lines []string
			for _, label := range slices.Sorted(maps.Keys(counts)) {
				judged += counts[label]
				lines = append(lines, fmt.Sprintf("%s: %d", label, counts[label]))
			}
			t.Logf("%d sends judged, %d failures; by kind:\n\t%s", judged, len(failures), strings.Join(lines, "\n\t"))
			if judged == 0 {
				t.Error("the pass judged no send")
			}
		})
	}
}
