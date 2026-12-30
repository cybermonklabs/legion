//go:build testhooks

package checks_test

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	nightSession = "session-of-the-night"
	nightCrew    = "Night crew"
	nightTitle   = "Night shift"
	nightCheck   = "night-check"

	beforeEveryWindow = 10 * 24 * time.Hour
)

type deliveryInputReads struct {
	reads    atomic.Int32
	kept     atomic.Int32
	failNext atomic.Bool
	between  atomic.Pointer[betweenReads]
}

type betweenReads struct {
	other string
	act   func()
	mu    sync.Mutex
	first string
}

func (b *betweenReads) begins(sql string) {
	if b == nil {
		return
	}
	read := "inputs"
	if sql != core.DeliveryInputsSQLForTest {
		if !strings.Contains(sql, b.other) {
			return
		}
		read = "other"
	}
	b.mu.Lock()
	var act func()
	switch b.first {
	case "":
		b.first = read
	case read:
	default:
		act, b.act = b.act, nil
	}
	b.mu.Unlock()
	if act != nil {
		act()
	}
}

func (r *deliveryInputReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	r.between.Load().begins(query.SQL)
	if query.SQL != core.DeliveryInputsSQLForTest {
		return ctx
	}
	r.reads.Add(1)
	if !r.failNext.CompareAndSwap(true, false) {
		return ctx
	}
	failed, cancel := context.WithCancel(ctx)
	cancel()
	return failed
}

func (*deliveryInputReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *deliveryInputReads) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		r.between.Load().begins(queued.SQL)
		if queued.SQL == core.DeliveryInputsSQLForTest {
			r.kept.Add(1)
		}
	}
	return ctx
}

func (*deliveryInputReads) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*deliveryInputReads) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (rig *deliveryEpochRig) write(t *testing.T, what, sql string, args ...any) {
	t.Helper()
	if _, err := rig.Database.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Errorf("%s: %v", what, err)
	}
}

func (rig *deliveryEpochRig) placeNightSession(t *testing.T, project string) {
	t.Helper()
	rig.write(t, "place the session in "+project, `insert into agent_sessions (id, project_key, placed_by_broker, person) values ($1, $2, true, 'alice')
		on conflict (id) do update set project_key = excluded.project_key`, nightSession, project)
}

func (rig *deliveryEpochRig) useNightSession(t *testing.T, project string) {
	t.Helper()
	rig.write(t, "a use of the session for "+project, `update agent_sessions set target_project_keys = target_project_keys || $2::text where id = $1`, nightSession, project)
}

func (rig *deliveryEpochRig) titleNightSession(t *testing.T, project string) {
	t.Helper()
	since := rig.hub.Mark()
	titled := testserver.AppendHubEvent(t, rig.hub, core.OwnerEventForTest(core.ProjectOwnerForTest("OPEN"), "user_state.updated", model.Actor{
		Kind: "session", ID: nightSession, Project: &project, Origin: &model.ActorOrigin{SessionTitle: nightTitle},
	}, map[string]any{}))
	rig.hub.WaitForEvent(t, since, "the titled event on the hub's feed", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "event" && core.DeliveryHubNoteEventIDForTest(&note) == titled.ID
	})
}

func (rig *deliveryEpochRig) groupNightCrew(t *testing.T, session string) {
	t.Helper()
	rig.write(t, "the group", `with created as (
			insert into delivery_session_groups (name, created_by, updated_by)
			values ($1, '{"kind":"user","id":"alice"}', '{"kind":"user","id":"alice"}') returning id
		) insert into delivery_session_group_members (session_id, group_id) select $2, id from created`, nightCrew, session)
}

func (rig *deliveryEpochRig) attribute(t *testing.T, number int, state, issue string) {
	t.Helper()
	head := delivery.PullRequestHead{
		Repo: "acme/widgets", Number: number, HeadSHA: "head-" + strconv.Itoa(number), HeadRef: "work", BaseRef: "main", State: state,
		AttributionReason: "nothing names an issue", AttributionComplete: true,
		URL: "https://github.com/acme/widgets/pull/" + strconv.Itoa(number),
	}
	if issue != "" {
		head.IssueKey, head.AttributionSource, head.AttributionReason = &issue, "title", "the title"
	}
	if err := delivery.UpsertPullRequestHead(context.Background(), rig.Database.Pool, api.ServerDepsForTest(rig.Served).Events, head); err != nil {
		t.Errorf("attribute pull request %d to %q: %v", number, issue, err)
	}
	rig.readHeadWords(t, number)
}

func (rig *deliveryEpochRig) readHeadWords(t *testing.T, number int) {
	t.Helper()
	if err := rig.Database.SettleItemClaimMarks(context.Background(), ""); err != nil {
		t.Errorf("settle the claims of pull request %d: %v", number, err)
	}
	rig.write(t, "the words of the pull request", `update pull_request_items item set own_words_owed_head = null,
		own_inputs = jsonb_build_object('version', 1, 'head_sha', h.head_sha, 'base_ref', h.base_ref, 'head_ref', h.head_ref,
			'title', h.title, 'read_inputs_digest', h.read_inputs_digest, 'url', h.url, 'inputs',
			'{"TitleKeys":[],"CitedIssues":[],"BranchKeys":[],"CommitKeys":[],"CommitTrailerKeys":[],"TitleOnlyKeys":[],"BodyTrailerKeys":[],"HeadRepo":"acme/widgets"}'::jsonb)
		from pull_request_heads h where h.repo = 'acme/widgets' and h.number = $1 and item.repo = h.repo and item.number = h.number`, number)
	rig.write(t, "the claims of the pull request", `select refresh_pull_request_item_claims('acme/widgets', $1)`, number)
}

