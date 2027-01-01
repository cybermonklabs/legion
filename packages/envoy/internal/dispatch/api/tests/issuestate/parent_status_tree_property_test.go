//go:build testhooks

package issuestate_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

var treeListings = [][]string{nil, {apitest.RuleProject}, {ruleUnlistedProject}, {apitest.RuleProject, ruleUnlistedProject}}

func treePropertyStart(t *testing.T, database *store.Store, listed []string) http.Handler {
	t.Helper()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, ParentStatusRuleProjects: listed, DocumentClock: clocktest.Held()})
	if err := repairAtBoot(t.Context(), deps, listed); err != nil {
		t.Fatalf("the start listing %v: %v", listed, err)
	}
	return handler
}

// TestTheIssueTreeKeepsItsRulesOverRandomWrites: from an empty database, each seed sends Dispatch
// a random sequence of writes of two projects, with a start that lists a random set of them now
// and then, and after each step requires that
//
//   - Dispatch took or refused the write as the model does, a refusal with the model's code, and a
//     hold of an issue (triage, backlog, icebox) is taken whatever lies below it;
//   - each issue's project, status and parent are the model's, so a start reopens the model's
//     issues and changes no link, and a reopen moves exactly the closed issues of listed projects
//     above it;
//   - rule 1 holds for the projects the last start listed: a closed issue of such a project has no
//     open issue below it, through issues of any project;
//   - no link names a missing issue and no issue is above itself, after an operator's delete too;
//   - a create takes a key no issue has held, so no link names a new issue beforehand.
//
// A failure names the seed, the step and every event before it. Each seed builds the shape a
// reopen's walk passes once (treePassingShape) and must meet each case of treeCasesEverySeed; once
// every seed has passed, each case of treeCaseNames must have been met by some step, so a
// generator that stops reaching one fails rather than passes on less.
func TestTheIssueTreeKeepsItsRulesOverRandomWrites(t *testing.T) {
	t.Parallel()
	met := &treeCases{counts: map[string]int{}}
	for seed := range uint64(8) {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			runTreeProperty(t, seed, 70, met)
		})
	}
	t.Cleanup(func() {
		if t.Failed() {
			return
		}
		for _, name := range treeCaseNames {
			if met.counts[name] == 0 {
				t.Errorf("no step met %q", name)
			}
		}
		t.Logf("cases met: %v", met.counts)
	})
}

const (
	treeCaseStartReopened    = "a start that reopened a closed issue over an open one"
	treeCaseReopenWalk       = "a reopen that moved a closed issue of a listed project above it"
	treeCaseWalkPassed       = "a reopen whose walk passed a closed issue of a project not listed"
	treeCaseCloseRefused     = "a close refused by rule 1"
	treeCaseUnlistedClose    = "a close of an issue of a project not listed over an open one"
	treeCaseCreateRefused    = "a create refused by rule 1"
	treeCaseMoveRefused      = "a move refused by rule 1"
	treeCaseCreateUnderAbove = "a create refused under a closed issue of a project not listed, below a closed issue of a listed one"
	treeCaseMoveUnderAbove   = "a move refused under a closed issue of a project not listed, below a closed issue of a listed one"
	treeCaseHoldOverOpen     = "a hold of an issue with an open issue below it"
	treeCaseCrossProject     = "a link taken from an issue of one project to an issue of the other"
	treeCaseDeletedParent    = "a create or a move under a deleted issue refused"
	treeCaseCycle            = "a move under the issue itself or an issue below it refused"
	treeCaseDeleteRefused    = "a delete refused by a child's link"
	treeCaseDeleteTaken      = "a delete taken"
	treeCaseClosedMove       = "a move of a closed issue refused"
	treeCaseProjectRefused   = "a write of another project kept the issue's project"
)

var treeCaseNames = []string{
	treeCaseStartReopened, treeCaseReopenWalk, treeCaseWalkPassed, treeCaseCloseRefused, treeCaseUnlistedClose,
	treeCaseCreateRefused, treeCaseMoveRefused, treeCaseCreateUnderAbove, treeCaseMoveUnderAbove, treeCaseHoldOverOpen,
	treeCaseCrossProject, treeCaseDeletedParent, treeCaseCycle, treeCaseDeleteRefused, treeCaseDeleteTaken,
	treeCaseClosedMove, treeCaseProjectRefused,
}

