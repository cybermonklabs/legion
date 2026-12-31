//go:build testhooks

package checks_test

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty/dutytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

type toldCheck struct {
	state, reason, whole string
}

type eventReader struct {
	lists  map[string][]string
	states map[string]map[string]toldCheck
}

func wholeState(state, reason, ciCase string, roles, results []string, failedRuns []int64) string {
	return fmt.Sprintf("%s %q %q roles %v results %v failed runs %v", state, reason, ciCase,
		slices.Sorted(slices.Values(roles)), slices.Sorted(slices.Values(results)), failedRuns)
}

func (r *eventReader) ready(head string) bool {
	list, told := r.lists[head]
	return told && !slices.ContainsFunc(list, func(check string) bool { return r.states[head][check].state != model.PassStandsYes })
}

func (r *eventReader) Take(event apitest.CheckStatesEvent) error {
	told := event.Payload
	list, known := r.lists[told.Head]
	news := !known || !delivery.SameStringSetForTest(list, told.Checks)
	r.lists[told.Head] = told.Checks
	if r.states[told.Head] == nil {
		r.states[told.Head] = map[string]toldCheck{}
	}
	states := r.states[told.Head]
	maps.DeleteFunc(states, func(check string, _ toldCheck) bool { return !slices.Contains(told.Checks, check) })
	if told.Check != nil {
		state := toldCheck{*told.State, told.Reason, wholeState(*told.State, told.Reason, told.CICase, told.Roles, told.Results, told.FailedCIRunIDs)}
		news = news || states[*told.Check] != state
		states[*told.Check] = state
	}
	if !news {
		return fmt.Errorf("the reader hears again what it knew: %s", event.Line())
	}
	return nil
}

func (r *eventReader) takeSettle(events []apitest.CheckStatesEvent) error {
	type headBefore struct {
		ready bool
		list  []string
	}
	before, loud := map[string]headBefore{}, map[string]bool{}
	for _, event := range events {
		head := event.Payload.Head
		if _, seen := before[head]; !seen {
			before[head] = headBefore{r.ready(head), r.lists[head]}
		}
		loud[head] = loud[head] || !event.Payload.Quiet
		if err := r.Take(event); err != nil {
			return err
		}
	}
	for head, was := range before {
		ready := r.ready(head)
		if loud[head] || ready == was.ready {
			continue
		}
		if ready {
			return fmt.Errorf("head %s became ready, and each of its events is quiet", strings.TrimLeft(head, "0"))
		}
		for _, check := range r.lists[head] {
			told, held := r.states[head][check]
			joinedWithNoResult := told.reason == model.PassSubjectReasonNoResult && !slices.Contains(was.list, check)
			if held && told.state != model.PassStandsYes && !joinedWithNoResult {
				return fmt.Errorf("head %s stopped being ready with %s, and each of its events is quiet", strings.TrimLeft(head, "0"), check)
			}
		}
	}
	return nil
}

func (r *eventReader) differs(heads []delivery.HeadStatesForTest) []string {
	var differences []string
	for _, head := range heads {
		list, told := r.lists[delivery.HeadStatesHeadForTest(&head)]
		if told && !delivery.SameStringSetForTest(list, (*delivery.HeadStatesChecksForTest(&head))) {
			differences = append(differences, fmt.Sprintf("head %s has the checks %v, and the reader holds %v", strings.TrimLeft(delivery.HeadStatesHeadForTest(&head), "0"), (*delivery.HeadStatesChecksForTest(&head)), list))
		}
		for _, state := range *delivery.HeadStatesStatesForTest(&head) {
			want, got := wholeState((*delivery.CheckStateAtStateForTest(&state)), (*delivery.CheckStateAtReasonForTest(&state)), delivery.CheckStateAtCiCaseForTest(&state), (*delivery.CheckStateAtRolesForTest(&state)), delivery.CheckStateAtResultsForTest(&state), delivery.CheckStateAtFailedCIRunIDsForTest(&state)), r.states[delivery.HeadStatesHeadForTest(&head)][(*delivery.CheckStateAtCheckForTest(&state))].whole
			if !delivery.CheckStateAtDeferredForTest(&state) && got != want {
				differences = append(differences, fmt.Sprintf("%s at head %s is %s, and the reader holds %s", (*delivery.CheckStateAtCheckForTest(&state)), strings.TrimLeft(delivery.HeadStatesHeadForTest(&head), "0"), want, cmp.Or(got, "nothing")))
			}
		}
	}
	return differences
}

