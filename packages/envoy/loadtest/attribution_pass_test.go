//go:build testhooks

package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var attributionTestRepos = []string{"cybermonklabs/legion", "theorem-labs/agent-infra"}

func writeAttributionFixture(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	writePRHeadsIssues(t, tx, 13)
	if _, err := tx.Exec(ctx, `insert into projects (key, name, next_number, default_assignee, default_repo) values ('AAA', 'Held fixture', 6, 'alice', 'cybermonklabs/legion')`); err != nil {
		t.Fatal(err)
	}
	rk := ""
	for n := 1; n <= 5; n++ {
		rk = rank.Between(rk, "")
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, 'AAA', $2, 'Held issue', 'triage', '{"kind":"user","id":"alice"}'::jsonb, $3)`, "AAA-"+strconv.Itoa(n), n, rk); err != nil {
			t.Fatalf("insert AAA-%d: %v", n, err)
		}
	}
	if heads, err := writeSeedCloneHeads(ctx, tx, []copyProjectSpan{{Project: "PRH", Issues: 130}}, attributionTestRepos); err != nil || heads != 130 {
		t.Fatalf("clone heads: wrote %d (%v), want 130", heads, err)
	}
	if _, err := tx.Exec(ctx, `insert into delivery_pull_requests (repo, number, title, url, author)
		values ('Theorem-Labs/agent-infra', 70, 'unread', 'https://github.com/Theorem-Labs/agent-infra/pull/70', 'alice')`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func placeAttributionFixture(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := placeSeedIssues(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into project_repository_ids (project, repo, repository_id)
		select project, repo, dense_rank() over (order by repo) from (
			select project_key, lower(repo) from issues where repo is not null
			union
			select key, lower(default_repo) from projects where default_repo is not null
		) named(project, repo)`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func databaseNow(t *testing.T, ctx context.Context, pool *store.Pool) time.Time {
	t.Helper()
	var now time.Time
	if err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	return now
}

// The staging writes stored pull requests that delivery reconcile's next attribution pass moves,
// every one crediting one issue: the first of those of no repository (PRH-1, not AAA-1, which
// holds), and where each issue names a repository, as pr-heads leaves a seed's copy, the first of
// all (AAA-1), by pull requests whose head is in a fork. The server's own attributor, with a real
// broker, then commits one transaction of 120 issue.pull_request_attribution_changed events, one
// for each staged row, each moving its row from that issue to nobody, all of them that issue's, one
// outbox lane. The reader finds that transaction as one pass of 120 events in its minute of the
// window, every event a staged row's, its largest lane the issue's 120, and no staged row left
// unchecked, and the pass's line and the lane's line pass on it. With nothing staged, the same pass
// commits no event and the reader finds no pass and no staging.
func TestAStagedBatchIsOnePassOfTheServersAttribution(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name          string
		rows          int
		placed        bool
		issue, reason string
	}{
		{name: "rows=120", rows: 120, issue: "PRH-1", reason: "but PRH-1 is not an issue of "},
		{name: "rows=120,each-issue-of-a-repository", rows: 120, placed: true, issue: "AAA-1", reason: "the head branch is in "},
		{name: "rows=0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rows := c.rows
			database := storetest.Open(t)
			ctx := context.Background()
			writeAttributionFixture(t, ctx, database.Pool)
			if c.placed {
				placeAttributionFixture(t, ctx, database.Pool)
			}
			if rows > 0 {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
				staged, err := stageAttributionRows(ctx, tx, attributionTestRepos, rows)
				if err != nil {
					t.Fatalf("stage %d rows: %v", rows, err)
				}
				if staged != c.issue {
					t.Errorf("the rows credit %s, want %s", staged, c.issue)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}
			ws := databaseNow(t, ctx, database.Pool)
			changed, err := delivery.NewAttributor().AttributePullRequests(ctx, database.Pool, events.NewBroker(), delivery.AttributionResolveBatch)
			if err != nil {
				t.Fatalf("the attribution pass: %v", err)
			}
			we := databaseNow(t, ctx, database.Pool)
			if changed != int64(rows) {
				t.Errorf("the pass changed %d rows' issue, want %d", changed, rows)
			}
			rec, err := readAttributionPasses(ctx, database.Pool, ws, we)
			if err != nil {
				t.Fatalf("read the passes: %v", err)
			}
			if !rec.Window.From.Equal(ws) || !rec.Window.To.Equal(we) {
				t.Errorf("the record's window is %v to %v, want %v to %v", rec.Window.From, rec.Window.To, ws, we)
			}
			if rows == 0 {
				if len(rec.Passes) != 0 || rec.Staging != nil {
					t.Errorf("with nothing staged the reader found passes %+v and staging %+v, want none", rec.Passes, rec.Staging)
				}
				return
			}
			if len(rec.Passes) != 1 {
				t.Fatalf("the reader found %d passes (%+v), want the one transaction of the pass", len(rec.Passes), rec.Passes)
			}
			p := rec.Passes[0]
			if p.Events != rows || p.Staged != rows || p.LargestLane != (attributionLane{Owner: c.issue, Events: rows}) || len(p.EventIDs) != rows {
				t.Errorf("the pass holds %d events (%d ids), %d of staged rows, its largest lane %+v, want %d, all staged, all %s's", p.Events, len(p.EventIDs), p.Staged, p.LargestLane, rows, c.issue)
			}
			for _, m := range []measure{attributionPassLine(rec, rec.largest(), nil), attributionLaneLine(rec.largest())} {
				if m.State != measurePass || m.Value == nil || *m.Value != float64(rows) {
					t.Errorf("the pass has the line %+v, want it passing at %d", m, rows)
				}
			}
			if p.CreatedAt.Before(ws) || !p.CreatedAt.Before(we) || p.Minute.After(p.CreatedAt) || !p.CreatedAt.Before(p.Minute.Add(time.Minute)) ||
				p.Minute.Before(ws) || (p.Minute.Sub(ws)%time.Minute) != 0 {
				t.Errorf("the pass at %v is named in minute %v, want the window's minute [%v + k min) that holds it", p.CreatedAt, p.Minute, ws)
			}
			if s := rec.Staging; s == nil || s.Rows != rows || s.Issue != c.issue || s.Unchecked != 0 || len(s.CheckedAt) != 1 || !s.CheckedAt[0].Equal(p.CreatedAt) {
				t.Errorf("the staging is %+v, want %d rows crediting %s, none unchecked, all checked by the pass at %v", s, rows, c.issue, p.CreatedAt)
			}
			var uncredited, moved, owners int
			var ids []int64
			if err := database.Pool.QueryRow(ctx, `
				select count(*) filter (where e.issue_key = e.payload->>'from' and e.payload->'to' = 'null'::jsonb
						and pr.issue_key is null and pr.attribution_body_trailer_keys = array[e.issue_key]
						and strpos(e.payload->>'reason', $2) > 0),
					count(distinct (pr.repo, pr.number)), count(distinct e.issue_key), array_agg(e.id order by e.id)
				from events e
				join delivery_pull_requests pr on pr.repo = e.payload->>'repo' and pr.number = (e.payload->>'number')::int
				where e.type = 'issue.pull_request_attribution_changed' and e.created_at = $1`, p.CreatedAt, c.reason).Scan(&uncredited, &moved, &owners, &ids); err != nil {
				t.Fatal(err)
			}
			if uncredited != rows || moved != rows || owners != 1 || !slices.Equal(ids, p.EventIDs) {
				t.Errorf("the pass's transaction holds %d events moving a staged row from the issue its trailer names to nobody because %q, of %d rows and %d issues, ids %v; want %d, one of each row, of one issue, ids %v",
					uncredited, c.reason, moved, owners, ids, rows, p.EventIDs)
			}
			var legion, infra []int
			if err := database.Pool.QueryRow(ctx, `select array_agg(number order by number) filter (where repo = 'cybermonklabs/legion'),
				array_agg(number order by number) filter (where repo = 'theorem-labs/agent-infra')
				from delivery_pull_requests where title = $1`, attributionStageTitle).Scan(&legion, &infra); err != nil {
				t.Fatal(err)
			}
			if len(legion) != rows/2 || len(infra) != rows/2 || legion[0] != 66 || infra[0] != 71 {
				t.Errorf("staged numbers %v in cybermonklabs/legion and %v in theorem-labs/agent-infra, want %d each from 66 and from 71, past every head and delivery row", legion, infra, rows/2)
			}
		})
	}
}