func (rig *deliveryEpochRig) mergeUnattributed(t *testing.T, number int, merged time.Time) {
	t.Helper()
	pr := apitest.HubPR(number, merged)
	pr.CreatedAt = new(merged.Add(-300 * time.Minute))
	apitest.UpsertPR(t, rig.Database, pr)
}

func (rig *deliveryEpochRig) mergeUnfetchable(t *testing.T, number int, ago time.Duration) {
	t.Helper()
	pr := apitest.HubPR(number, rig.noon.Add(-ago))
	pr.Partial = true
	apitest.UpsertPR(t, rig.Database, pr)
	if err := delivery.MarkPullRequestUnfetchable(t.Context(), rig.Database.Pool, pr.Repo, pr.Number, "gone"); err != nil {
		t.Fatal(err)
	}
}

func (rig *deliveryEpochRig) failNightCheck(t *testing.T, number int) {
	t.Helper()
	rig.attribute(t, number, "open", "")
	started, done := rig.noon.Add(-2*time.Hour), rig.noon.Add(-time.Hour)
	apitest.SeedPipelineRun(t, rig.Database.Pool, delivery.DeliveryRun{
		RunID: int64(number), Kind: delivery.DeliveryRunKindPRChecks, PRNumber: &number, Event: new("pull_request"),
		StartedAt: started, CompletedAt: &done, Conclusion: new(delivery.DeliveryRunConclusionFailure),
	}, []apitest.PipelineFixtureJob{{Name: nightCheck, Conclusion: "failure", Start: started, End: done}})
}

func (rig *deliveryEpochRig) nameHubRepository(t *testing.T, repository *string) {
	t.Helper()
	rig.write(t, "the repository that OPEN names", `update projects set default_repo = $1 where key = 'OPEN'`, repository)
}

func (rig *deliveryEpochRig) settlePages(t *testing.T) {
	t.Helper()
	rig.hub.SettlePastQuiet(t)
	rig.settleAtMost(t, 0, 100, "")
}

func (rig *deliveryEpochRig) shows(page, text string) bool {
	return strings.Contains(string(rig.held[page]), text)
}

func TestATimedRefreshAtWhichNothingChangedMakesNoDeliveryBodyAgain(t *testing.T) {
	t.Parallel()
	reads := &deliveryInputReads{}
	rig := newDeliveryEpochRig(t, reads, nil)
	rig.placeNightSession(t, "VAULT")
	rig.titleNightSession(t, "OPEN")
	rig.groupNightCrew(t, nightSession)
	rig.merge(t, 3, rig.open, nightSession)
	rig.failNightCheck(t, 9)
	rig.attribute(t, 9, "open", rig.vault)
	rig.mergeUnfetchable(t, 4, beforeEveryWindow)
	rig.subscribe(t, "carol", "near", "measures", "pipeline")
	rig.follow(t, "alice", "measures", "pipeline")
	rig.follow(t, "bob", "measures", "pipeline")
	rig.settlePages(t)

	if reads.kept.Load() == 0 {
		t.Fatal("no view of a reader kept its inputs with its rows")
	}
	since, before := rig.hub.Mark(), reads.reads.Load()
	for checks := range int32(3) {
		rig.titleNightSession(t, "OPEN")
		rig.useNightSession(t, "USED"+strconv.Itoa(int(checks)))
		rig.passAccessCheck()
		rig.settleAtMost(t, since, 0, "")
		if n := reads.reads.Load() - before; n != checks+1 {
			t.Fatalf("%d reads of the inputs of ten views at %d checks of access, want one for each check", n, checks+1)
		}
	}
	rig.requireTitles(t, "after the checks", map[string][]int{"alice near": {1, 2, 3}, "bob near": {1, 2, 3}, "carol near": {1, 3}})
}

func TestADeliveryViewReadsNoInputsWhileEverythingIsPublic(t *testing.T) {
	t.Parallel()
	reads := &deliveryInputReads{}
	database := apitest.TracePublicSocketStore(t, storetest.Open(t), reads)
	apitest.SeedPeople(t, database, "alice")
	noon := epochNoon()
	clock := clocktest.New(noon)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		Store: database, Clock: clock, LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(),
	}, nil)
	hub := rig.HubOnClock(clock)
	issue := testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
	apitest.SeedHubSettings(t, database)
	apitest.UpsertPR(t, database, prNaming(1, noon.Add(-time.Hour), issue))
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	for sub, view := range map[string]core.DeliveryLiveView{
		"timeline": testserver.TimelineRange(noon.Add(-48*time.Hour), noon, ""), "pipeline": testserver.LivePipelineView(&noon),
	} {
		client.Send(t, testserver.DeliverySubscribe(sub, view))
		client.Snapshot(t, sub)
	}
	hub.SettleConnected(t)
	api.ServerSocketAccessForTest(rig.Served).Invalidate()
	apitest.UpsertPR(t, database, prNaming(2, noon.Add(-2*time.Hour), issue))
	hub.SettlePastQuiet(t)
	if kept, proved := reads.kept.Load(), reads.reads.Load(); kept != 0 || proved != 0 {
		t.Errorf("while everything is public the views read their inputs %d times with their rows and %d times after, want never", kept, proved)
	}
}