var treeCasesEverySeed = []string{
	treeCaseWalkPassed, treeCaseCreateUnderAbove, treeCaseMoveUnderAbove, treeCaseStartReopened, treeCaseHoldOverOpen,
}

type treeCases struct {
	mu     sync.Mutex
	counts map[string]int
}

func (c *treeCases) Add(cases []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, name := range cases {
		c.counts[name]++
	}
}

const treeMaxIssues = 24

var treeHolds = []string{model.IssueStatusTriage, "backlog", "icebox"}

type treeModelIssue struct {
	project, status, parent string
}

type treeModel struct {
	issues  map[string]treeModelIssue
	listed  []string
	gone    []string
	created string
}

func (m *treeModel) Keys() []string { return slices.Sorted(maps.Keys(m.issues)) }

func (m *treeModel) closed(key string) bool {
	issue, ok := m.issues[key]
	return ok && issue.status == "done"
}

func (m *treeModel) Open(key string) bool {
	issue, ok := m.issues[key]
	return ok && issue.status != "done"
}

func (m *treeModel) ruleClosed(key string) bool {
	return m.closed(key) && slices.Contains(m.listed, m.issues[key].project)
}

func (m *treeModel) Above(key string) []string {
	var chain []string
	for current := key; len(chain) <= len(m.issues); {
		parent := m.issues[current].parent
		if parent == "" {
			break
		}
		chain = append(chain, parent)
		current = parent
	}
	return chain
}

func (m *treeModel) isAbove(key, ancestor string) bool {
	return slices.Contains(m.Above(key), ancestor)
}

func (m *treeModel) hasOpenBelow(key string) bool {
	for below := range m.issues {
		if m.Open(below) && m.isAbove(below, key) {
			return true
		}
	}
	return false
}

func (m *treeModel) closedAtOrAbove(key string) bool {
	if m.ruleClosed(key) {
		return true
	}
	return slices.ContainsFunc(m.Above(key), m.ruleClosed)
}

func (m *treeModel) named(key string) bool {
	for _, issue := range m.issues {
		if issue.parent == key {
			return true
		}
	}
	return false
}

func (m *treeModel) walkPasses(key string) bool {
	if !m.closed(key) {
		return false
	}
	passed := false
	for _, above := range m.Above(key) {
		if m.ruleClosed(above) {
			return passed
		}
		passed = passed || m.closed(above)
	}
	return false
}

type treeEventKind int

const (
	treeCreate treeEventKind = iota
	treeStatus
	treeMove
	treeDelete
	treeProjectMove
	treeStart
)

type treeEvent struct {
	kind    treeEventKind
	key     string
	project string
	parent  string
	status  string
	writer  int
	listed  []string
}

func (e treeEvent) String() string {
	switch e.kind {
	case treeCreate:
		return fmt.Sprintf("create in %s under %q", e.project, e.parent)
	case treeStatus:
		return fmt.Sprintf("%s to %s through %s", e.key, e.status, ruleStatusWriters[e.writer].name)
	case treeMove:
		return fmt.Sprintf("move %s under %q", e.key, e.parent)
	case treeDelete:
		return "delete " + e.key
	case treeProjectMove:
		return fmt.Sprintf("move %s to project %s", e.key, e.project)
	default:
		return fmt.Sprintf("start listing %v", e.listed)
	}
}

type treeOutcome struct {
	taken bool
	codes []string
}

func treeTaken() treeOutcome                  { return treeOutcome{taken: true} }
func treeRefused(codes ...string) treeOutcome { return treeOutcome{codes: codes} }