// A copy whose only issues are the probe's has none that a staged pull request may credit, so the
// staging is refused and says so.
func TestAStagingWithNoIssueToCreditIsRefused(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, statement := range []string{
		`insert into people (email, member_kind) values ('alice', 'full') on conflict do nothing`,
		`insert into projects (key, name, next_number, default_assignee, default_repo) values ('` + probeProjectA + `', 'Probe fixture', 2, 'alice', 'cybermonklabs/legion')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('` + probeProjectA + `-1', '` + probeProjectA + `', 1, 'Probe issue', 'triage', '{"kind":"user","id":"alice"}'::jsonb, '` + rank.Between("", "") + `')`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const want = "which a staged pull request would credit"
	if issue, err := stageAttributionRows(ctx, tx, attributionTestRepos, 120); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("staging on a copy with the probe's issues alone credits %q (%v), want a refusal saying %q", issue, err, want)
	}
}

// loadgen run refuses an -attribution-stage one pass cannot hold at least 110 of, one larger than
// a pass reads (delivery.AttributionResolveBatch), one of no saved mix's window and one with no
// repositories, before it reaches anything.
func TestTheRunRefusesAStagingOnePassDoesNotHold(t *testing.T) {
	t.Parallel()
	repos := strings.Join(attributionTestRepos, ",")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-source", "mix", "-attribution-stage", "109", "-attribution-repos", repos}, "-attribution-stage 109 is below 110"},
		{[]string{"-source", "mix", "-attribution-stage", strconv.Itoa(delivery.AttributionResolveBatch + 1), "-attribution-repos", repos},
			"above the " + strconv.Itoa(delivery.AttributionResolveBatch)},
		{[]string{"-attribution-stage", "120", "-attribution-repos", repos}, "it needs -source mix"},
		{[]string{"-source", "mix", "-attribution-stage", "120"}, "-attribution-stage needs -attribution-repos"},
		{[]string{"-source", "mix", "-attribution-repos", repos}, "-attribution-repos belongs to -attribution-stage"},
	} {
		if err := runLoad(c.args); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("loadgen run %v: %v, want a refusal saying %q", c.args, err, c.want)
		}
	}
}