func TestAHiddenChangeTellsAnOutsiderNothingAtTheTimedRefresh(t *testing.T) {
	t.Parallel()
	rig := newDeliveryEpochRig(t, nil, nil)
	rig.write(t, "the private BUNKER", `insert into projects (key, name, default_assignee, visibility) values ('BUNKER', 'Bunker', 'alice', 'private')`)
	rig.placeNightSession(t, "VAULT")
	rig.merge(t, 3, rig.open, nightSession)
	rig.subscribe(t, "carol", "near", "measures", "pipeline")
	rig.settlePages(t)
	rig.subscribe(t, "carol before", "near", "measures", "pipeline")
	rig.settleAtMost(t, 0, 100, "")
	first := map[string]string{}
	for _, sub := range []string{"near", "measures", "pipeline"} {
		frames := rig.frames["carol before "+sub]
		if len(frames) != 1 {
			t.Fatalf("a page of %s got %d frames before the hidden change, want its snapshot alone", sub, len(frames))
		}
		first[sub] = frames[0]
	}
	clear(rig.frames)

	since := rig.hub.Mark()
	rig.placeNightSession(t, "BUNKER")
	rig.passAccessCheck()
	if n := rig.settleAtMost(t, since, 6, ""); n != 6 {
		t.Fatalf("the check of access after a hidden session moved cost %d recomputes, want one for each of six views", n)
	}
	for page, frames := range rig.frames {
		if strings.HasPrefix(page, "carol") {
			t.Errorf("%s got %q for a change that carol cannot see, want nothing", page, frames)
		}
	}
	rig.subscribe(t, "carol after", "near", "measures", "pipeline")
	rig.settleAtMost(t, since, 6, "")
	for sub, before := range first {
		if after := rig.frames["carol after "+sub]; !slices.Equal(after, []string{before}) {
			t.Errorf("a new page of %s got\n%q, want what a page got before the hidden change:\n%s", sub, after, before)
		}
	}
}

type deliveryInputCase struct {
	name, person, sub, text string
	frames                  string
	shown                   bool
	before, change          func(*testing.T, *deliveryEpochRig)
	recomputes              int
}

func requireDeliveryBodyFollows(t *testing.T, tc deliveryInputCase) {
	t.Helper()
	rig := newDeliveryEpochRig(t, nil, nil)
	if tc.before != nil {
		tc.before(t, rig)
	}
	sub := cmp.Or(tc.sub, "near")
	rig.subscribe(t, "carol", sub)
	rig.settlePages(t)
	open, late := tc.person+" "+cmp.Or(tc.frames, sub), tc.person+" again "+sub
	if shown := rig.shows(open, tc.text); shown != tc.shown {
		t.Fatalf("before the change %s shows %q: %t, want %t; it holds %s", open, tc.text, shown, tc.shown, rig.held[open])
	}

	since := rig.hub.Mark()
	tc.change(t, rig)
	rig.passAccessCheck()
	if n := rig.settleAtMost(t, since, tc.recomputes, ""); n != tc.recomputes {
		t.Errorf("the check of access after the change cost %d recomputes, want %d", n, tc.recomputes)
	}
	rig.subscribe(t, tc.person+" again", sub)
	rig.settleAtMost(t, since, tc.recomputes, "")
	for _, page := range []string{open, late} {
		if rig.held[page] == nil || rig.shows(page, tc.text) == tc.shown {
			t.Errorf("one check of access after the change %s holds %s, want it to show %q: %t", page, rig.held[page], tc.text, !tc.shown)
		}
	}
}