const (
	stopsPart   = 3
	stopsHeads  = 4
	stopsRounds = 45
)

var stopsKinds = []string{"is stopped", "loses its lease", "meets a change"}

var stopsJobs = map[string]string{"c1": apitest.CheckStatesJob, "c2": "acme-lint"}

type stopsRun struct {
	t        *testing.T
	rig      *testserver.CheckStatesRig
	random   *rand.Rand
	settler  *delivery.CheckStatesSettlerForTest
	evidence cievents.Reader
	reader   eventReader
	steps    []string
	counts   map[string]int

	listed   []string
	drafts   map[string]int
	open     map[int]bool
	unreadAt int
	runID    int64
	settlers int
	read     int64
}

func (s *stopsRun) step(format string, args ...any) {
	s.steps = append(s.steps, fmt.Sprintf(format, args...))
}

func (s *stopsRun) Fail(what string, details ...string) {
	s.t.Helper()
	s.t.Fatalf("%s:\n%s\nafter these steps:\n%s", what, strings.Join(details, "\n"), strings.Join(s.steps, "\n"))
}

func (s *stopsRun) nextSettler(part int) {
	s.settlers++
	s.settler = startedSettler(s.t, s.rig, fmt.Sprintf("settler %d", s.settlers))
	(*core.CheckStatesSchedulePartForTest(delivery.CheckStatesSettlerScheduleForTest(s.settler))), (*core.CheckStatesScheduleRoundsForTest(delivery.CheckStatesSettlerScheduleForTest(s.settler))) = part, 1
	s.evidence = (*delivery.CheckStatesSettlerEvidenceForTest(s.settler))
	s.readCI()
}

func (s *stopsRun) readCI() {
	(*delivery.CheckStatesSettlerEvidenceForTest(s.settler)) = s.evidence
	if s.unreadAt != 0 {
		(*delivery.CheckStatesSettlerEvidenceForTest(s.settler)) = unreadCI{Reader: s.evidence, head: partsHead(s.unreadAt)}
	}
}

func (s *stopsRun) Upload() {
	text := "# Checks\n\n"
	for _, check := range s.listed {
		if job, isCI := stopsJobs[check]; isCI {
			text += apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary+` ci_check="`+job+`"`, "CI runs "+job+".") + "\n"
			continue
		}
		text += apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary, fmt.Sprintf("The server keeps the rule %s names, in draft %d.", check, s.drafts[check])) + "\n"
	}
	s.rig.Verification = s.rig.Upload(s.t, s.rig.Issue, text)
}

func (s *stopsRun) WriteHead(head int, open bool) {
	s.open[head] = open
	state := "closed"
	if open {
		state = "open"
	}
	apitest.WriteHead(s.t, s.rig.Database, apitest.CiJobRepository, 100+head, partsHead(head), state, s.rig.Issue)
}

func (s *stopsRun) Result(check string, head int, verdict string, replace bool) {
	if replace {
		s.rig.Exec(s.t, `delete from check_results where check_issue_key = $1 and check_block_id = $2 and commit_sha = $3`, s.rig.Issue, check, partsHead(head))
	}
	storeResults(s.t, s.rig, check, verdict, partsHead(head))
}

func (s *stopsRun) runCI(check string, head int, conclusion string) {
	s.runID++
	at := apitest.CiTime(s.t, apitest.CiRunCompletedAt).Add(time.Duration(s.runID) * time.Second).Format(time.RFC3339)
	s.rig.Ci.Webhook(apitest.CiJobRepository, partsHead(head), stopsJobs[check], 9000+s.runID, "completed", conclusion, at)
}