// The run stages as its window opens, after the warm-up, and not before: a staging before the
// window could meet a reconcile pass in the warm-up, which would move the rows outside it. The
// staged rows' created_at, their transaction's start on the database's clock, is at or past the
// window's start, a second after the call.
func TestTheRunStagesAsItsWindowOpens(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeAttributionFixture(t, ctx, database.Pool)
	st := &step{cfg: runConfig{attributionStage: 120, attributionRepos: attributionTestRepos, ep: endpoints{pg: database.Pool.Config().ConnString()}},
		lg: newLogger("attribution-test")}
	st.winStart = databaseNow(t, ctx, database.Pool).Add(time.Second)
	st.stageAttributionAtWindow(ctx)
	var staged int
	var at time.Time
	if err := database.Pool.QueryRow(ctx, `select count(*), coalesce(min(created_at), 'epoch') from delivery_pull_requests where title = $1`, attributionStageTitle).Scan(&staged, &at); err != nil {
		t.Fatal(err)
	}
	if staged != 120 || at.Before(st.winStart) {
		t.Errorf("the run staged %d rows at %v, want 120 at or past the window's start %v", staged, at, st.winStart)
	}
}

// The staging names no repository, neither in the line that it is done nor in an error: it gives
// their number, and the place of the one it failed at.
func TestTheStagingNamesNoRepository(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ before, want string }{
		"staged":              {"", " in 2 repositories at the window's start"},
		"no number to go on":  {"alter table delivery_pull_requests rename to delivery_pull_requests_gone", "read the last pull request number of repository 1 of 2: "},
		"a row it cannot add": {"alter table delivery_pull_requests add constraint none_staged check (author <> 'loadgen')", "stage 60 stored pull requests of repository 1 of 2: "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := t.Context()
			writeAttributionFixture(t, ctx, database.Pool)
			if row.before != "" {
				if _, err := database.Pool.Exec(ctx, row.before); err != nil {
					t.Fatal(err)
				}
			}
			var logged strings.Builder
			st := &step{cfg: runConfig{attributionStage: 120, attributionRepos: []string{"plover-works/ledger", "plover-works/teams"}, ep: endpoints{pg: database.Pool.Config().ConnString()}},
				lg: newLogger("attribution-test", &logged), winStart: databaseNow(t, ctx, database.Pool)}
			st.stageAttributionAtWindow(ctx)
			if got := logged.String(); !strings.Contains(got, row.want) || strings.Contains(got, "plover") {
				t.Errorf("the staging logged %q, want %q and no repository", got, row.want)
			}
		})
	}
	if _, err := parseAttributionRepos("acme/widgets,plover"); err == nil || !strings.Contains(err.Error(), "entry 2") || strings.Contains(err.Error(), "plover") {
		t.Errorf("-attribution-repos with a second entry without an owner answered %v, want the entry's number alone", err)
	}
}