func TestADeliveryBodyFollowsEachOfItsInputsAtTheTimedRefresh(t *testing.T) {
	t.Parallel()
	mergeSeen := func(t *testing.T, rig *deliveryEpochRig) { rig.mergeUnattributed(t, 3, rig.noon.Add(-3*time.Hour)) }
	hideMerged := func(t *testing.T, rig *deliveryEpochRig) {
		rig.attribute(t, 3, "merged", rig.vault)
		rig.hub.SettlePastQuiet(t)
	}
	showMerged := func(t *testing.T, rig *deliveryEpochRig) {
		rig.attribute(t, 3, "merged", rig.open)
		rig.hub.SettlePastQuiet(t)
	}
	mergeHidden := func(t *testing.T, rig *deliveryEpochRig) {
		mergeSeen(t, rig)
		rig.attribute(t, 3, "merged", rig.vault)
	}
	closeRepository := func(t *testing.T, rig *deliveryEpochRig) { rig.nameHubRepository(t, nil) }
	for _, tc := range []deliveryInputCase{
		{
			name: "a session of a pull request, left out until it moves", person: "carol", text: nightSession, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				rig.placeNightSession(t, "VAULT")
				rig.merge(t, 3, rig.open, nightSession)
			},
			change: func(t *testing.T, rig *deliveryEpochRig) { rig.placeNightSession(t, "OPEN") },
		},
		{
			name: "a group, left out until its hidden member moves", person: "carol", text: nightCrew, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				rig.placeNightSession(t, "VAULT")
				rig.groupNightCrew(t, nightSession)
			},
			change: func(t *testing.T, rig *deliveryEpochRig) { rig.placeNightSession(t, "OPEN") },
		},
		{
			name: "a group that a hidden session joins, though nothing logs the change", person: "carol", text: nightCrew, shown: true, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				rig.placeNightSession(t, "VAULT")
				rig.groupNightCrew(t, "session-of-the-day")
			},
			change: func(t *testing.T, rig *deliveryEpochRig) {
				rig.write(t, "no log of a group's members", `alter table delivery_session_group_members disable trigger delivery_session_group_members_changed`)
				rig.write(t, "the hidden member", `insert into delivery_session_group_members (session_id, group_id)
					select $1, id from delivery_session_groups where name = $2`, nightSession, nightCrew)
			},
		},
		{
			name: "a session's title that a credential of a hidden project gives anew", person: "carol", text: nightTitle, shown: true, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				rig.placeNightSession(t, "OPEN")
				rig.titleNightSession(t, "OPEN")
				rig.merge(t, 3, rig.open, nightSession)
			},
			change: func(t *testing.T, rig *deliveryEpochRig) { rig.titleNightSession(t, "VAULT") },
		},
		{
			name: "a hidden project whose key a title already names", person: "carol", text: "NIGHT-7", shown: true, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				pr := prNaming(3, rig.noon.Add(-3*time.Hour), rig.open)
				pr.Title = "feat: ready for NIGHT-7"
				apitest.UpsertPR(t, rig.Database, pr)
			},
			change: func(t *testing.T, rig *deliveryEpochRig) {
				rig.write(t, "the private NIGHT", `insert into projects (key, name, default_assignee, visibility) values ('NIGHT', 'Night', 'alice', 'private')`)
			},
		},
		{
			name: "the reader loses a project", person: "bob", text: "feat: change 2", shown: true, recomputes: 2,
			change: func(t *testing.T, rig *deliveryEpochRig) { rig.takeBobOff(t, "VAULT") },
		},
		{
			name: "the reader gets a project", person: "carol", text: "feat: change 2", recomputes: 1,
			change: func(t *testing.T, rig *deliveryEpochRig) {
				testserver.SeedMember(t, rig.Database, *api.ServerDepsForTest(rig.Served), epochCarol, "full", "VAULT")
			},
		},
		{
			name: "a check run whose pull request gets a hidden issue", person: "carol", sub: "pipeline", text: nightCheck, shown: true, recomputes: 1,
			before: func(t *testing.T, rig *deliveryEpochRig) { rig.failNightCheck(t, 9) },
			change: func(t *testing.T, rig *deliveryEpochRig) { rig.attribute(t, 9, "open", rig.vault) },
		},
		{
			name: "a check run, left out until its pull request leaves the hidden issue", person: "carol", sub: "pipeline", text: nightCheck, recomputes: 1,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				rig.failNightCheck(t, 9)
				rig.attribute(t, 9, "open", rig.vault)
			},
			change: func(t *testing.T, rig *deliveryEpochRig) { rig.attribute(t, 9, "open", rig.open) },
		},
		{
			name: "a pull request of a timeline that gets a hidden issue", person: "carol", text: "feat: change 3", shown: true, recomputes: 4,
			before: mergeSeen, change: hideMerged,
		},
		{
			name: "a pull request of a view of measures that gets a hidden issue", person: "carol", sub: "measures", text: `"max_minutes":300`, shown: true, recomputes: 4,
			before: mergeSeen, change: hideMerged,
		},
		{
			name: "a pull request of a pipeline that gets a hidden issue", person: "carol", sub: "pipeline", text: `"max_minutes":300`, shown: true, recomputes: 4,
			before: mergeSeen, change: hideMerged,
		},
		{
			name: "a pull request of a timeline, left out until it leaves the hidden issue", person: "carol", text: "feat: change 3", recomputes: 4,
			before: mergeHidden, change: showMerged,
		},
		{
			name: "a pull request of a view of measures, left out until it leaves the hidden issue", person: "carol", sub: "measures", text: `"max_minutes":300`, recomputes: 4,
			before: mergeHidden, change: showMerged,
		},
		{
			name: "a pull request of a pipeline, left out until it leaves the hidden issue", person: "carol", sub: "pipeline", text: `"max_minutes":300`, recomputes: 4,
			before: mergeHidden, change: showMerged,
		},
		{
			name: "a repository that closes to the reader, though nothing logs it", person: "carol", text: "feat: change 3", shown: true, recomputes: 1,
			before: mergeSeen, change: closeRepository,
		},
		{
			name: "a repository closed to the reader until a project they see names it", person: "carol", text: "feat: change 3", recomputes: 1,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				mergeSeen(t, rig)
				closeRepository(t, rig)
			},
			change: func(t *testing.T, rig *deliveryEpochRig) { rig.nameHubRepository(t, new("acme/widgets")) },
		},
		{
			name: "an unfetchable pull request from before the window that gets a hidden issue", person: "carol", sub: "pipeline", frames: "freshness",
			text: `"unfetchable_count":1`, shown: true, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) { rig.mergeUnfetchable(t, 3, beforeEveryWindow) }, change: hideMerged,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			requireDeliveryBodyFollows(t, tc)
		})
	}
}

const nightDeploy = 77

