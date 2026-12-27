package mergebotstore_test

import (
	"context"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

var day = time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)

func openStore(t *testing.T) (*mergebotstore.Store, *store.Pool) {
	t.Helper()
	pool := storetest.Open(t).Pool
	return mergebotstore.New(pool), pool
}

func newID(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func group(t *testing.T, pool *store.Pool, repo string, passAt time.Time) mergebot.Group {
	t.Helper()
	priority := 1
	own := deliveryrank.Base{Issue: "ACME-7", Project: "ACME", Board: "a0", CreatedAt: day.Add(-time.Hour)}
	omitted := deliveryrank.Base{Issue: "ACME-10", Project: "ACME", Board: "a1", CreatedAt: day.Add(-2 * time.Hour)}
	lender := deliveryrank.Base{Issue: "OTHER-1", Project: "OTHER", Board: "00", CreatedAt: day.Add(-3 * time.Hour), Private: true}
	return mergebot.Group{
		Repo: repo, ID: newID(t), PassAt: passAt, Judgement: storetest.Judgement(t, pool, passAt), BaseSHA: passAt.Format(time.RFC3339Nano),
		Members: []mergebot.Member{
			{Number: 7, Head: "head-7", Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: own.Issue, Project: own.Project,
				Priority: &priority, BoardRank: own.Board, Ranked: deliveryrank.Ranked{Own: own, Effective: lender}}},
			{Number: 8, Head: "head-8", Rank: mergewindow.DeliveryRank{Known: true}},
			{Number: 9, Head: "head-9", Rank: mergewindow.DeliveryRank{Unread: "the issue of #9"}},
		},
		Size: 4,
		LeftOut: []mergebot.LeftOut{
			{Number: 10, Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: omitted.Issue, Project: omitted.Project,
				BoardRank: omitted.Board, Ranked: deliveryrank.Ranked{Own: omitted, Effective: lender}}, Reason: mergebot.LeftOutCheckNotPassed, Check: "lint"},
			{Number: 11, Rank: mergewindow.DeliveryRank{Known: true}, Reason: mergebot.LeftOutWaitsForLayer, Behind: 10},
			{Number: 12, Rank: mergewindow.DeliveryRank{Unread: "the Dispatch issue of #12"}, Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactRank},
			{Number: 13, Rank: mergewindow.DeliveryRank{Known: true}, Reason: mergebot.LeftOutBeyondSize},
		},
		Mode: mergebot.ModePrint,
	}
}

func record(t *testing.T, s *mergebotstore.Store, g mergebot.Group) {
	t.Helper()
	if recorded, err := s.RecordGroup(t.Context(), g); err != nil || !recorded {
		t.Fatalf("RecordGroup(%s at %s) = %t, %v; want it recorded", g.ID, g.PassAt, recorded, err)
	}
}

func ids(groups []mergebot.Group) []uuid.UUID {
	out := make([]uuid.UUID, len(groups))
	for k, g := range groups {
		out[k] = g.ID
	}
	return out
}

func sameGroup(got, want mergebot.Group) bool {
	if !got.PassAt.Equal(want.PassAt) {
		return false
	}
	got.PassAt, want.PassAt = time.Time{}, time.Time{}
	if want.LeftOut == nil {
		want.LeftOut = []mergebot.LeftOut{}
	}
	if want.Members == nil {
		want.Members = []mergebot.Member{}
	}
	return reflect.DeepEqual(got, want)
}