func attributionLineFixture(t *testing.T) string {
	t.Helper()
	dir := judgeInputFixture(t)
	writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: &mixRecord{Entries: []mixEntryRecord{issueReadPlanned}}, Parts: []string{partAttribution}})
	writeJudgeStepJSON(t, dir, copyRecordFile, copyRecord{Schema: 1, Multiple: 1, Source: copySource{Kind: copySourceSeed, SnapshotTime: winStart.Add(-2 * time.Hour), BuildStartedAt: winStart.Add(-2 * time.Hour)}})
	return dir
}

func judgedAttribution(t *testing.T, dir string, rec *attributionPassesRecord) []measure {
	t.Helper()
	_ = os.Remove(filepath.Join(dir, attributionPassesFile))
	if rec != nil {
		writeJudgeStepJSON(t, dir, attributionPassesFile, rec)
	}
	readAssembledInput(t, dir)
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	ms := runJudgeMeasures(in)
	if _, named := reportExit(ms); slices.ContainsFunc(named, func(id string) bool { return strings.HasPrefix(id, measureAttributionPass) }) {
		t.Errorf("the verdict names an attribution line: %v", named)
	}
	return ms
}

var (
	stagedPass = attributionPass{CreatedAt: winStart.Add(4*time.Minute + 2*time.Second), Minute: winStart.Add(4 * time.Minute), Events: 120, Staged: 120,
		LargestLane: attributionLane{Owner: "LGA-1", Events: 120}, EventIDs: idRange(5001, 5120)}
	lonePass = attributionPass{CreatedAt: winStart.Add(7*time.Minute + 30*time.Second), Minute: winStart.Add(7 * time.Minute), Events: 1,
		LargestLane: attributionLane{Owner: "LGB-7", Events: 1}, EventIDs: []int64{6000}}
	attributionWindow = reportWindow{From: winStart, To: winStart.Add(30 * time.Minute)}
)

func idRange(from, to int64) []int64 {
	var out []int64
	for id := from; id <= to; id++ {
		out = append(out, id)
	}
	return out
}