func (rig *deliveryEpochRig) fillKeys(t *testing.T, number int, projects ...string) {
	t.Helper()
	rig.write(t, "no log of a pull request's keys", `alter table delivery_pull_requests disable trigger user`)
	rig.write(t, "the keys of the pull request", `update delivery_pull_requests set target_project_keys = $2 where number = $1`, number, projects)
}

func TestADeliveryBodyFollowsTheStoredKeysOfItsRowsAtTheTimedRefresh(t *testing.T) {
	t.Parallel()
	mergeSeen := func(t *testing.T, rig *deliveryEpochRig) { rig.mergeUnattributed(t, 3, rig.noon.Add(-3*time.Hour)) }
	openKeys := func(t *testing.T, rig *deliveryEpochRig) { rig.fillKeys(t, 3, "OPEN") }
	for _, tc := range []deliveryInputCase{
		{
			name: "a pull request whose own keys hide it, though nothing logs them", person: "carol", text: "feat: change 3", shown: true, recomputes: 4,
			before: mergeSeen, change: func(t *testing.T, rig *deliveryEpochRig) { rig.fillKeys(t, 3, "VAULT") },
		},
		{
			name: "a pull request that its own keys hide until they change", person: "carol", text: "feat: change 3", recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				mergeSeen(t, rig)
				rig.fillKeys(t, 3, "VAULT")
			},
			change: openKeys,
		},
		{
			name: "a waiting pull request that its own keys hide until they change", person: "carol", text: `"waiting":[{`, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				rig.mergeUnattributed(t, 3, rig.noon.Add(-4*24*time.Hour))
				rig.fillKeys(t, 3, "VAULT")
			},
			change: openKeys,
		},
		{
			name: "a deploy whose commit becomes the head of a hidden pull request", person: "carol", sub: "pipeline", text: `"success":1`, shown: true, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				started, done := rig.noon.Add(-2*time.Hour), rig.noon.Add(-time.Hour)
				apitest.SeedPipelineRun(t, rig.Database.Pool, delivery.DeliveryRun{
					RunID: nightDeploy, Kind: delivery.DeliveryRunKindDeploy, HeadBranch: new("main"), Event: new("push"),
					StartedAt: started, CompletedAt: &done, Conclusion: new(delivery.DeliveryRunConclusionSuccess),
				}, []apitest.PipelineFixtureJob{{Name: "release / release", Conclusion: "success", Start: started, End: done}})
			},
			change: func(t *testing.T, rig *deliveryEpochRig) {
				if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, api.ServerDepsForTest(rig.Served).Events, delivery.PullRequestHead{
					Repo: "acme/widgets", Number: nightDeploy, HeadSHA: "s" + strconv.Itoa(nightDeploy), HeadRef: "work", BaseRef: "main", State: "open",
					IssueKey: &rig.vault, AttributionSource: "title", AttributionReason: "the title", AttributionComplete: true,
					URL: "https://github.com/acme/widgets/pull/" + strconv.Itoa(nightDeploy),
				}); err != nil {
					t.Fatalf("open a pull request at the deploy's commit: %v", err)
				}
				rig.readHeadWords(t, nightDeploy)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			requireDeliveryBodyFollows(t, tc)
		})
	}
}

func TestAChangeBetweenTheReadsOfOneDeliveryBodyIsFoundAtTheTimedRefresh(t *testing.T) {
	t.Parallel()
	seenSession := func(t *testing.T, rig *deliveryEpochRig) {
		rig.placeNightSession(t, "OPEN")
		rig.groupNightCrew(t, nightSession)
		rig.merge(t, 3, rig.open, nightSession)
	}
	hideSession := func(t *testing.T, rig *deliveryEpochRig) { rig.placeNightSession(t, "VAULT") }
	for _, tc := range []struct {
		name, sub, other, text string
		before, act            func(*testing.T, *deliveryEpochRig)
	}{
		{name: "the sessions that the reader sees", other: "public.dispatch_agent_standings(", text: nightSession, before: seenSession, act: hideSession},
		{name: "the groups that the reader sees", other: "from delivery_session_groups g", text: nightCrew, before: seenSession, act: hideSession},
		{
			name: "the pull requests of the check runs", sub: "pipeline", other: "public.pull_request_item_current_claims(", text: nightCheck,
			before: func(t *testing.T, rig *deliveryEpochRig) { rig.failNightCheck(t, 9) },
			act:    func(t *testing.T, rig *deliveryEpochRig) { rig.attribute(t, 9, "open", rig.vault) },
		},
		{
			name: "the unfetchable pull requests", sub: "pipeline", other: "from delivery_pull_requests where unfetchable_at is not null", text: `"unfetchable_count":1`,
			before: func(t *testing.T, rig *deliveryEpochRig) { rig.mergeUnfetchable(t, 3, beforeEveryWindow) },
			act:    func(t *testing.T, rig *deliveryEpochRig) { rig.attribute(t, 3, "merged", rig.vault) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reads := &deliveryInputReads{}
			rig := newDeliveryEpochRig(t, reads, nil)
			tc.before(t, rig)
			sub := cmp.Or(tc.sub, "near")
			rig.subscribe(t, "carol", sub)
			rig.settlePages(t)
			if !rig.shows("carol "+sub, tc.text) {
				t.Fatalf("before the change carol's page does not show %q: %s", tc.text, rig.held["carol "+sub])
			}

			var acted atomic.Bool
			between := &betweenReads{other: tc.other, act: func() {
				tc.act(t, rig)
				acted.Store(true)
			}}
			at := func(note core.DeliveryHubNoteForTest) {
				if !strings.Contains(core.DeliveryHubNoteViewForTest(&note), epochCarol) {
					return
				}
				switch core.DeliveryHubNoteWhatForTest(&note) {
				case "recompute begin":
					reads.between.Store(between)
				case "recompute read":
					reads.between.Store(nil)
				}
			}
			rig.atNote.Store(&at)
			rig.merge(t, 4, rig.open)
			rig.settlePages(t)
			if !acted.Load() {
				t.Fatal("nothing changed between the two reads of carol's body")
			}
			rig.passAccessCheck()
			rig.settleAtMost(t, 0, 100, "")
			rig.subscribe(t, "carol again", sub)
			rig.settleAtMost(t, 0, 100, "")
			if page := "carol again " + sub; rig.held[page] == nil || rig.shows(page, tc.text) {
				t.Errorf("one check of access after the change a new page of carol's holds %s, want a body without %q", rig.held[page], tc.text)
			}
		})
	}
}