func TestRecordGroupInsertsOnceAndAnswersWhetherTheRowIsNew(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	first := group(t, pool, "cybermonklabs/legion", day.Add(9*time.Hour))
	record(t, s, first)

	again := first
	again.BaseSHA, again.Size, again.Members = "base-2", 2, first.Members[:1]
	if recorded, err := s.RecordGroup(t.Context(), again); err != nil || recorded {
		t.Fatalf("RecordGroup of a recorded id = %t, %v; want false and no error", recorded, err)
	}
	if got, found, err := s.LastGroup(t.Context(), "cybermonklabs/legion"); err != nil || !found || !sameGroup(got, first) {
		t.Fatalf("LastGroup after a second record of its id = %+v, %t, %v; want the first record as it was, %+v", got, found, err, first)
	}

	elsewhere := first
	elsewhere.Repo = "cybermonklabs/other"
	record(t, s, elsewhere)

	bare := group(t, pool, "cybermonklabs/legion", day.Add(10*time.Hour))
	bare.LeftOut = nil
	record(t, s, bare)
	if got, found, err := s.LastGroup(t.Context(), "cybermonklabs/legion"); err != nil || !found || !sameGroup(got, bare) {
		t.Fatalf("LastGroup of a group that left nothing out = %+v, %t, %v; want %+v", got, found, err, bare)
	}

	t.Run("historical groups without ranked facts", func(t *testing.T) {
		t.Parallel()
		s, pool := openStore(t)
		legacy := group(t, pool, "acme/widgets", day.Add(time.Hour))
		legacy.Members, legacy.LeftOut = legacy.Members[:1], legacy.LeftOut[:1]
		legacy.Members[0].Rank.Ranked, legacy.LeftOut[0].Rank.Ranked = deliveryrank.Ranked{}, deliveryrank.Ranked{}
		members := `[{"number":7,"head":"head-7","rank":{"known":true,"has_issue":true,"issue_key":"ACME-7","project":"ACME","priority":1,"board_rank":"a0"}}]`
		leftOut := `[{"number":10,"rank":{"known":true,"has_issue":true,"issue_key":"ACME-10","project":"ACME","board_rank":"a1"},"reason":"check_not_passed","check":"lint"}]`
		if _, err := pool.Exec(t.Context(), `insert into merge_bot_groups
			(repo, id, pass_at, base_sha, members, size, left_out, mode, judgement)
			values ($1, $2, $3, $4, $5::jsonb, $6, $7::jsonb, $8, $9)`,
			legacy.Repo, legacy.ID, legacy.PassAt, legacy.BaseSHA, members, legacy.Size, leftOut, legacy.Mode, legacy.Judgement); err != nil {
			t.Fatal(err)
		}
		if got, found, err := s.LastGroup(t.Context(), legacy.Repo); err != nil || !found || !sameGroup(got, legacy) {
			t.Fatalf("LastGroup of a historical rank = %+v, %t, %v; want %+v", got, found, err, legacy)
		}
		if got, err := s.DayGroups(t.Context(), legacy.Repo, day); err != nil || len(got) != 1 || !sameGroup(got[0], legacy) {
			t.Fatalf("DayGroups of a historical rank = %+v, %v; want [%+v]", got, err, legacy)
		}
		if got, found, err := s.GroupAtOrBefore(t.Context(), legacy.Repo, legacy.PassAt, nil, nil); err != nil || !found || !sameGroup(got, legacy) {
			t.Fatalf("GroupAtOrBefore of a historical rank = %+v, %t, %v; want %+v", got, found, err, legacy)
		}
	})
}

func TestLastGroupAnswersTheNewestAcceptedJudgement(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	if _, found, err := s.LastGroup(t.Context(), "cybermonklabs/legion"); err != nil || found {
		t.Fatalf("LastGroup with no group = %t, %v; want false", found, err)
	}
	record(t, s, group(t, pool, "cybermonklabs/legion", day.Add(10*time.Hour)))
	newer := group(t, pool, "cybermonklabs/legion", day.Add(11*time.Hour))
	record(t, s, newer)
	record(t, s, group(t, pool, "cybermonklabs/other", day.Add(12*time.Hour)))
	if got, found, err := s.LastGroup(t.Context(), "cybermonklabs/legion"); err != nil || !found || got.ID != newer.ID {
		t.Fatalf("LastGroup = %s, %t, %v; want the group of the later pass, %s", got.ID, found, err, newer.ID)
	}
}