// The step's attribution lines, reported and not gated: the first names each attribution pass of
// the window with its minute and event count, says the load test staged the rows, not production's
// backlog, and that one pass holds at least 110 events; the second gives the largest pass's
// largest lane, the most events of one owner, against 100; the send's round trip and the commit to
// the last event's acknowledgement are unmeasured on a build that gives neither. A run on a seed
// whose step names no such pass says so in words, and with no pass in the window the lane line is
// unmeasured. A step without attribution-passes.json has every line unmeasured, naming the file.
func TestTheAttributionLinesNameTheLoadTestsStagedPass(t *testing.T) {
	t.Parallel()
	dir := attributionLineFixture(t)
	ms := judgedAttribution(t, dir, &attributionPassesRecord{Window: attributionWindow,
		Staging: &attributionStaging{At: winStart.Add(-time.Minute), Rows: 120, Issue: "LGA-1", CheckedAt: []time.Time{stagedPass.CreatedAt}},
		Passes:  []attributionPass{stagedPass, lonePass}})
	m := measureByID(t, ms, measureAttributionPass)
	if m.Gated || m.State != measurePass || m.Value == nil || *m.Value != 120 || m.Limit == nil || *m.Limit != 110 || m.Comparison != compareAtLeast {
		t.Errorf("a 120-event pass's line is %+v, want reported, passing, 120 against at least 110", m)
	}
	for _, want := range []string{"staged by the load test", "not production's backlog", "12:04Z: 120 events, 120 of them staged rows'", "12:07Z: 1 event",
		"the pass at 12:04Z holds at least 110 events", "120 stored pull requests crediting LGA-1 at 11:59:00Z"} {
		if !strings.Contains(m.Reason, want) {
			t.Errorf("the line's reason %q does not say %q", m.Reason, want)
		}
	}
	m = measureByID(t, ms, measureAttributionLane)
	if m.Gated || m.State != measurePass || m.Value == nil || *m.Value != 120 || m.Limit == nil || *m.Limit != 100 || m.Comparison != compareAtLeast ||
		!strings.Contains(m.Reason, "the pass at 12:04Z: 120 of its 120 events are LGA-1's, one outbox lane") {
		t.Errorf("the largest lane's line is %+v, want reported, passing, LGA-1's 120 against at least 100", m)
	}
	for _, id := range []string{measureAttributionSendP50, measureAttributionCommitToAck} {
		if m := measureByID(t, ms, id); m.Gated || m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, attributionNoSignal) {
			t.Errorf("on a build with no signal %s is %+v, want reported unmeasured: %s", id, m, attributionNoSignal)
		}
	}

	ms = judgedAttribution(t, dir, &attributionPassesRecord{Window: attributionWindow,
		Staging: &attributionStaging{At: winStart.Add(-time.Minute), Rows: 120, Issue: "LGA-1", Unchecked: 120}, Passes: []attributionPass{lonePass}})
	m = measureByID(t, ms, measureAttributionPass)
	if m.Gated || m.State != measureFail || m.Value == nil || *m.Value != 1 {
		t.Errorf("a step with no 110-event pass has the line %+v, want reported, failing at 1", m)
	}
	for _, want := range []string{"this run on a seed holds no attribution pass of at least 110 events in its window", "staged by the load test",
		"12:07Z: 1 event", "120 of the 120 staged rows no pass has checked"} {
		if !strings.Contains(m.Reason, want) {
			t.Errorf("the line's reason %q does not say %q", m.Reason, want)
		}
	}
	if m := measureByID(t, ms, measureAttributionLane); m.Gated || m.State != measureFail || m.Value == nil || *m.Value != 1 {
		t.Errorf("a step whose largest pass is one event has the lane line %+v, want reported, failing at 1", m)
	}

	ms = judgedAttribution(t, dir, &attributionPassesRecord{Window: attributionWindow,
		Staging: &attributionStaging{At: winStart.Add(-time.Minute), Rows: 120, Issue: "LGA-1", CheckedAt: []time.Time{winStart.Add(-10 * time.Second)}}})
	m = measureByID(t, ms, measureAttributionPass)
	if m.Gated || m.State != measureFail || m.Value == nil || *m.Value != 0 {
		t.Errorf("a step with no pass in its window has the line %+v, want reported, failing at 0", m)
	}
	for _, want := range []string{"no attribution pass in the window", "this run on a seed holds no attribution pass of at least 110 events in its window",
		"a pass checked them at 11:59:50Z, outside the window"} {
		if !strings.Contains(m.Reason, want) {
			t.Errorf("the line's reason %q does not say %q", m.Reason, want)
		}
	}
	if m := measureByID(t, ms, measureAttributionLane); m.Gated || m.State != measureUnmeasured || !strings.Contains(m.Reason, "no attribution pass in the window") {
		t.Errorf("with no pass in the window the lane line is %+v, want reported unmeasured, saying so", m)
	}

	ms = judgedAttribution(t, dir, nil)
	for _, id := range []string{measureAttributionPass, measureAttributionLane, measureAttributionSendP50, measureAttributionCommitToAck} {
		if m := measureByID(t, ms, id); m.Gated || m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, attributionPassesFile) {
			t.Errorf("with no %s, %s is %+v, want reported unmeasured naming the file", attributionPassesFile, id, m)
		}
	}
}