func TestADeliveryBodyWhoseInputsCannotBeReadHoldsUpNoOtherView(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T) (rig *deliveryEpochRig, since int, retry time.Time) {
		t.Helper()
		reads, held := &deliveryInputReads{}, &testserver.HeldWrites{}
		rig = newDeliveryEpochRig(t, reads, held.Listen)
		rig.queueDeliveryFrames(t, held)
		rig.takeBobOff(t, "VAULT")
		since = rig.hub.Mark()
		reads.failNext.Store(true)
		rig.passAccessCheck()
		testwait.Eventually(t, "a read of the inputs that fails", func() bool { return !reads.failNext.Load() })
		retry = rig.hub.Clock.Now().Add(core.DeliveryLiveRetryForTest)
		held.Release()
		rig.settleAtMost(t, since, 2, epochAliceView)
		rig.requireTitles(t, "while the inputs of alice's body are unread",
			map[string][]int{"alice near": {1, 2, 3}, "bob near": {1, 3, 4, 5}, "bob far": {1, 3, 4, 5}})
		if n := rig.snapshots["alice near"]; n != 0 {
			t.Errorf("alice's page got %d snapshots of a body whose inputs are unread, want none", n)
		}
		return rig, since, retry
	}
	t.Run("until its retry reads them", func(t *testing.T) {
		t.Parallel()
		rig, since, retry := open(t)
		rig.hub.Clock.AwaitArmedAt(t, "the hub's next read of the inputs", retry)
		rig.hub.Clock.Set(retry)
		rig.settleAtMost(t, since, 2, "")
		rig.requireTitles(t, "once the inputs were read", map[string][]int{"alice near": {1, 2, 3, 4, 5}})
		if n := rig.hub.Count(since, recomputeOf(epochAliceView)); n != 0 {
			t.Errorf("alice's unchanged view was made %d times, want never", n)
		}
	})
	t.Run("until another page of the reader's opens", func(t *testing.T) {
		t.Parallel()
		rig, since, _ := open(t)
		rig.subscribe(t, "alice again", "near")
		rig.settleAtMost(t, since, 3, "")
		rig.requireTitles(t, "once another page was open", map[string][]int{"alice near": {1, 2, 3, 4, 5}, "alice again near": {1, 2, 3, 4, 5}})
	})
}

func TestAPageWhoseAccessIsReadLateGetsTheBodyOfItsNewDeliveryView(t *testing.T) {
	t.Parallel()
	reads := &failedViewerReads{person: epochCarol, once: true}
	rig := newDeliveryEpochRig(t, reads, nil)
	testserver.SeedMember(t, rig.Database, *api.ServerDepsForTest(rig.Served), epochCarol, "full", "VAULT")
	rig.subscribe(t, "carol", "near")
	rig.subscribe(t, "carol again", "near")
	rig.settlePages(t)
	rig.requireTitles(t, "while carol is on VAULT", map[string][]int{"carol near": {1, 2}, "carol again near": {1, 2}})

	rig.takeOff(t, epochCarol, "VAULT")
	reads.armed.Store(true)
	since := rig.hub.Mark()
	rig.passAccessCheck()
	testwait.Eventually(t, "a new view for one of carol's pages", func() bool { return rig.hub.Count(since, recomputeOf(epochCarol)) == 1 })
	rig.settleAtMost(t, since, 1, `"Sees":["OPEN","VAULT"]`)
	if near, again := len(rig.titled(t, "carol near")), len(rig.titled(t, "carol again near")); near+again != 3 {
		t.Fatalf("carol's pages show %d and %d titles, want one page moved and one whose access was not read", near, again)
	}

	reached, release := rig.holdAt(t, recomputeOf(""), func() {})
	rig.subscribe(t, "alice again", "far")
	testwait.Receive(t, "the view of alice's new page under way", reached)
	rig.passAccessCheck()
	release()
	rig.settleAtMost(t, since, 2, "")
	rig.requireTitles(t, "once each access was read", map[string][]int{"carol near": {1}, "carol again near": {1}, "alice again far": {1, 2}})
}