func TestOutcomesBetweenKeepsTheFirstOutcomeOfEachHead(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	groupID := newID(t)
	at := func(minutes int) time.Time { return day.Add(time.Duration(minutes) * time.Minute) }
	landed := mergebot.Outcome{Repo: "cybermonklabs/legion", Number: 7, Head: "head-7", Kind: mergebot.OutcomeLanded, At: at(10), GroupSHA: "group-7", Run: 41}
	own := mergebot.Outcome{Repo: "cybermonklabs/legion", Number: 8, Head: "head-8a", Kind: mergebot.OutcomeLeftOwnFailure, At: at(20), GroupSHA: "group-8", GroupID: groupID, Run: 42, Test: "//pkg:test"}
	other := mergebot.Outcome{Repo: "cybermonklabs/legion", Number: 8, Head: "head-8b", Kind: mergebot.OutcomeLeftOther, At: at(30)}
	oldest := mergebot.Outcome{Repo: "cybermonklabs/legion", Number: 6, Head: "head-6", Kind: mergebot.OutcomeLanded, At: at(5)}
	foreign := mergebot.Outcome{Repo: "cybermonklabs/other", Number: 9, Head: "head-9", Kind: mergebot.OutcomeLanded, At: at(40)}
	if err := s.RecordOutcomes(t.Context(), []mergebot.Outcome{other, oldest, landed, foreign}); err != nil {
		t.Fatal(err)
	}
	replaced := own
	replaced.Kind, replaced.At = mergebot.OutcomeLeftOther, at(50)
	if err := s.RecordOutcomes(t.Context(), []mergebot.Outcome{own, replaced}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordOutcomes(t.Context(), []mergebot.Outcome{{Repo: "cybermonklabs/legion", Number: 7, Head: "head-7", Kind: mergebot.OutcomeLeftOther, At: at(60)}}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordOutcomes(t.Context(), nil); err != nil {
		t.Fatalf("RecordOutcomes of none = %v; want it to write nothing and succeed", err)
	}
	got, err := s.OutcomesBetween(t.Context(), "cybermonklabs/legion", at(10), at(40))
	if err != nil {
		t.Fatal(err)
	}
	want := []mergebot.Outcome{landed, own, other}
	if len(got) != len(want) {
		t.Fatalf("OutcomesBetween = %+v; want %+v", got, want)
	}
	for k := range want {
		if !got[k].At.Equal(want[k].At) {
			t.Fatalf("OutcomesBetween[%d] ended at %s; want %s", k, got[k].At, want[k].At)
		}
		got[k].At, want[k].At = time.Time{}, time.Time{}
		if got[k] != want[k] {
			t.Fatalf("OutcomesBetween[%d] = %+v; want %+v", k, got[k], want[k])
		}
	}
	if all, err := s.OutcomesBetween(t.Context(), "cybermonklabs/legion", day, day.Add(24*time.Hour)); err != nil || len(all) != 4 {
		t.Fatalf("OutcomesBetween for the day = %+v, %v; want the 4 heads of the repository", all, err)
	}
}

func TestOutcomesBetweenAnswersTheRepositorysOutcomesInTheWindowOldestFirst(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	repo := "cybermonklabs/legion"
	from, to := day.Add(6*time.Hour), day.Add(18*time.Hour)
	outcome := func(repo string, number int, at time.Time) mergebot.Outcome {
		return mergebot.Outcome{Repo: repo, Number: number, Head: "head", Kind: mergebot.OutcomeLanded, At: at}
	}
	if err := s.RecordOutcomes(t.Context(), []mergebot.Outcome{
		outcome(repo, 4, to.Add(-time.Microsecond)),
		outcome(repo, 1, from.Add(-time.Microsecond)),
		outcome(repo, 5, to),
		outcome("cybermonklabs/other", 6, day.Add(12*time.Hour)),
		outcome(repo, 3, day.Add(12*time.Hour)),
		outcome(repo, 2, from),
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.OutcomesBetween(t.Context(), repo, from, to)
	if err != nil {
		t.Fatal(err)
	}
	numbers := make([]int, len(got))
	for k, o := range got {
		numbers[k] = o.Number
	}
	if !reflect.DeepEqual(numbers, []int{2, 3, 4}) || !got[0].At.Equal(from) {
		t.Fatalf("OutcomesBetween(%s, %s) = %+v; want #2 at from, #3 and #4, oldest first", from, to, got)
	}
	if none, err := s.OutcomesBetween(t.Context(), "cybermonklabs/none", from, to); err != nil || none == nil || len(none) != 0 {
		t.Fatalf("OutcomesBetween of a repository with none = %#v, %v; want an empty list", none, err)
	}
}

func TestDayGroupsAnswersOnlyThatUTCDaysGroupsOfTheRepositoryInJudgementOrder(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	repo := "cybermonklabs/legion"
	before := group(t, pool, repo, day.Add(-time.Microsecond))
	first := group(t, pool, repo, day)
	noon := group(t, pool, repo, day.Add(12*time.Hour))
	last := group(t, pool, repo, day.Add(24*time.Hour-time.Microsecond))
	after := group(t, pool, repo, day.Add(24*time.Hour))
	foreign := group(t, pool, "cybermonklabs/other", day.Add(13*time.Hour))
	for _, g := range []mergebot.Group{before, first, noon, last, after, foreign} {
		record(t, s, g)
	}
	want := []uuid.UUID{first.ID, noon.ID, last.ID}
	for _, asked := range []time.Time{day, day.Add(15 * time.Hour)} {
		got, err := s.DayGroups(t.Context(), repo, asked)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(ids(got), want) {
			t.Fatalf("DayGroups(%s) = %v; want %v, the day's three of %s in pass order", asked, ids(got), want, repo)
		}
		if !sameGroup(got[1], noon) {
			t.Fatalf("DayGroups(%s)[1] = %+v; want %+v", asked, got[1], noon)
		}
	}
	if got, err := s.DayGroups(t.Context(), "cybermonklabs/none", day); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("DayGroups of a repository with none = %#v, %v; want an empty list", got, err)
	}
}

func insertQueueRead(t *testing.T, ctx context.Context, pool *store.Pool, repo string, readAt time.Time, groups string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into merge_bot_queue_reads (repo, read_at, groups) values ($1, $2, $3::jsonb)`, repo, readAt, groups); err != nil {
		t.Fatal(err)
	}
}

func TestDayQueueReadsAnswersOnlyThatUTCDaysReadsOfTheRepositoryInOrder(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	ctx := t.Context()
	repo := "cybermonklabs/legion"
	insertQueueRead(t, ctx, pool, repo, day.Add(24*time.Hour-time.Microsecond), `[]`)
	insertQueueRead(t, ctx, pool, repo, day.Add(-time.Microsecond), `[]`)
	insertQueueRead(t, ctx, pool, repo, day.Add(8*time.Hour), `[
		{"group_sha": "group-7", "entries": [{"number": 7, "head": "head-7", "position": 1}, {"number": 8, "head": "head-8", "position": 2}]},
		{"group_sha": "group-x", "entries": [{"position": 3}]},
		{"entries": [{"number": 9, "head": "head-9", "position": 4}]}]`)
	insertQueueRead(t, ctx, pool, repo, day.Add(24*time.Hour), `[]`)
	insertQueueRead(t, ctx, pool, "cybermonklabs/other", day.Add(9*time.Hour), `[]`)
	insertQueueRead(t, ctx, pool, repo, day, `[]`)

	want := []mergebot.QueueRead{
		{Repo: repo, ReadAt: day, Groups: []mergebot.QueueGroup{}},
		{Repo: repo, ReadAt: day.Add(8 * time.Hour), Groups: []mergebot.QueueGroup{
			{GroupSHA: "group-7", Entries: []mergebot.QueueEntry{{Number: 7, Head: "head-7", Position: 1}, {Number: 8, Head: "head-8", Position: 2}}},
			{GroupSHA: "group-x", Entries: []mergebot.QueueEntry{{Position: 3}}},
			{Entries: []mergebot.QueueEntry{{Number: 9, Head: "head-9", Position: 4}}},
		}},
		{Repo: repo, ReadAt: day.Add(24*time.Hour - time.Microsecond), Groups: []mergebot.QueueGroup{}},
	}
	for _, asked := range []time.Time{day, day.Add(15 * time.Hour)} {
		got, err := s.DayQueueReads(ctx, repo, asked)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) {
			t.Fatalf("DayQueueReads(%s) = %+v; want %+v", asked, got, want)
		}
		for k := range want {
			if !got[k].ReadAt.Equal(want[k].ReadAt) {
				t.Fatalf("DayQueueReads(%s)[%d] began at %s; want %s", asked, k, got[k].ReadAt, want[k].ReadAt)
			}
			read, expected := got[k], want[k]
			read.ReadAt, expected.ReadAt = time.Time{}, time.Time{}
			if !reflect.DeepEqual(read, expected) {
				t.Fatalf("DayQueueReads(%s)[%d] = %+v; want %+v", asked, k, read, expected)
			}
		}
	}
	if got, err := s.DayQueueReads(ctx, "cybermonklabs/none", day); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("DayQueueReads of a repository with none = %#v, %v; want an empty list", got, err)
	}
}

type snapshotRead struct {
	name          string
	before, after int
	read          func(ctx context.Context, q store.Queryer) (int, error)
}

func counted[T any](rows []T, err error) (int, error) { return len(rows), err }

func requireSnapshotReads(t *testing.T, database *store.Store, commit func(n int), reads []snapshotRead) {
	t.Helper()
	requests := storetest.Request(t, database)
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "reader@example.com", Open: true})
	commit(1)
	tx, err := requests.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var role string
	if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("the snapshot's role = %q, %v; want %s", role, err, store.RequestRole)
	}
	commit(2)
	for _, r := range reads {
		if got, err := r.read(ctx, tx); err != nil || got != r.before {
			t.Errorf("%s in the snapshot before the second commit = %d, %v; want %d", r.name, got, err, r.before)
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for _, r := range reads {
		if got, err := r.read(ctx, requests.Pool); err != nil || got != r.after {
			t.Errorf("%s after the snapshot = %d, %v; want %d", r.name, got, err, r.after)
		}
	}
}

func TestAReaderAnswersTheSnapshotOfTheRequestTransactionItIsGiven(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool, repo := database.Pool, "acme/widgets"
	s := mergebotstore.New(pool)
	commit := func(n int) {
		t.Helper()
		at := day.Add(time.Duration(n) * time.Hour)
		exec := func(sql string, args ...any) {
			t.Helper()
			if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
				t.Fatal(err)
			}
		}
		record(t, s, group(t, pool, repo, at))
		if err := s.RecordOutcomes(t.Context(), []mergebot.Outcome{{Repo: repo, Number: n, Head: "head", Kind: mergebot.OutcomeLanded, At: at}}); err != nil {
			t.Fatal(err)
		}
		if recorded, err := s.RecordRunCause(t.Context(), mergebot.RunCause{Repo: repo, Run: int64(n), Attempt: 1, GroupSHA: "group", At: at, Verdict: "lands"}); err != nil || !recorded {
			t.Fatalf("RecordRunCause = %t, %v", recorded, err)
		}
		insertQueueRead(t, t.Context(), pool, repo, at, map[int]string{
			1: `[{"group_sha": "group-7", "entries": [{"number": 7, "head": "head-7", "position": 1}]}]`,
			2: `[]`,
		}[n])
		exec(`insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ($1, 'tested-' || $2::int::text, 'queue/tested', 'base')`, repo, n)
		exec(`insert into merge_bot_merges (repo, action, intended_at) values ($1, 'drained', $2)`, repo, at)
		staging := newID(t)
		exec(`insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, started_at, ended_at) values ($1, $2, $2, 'base', '[]', '[]', $3, $3)`, repo, staging, at)
		exec(`insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test) values ($1, $2, 7, 'head', 'ACME-7', 'own_failure', 41, '//pkg:test')`, repo, staging)
		exec(`insert into merge_bot_tree_checks (repo, id, kind, head_sha, head_ref, base_sha, members, verdict, staging, state, check_run, ci_run, ci_sends, intended_at)
			values ($1, $2::uuid, 'merge_group', $2::uuid::text, 'refs/heads/queue', 'base', '[]', 'runs_ci', $2::uuid, 'ci_running', 501, 601, 1, $3)`, repo, staging, at)
	}
	noon := day.Add(12 * time.Hour)
	requireSnapshotReads(t, database, commit, []snapshotRead{
		{"DayGroups", 1, 2, func(ctx context.Context, q store.Queryer) (int, error) {
			return counted(mergebotstore.NewReader(q).DayGroups(ctx, repo, day))
		}},
		{"the hour of GroupAtOrBefore", 1, 2, func(ctx context.Context, q store.Queryer) (int, error) {
			g, _, err := mergebotstore.NewReader(q).GroupAtOrBefore(ctx, repo, noon, nil, nil)
			return g.PassAt.Hour(), err
		}},
		{"DayQueueReads", 1, 2, func(ctx context.Context, q store.Queryer) (int, error) {
			return counted(mergebotstore.NewReader(q).DayQueueReads(ctx, repo, day))
		}},
		{"the hour of QueueEntryStart, which the second queue read ends", 1, 0, func(ctx context.Context, q store.Queryer) (int, error) {
			first, _, _, _, err := mergebotstore.NewReader(q).QueueEntryStart(ctx, repo, 7, "head-7", noon)
			return first.Hour(), err
		}},
		{"OutcomesBetween", 1, 2, func(ctx context.Context, q store.Queryer) (int, error) {
			return counted(mergebotstore.NewReader(q).OutcomesBetween(ctx, repo, day, noon))
		}},
		{"RunCausesBetween", 1, 2, func(ctx context.Context, q store.Queryer) (int, error) {
			return counted(mergebotstore.NewReader(q).RunCausesBetween(ctx, repo, day, noon))
		}},
		{"TestedBases", 1, 2, func(ctx context.Context, q store.Queryer) (int, error) {
			bases, err := mergebotstore.NewReader(q).TestedBases(ctx, repo, []string{"tested-1", "tested-2"})
			return len(bases), err
		}},
		{"DayMergeJournal", 1, 2, func(ctx context.Context, q store.Queryer) (int, error) {
			return counted(mergebotstore.NewReader(q).DayMergeJournal(ctx, repo, day))
		}},
		{"DayStagings", 1, 2, func(ctx context.Context, q store.Queryer) (int, error) {
			return counted(mergebotstore.NewReader(q).DayStagings(ctx, repo, day))
		}},
		{"DayStagingLeft", 1, 2, func(ctx context.Context, q store.Queryer) (int, error) {
			return counted(mergebotstore.NewReader(q).DayStagingLeft(ctx, repo, day))
		}},
		{"DayEndedStagings", 1, 2, func(ctx context.Context, q store.Queryer) (int, error) {
			return counted(mergebotstore.NewReader(q).DayEndedStagings(ctx, repo, day))
		}},
		{"DayEndedStagingLeft", 1, 2, func(ctx context.Context, q store.Queryer) (int, error) {
			return counted(mergebotstore.NewReader(q).DayEndedStagingLeft(ctx, repo, day))
		}},
		{"DayTreeChecks", 1, 2, func(ctx context.Context, q store.Queryer) (int, error) {
			return counted(mergebotstore.NewReader(q).DayTreeChecks(ctx, repo, day))
		}},
	})
}

func TestDeliveryReadsAnswerTheSnapshotOfTheRequestTransactionTheyAreGiven(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	repo := "acme/widgets"
	settings := delivery.DeliverySettings{DeployRepo: repo, ProductionJobNames: []string{"production"}}
	noon := day.Add(12 * time.Hour)
	commit := func(n int) {
		t.Helper()
		at := day.Add(time.Duration(n) * time.Hour)
		exec := func(sql string, args ...any) {
			t.Helper()
			if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
				t.Fatal(err)
			}
		}
		exec(`insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, unfetchable_at)
			values ($1, $2::int, 'feat: a widget', 'https://github.com/acme/widgets/pull/' || $2::int::text, 'octocat', $3, $3, $3)`, repo, n, at)
		exec(`insert into delivery_runs (repo, run_id, kind, head_sha, head_commit_at, started_at, created_at, url, head_branch, event)
			values ($1, $2::bigint, 'deploy', 'head', $3, $3, $3, 'https://github.com/acme/widgets/actions/runs/' || $2::bigint::text, 'main', 'push')`, repo, n, at)
		exec(`insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion)
			values ($1, $2, 'production', $3, $3, 'success'), ($1, $2, 'smoke', $3, $3, 'failure')`, repo, n, at)
		exec(`insert into merge_bot_queue_reads (repo, read_at, groups, entries)
			select $1::text, $2::timestamptz, jsonb_build_array(jsonb_build_object('entries', entries)), entries
			from (select jsonb_agg(jsonb_build_object('number', k, 'head', 'head', 'position', k, 'state', 'QUEUED')) as entries from generate_series(1, $3::int) k) queue`, repo, at, n)
	}
	window := func(count func(delivery.MergedRows, delivery.Deploys) int) func(context.Context, store.Queryer) (int, error) {
		return func(ctx context.Context, q store.Queryer) (int, error) {
			merged, deploys, err := delivery.ReadWindowRows(ctx, q, settings, day, noon, true, true)
			return count(merged, deploys), err
		}
	}
	requireSnapshotReads(t, database, commit, []snapshotRead{
		{"the pull requests of ReadWindowRows", 1, 2, window(func(m delivery.MergedRows, _ delivery.Deploys) int { return len(m.PullRequests) })},
		{"the deploy runs of ReadWindowRows", 1, 2, window(func(m delivery.MergedRows, _ delivery.Deploys) int { return len(m.ApplyRuns) })},
		{"the named and failed jobs of ReadWindowRows", 2, 4, window(func(m delivery.MergedRows, _ delivery.Deploys) int {
			jobs := 0
			for _, own := range m.ApplyJobs {
				jobs += len(own)
			}
			return jobs
		})},
		{"the deploys of ReadWindowRows", 1, 2, window(func(_ delivery.MergedRows, d delivery.Deploys) int { return len(d.Applies) })},
		{"ListPullRequestsWaitingAt", 1, 2, func(ctx context.Context, q store.Queryer) (int, error) {
			return counted(delivery.ListPullRequestsWaitingAt(ctx, q, repo, noon))
		}},
		{"CountUnfetchablePullRequests", 1, 2, delivery.CountUnfetchablePullRequests},
		{"the queue entries of ReadWindowTailIn", 1, 2, func(ctx context.Context, q store.Queryer) (int, error) {
			tail, err := delivery.ReadWindowTailIn(ctx, q, repo, nil, noon)
			return tail.QueueEntries, err
		}},
	})
}
