//go:build testhooks

package cievents

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

const renamedRepo = "octo-org/renamed-repo"

type looksRig struct {
	*world
	step *RepairStep
	logs *logtest.Buffer
	now  time.Time
}

func newLooksRig(t *testing.T) *looksRig {
	t.Helper()
	rig := &looksRig{world: newWorld(t), logs: &logtest.Buffer{}, now: mins(0)}
	rig.step = rig.process()
	return rig
}

func (rig *looksRig) process() *RepairStep {
	step := NewRepairStep(rig.pool, &lanerepair.Publisher{}, DefaultWaits, slog.New(slog.NewJSONHandler(rig.logs, nil)), metrics.New())
	step.Now = func() time.Time { return rig.now }
	return step
}

func (rig *looksRig) moment() intakeMoment {
	return intakeMoment{now: rig.now, cutoff: rig.now, answersThrough: rig.now, known: true}
}

func (rig *looksRig) intake(msgs ...Message) {
	rig.t.Helper()
	ctx, raws := rig.t.Context(), make([]Raw, len(msgs))
	for i, msg := range msgs {
		raws[i] = rawOf(rig.t, msg)
		raws[i].PublishedAt = rig.now
	}
	if err := pgx.BeginFunc(ctx, rig.pool, func(tx pgx.Tx) error {
		results, err := ApplyBatch(ctx, tx, Default(), raws)
		if err != nil {
			return err
		}
		var applied []Applied
		for _, result := range results {
			applied = append(applied, result.Applied...)
		}
		return MarkOwed(ctx, tx, applied)
	}); err != nil {
		rig.t.Fatal(err)
	}
}

func (rig *looksRig) take() uint64 { return uint64(rig.nextSeq()) }

func (n needRow) String() string {
	gaveUp := "stays"
	if n.gaveUp != nil {
		gaveUp = "gives up at " + n.gaveUp.UTC().Format(time.DateTime)
	}
	return fmt.Sprintf("%s of %s@%s due %s, held back %t, %s", n.owed, n.object.Repo, n.object.HeadSHA[:12], n.due.UTC().Format(time.DateTime), n.heldBack, gaveUp)
}

func namesOf[T fmt.Stringer](of []T) []string {
	names := make([]string, len(of))
	for i, one := range of {
		names[i] = one.String()
	}
	slices.Sort(names)
	return names
}