func (m *treeModel) outcome(e treeEvent) treeOutcome {
	switch e.kind {
	case treeCreate:
		if e.parent == "" {
			return treeTaken()
		}
		if _, ok := m.issues[e.parent]; !ok {
			return treeRefused("PARENT_INPUT")
		}
		if m.closed(e.parent) && m.closedAtOrAbove(e.parent) {
			return treeRefused("PARENT_STATUS_CONFLICT")
		}
		return treeTaken()
	case treeStatus:
		switch {
		case m.closed(e.key) && e.status == "done":
			return treeRefused("ISSUE_CLOSED")
		case e.status == "done" && slices.Contains(m.listed, m.issues[e.key].project) && m.hasOpenBelow(e.key):
			return treeRefused("PARENT_STATUS_CONFLICT")
		}
		return treeTaken()
	case treeMove:
		if e.parent != "" {
			if _, ok := m.issues[e.parent]; !ok {
				return treeRefused("PARENT_INPUT")
			}
			if e.parent == e.key {
				return treeRefused("PARENT_INPUT")
			}
			if m.isAbove(e.parent, e.key) {
				return treeRefused("ISSUE_CYCLE")
			}
		}
		if m.closed(e.key) {
			return treeRefused("ISSUE_CLOSED")
		}
		if e.parent != "" && m.closed(e.parent) && m.closedAtOrAbove(e.parent) {
			return treeRefused("PARENT_STATUS_CONFLICT")
		}
		return treeTaken()
	case treeDelete:
		if m.named(e.key) {
			return treeRefused(pgerrcode.ForeignKeyViolation)
		}
		return treeTaken()
	}
	return treeTaken()
}

func (m *treeModel) cases(e treeEvent, want treeOutcome) []string {
	var met []string
	_, parentHeld := m.issues[e.parent]
	refusedBy := func(code string) bool { return !want.taken && slices.Contains(want.codes, code) }
	project := e.project
	if e.kind == treeMove {
		project = m.issues[e.key].project
	}
	switch e.kind {
	case treeCreate, treeMove:
		aboveUnlisted := refusedBy("PARENT_STATUS_CONFLICT") && !m.ruleClosed(e.parent)
		switch {
		case aboveUnlisted && e.kind == treeCreate:
			met = append(met, treeCaseCreateRefused, treeCaseCreateUnderAbove)
		case aboveUnlisted:
			met = append(met, treeCaseMoveRefused, treeCaseMoveUnderAbove)
		case refusedBy("PARENT_STATUS_CONFLICT") && e.kind == treeCreate:
			met = append(met, treeCaseCreateRefused)
		case refusedBy("PARENT_STATUS_CONFLICT"):
			met = append(met, treeCaseMoveRefused)
		case refusedBy("PARENT_INPUT") && slices.Contains(m.gone, e.parent):
			met = append(met, treeCaseDeletedParent)
		case refusedBy("PARENT_INPUT") && parentHeld, refusedBy("ISSUE_CYCLE"):
			met = append(met, treeCaseCycle)
		case refusedBy("ISSUE_CLOSED"):
			met = append(met, treeCaseClosedMove)
		case want.taken && parentHeld && m.issues[e.parent].project != project:
			met = append(met, treeCaseCrossProject)
		}
	case treeStatus:
		switch {
		case refusedBy("PARENT_STATUS_CONFLICT"):
			met = append(met, treeCaseCloseRefused)
		case want.taken && e.status == "done" && m.Open(e.key) && m.hasOpenBelow(e.key):
			met = append(met, treeCaseUnlistedClose)
		case want.taken && slices.Contains(treeHolds, e.status) && m.hasOpenBelow(e.key):
			met = append(met, treeCaseHoldOverOpen)
		}
		if want.taken && m.closed(e.key) && e.status != "done" && slices.ContainsFunc(m.Above(e.key), m.ruleClosed) {
			met = append(met, treeCaseReopenWalk)
			if m.walkPasses(e.key) {
				met = append(met, treeCaseWalkPassed)
			}
		}
	case treeDelete:
		if want.taken {
			met = append(met, treeCaseDeleteTaken)
		} else {
			met = append(met, treeCaseDeleteRefused)
		}
	case treeProjectMove:
		met = append(met, treeCaseProjectRefused)
	}
	return met
}

