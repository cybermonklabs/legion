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
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads1, callerServer{}, true, 1, 5},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads2, callerServer{}, true, 2, 5},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads3, callerServer{}, true, 3, 5},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads4, callerServer{}, true, 4, 5},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads5, callerServer{}, true, 5, 5},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads1, callerServer{public: true}, true, 1, 7},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads2, callerServer{public: true}, true, 2, 7},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads3, callerServer{public: true}, true, 3, 7},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads4, callerServer{public: true}, true, 4, 7},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads5, callerServer{public: true}, true, 5, 7},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads6, callerServer{public: true}, true, 6, 7},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads7, callerServer{public: true}, true, 7, 7},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites1, callerServer{}, false, 1, 16},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites2, callerServer{}, false, 2, 16},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites3, callerServer{}, false, 3, 16},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites4, callerServer{}, false, 4, 16},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites5, callerServer{}, false, 5, 16},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites6, callerServer{}, false, 6, 16},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites7, callerServer{}, false, 7, 16},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites8, callerServer{}, false, 8, 16},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites9, callerServer{}, false, 9, 16},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites10, callerServer{}, false, 10, 16},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites11, callerServer{}, false, 11, 16},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites12, callerServer{}, false, 12, 16},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites13, callerServer{}, false, 13, 16},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites14, callerServer{}, false, 14, 16},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites15, callerServer{}, false, 15, 16},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites16, callerServer{}, false, 16, 16},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites1, callerServer{public: true}, false, 1, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites2, callerServer{public: true}, false, 2, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites3, callerServer{public: true}, false, 3, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites4, callerServer{public: true}, false, 4, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites5, callerServer{public: true}, false, 5, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites6, callerServer{public: true}, false, 6, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites7, callerServer{public: true}, false, 7, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites8, callerServer{public: true}, false, 8, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites9, callerServer{public: true}, false, 9, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites10, callerServer{public: true}, false, 10, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites11, callerServer{public: true}, false, 11, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites12, callerServer{public: true}, false, 12, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites13, callerServer{public: true}, false, 13, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites14, callerServer{public: true}, false, 14, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites15, callerServer{public: true}, false, 15, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites16, callerServer{public: true}, false, 16, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites17, callerServer{public: true}, false, 17, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites18, callerServer{public: true}, false, 18, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites19, callerServer{public: true}, false, 19, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites20, callerServer{public: true}, false, 20, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookReads, callerServer{hooks: true}, true, 1, 1},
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

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads4(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads5(t *testing.T) {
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

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads5(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads6(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads7(t *testing.T) {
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

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites9(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites10(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites11(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites12(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites13(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites14(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites15(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites16(t *testing.T) {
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

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites13(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites14(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites15(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites16(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites17(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites18(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites19(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites20(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookReads(t *testing.T) {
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
	writes := slices.IndexFunc(dealt, func(held callerDealt) bool { return !held.part.reads })
	expect := func(t *testing.T, dealt []callerDealt, want map[callerRow]callerAnswer, witnesses []callerWitness, says ...string) {
		t.Helper()
		problems := callerPartitionProblems("TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit", dealt, mounts, want, witnesses)
		for _, opens := range says {
			if !slices.ContainsFunc(problems, func(problem string) bool { return strings.HasPrefix(problem, opens) }) {
				t.Errorf("the check of the partition says %q, want a problem that opens %q", problems, opens)
			}
		}
	}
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
		{"writes in lanes that are no multiple of the capture's", func(dealt []callerDealt) { dealt[writes].part.lanes = callerWriteLanes + 1 },
			[]string{fmt.Sprintf("%s is one of %d lanes of writes", dealt[writes].part.name(), callerWriteLanes+1)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			spoiled := slices.Clone(dealt)
			row.spoil(spoiled)
			expect(t, spoiled, want, nil, row.says...)
		})
	}
	stray := callerAnswer{Method: http.MethodGet, Pattern: "/api/v1/nowhere", Hooks: callerSetting(false), Caller: capturedCallers[0].id}
	t.Run("a table row no part sends", func(t *testing.T) {
		held := maps.Clone(want)
		held[stray.row()] = stray
		expect(t, dealt, held, nil, callerAnswersPath+" holds a row that no part sends, "+stray.mounted().mount)
	})
	t.Run("a witness no part sends", func(t *testing.T) {
		witness := callerWitness{callerReach: callerReach{"a listed check", stray.mounted()}}
		expect(t, dealt, want, []callerWitness{witness}, "the witness of "+witness.entry)
	})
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
	share := map[string]bool{}
	for _, mount := range part.sends(mounts) {
		share[mount.name()] = !mount.socket
	}
	visits := visitsOf(t, part.server.hooks, func(route apiRoute) bool { return share[composedName(route)] })
	for _, mount := range part.sends(mounts) {
		sent[callerMounted{part.server, mount.name()}] = true
		t.Run(mount.name(), func(t *testing.T) {
			run.answers(t, world, mount, requests[mount.name()](t, world, mount))
		})
		if !mount.socket {
			visits.addNamed(mount.name())
		}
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