func TestADeliveryViewFollowsAnAccessChangeThatNoNoticeTold(t *testing.T) {
	t.Parallel()
	rig := newDeliveryEpochRig(t, nil, nil)
	epoch := api.ServerSocketAccessForTest(rig.Served).Epoch()
	rig.takeBobOff(t, "VAULT")
	requireNoNotice(t, epoch)
	since := rig.hub.Mark()
	rig.merge(t, 3, rig.open)
	rig.hub.PassQuiet(t)
	rig.settleAtMost(t, since, 5, "")
	rig.requireTitles(t, "before any check of access", map[string][]int{"alice near": {1, 2, 3}, "bob near": {1, 3}, "bob far": {1, 3}})
}

func TestScopedDeliveryEpochEndInvalidatesCachedAndQueuedViewsWithSameViewerKey(t *testing.T) {
	t.Parallel()
	for name, noticeLost := range map[string]bool{"with its notice": false, "with its notice lost": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hiddenSessionLeavesDeliveryViews(t, noticeLost)
		})
	}
}

func hiddenSessionLeavesDeliveryViews(t *testing.T, noticeLost bool) {
	t.Helper()
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice", epochBob)
	notices, writes := apitest.NewNoticeHub(database), &testserver.HeldWrites{}
	noon := epochNoon()
	clock := clocktest.New(noon)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		Store: database, Notices: notices.Hub, Clock: clock, LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(),
	}, writes.Listen)
	hub := rig.HubOnClock(clock)
	public := testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
	testserver.CreatePlainIssue(t, rig.Handler, "VAULT")
	testserver.MakeMessageProjectPrivate(t, *api.ServerDepsForTest(rig.Served))
	apitest.SeedHubSettings(t, database)
	use := func(use store.SessionUse) {
		t.Helper()
		if _, err := store.RecordSessionUse(t.Context(), database.Pool, use); err != nil {
			t.Fatalf("record the use %+v: %v", use, err)
		}
	}
	merge := func(number int, sessions ...string) {
		t.Helper()
		pr := prNaming(number, noon.Add(-time.Duration(number)*time.Hour), public)
		pr.Sessions = sessions
		apitest.UpsertPR(t, database, pr)
	}
	use(store.SessionUse{Session: nightSession, Person: epochBob, Broker: true})
	merge(1, nightSession)
	if !noticeLost {
		notices.Run(t)
	}

	open := func(login string) (*testserver.SocketClient, string) {
		t.Helper()
		client := rig.DialBuild(t, "dev", apitest.AsUser(login))
		client.Send(t, testserver.DeliverySubscribe("timeline", testserver.TimelineRange(noon.Add(-48*time.Hour), noon, "")))
		body := string(client.Snapshot(t, "timeline").Body)
		hub.SettleConnected(t)
		hub.SettlePastQuiet(t)
		return client, body
	}
	bob, body := open(epochBob)
	if !strings.Contains(body, nightSession) {
		t.Fatalf("bob's first timeline lacks the session %s that he sees: %s", nightSession, body)
	}
	if _, body := open("alice"); !strings.Contains(body, nightSession) {
		t.Fatalf("alice's first timeline lacks the session %s: %s", nightSession, body)
	}
	resolve := func() string {
		t.Helper()
		viewer, err := access.Resolve(t.Context(), database.Pool, model.BrowserActor(epochBob))
		if err != nil {
			t.Fatalf("read what bob sees: %v", err)
		}
		raw, err := json.Marshal(viewer)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	sees := resolve()

	writes.Hold(t)
	merge(2)
	hub.SettlePastQuiet(t)
	apitest.WaitUntil(t, "a write of each socket held", func() bool { return writes.Waiting.Load() == 2 })
	merge(3, nightSession)
	hub.SettlePastQuiet(t)
	for _, socket := range rig.Sockets(t, 2) {
		if len(core.LiveSocketQueueForTest(socket)) == 0 {
			t.Fatalf("no frame of the timeline is queued for %s behind the held write", socket.Caller.ID)
		}
	}

	epoch := api.ServerSocketAccessForTest(rig.Served).Epoch()
	use(store.SessionUse{Session: nightSession, Person: "alice", Project: "VAULT", Projects: []string{"VAULT"}, Broker: true})
	if noticeLost {
		requireNoNotice(t, epoch)
		hub.Clock.Advance(accessCheckEvery)
		api.ServerSocketAccessForTest(rig.Served).Invalidate()
	} else {
		testwait.Receive(t, "the notice that the session got a project", epoch)
	}
	if now := resolve(); now != sees {
		t.Fatalf("bob sees %s once the session is in VAULT, want what he saw before: %s", now, sees)
	}
	writes.Release()

	for renewed := false; !renewed; {
		frame := bob.Next(t, "bob's timeline without the hidden session")
		raw, err := json.Marshal(frame)
		if err != nil {
			t.Fatal(err)
		}
		if delta, ok := frame.(core.DeliveryLiveDelta); ok && slices.Equal(testserver.LiveUpsertIDs(t, delta, "prs"), []string{"acme/widgets#2"}) {
			continue
		}
		if strings.Contains(string(raw), nightSession) {
			t.Fatalf("bob is sent the hidden session: %s", raw)
		}
		if snapshot, ok := frame.(core.DeliveryLiveSnapshot); ok {
			renewed = true
			if _, ok := snapshot.Revs.Items["prs"]["acme/widgets#3"]; !ok {
				t.Fatalf("bob's new timeline lacks acme/widgets#3, which he sees: %v", snapshot.Revs.Items["prs"])
			}
		}
	}
	if _, body := open(epochBob); strings.Contains(body, nightSession) {
		t.Errorf("a new page of bob's is sent the kept body with the hidden session: %s", body)
	}
	if _, body := open("alice"); !strings.Contains(body, nightSession) {
		t.Errorf("alice's new page lacks the session, which she sees: %s", body)
	}
}