func (m *treeModel) apply(e treeEvent, created string) {
	switch e.kind {
	case treeCreate:
		m.issues[created] = treeModelIssue{project: e.project, status: model.IssueStatusTriage, parent: e.parent}
		m.created = created
	case treeStatus:
		issue := m.issues[e.key]
		if issue.status == "done" && e.status != "done" {
			for _, above := range m.Above(e.key) {
				if m.ruleClosed(above) {
					reopened := m.issues[above]
					reopened.status = "in_progress"
					m.issues[above] = reopened
				}
			}
		}
		issue.status = e.status
		m.issues[e.key] = issue
	case treeMove:
		issue := m.issues[e.key]
		issue.parent = e.parent
		m.issues[e.key] = issue
	case treeDelete:
		delete(m.issues, e.key)
		m.gone = append(m.gone, e.key)
	}
}

func (m *treeModel) start(listed []string) {
	m.listed = slices.Clone(listed)
	var repaired []string
	for _, key := range m.Keys() {
		if m.ruleClosed(key) && m.hasOpenBelow(key) {
			repaired = append(repaired, key)
		}
	}
	for _, key := range repaired {
		issue := m.issues[key]
		issue.status = "in_progress"
		m.issues[key] = issue
	}
}

func (m *treeModel) Next(rng *rand.Rand) treeEvent {
	keys := m.Keys()
	projects := []string{apitest.RuleProject, ruleUnlistedProject}
	pick := func() string { return keys[rng.IntN(len(keys))] }
	among := func(holds func(key string) bool) string {
		if matching := slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return !holds(key) }); len(matching) > 0 {
			return matching[rng.IntN(len(matching))]
		}
		return pick()
	}
	parentOf := func() string {
		switch roll := rng.IntN(20); {
		case roll == 0:
			return apitest.RuleProject + "-999"
		case roll == 1 && len(m.gone) > 0:
			return m.gone[rng.IntN(len(m.gone))]
		case roll < 4:
			return ""
		case roll < 10:
			return among(m.closed)
		}
		return pick()
	}
	roll := rng.IntN(100)
	switch {
	case len(keys) == 0 || (roll < 20 && len(keys) < treeMaxIssues):
		parent := ""
		if len(keys) > 0 {
			parent = parentOf()
		}
		return treeEvent{kind: treeCreate, project: projects[rng.IntN(len(projects))], parent: parent}
	case roll < 25:
		return treeEvent{kind: treeStart, listed: treeListings[rng.IntN(len(treeListings))]}
	case roll < 30:
		return treeEvent{kind: treeDelete, key: pick()}
	case roll < 32:
		key := pick()
		other := apitest.RuleProject
		if m.issues[key].project == apitest.RuleProject {
			other = ruleUnlistedProject
		}
		return treeEvent{kind: treeProjectMove, key: key, project: other}
	case roll < 50:
		key := pick()
		if rng.IntN(5) > 0 {
			key = among(m.Open)
		}
		return treeEvent{kind: treeMove, key: key, parent: parentOf()}
	}
	writer := rng.IntN(len(ruleStatusWriters))
	if rng.IntN(10) < 4 {
		key := pick()
		switch rng.IntN(4) {
		case 0, 1:
			key = among(func(key string) bool {
				return m.Open(key) && !m.hasOpenBelow(key) && (m.named(key) || m.closed(m.issues[key].parent))
			})
		case 2:
			key = among(m.hasOpenBelow)
		}
		return treeEvent{kind: treeStatus, key: key, status: "done", writer: writer}
	}
	status := []string{"todo", "in_progress", "testing", "needs_review", "retro"}[rng.IntN(5)]
	if rng.IntN(3) == 0 {
		status = treeHolds[rng.IntN(len(treeHolds))]
	}
	key := pick()
	switch rng.IntN(5) {
	case 0:
		key = among(m.walkPasses)
	case 1:
		key = among(func(key string) bool { return m.closed(key) && slices.ContainsFunc(m.Above(key), m.ruleClosed) })
	case 2:
		key = among(func(key string) bool { return m.closed(key) && slices.ContainsFunc(m.Above(key), m.closed) })
	}
	return treeEvent{kind: treeStatus, key: key, status: status, writer: writer}
}