func (s *stopsRun) change() {
	head := 1 + s.random.IntN(stopsHeads)
	ordinary, ci := fmt.Sprintf("n%d", 1+s.random.IntN(4)), fmt.Sprintf("c%d", 1+s.random.IntN(2))
	passes := s.random.IntN(3) > 0
	kind := s.random.IntN(22)
	switch {
	case kind < 8:
		check := ordinary
		if s.random.IntN(3) == 0 {
			check = ci
		}
		if at := slices.Index(s.listed, check); at >= 0 {
			s.listed = slices.Delete(s.listed, at, at+1)
		} else {
			s.listed = append(s.listed, check)
		}
		s.Upload()
		s.step("the list becomes %v", s.listed)
	case kind == 8:
		kept := s.listed
		s.listed = nil
		s.Upload()
		s.listed = kept
		s.step("the list becomes empty")
		s.counts["empty list"]++
	case kind < 12:
		verdict := map[bool]string{true: "pass", false: "fail"}[passes]
		replace := s.random.IntN(3) > 0
		s.Result(ordinary, head, verdict, replace)
		s.step("a %s of %s at head %d (in place of the earlier ones: %v)", verdict, ordinary, head, replace)
	case kind < 15:
		conclusion := map[bool]string{true: "success", false: "failure"}[passes]
		s.runCI(ci, head, conclusion)
		s.step("CI's run %d of %s at head %d is a %s", 9000+s.runID, ci, head, conclusion)
	case kind < 17:
		s.WriteHead(head, !s.open[head])
		s.step("head %d is open: %v", head, s.open[head])
	case kind < 19:
		s.drafts[ordinary]++
		s.Upload()
		s.step("the words of %s change", ordinary)
	default:
		if s.unreadAt == 0 {
			s.unreadAt = head
		} else {
			s.unreadAt = 0
		}
		s.readCI()
		s.step("CI cannot be read at head %d (0 is none)", s.unreadAt)
	}
	s.rig.Owe(s.t, s.rig.Issue)
}

func (s *stopsRun) Settle(stop string, at int) bool {
	s.t.Helper()
	ctx, cancel := context.WithCancel(poolguard.WithTransactionTracking(s.t.Context()))
	defer cancel()
	parts, disturbed := 0, false
	(*core.CheckStatesHooksAfterPartForTest(delivery.CheckStatesSettlerHooksForTest(s.settler))) = func(string) {
		if parts++; parts != at {
			return
		}
		disturbed = true
		switch stop {
		case "is stopped":
			cancel()
		case "loses its lease":
			lease := delivery.CheckStatesLeasePrefixForTest + s.rig.Issue
			dutytest.LoseLease(s.t, s.rig.Database.Pool, lease)
			s.settlers++
			holder := s.rig.NewSettler(s.t, fmt.Sprintf("settler %d", s.settlers))
			if !duty.ExclusiveFenced(s.t.Context(), nil, delivery.CheckStatesSettlerLeasesForTest(holder), lease, time.Time{}, 0, func(context.Context) {}) {
				s.Fail("no other settler could take the lease")
			}
		case "meets a change":
			s.change()
		}
	}
	var closed []int
	for head, open := range s.open {
		if !open {
			closed = append(closed, head)
		}
	}
	ran, failed, owed := delivery.CheckStatesSettlerSettleForTest(s.settler, ctx, s.rig.Issue)
	through := ran && !failed && !owed && ctx.Err() == nil
	if !disturbed {
		stop = "runs undisturbed"
	}
	s.step("a settle in parts of %d %s and gets through: %v; it ended %d parts before its last", (*core.CheckStatesSchedulePartForTest(delivery.CheckStatesSettlerScheduleForTest(s.settler))), stop, through, parts)
	s.counts[stop]++
	events := apitest.CheckStateEventsAfter(s.t, s.rig.Database, s.read)
	for _, event := range events {
		s.step("  head %s: %s %s/%s, quiet %v, of %v", strings.TrimLeft(event.Payload.Head, "0"), cmp.Or(event.Check(), "the list"),
			event.State(), event.Payload.Reason, event.Payload.Quiet, event.Payload.Checks)
	}
	if err := s.reader.takeSettle(events); err != nil {
		s.Fail(err.Error())
	}
	for _, head := range closed {
		if !holdsPublishedSet(s.t, s.rig.Database, s.rig.Issue, apitest.CiJobRepository, partsHead(head)) {
			delete(s.reader.lists, partsHead(head))
			delete(s.reader.states, partsHead(head))
		}
	}
	s.read = apitest.LastEventID(s.t, s.rig.Database)
	if disturbed && stop == "loses its lease" {
		s.nextSettler(stopsPart)
	}
	if through {
		s.Compare()
	}
	return through
}