func TestTheFreshnessOfAConnectionIsThatOfItsReader(t *testing.T) {
	t.Parallel()
	rig := newDeliveryEpochRig(t, nil, nil)
	rig.subscribe(t, "carol", "near")
	rig.settlePages(t)
	if err := delivery.RecordEventAt(t.Context(), rig.Database.Pool); err != nil {
		t.Fatalf("record that an event came: %v", err)
	}
	fail := func(status string) string {
		t.Helper()
		text := "GitHub " + status + " while reading " + rig.vault
		if err := delivery.RecordReconcileError(t.Context(), rig.Database.Pool, text); err != nil {
			t.Fatalf("record the error %s: %v", status, err)
		}
		rig.hub.WaitFreshnessHeard(t, "the hub to hear the error "+status, func(heard core.DeliveryFreshnessHeardForTest) bool {
			told := core.DeliveryFreshnessHeardLastErrorForTest(&heard)
			return told != nil && *told == text
		})
		rig.settleAtMost(t, 0, 100, "")
		return text
	}
	verdict := func(page string) delivery.DeliveryFreshnessView {
		t.Helper()
		var frame core.DeliveryLiveFreshness
		if err := json.Unmarshal(rig.held[page+" freshness"], &frame); err != nil {
			t.Fatalf("decode the freshness of %s: %v", page, err)
		}
		return frame.Freshness
	}
	requireError := func(page, want string) {
		t.Helper()
		if got := verdict(page).LastError; got == nil || *got != want {
			t.Errorf("%s's freshness = %s, want the error %q", page, rig.held[page+" freshness"], want)
		}
	}

	raw := fail("502")
	requireError("alice", raw)
	requireError("carol", core.ScopedDeliveryFreshnessErrorForTest)
	if verdict("alice").LastEventAt == nil || verdict("carol").LastEventAt != nil {
		t.Errorf("the freshness of alice is %s and of carol %s, want the time of the last event for alice alone",
			rig.held["alice freshness"], rig.held["carol freshness"])
	}
	clear(rig.frames)
	requireError("alice", fail("503"))
	if frames := rig.frames["carol freshness"]; len(frames) != 0 {
		t.Errorf("carol is told %q for an error whose text she may not read, want nothing new", frames)
	}

	rig.mergeUnfetchable(t, 3, 3*time.Hour)
	rig.mergeUnfetchable(t, 4, 4*time.Hour)
	rig.attribute(t, 4, "merged", rig.vault)
	rig.settlePages(t)
	rig.passAccessCheck()
	rig.settlePages(t)
	rig.subscribe(t, "carol again", "measures")
	rig.settlePages(t)
	for page, want := range map[string]int{"alice": 2, "bob": 2, "carol": 1, "carol again": 1} {
		if got := verdict(page).UnfetchableCount; got != want {
			t.Errorf("%s is told of %d unfetchable pull requests, want %d", page, got, want)
		}
	}
	if !rig.shows("carol again measures", `"unfetchable_count":1`) {
		t.Errorf("the body of carol's new page counts another number than her freshness: %s", rig.held["carol again measures"])
	}
}

func TestAFreshnessWhoseReaderLostAProjectWhileItWaitedIsToldAnew(t *testing.T) {
	t.Parallel()
	held := &testserver.HeldWrites{}
	rig := newDeliveryEpochRig(t, nil, held.Listen)
	held.Hold(t)
	rig.merge(t, 3, rig.open)
	rig.hub.SettlePastQuiet(t)
	apitest.WaitUntil(t, "a write of each socket held", func() bool { return held.Waiting.Load() == 2 })
	sockets, queued := rig.Sockets(t, 2), map[*core.LiveSocketForTest]int{}
	for _, socket := range sockets {
		queued[socket] = len(core.LiveSocketQueueForTest(socket))
	}
	raw := "GitHub 502 while reading " + rig.vault
	if err := delivery.RecordReconcileError(t.Context(), rig.Database.Pool, raw); err != nil {
		t.Fatalf("record an error that names an issue of VAULT: %v", err)
	}
	apitest.WaitUntil(t, "the freshness queued on each socket", func() bool {
		return !slices.ContainsFunc(sockets, func(socket *core.LiveSocketForTest) bool {
			return len(core.LiveSocketQueueForTest(socket)) == queued[socket]
		})
	})
	clear(rig.frames)
	rig.takeBobOff(t, "VAULT")
	rig.changeAccess()
	held.Release()
	rig.settleAtMost(t, 0, 100, "")
	for _, frame := range rig.frames["bob freshness"] {
		if strings.Contains(frame, rig.vault) {
			t.Errorf("bob is told an error that names VAULT's issue after he lost VAULT: %s", frame)
		}
	}
	if !rig.shows("bob freshness", core.ScopedDeliveryFreshnessErrorForTest) {
		t.Errorf("bob's freshness = %s, want the fixed text in place of the error that he was not sent", rig.held["bob freshness"])
	}
	if !rig.shows("alice freshness", rig.vault) {
		t.Errorf("alice's freshness = %s, want the error with its text", rig.held["alice freshness"])
	}
}