func givenUpKeys(s *RepairStep) (keys []string) {
	for _, all := range s.given {
		for _, g := range all {
			keys = append(keys, fmt.Sprint(g.key))
		}
	}
	for _, g := range s.givenWhole {
		keys = append(keys, fmt.Sprint(g.key))
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

func (rig *looksRig) passFindsWhatTheViewHolds(when string) (needs []int) {
	t := rig.t
	t.Helper()
	m := rig.moment()
	search := rig.step.searchNeeds(t.Context(), m)
	rows, err := collect(t.Context(), rig.pool, needRows(`ci_repair_needs n`), (*needRow).columns, rig.step.needWaits(m.answersThrough)...)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := namesOf(search.rows), namesOf(rows); !slices.Equal(got, want) {
		t.Fatalf("%s: the search finds\n%s\nand the view holds\n%s\n%s", when, strings.Join(got, "\n"), strings.Join(want, "\n"), rig.logs)
	}
	if err := rig.step.noteGaveUp(t.Context(), search, m.now); err != nil {
		t.Fatal(err)
	}
	other := rig.process()
	other.Logger = slog.New(slog.DiscardHandler)
	if err := other.noteGaveUp(t.Context(), &needSearch{rows: rows, compared: true, wholeRead: true}, m.now); err != nil {
		t.Fatal(err)
	}
	if got, want := givenUpKeys(rig.step), givenUpKeys(other); !slices.Equal(got, want) {
		t.Fatalf("%s: the process knows the give-ups\n%s\nand the view holds\n%s", when, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, n := range rows {
		needs = append(needs, n.need)
	}
	return needs
}

type history struct {
	*looksRig
	rand *rand.Rand
}

func (h *history) message() Message {
	t := h.t
	commit := int64(h.rand.IntN(5))
	sha, suite := headSHA(int(3000+commit)), 3000+commit*10+int64(h.rand.IntN(2))
	id, workflow, attempt := suite*10+int64(h.rand.IntN(3)), suite*100, 1+h.rand.IntN(2)
	repo := testRepo
	if h.rand.IntN(5) == 0 {
		repo = renamedRepo
	}
	run := testRun{id: id, suite: suite, sha: sha, repo: repo}
	renamed := func(body map[string]any) map[string]any {
		body["repository"] = map[string]any{"id": testRepoID, "full_name": repo, "name": strings.Split(repo, "/")[1], "default_branch": "main"}
		return body
	}
	check := func(status string) Message {
		return delivery(t, recorded(t, "completed", run, func(body, checkRun map[string]any) {
			if status != "completed" {
				body["action"] = "created"
			}
			checkRun["name"], checkRun["status"], checkRun["started_at"] = fmt.Sprintf("job %d", id), status, githubTime(h.now.Add(-time.Minute))
			checkRun["conclusion"], checkRun["completed_at"] = nil, nil
			if status == "completed" {
				checkRun["conclusion"], checkRun["completed_at"] = "success", githubTime(h.now)
			}
		}), h.take())
	}
	answer := func(status int, body string) Message {
		in := contracts.RepairInput{Kind: contracts.GithubCheckRun, Repo: testRepo, ObjectID: id, Need: "1", HeadSHA: sha, Reason: contracts.RepairOverdue,
			BoundaryEpoch: testEpoch, ReadAt: h.now, Status: status, Phase: contracts.RepairPhaseObject}
		if body != "" {
			in.Body = json.RawMessage(body)
		}
		return repairOf(t, in, h.take())
	}
	switch h.rand.IntN(12) {
	case 0, 1:
		return check("in_progress")
	case 2:
		return check("completed")
	case 3, 4:
		return deliveryOf(t, contracts.GithubCheckSuite, mustJSON(t, renamed(map[string]any{"action": "completed",
			"check_suite": newTestSuite(suite, sha, 1+h.rand.IntN(3), h.now).object(t)})), h.take())
	case 5, 6:
		a := newTestAttempt(workflow, attempt, suite, sha, h.now)
		if h.rand.IntN(2) == 0 {
			a.status, a.conclusion = "in_progress", nil
		}
		return deliveryOf(t, contracts.GithubWorkflowRun, mustJSON(t, renamed(map[string]any{"action": "completed", "workflow_run": a.object(t)})), h.take())
	case 7:
		status, conclusion, completed := "in_progress", any(nil), any(nil)
		if h.rand.IntN(2) == 0 {
			status, conclusion, completed = "completed", "success", githubTime(h.now)
		}
		return deliveryOf(t, contracts.GithubWorkflowJob, mustJSON(t, renamed(map[string]any{"action": status, "workflow_job": map[string]any{
			"id": id, "run_id": workflow, "run_attempt": attempt, "head_sha": sha, "status": status, "conclusion": conclusion, "name": fmt.Sprintf("job %d", id),
			"workflow_name": "ci", "started_at": githubTime(h.now), "completed_at": completed}})), h.take())
	case 8:
		if h.rand.IntN(2) == 0 {
			return statusMarker(t, sha, "ci/marked", h.take())
		}
		return testStatus{sha: sha, context: "ci/marked", state: "success", id: h.nextSeq(), created: h.now, by: botA}.delivery(t, h.take())
	case 9:
		return markerOf(t, recorded(t, "completed", run, nil), h.take())
	case 10:
		return answer(http.StatusOK, `{"id":"no number"}`)
	}
	return answer([]int{http.StatusNotFound, http.StatusBadGateway}[h.rand.IntN(2)], "")
}

func (h *history) pullRequest() {
	number, sha := 1+h.rand.IntN(4), headSHA(3000+h.rand.IntN(5))
	switch h.rand.IntN(4) {
	case 0:
		h.exec(`update pull_request_heads set state = 'closed' where repo = $1 and number = $2`, testRepo, number)
	case 1:
		h.exec(`update pull_request_heads set state = 'merged', merged_at = now() where repo = $1 and number = $2`, testRepo, number)
	default:
		h.exec(`insert into pull_request_former_heads (repo, number, head_sha) select repo, number, head_sha from pull_request_heads
			where repo = $1 and number = $2 and head_sha <> $3 on conflict do nothing`, testRepo, number, sha)
		h.exec(`insert into pull_request_heads (repo, number, head_sha, state) values ($1, $2, $3, 'open')
			on conflict (repo, number) do update set head_sha = excluded.head_sha, state = 'open', merged_at = null`, testRepo, number, sha)
	}
}

func (h *history) receipt() {
	if h.rand.IntN(2) == 0 {
		h.exec(`delete from ci_receipt_debts`)
		return
	}
	commit := int64(h.rand.IntN(5))
	h.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, received_at,
			receipt_seq, raw_stream, claimed_through, claimed_at)
		values ($1, $2, $3, 'check_run', $4, '', 0, 'lost-' || $5::bigint, $6, $5::bigint, $7, $5::bigint, $8, $5::bigint, $7)`,
		testRepo, testRepoID, headSHA(int(3000+commit)), (3000+commit*10)*10, h.nextSeq(), testEpoch, h.now, cievidence.CopiesStream)
}

// A look by older rules counts as none where nothing else asks for a new one. So after a change of the rules a
// pass with time for three groups reads the present head of an open pull request, the quiet commit that moved
// last, and the commit that has a new message. Controls: each old look keeps its place by its time, so the pass
// reads the three quiet commits; the time of a look that counts as none stays in the order; a changed commit
// with a look by older rules counts as new.
func TestAfterAChangeOfTheRulesWhatChangedGoesFirst(t *testing.T) {
	t.Parallel()
	rig := newLooksRig(t)
	open, changed := headSHA(2004), headSHA(2005)
	rig.exec(`insert into pull_request_heads (repo, number, head_sha, state, merged_at)
		select $1, g, lpad(to_hex(167772160 + g), 40, '0'), case g when 2004 then 'open' else 'merged' end, now() from generate_series(2001, 2005) g`, testRepo)
	rig.exec(`insert into ci_head_evidence (repo, head_sha, generation, moved_at)
		select $1, lpad(to_hex(167772160 + g), 40, '0'), 1, now() - (2010 - g) * interval '1 hour' from generate_series(2001, 2003) g`, testRepo)
	rig.openRun(1, 2, changed, testApp, mins(-10))
	rig.exec(`update ci_check_runs set repository_id = $1`, testRepoID)
	rig.step.searchNeeds(t.Context(), rig.moment())
	rig.exec(`update ci_repair_looks l set rules = l.rules # 1, looked_at = $1::timestamptz + h.number * interval '1 second'
		from pull_request_heads h where h.head_sha = l.head_sha`, rig.now)
	rig.now = rig.now.Add(10 * time.Minute)
	rig.intake(newTestSuite(2, changed, 1, rig.now).delivery(t, rig.take()))
	rig.step.commitsPerLook, rig.step.looksLast = 1, time.Hour
	_, commits, err := rig.step.commitsToLook(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, c := range commits {
		order = append(order, c.ref.SHA)
	}
	if want := []string{open, headSHA(2003), changed, headSHA(2002), headSHA(2001)}; !slices.Equal(order, want) {
		t.Errorf("the order is %v, want %v", order, want)
	}
	looks := 0
	rig.step.Now = func() time.Time {
		if looks++; looks == 3 {
			rig.step.looksLast = time.Nanosecond
		}
		return rig.now
	}
	search := rig.step.searchNeeds(t.Context(), rig.moment())
	if quiet := map[HeadRef]bool{{Repo: testRepo, SHA: headSHA(2001)}: true, {Repo: testRepo, SHA: headSHA(2002)}: true}; !maps.Equal(search.left, quiet) {
		t.Errorf("after three groups %v are left, want %v", search.left, quiet)
	}
	if !slices.ContainsFunc(search.rows, func(n needRow) bool { return n.object.HeadSHA == changed && n.need == 1 }) {
		t.Errorf("the pass finds %v, want the run that is open after its suite's end", namesOf(search.rows))
	}
}

// A pass asks the view about the commits that it did not look at, that changed since, or that had a need, and
// finds what the whole view holds, whatever happens in between. Controls: the scope of the pass before; the
// generation of the repository's name alone; a commit without a generation left out; a found need taken from
// what is due; a kind of CI message that raises no generation.
func TestTheSearchFindsWhatTheWholeViewFinds(t *testing.T) {
	t.Parallel()
	for seed := range uint64(6) {
		t.Run(fmt.Sprintf("history %d", seed), func(t *testing.T) {
			t.Parallel()
			h := &history{looksRig: newLooksRig(t), rand: rand.New(rand.NewPCG(seed, 1))}
			h.exec(`insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
				values ($1, 0, $2, 0, $3, $3) on conflict do nothing`, copyPositionKey(cievidence.CopiesStream), testEpoch, h.now)
			h.openRun(1, 2, headSHA(3000), testApp, mins(-60))
			h.doneSuite(2, headSHA(3000), 1, 1, mins(-50))
			found := map[int]int{}
			for step := range 150 {
				switch h.rand.IntN(8) {
				case 0, 1:
					h.pullRequest()
				case 2:
					h.receipt()
				default:
					h.intake(h.message())
				}
				if h.now = h.now.Add(time.Duration(h.rand.IntN(6)) * time.Minute); h.rand.IntN(25) == 0 {
					h.now = h.now.Add(25 * time.Hour)
				}
				if h.rand.IntN(3) != 0 {
					for _, need := range h.passFindsWhatTheViewHolds(fmt.Sprintf("after step %d", step)) {
						found[need]++
					}
				}
			}
			t.Logf("rows by need: %v; give-ups named: %d", found, warnings(h.logs, "dispatch ci repair: gave up"))
			if len(found) < 4 {
				t.Errorf("the history shows the needs %v, want four or more", found)
			}
		})
	}
	t.Run("a function that the view reaches through another one changes", func(t *testing.T) {
		t.Parallel()
		rig := newLooksRig(t)
		rig.exec(`create function ci_test_reached() returns integer language sql stable as $$ select 0 $$`)
		rig.exec(`create or replace function ci_suite_newest_attempt(suite bigint) returns integer language sql stable as $$
			select coalesce(max(run_attempt), 0) + ci_test_reached() from ci_workflow_runs where check_suite_id = suite and not stub $$`)
		for n := range 3 {
			rig.openHead(testRepo, 2001+n, headSHA(2001+n))
		}
		looks := func(want int) {
			t.Helper()
			_, commits, err := rig.step.commitsToLook(t.Context())
			if err != nil || len(commits) != want {
				t.Fatalf("%d commits need a look, want %d; %v", len(commits), want, err)
			}
			rig.step.searchNeeds(t.Context(), rig.moment())
		}
		looks(3)
		looks(0)
		rig.exec(`create or replace function ci_test_reached() returns integer language sql stable as $$ select 0 + 0 $$`)
		looks(3)
		var rules []int64
		for _, path := range []string{"public", "pg_catalog, public"} {
			if err := pgx.BeginFunc(t.Context(), rig.pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `set local search_path = `+path); err != nil {
					return err
				}
				read, err := readLookRules(t.Context(), tx)
				rules = append(rules, read)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		if rules[0] != rules[1] {
			t.Errorf("the rules read %d and %d by the search_path of the session, want one number", rules[0], rules[1])
		}
	})
	t.Run("a commit of the merge queue becomes the head of a pull request", func(t *testing.T) {
		t.Parallel()
		rig := newLooksRig(t)
		sha := headSHA(2001)
		attempt := newTestAttempt(100, 1, 2, sha, rig.now)
		attempt.event, attempt.branch = "merge_group", "gh-readonly-queue/main/pr-1"
		rig.intake(deliveryOf(t, contracts.GithubWorkflowRun, mustJSON(t, map[string]any{"action": "completed", "workflow_run": attempt.object(t),
			"repository": map[string]any{"id": testRepoID, "full_name": testRepo, "name": strings.Split(testRepo, "/")[1], "default_branch": "main"}}), rig.take()))
		rig.intake(newTestSuite(2, sha, 3, rig.now).delivery(t, rig.take()))
		if needs := rig.passFindsWhatTheViewHolds("while only the merge queue has the commit"); len(needs) != 0 {
			t.Fatalf("the view holds the needs %v, want none", needs)
		}
		rig.openHead(testRepo, 1, sha)
		if needs := rig.passFindsWhatTheViewHolds("after a pull request opened at it"); !slices.Contains(needs, 3) {
			t.Errorf("the view holds the needs %v, want the runs that the suite lacks", needs)
		}
		if !strings.Contains(rig.logs.String(), `"owing":1,`) {
			t.Errorf("no pass says that one commit owes:\n%s", rig.logs)
		}
	})
	t.Run("the completion of a suite is the first message under a new name", func(t *testing.T) {
		t.Parallel()
		rig := newLooksRig(t)
		sha := headSHA(2001)
		number := func(repo string) (id *int64) {
			t.Helper()
			if err := rig.pool.QueryRow(t.Context(), `select ci_evidence_repository_id($1)`, repo).Scan(&id); err != nil {
				t.Fatal(err)
			}
			return id
		}
		rig.openHead(testRepo, 2001, sha)
		rig.openRun(1, 2, sha, testApp, mins(-10))
		rig.passFindsWhatTheViewHolds("before the repository is renamed")
		if id := number(renamedRepo); id != nil {
			t.Fatalf("a name without a check run and without a suite has the number %d, want none", *id)
		}
		rig.intake(deliveryOf(t, contracts.GithubCheckSuite, mustJSON(t, map[string]any{"action": "completed", "check_suite": newTestSuite(2, sha, 1, rig.now).object(t),
			"repository": map[string]any{"id": testRepoID, "full_name": renamedRepo, "name": strings.Split(renamedRepo, "/")[1], "default_branch": "main"}}), rig.take()))
		if id := number(renamedRepo); id == nil || *id != testRepoID {
			t.Errorf("the new name has the number %v, want that of the suite", id)
		}
		_, commits, err := rig.step.commitsToLook(t.Context())
		if err != nil || len(commits) != 1 || commits[0].ref != (HeadRef{Repo: testRepo, SHA: sha}) {
			t.Errorf("%+v need a look (%v), want the commit under the name that its pull request has", commits, err)
		}
		rig.now = rig.now.Add(10 * time.Minute)
		if needs := rig.passFindsWhatTheViewHolds("after the suite's end"); !slices.Contains(needs, 1) {
			t.Errorf("the view holds the needs %v, want the run that is open after its suite's end", needs)
		}
	})
	t.Run("new and changed commits share the time", func(t *testing.T) {
		t.Parallel()
		rig := newLooksRig(t)
		rig.exec(`insert into pull_request_heads (repo, number, head_sha, state, merged_at)
			select $1, g, lpad(to_hex(167772160 + g), 40, '0'), case when g % 4 = 0 then 'open' else 'merged' end, now() from generate_series(1, 4000) g`, testRepo)
		rig.exec(`insert into ci_head_evidence (repo, head_sha, generation, moved_at) select $1, lpad(to_hex(167772160 + g), 40, '0'), 2, now() - g * interval '1 second' from generate_series(1, 4000) g`, testRepo)
		rig.exec(`insert into ci_repair_looks (repo, head_sha, generation, repository_id, rules, owes, looked_at)
			select $1, lpad(to_hex(167772160 + g), 40, '0'), 1, 0, 0, false, now() - g * interval '1 second' from generate_series(2001, 4000) g`, testRepo)
		_, commits, err := rig.step.commitsToLook(t.Context())
		if err != nil || len(commits) != 4000 {
			t.Fatalf("%d commits need a look, want 4000; %v", len(commits), err)
		}
		news := func(of []commitToLook) (n int) {
			for _, c := range of {
				if c.new {
					n++
				}
			}
			return n
		}
		if first, second := news(commits[:1000]), news(commits[1000:2000]); first != 1000 || second != 0 {
			t.Errorf("the first two groups hold %d new commits and the next two %d, want 1000 and 0", first, second)
		}
		if first := commits[0]; !first.open || first.ref.SHA != headSHA(4) || slices.ContainsFunc(commits[:500], func(c commitToLook) bool { return !c.open }) {
			t.Errorf("the first commit is %+v, want the open head that moved last, and 499 other open heads behind it", first)
		}
		if first := commits[1000]; first.ref.SHA != headSHA(4000) {
			t.Errorf("the first changed commit is %+v, want the one looked at longest ago", first)
		}
		rig.step.looksLast = time.Nanosecond
		if search := rig.step.searchNeeds(t.Context(), rig.moment()); !search.compared || len(search.left) != 3500 {
			t.Errorf("with time for one group %d commits are left, want 3500", len(search.left))
		}
	})
	const view = `alter view ci_repair_needs set (security_invoker = on)`
	for _, row := range []struct {
		name, read, statement, lock string
		asks                        bool
	}{
		{"the read for all commits hangs", readOfAllCommits, `n.need in ` + needsReadWhole, view, true},
		{"the comparison hangs", readOfComparison, `left join ci_repair_looks l on`, `lock table ci_repair_looks in access exclusive mode`, true},
		{"the read of a group hangs", readOfGroup, `ci_window_evidence_stamp(a.repo, a.head_sha) stamp`, view, true},
		{"the read of what silent commits wait for hangs", readOfWaits, `n.gave_up_at > $7`, view, false},
		{"the read of what a gap holds hangs", readOfGapReads, `started as (`, view, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSilentRig(t)
			rig.keepLooks = true
			sha, ended := rig.head(2001), rig.head(2002)
			rig.loseCopies(1)
			rig.goesOn(2001, sha, "", mins(0))
			rig.ended(2002, ended, "", mins(29))
			rig.exec(`insert into pull_request_heads (repo, number, head_sha, state) values ($1, 2003, $2, 'open')`, testRepo, headSHA(2003))
			rig.receipt(1, headSHA(2003), contracts.GithubCheckRun, 99, "", 0)
			rig.exec(`update ci_receipt_debts set claimed_through = raw_seq, lease_through = raw_seq, claimed_at = now() - interval '2 hours', answer_after = now() - interval '2 hours'`)
			rig.storedAnswer("stored-1", headSHA(2003))
			var release func()
			rig.step.Pool = storetest.Traced(t, rig.pool, &aroundStatement{text: row.statement, before: func() { release = rig.lock(row.lock) }, after: func() { release() }}, nil)
			rig.step.needsReads.limits = map[string]time.Duration{row.read: 500 * time.Millisecond}
			read := rig.passAt(mins(30), time.Minute)
			text := string(rig.metrics.Text("envoy_dispatch_ci_repair_needs_read_timeouts_total"))
			for _, read := range []string{readOfGapEnds, readOfAllCommits, readOfComparison, readOfGroup, readOfWaits, readOfGapReads, readOfReruns} {
				want := 0
				if read == row.read {
					want = 1
				}
				if line := fmt.Sprintf("envoy_dispatch_ci_repair_needs_read_timeouts_total{read=%q} %d\n", read, want); !strings.Contains(text, line) {
					t.Errorf("the counter reads\n%s\nwant %s", text, line)
				}
			}
			if got := warnings(rig.logs, "ran out of time"); got != 1 {
				t.Errorf("%d lines name a limit, want 1\n%s", got, rig.logs)
			}
			if lines := rig.logs.Lines(`"level":"ERROR"`); lines != "" {
				t.Errorf("the pass logged a failure:\n%s", lines)
			}
			if !slices.Contains(read, runRead(99)) {
				t.Errorf("the pass reads %v, want the object of the receipt whose claim lapsed", read)
			}
			if asked := slices.Concat(rig.questions...); slices.Contains(asked, sha) != row.asks {
				t.Errorf("the pass asks about %v; is the silent commit to be among them? %t\n%s", asked, row.asks, rig.logs)
			}
			var stored int
			if err := rig.pool.QueryRow(t.Context(), `select count(*) from ci_repair_outbox where message_id = 'stored-1' and published_at is null`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored != 0 {
				t.Errorf("the stored answer still waits\n%s", rig.logs)
			}
		})
	}
}

func (w *world) lock(statement string) (release func()) {
	w.t.Helper()
	ctx := context.WithoutCancel(w.t.Context())
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		w.t.Fatal(err)
	}
	release = sync.OnceFunc(func() { _ = tx.Rollback(ctx) })
	w.t.Cleanup(release)
	if _, err := tx.Exec(ctx, statement); err != nil {
		w.t.Fatalf("%s: %v", statement, err)
	}
	return release
}

func (rig *looksRig) givesUp(id int64, sha string, at time.Time) {
	rig.t.Helper()
	ended := at.Add(-24 * time.Hour)
	rig.openRun(id, id*10, sha, testApp, ended.Add(-time.Minute))
	rig.doneSuite(id*10, sha, 1, 1, ended)
	rig.readRun(id, at.Add(-time.Hour), http.StatusOK)
}

func (rig *looksRig) gauge() (total int64) {
	for _, sample := range rig.step.gaveUp {
		total += sample.Value
	}
	return total
}

// A give-up counts, and is not named again, while the pass did not read its commit though it had to. It goes
// where the commit left the scope or was read by another process. One that the process has not met is named
// only within a day. Controls: nothing is kept; everything unread is kept; the day counts for the first pass
// alone.
func TestAGiveUpCountsUntilItsCommitIsReadAgain(t *testing.T) {
	t.Parallel()
	const line = "dispatch ci repair: gave up"
	row := func(name string, run func(t *testing.T, rig *looksRig, pass func(lines int, gauge int64))) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newLooksRig(t)
			passes := 0
			run(t, rig, func(lines int, gauge int64) {
				t.Helper()
				passes, rig.now = passes+1, rig.now.Add(5*time.Minute)
				if err := rig.step.noteGaveUp(t.Context(), rig.step.searchNeeds(t.Context(), rig.moment()), rig.now); err != nil {
					t.Fatal(err)
				}
				if got := warnings(rig.logs, line); got != lines || rig.gauge() != gauge {
					t.Errorf("after pass %d %d lines name a give-up and the gauge is %d, want %d and %d\n%s", passes, got, rig.gauge(), lines, gauge, rig.logs)
				}
			})
		})
	}
	two := func(rig *looksRig) (first, second string) {
		first, second = headSHA(2001), headSHA(2002)
		rig.openHead(testRepo, 2001, first)
		rig.openHead(testRepo, 2002, second)
		rig.givesUp(1, first, mins(-60))
		rig.givesUp(2, second, mins(-60))
		return first, second
	}
	row("a group left over", func(t *testing.T, rig *looksRig, pass func(int, int64)) {
		two(rig)
		pass(2, 2)
		rig.step.commitsPerLook, rig.step.looksLast = 1, time.Nanosecond
		pass(2, 2)
		rig.step.commitsPerLook, rig.step.looksLast = 0, 0
		pass(2, 2)
	})
	row("the comparison reaches its limit", func(t *testing.T, rig *looksRig, pass func(int, int64)) {
		two(rig)
		pass(2, 2)
		rig.step.needsReads.limits = map[string]time.Duration{readOfComparison: time.Nanosecond}
		release := rig.lock(`lock table ci_repair_looks in access exclusive mode`)
		defer release()
		pass(2, 2)
	})
	row("the commit leaves the scope", func(t *testing.T, rig *looksRig, pass func(int, int64)) {
		two(rig)
		pass(2, 2)
		rig.exec(`update pull_request_heads set state = 'closed' where number = 2001`)
		pass(2, 1)
	})
	row("another process reads the commit without its need", func(t *testing.T, rig *looksRig, pass func(int, int64)) {
		first, _ := two(rig)
		pass(2, 2)
		rig.intake(runDelivery(t, 1, 10, first, "job 1", mins(-1600), mins(-1500), rig.take()))
		rig.process().searchNeeds(t.Context(), rig.moment())
		pass(2, 1)
	})
	row("the process reads old and new give-ups late", func(t *testing.T, rig *looksRig, pass func(int, int64)) {
		for n := range int64(2) {
			sha, key := headSHA(int(2001+n)), fmt.Sprintf("GVUP-%d", 2001+n)
			rig.issue(key)
			rig.exec(`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, $2, $3, 'open', $4)`, testRepo, 2001+n, sha, key)
			rig.givesUp(10+n, sha, mins(-3*1440))
			rig.givesUp(20+n, sha, mins(-60))
		}
		before := rig.owed("GVUP-2001") + rig.owed("GVUP-2002")
		rig.step.commitsPerLook, rig.step.looksLast = 1, time.Nanosecond
		pass(1, 2)
		pass(2, 4)
		pass(2, 4)
		if marked := rig.owed("GVUP-2001") + rig.owed("GVUP-2002") - before; marked != 2 {
			t.Errorf("the passes marked the two commits %d times, want each once", marked)
		}
	})
}

func (rig *needsRig) storedAnswer(id, sha string) {
	rig.t.Helper()
	in := contracts.RepairInput{Kind: contracts.GithubCheckRun, Repo: testRepo, ObjectID: 98, Need: "1", HeadSHA: sha, Reason: contracts.RepairOverdue,
		BoundaryEpoch: rig.epoch, ReadAt: mins(15), Status: http.StatusNotFound, Phase: contracts.RepairPhaseObject}
	rig.exec(`insert into ci_repair_outbox (message_id, subject, answer, repo, head_sha, kind, object_id, context, attempt, stream_epoch, raw_stream, claimed_through, stored_at)
		values ($1, $2, $3, $4, $5, $6, 98, '', 0, $7, $8, 1, $9)`, id, contracts.GithubCIRepairEnvelope(in).Topic, mustJSON(rig.t, in), testRepo, sha,
		contracts.GithubCheckRun, rig.epoch, cievidence.CopiesStream, mins(15))
}