func (s *stopsRun) Compare() {
	s.t.Helper()
	computed, err := delivery.CheckStatesSettlerComputeForTest(s.settler, poolguard.WithTransactionTracking(s.t.Context()), s.rig.Issue)
	if err != nil {
		s.Fail("compute the states: " + err.Error())
	}
	if differences := s.reader.differs(delivery.CheckStatesComputedHeadsForTest(&computed)); len(differences) > 0 {
		s.Fail("after a settle that got through, a reader of the events alone is wrong", differences...)
	}
	s.counts["compared"]++
	if s.unreadAt != 0 && s.open[s.unreadAt] {
		s.counts["compared with CI unread"]++
	}
}

func TestAReaderOfTheEventsAloneIsRightWhereverASettleStops(t *testing.T) {
	t.Parallel()
	var counts [6]map[string]int
	t.Cleanup(func() {
		if slices.ContainsFunc(counts[:], func(counted map[string]int) bool { return counted == nil }) {
			return
		}
		for _, kind := range append(slices.Clone(stopsKinds), "compared with CI unread") {
			settles := 0
			for _, counted := range counts {
				settles += counted[kind]
			}
			if settles < 2*len(counts) {
				t.Errorf("%d settles of %d seeds: %s, want at least two for each seed on average", settles, len(counts), kind)
			}
		}
	})
	for seed := range counts {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			s := &stopsRun{t: t, rig: testserver.NewCheckStatesRig(t, ""), random: rand.New(rand.NewPCG(uint64(seed), 7332)), counts: map[string]int{},
				reader: eventReader{lists: map[string][]string{}, states: map[string]map[string]toldCheck{}},
				listed: []string{"n1", "c1", "n2", "n3", "c2"}, drafts: map[string]int{}, open: map[int]bool{}}
			s.read = apitest.LastEventID(t, s.rig.Database)
			s.Upload()
			for head := 1; head <= stopsHeads; head++ {
				s.WriteHead(head, head < stopsHeads)
				s.Result("n1", head, "pass", false)
				s.runCI("c1", head, "success")
			}
			s.nextSettler(1 << 30)
			s.rig.Owe(t, s.rig.Issue)
			if !s.Settle("", 0) {
				s.Fail("the first settle, in one transaction as a release before this one, did not get through")
			}
			s.nextSettler(stopsPart)
			told := s.read
			s.rig.Owe(t, s.rig.Issue)
			if !s.Settle("", 0) || s.read != told {
				s.Fail("a settle on the rows that one transaction wrote told something again")
			}

			for range stopsRounds {
				for range 1 + s.random.IntN(4) {
					s.change()
				}
				(*core.CheckStatesSchedulePartForTest(delivery.CheckStatesSettlerScheduleForTest(s.settler))) = 1 + s.random.IntN(stopsPart)
				rarest := slices.MinFunc(stopsKinds, func(a, b string) int { return cmp.Compare(s.counts[a], s.counts[b]) })
				s.Settle(rarest, 1+s.random.IntN(stopsPart/(*core.CheckStatesSchedulePartForTest(delivery.CheckStatesSettlerScheduleForTest(s.settler)))))
			}

			s.unreadAt = 0
			s.readCI()
			s.step("CI can be read at every head")
			s.rig.Owe(t, s.rig.Issue)
			for try := 0; !s.Settle("", 0); try++ {
				if try == 5 {
					s.Fail("no settle got through at the end")
				}
			}
			s.rig.Owe(t, s.rig.Issue)
			told = s.read
			if !s.Settle("", 0) || s.read != told {
				s.Fail("the last settle told something again")
			}
			t.Logf("%d steps: %v", len(s.steps), s.counts)
			counts[seed] = s.counts
		})
	}
}