type treeRun struct {
	t        *testing.T
	seed     uint64
	database *store.Store
	handler  http.Handler
	model    *treeModel
	events   []treeEvent
}

func (run *treeRun) Fail(format string, args ...any) {
	run.t.Helper()
	var history strings.Builder
	for index, e := range run.events {
		fmt.Fprintf(&history, "\n  %d. %s", index+1, e)
	}
	run.t.Fatalf("seed %d, step %d (%s): %s\nevents:%s", run.seed, len(run.events), run.events[len(run.events)-1], fmt.Sprintf(format, args...), history.String())
}

func runTreeProperty(t *testing.T, seed uint64, steps int, met *treeCases) {
	database := storetest.Open(t)
	run := &treeRun{t: t, seed: seed, database: database, model: &treeModel{issues: map[string]treeModelIssue{}}}
	run.handler = treePropertyStart(t, database, nil)
	apitest.CreateTestProject(t, run.handler, apitest.RuleProject)
	apitest.CreateTestProject(t, run.handler, ruleUnlistedProject)
	rng := rand.New(rand.NewPCG(seed, 0x7ee))
	shapeAt := 20 + rng.IntN(steps-40)
	var shape *treePassingShape
	seedMet := &treeCases{counts: map[string]int{}}
	for step := range steps {
		if step == shapeAt {
			shape = &treePassingShape{}
		}
		e, shaped := shape.Next(run.model, rng)
		if !shaped {
			e = run.model.Next(rng)
		}
		run.events = append(run.events, e)
		cases := run.step(e)
		run.requireState()
		met.Add(cases)
		seedMet.Add(cases)
	}
	for _, name := range treeCasesEverySeed {
		if seedMet.counts[name] == 0 {
			t.Errorf("seed %d met no %q", seed, name)
		}
	}
}

type treePassingShape struct {
	step                        int
	listed, other, a, u, x, own string
}

func (s *treePassingShape) Next(m *treeModel, rng *rand.Rand) (treeEvent, bool) {
	if s == nil {
		return treeEvent{}, false
	}
	anyProject := []string{apitest.RuleProject, ruleUnlistedProject}[rng.IntN(2)]
	writer := rng.IntN(len(ruleStatusWriters))
	s.step++
	switch s.step {
	case 1:
		s.listed, s.other = apitest.RuleProject, ruleUnlistedProject
		if rng.IntN(2) == 0 {
			s.listed, s.other = s.other, s.listed
		}
		return treeEvent{kind: treeStart, listed: []string{s.listed}}, true
	case 2:
		return treeEvent{kind: treeCreate, project: s.listed}, true
	case 3:
		s.a = m.created
		return treeEvent{kind: treeCreate, project: s.other, parent: s.a}, true
	case 4:
		s.u = m.created
		return treeEvent{kind: treeCreate, project: anyProject, parent: s.u}, true
	case 5:
		s.x = m.created
		return treeEvent{kind: treeStatus, key: s.x, status: "done", writer: writer}, true
	case 6:
		return treeEvent{kind: treeStatus, key: s.u, status: "done", writer: writer}, true
	case 7:
		return treeEvent{kind: treeStatus, key: s.a, status: "done", writer: writer}, true
	case 8:
		return treeEvent{kind: treeCreate, project: anyProject, parent: s.u}, true
	case 9:
		return treeEvent{kind: treeCreate, project: anyProject}, true
	case 10:
		s.own = m.created
		return treeEvent{kind: treeMove, key: s.own, parent: s.u}, true
	case 11:
		return treeEvent{kind: treeStatus, key: s.x, status: "todo", writer: writer}, true
	case 12:
		return treeEvent{kind: treeStart, listed: []string{apitest.RuleProject, ruleUnlistedProject}}, true
	case 13:
		return treeEvent{kind: treeStatus, key: s.u, status: "icebox", writer: writer}, true
	}
	return treeEvent{}, false
}