// On a build that serves the outbox's send histogram, the send line is the median of its
// observations over the window, from the window's delta as the live delivery lines read theirs; on
// one whose delta holds no such series it is unmeasured, saying no server signal gives it yet.
func TestTheSendLineReadsTheOutboxSendHistogramWhereTheBuildServesIt(t *testing.T) {
	t.Parallel()
	rec := &attributionPassesRecord{Window: attributionWindow, Staging: &attributionStaging{Rows: 120, Issue: "LGA-1"}, Passes: []attributionPass{stagedPass}}
	with := map[string]float64{}
	histObs(with, outboxSendMetric, nil, slices.Concat(slices.Repeat([]float64{0.004}, 60), slices.Repeat([]float64{0.02}, 40))...)
	without := map[string]float64{}
	histObs(without, liveDeliveryMetric, map[string]string{"path": "bus"}, slices.Repeat([]float64{0.1}, 100)...)
	for _, c := range []struct {
		name  string
		delta map[string]float64
	}{{"served", with}, {"absent", without}} {
		m := measureByID(t, runJudgeMeasures(judgeInput{Window: windowSeries{Delta: c.delta}, AttributionPasses: rec}), measureAttributionSendP50)
		if c.name == "absent" {
			if m.Gated || m.State != measureUnmeasured || m.Value != nil || m.Reason != attributionNoSignal {
				t.Errorf("with no %s series the send line is %+v, want reported unmeasured: %s", outboxSendMetric, m, attributionNoSignal)
			}
			continue
		}
		want, _ := aggregateHistogram(with, outboxSendMetric, func(map[string]string) bool { return true }).interpolatedPercentile(0.5)
		if m.Gated || m.State != measurePass || m.Value == nil || *m.Value != want || m.ValueKind != valueInterpolated || m.Unit != unitSeconds ||
			want <= 0.0025 || want > 0.005 || !strings.Contains(m.Reason, "100 sends") {
			t.Errorf("with the send histogram served the send line is %+v, want the window's median %g s of its 100 sends, reported", m, want)
		}
	}
}

func TestTheAckLineReadsTheSentBatchLinesWhereTheBuildLogsThem(t *testing.T) {
	t.Parallel()
	complete := sentBatchLine(4990, 5100, 850, 5100) + sentBatchLine(5101, 5130, 1240, 5120) +
		sentBatchLine(5200, 5300, 9000, 5250) + sentBatchLine(6000, 6000, 30000, 6000)
	firstHalf := sentBatchLine(5001, 5060, 500, 5060)
	lastHalf := sentBatchLine(5061, 5120, 900, 5120)
	for _, c := range []struct {
		name   string
		log    string
		want   float64
		reason string
	}{
		{name: "complete", log: complete, want: 1.24},
		{name: "timing-variant", log: strings.Replace(complete, "max_commit_to_ack_ms=1240", "max_commit_to_ack_ms=2200", 1), want: 2.2},
		{name: "complete-duplicate", log: complete + complete, want: 1.24},
		{name: "extra-no-send-publication", log: strings.Replace(complete, "published=111", "published=112", 1), want: 1.24},
		{name: "complete-reversed", log: lastHalf + firstHalf, want: 0.9},
		{name: "missing-half", log: firstHalf, reason: "60 of 120"},
		{name: "duplicate-half", log: firstHalf + firstHalf, reason: "60 of 120"},
		{name: "foreign-slowest", log: sentBatchLine(4990, 5060, 9000, 4990) + lastHalf, reason: "maximum event 4990 is not in the pass"},
		{name: "sparse-span", log: strings.NewReplacer("sent=141", "sent=2", "published=141", "published=2", "commit_to_ack_sent_stamped=141", "commit_to_ack_sent_stamped=2").
			Replace(sentBatchLine(4990, 5130, 9000, 5001)), reason: "does not prove membership"},
		{name: "gap", log: sentBatchLine(5001, 5060, 500, 5060) + sentBatchLine(5062, 5120, 900, 5120), reason: "119 of 120"},
		{name: "not-all-published", log: strings.Replace(firstHalf, "published=60", "published=59", 1) + lastHalf, reason: "published"},
		{name: "unstamped-with-maximum", log: strings.Replace(firstHalf, "commit_to_ack_sent_stamped=60", "commit_to_ack_sent_stamped=59 commit_to_ack_unstamped=1", 1) + lastHalf,
			reason: "1 event without a commit stamp"},
		{name: "unstamped-last-half", log: firstHalf + strings.Replace(sentBatchLine(5061, 5120, -1, 0), "\n", " commit_to_ack_unstamped=60\n", 1),
			reason: "60 events without a commit stamp"},
		{name: "missing-maximum-id", log: strings.Replace(firstHalf, " max_commit_to_ack_id=5060", "", 1) + lastHalf, reason: "max_commit_to_ack_id"},
		{name: "maximum-outside-span", log: sentBatchLine(5001, 5060, 500, 5120) + lastHalf, reason: "outside its sent span"},
		{name: "missing-stamped-count", log: strings.Replace(firstHalf, " commit_to_ack_sent_stamped=60", "", 1) + lastHalf, reason: "commit_to_ack_sent_stamped"},
		{name: "incomplete-stamped-count", log: strings.Replace(firstHalf, "commit_to_ack_sent_stamped=60", "commit_to_ack_sent_stamped=59", 1) + lastHalf, reason: "stamped"},
		{name: "distinct-duplicate-span", log: firstHalf + strings.Replace(firstHalf, "instance=i-1", "instance=i-2", 1) + lastHalf, reason: "overlap"},
		{name: "conflicting-duplicate", log: firstHalf + strings.Replace(firstHalf, "max_commit_to_ack_ms=500", "max_commit_to_ack_ms=600", 1) + lastHalf, reason: "overlap"},
		{name: "unstamped-overlap", log: complete + strings.Replace(firstHalf, "\n", " commit_to_ack_unstamped=1\n", 1), reason: "1 event without a commit stamp"},
		{name: "bad-timing-overlap", log: complete + strings.Replace(firstHalf, "max_commit_to_ack_ms=500", "max_commit_to_ack_ms=bad", 1), reason: "max_commit_to_ack_ms"},
		{name: "negative-unstamped", log: strings.Replace(firstHalf, "\n", " commit_to_ack_unstamped=-1\n", 1) + lastHalf, reason: "commit_to_ack_unstamped"},
		{name: "overlapping-batches", log: firstHalf + sentBatchLine(5060, 5120, 900, 5120), reason: "overlap"},
		{name: "missing-sent-count", log: strings.Replace(firstHalf, " sent=60", "", 1) + lastHalf, reason: "sent"},
		{name: "missing-published-count", log: strings.Replace(firstHalf, " published=60", "", 1) + lastHalf, reason: "published"},
		{name: "no-pass-batch", log: sentBatchLine(5200, 5300, 9000, 5250), reason: "no sent batch"},
		{name: "unlogged", log: sentBatchLine(4990, 5100, -1, 0) + sentBatchLine(5101, 5130, -1, 0), reason: attributionNoSignal},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := attributionLineFixture(t)
			rec := &attributionPassesRecord{Window: attributionWindow, Staging: &attributionStaging{At: winStart.Add(-time.Minute), Rows: 120, Issue: "LGA-1"},
				Passes: []attributionPass{stagedPass, lonePass}}
			if err := os.WriteFile(filepath.Join(dir, "final-metrics-outbox.log"), []byte(c.log), 0o600); err != nil {
				t.Fatal(err)
			}
			m := measureByID(t, judgedAttribution(t, dir, rec), measureAttributionCommitToAck)
			if c.reason != "" {
				if m.Gated || m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, c.reason) {
					t.Errorf("the acknowledgement line is %+v, want unmeasured with reason containing %q", m, c.reason)
				}
				return
			}
			if m.Gated || m.State != measurePass || m.Value == nil || *m.Value != c.want || m.Unit != unitSeconds ||
				!strings.Contains(m.Reason, "120 events") || !strings.Contains(m.Reason, "12:04Z") {
				t.Errorf("the acknowledgement line is %+v, want reported, %g s for all 120 events of the pass at 12:04Z", m, c.want)
			}
		})
	}
}