func (run *treeRun) step(e treeEvent) []string {
	run.t.Helper()
	m := run.model
	switch e.kind {
	case treeStart:
		before := run.Snapshot()
		run.handler = treePropertyStart(run.t, run.database, e.listed)
		statuses := maps.Clone(m.issues)
		m.start(e.listed)
		after := run.Snapshot()
		for key, issue := range before {
			if after[key].parent != issue.parent {
				run.Fail("the start changed %s's parent from %q to %q; a start changes no link", key, issue.parent, after[key].parent)
			}
		}
		if !maps.Equal(statuses, m.issues) {
			return []string{treeCaseStartReopened}
		}
		return nil
	case treeDelete:
		want := m.outcome(e)
		constraint, err := treeOperatorDelete(run.t.Context(), run.database, e.key)
		if err != nil {
			run.Fail("the operator's delete: %v", err)
		}
		switch {
		case want.taken && constraint != "":
			run.Fail("the delete of %s, which no issue names as its parent, was refused by %s", e.key, constraint)
		case !want.taken && constraint != "issues_parent_key_fkey":
			run.Fail("the delete of %s, which an issue names as its parent, answered constraint %q, want issues_parent_key_fkey", e.key, constraint)
		}
		cases := m.cases(e, want)
		if want.taken {
			m.apply(e, "")
		}
		return cases
	case treeProjectMove:
		response := run.Send(apitest.PatchOf(e.key, map[string]any{"project": e.project}))
		if response.Code >= http.StatusInternalServerError {
			run.Fail("status=%d body=%.400s", response.Code, response.Body.String())
		}
		return m.cases(e, treeTaken())
	}
	var write apitest.RuleWrite
	switch e.kind {
	case treeCreate:
		body := map[string]any{"project": e.project, "title": fmt.Sprintf("Step %d", len(run.events)), "force": true}
		if e.parent != "" {
			body["parent"] = e.parent
		}
		write = apitest.RuleWrite{Method: http.MethodPost, Path: "/api/v1/issues", Body: body}
	case treeStatus:
		write = ruleStatusWriters[e.writer].write(e.key, e.status)
	case treeMove:
		var parent any
		if e.parent != "" {
			parent = e.parent
		}
		write = apitest.PatchOf(e.key, map[string]any{"parent": parent})
	}
	want := m.outcome(e)
	response := run.Send(write)
	var answer struct {
		Code string `json:"code"`
		Key  string `json:"key"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &answer)
	taken := response.Code == http.StatusOK || response.Code == http.StatusCreated
	switch {
	case want.taken && !taken && e.kind == treeStatus && slices.Contains(treeHolds, e.status):
		run.Fail("a hold is taken whatever lies below it, and this one answered status=%d body=%.400s", response.Code, response.Body.String())
	case want.taken && !taken:
		run.Fail("the model takes it, and Dispatch answered status=%d body=%.400s", response.Code, response.Body.String())
	case !want.taken && taken:
		run.Fail("the model refuses it with %v, and Dispatch took it: status=%d body=%.400s", want.codes, response.Code, response.Body.String())
	case !want.taken && !slices.Contains(want.codes, answer.Code):
		run.Fail("the model refuses it with %v, and Dispatch answered status=%d body=%.400s", want.codes, response.Code, response.Body.String())
	}
	cases := m.cases(e, want)
	if !want.taken {
		return cases
	}
	if e.kind == treeCreate {
		if _, held := m.issues[answer.Key]; held || slices.Contains(m.gone, answer.Key) || !strings.HasPrefix(answer.Key, e.project+"-") {
			run.Fail("the create took the key %q, which an issue holds or held, or which is not of project %s", answer.Key, e.project)
		}
	}
	m.apply(e, answer.Key)
	return cases
}

func (run *treeRun) Send(write apitest.RuleWrite) *httptest.ResponseRecorder {
	run.t.Helper()
	return apitest.DispatchRequest(run.t, run.handler, write.Method, write.Path, write.Body, "alice")
}

func (run *treeRun) requireState() {
	run.t.Helper()
	held := run.Snapshot()
	m := run.model
	for _, key := range slices.Sorted(maps.Keys(held)) {
		want, ok := m.issues[key]
		if !ok {
			run.Fail("Dispatch holds %s %+v, which the model does not", key, held[key])
		}
		if held[key] != want {
			run.Fail("Dispatch holds %s as %+v, the model as %+v", key, held[key], want)
		}
	}
	for _, key := range m.Keys() {
		if _, ok := held[key]; !ok {
			run.Fail("the model holds %s %+v, which Dispatch does not", key, m.issues[key])
		}
	}
	stored := &treeModel{issues: held, listed: m.listed}
	for key, issue := range held {
		if issue.parent == "" {
			continue
		}
		if _, ok := held[issue.parent]; !ok {
			run.Fail("%s's link names %s, which Dispatch does not hold", key, issue.parent)
		}
		if stored.isAbove(key, key) {
			run.Fail("%s is above itself", key)
		}
		if stored.Open(key) {
			for _, above := range stored.Above(key) {
				if stored.ruleClosed(above) {
					run.Fail("rule 1: the closed %s of a listed project (%v) holds the open %s below it", above, m.listed, key)
				}
			}
		}
	}
}

func (run *treeRun) Snapshot() map[string]treeModelIssue {
	run.t.Helper()
	rows, err := run.database.Pool.Query(run.t.Context(), `select key, project_key, status, coalesce(parent_key, '') from issues`)
	if err != nil {
		run.Fail("read the issues: %v", err)
	}
	defer rows.Close()
	issues := map[string]treeModelIssue{}
	for rows.Next() {
		var key string
		var issue treeModelIssue
		if err := rows.Scan(&key, &issue.project, &issue.status, &issue.parent); err != nil {
			run.Fail("read the issues: %v", err)
		}
		issues[key] = issue
	}
	if err := rows.Err(); err != nil {
		run.Fail("read the issues: %v", err)
	}
	return issues
}

func treeOperatorDelete(ctx context.Context, database *store.Store, key string) (string, error) {
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return deleteWithReferrers(ctx, tx, "issues", "key", []string{key})
	})
	if state := store.ReadSQLState(err); state.Is(pgerrcode.ForeignKeyViolation) {
		return state.PgError().ConstraintName, nil
	}
	return "", err
}

func deleteWithReferrers(ctx context.Context, tx pgx.Tx, table, column string, values []string) error {
	if len(values) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `
		select c.conrelid::regclass::text, a.attname::text, r.attname::text, cardinality(c.conkey)
		from pg_constraint c
		join pg_attribute a on a.attrelid = c.conrelid and a.attnum = c.conkey[1]
		join pg_attribute r on r.attrelid = c.confrelid and r.attnum = c.confkey[1]
		where c.contype = 'f' and c.confdeltype in ('a', 'r') and c.confrelid = $1::regclass
		  and c.conname <> 'issues_parent_key_fkey'
	`, table)
	if err != nil {
		return err
	}
	type referrer struct {
		table, column, referenced string
		columns                   int
	}
	referrers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (referrer, error) {
		var r referrer
		err := row.Scan(&r.table, &r.column, &r.referenced, &r.columns)
		return r, err
	})
	if err != nil {
		return err
	}
	for _, r := range referrers {
		if r.columns != 1 {
			return fmt.Errorf("%s refers to %s through a foreign key of %d columns, which this delete does not follow", r.table, table, r.columns)
		}
		var referenced []string
		if err := tx.QueryRow(ctx, fmt.Sprintf(`select coalesce(array_agg(%s::text), '{}') from %s where %s::text = any($1)`,
			pgx.Identifier{r.referenced}.Sanitize(), table, pgx.Identifier{column}.Sanitize()), values).Scan(&referenced); err != nil {
			return err
		}
		if err := deleteWithReferrers(ctx, tx, r.table, r.column, referenced); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, fmt.Sprintf(`delete from %s where %s::text = any($1)`, table, pgx.Identifier{column}.Sanitize()), values)
	return err
}
