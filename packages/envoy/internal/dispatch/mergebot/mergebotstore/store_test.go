package mergebotstore_test

import (
	"context"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/mergebottest"
)

// TestMain runs the tests 4 at once (storetest.SetDefaultParallel), each on a database of its own,
// cloned from the template storetest.Main finds or makes before the first test.
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

// day is the UTC day the tests record in.
var day = time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)

// openStore is a Store on a database of the test's own, and that database's pool.
func openStore(t *testing.T) (*mergebotstore.Store, *store.Pool) {
	t.Helper()
	pool := storetest.Open(t).Pool
	return mergebotstore.New(pool), pool
}

// newID is a fresh group id, a UUIDv7 as the bot makes them.
func newID(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// The member and omitted issue inherit a private cross-project rank, so a round trip must retain
// both own and effective facts, not only the display fields.
func group(t *testing.T, pool *store.Pool, repo string, passAt time.Time) mergebot.Group {
	t.Helper()
	priority := 1
	own := deliveryrank.Base{Issue: "ACME-7", Project: "ACME", Board: "a0", CreatedAt: day.Add(-time.Hour)}
	omitted := deliveryrank.Base{Issue: "ACME-10", Project: "ACME", Board: "a1", CreatedAt: day.Add(-2 * time.Hour)}
	lender := deliveryrank.Base{Issue: "OTHER-1", Project: "OTHER", Board: "00", CreatedAt: day.Add(-3 * time.Hour), Private: true}
	return mergebot.Group{
		Repo: repo, ID: newID(t), PassAt: passAt, Judgement: mergebottest.Judgement(t, pool, passAt), BaseSHA: passAt.Format(time.RFC3339Nano),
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

// record records g and fails the test unless the call recorded it.
func record(t *testing.T, s *mergebotstore.Store, g mergebot.Group) {
	t.Helper()
	if recorded, err := s.RecordGroup(t.Context(), g); err != nil || !recorded {
		t.Fatalf("RecordGroup(%s at %s) = %t, %v; want it recorded", g.ID, g.PassAt, recorded, err)
	}
}

// ids is each group's id, in order.
func ids(groups []mergebot.Group) []uuid.UUID {
	out := make([]uuid.UUID, len(groups))
	for k, g := range groups {
		out[k] = g.ID
	}
	return out
}

// sameGroup reports whether got is want as the store keeps it: every field, the pass's time at
// the microsecond Postgres keeps, compared as an instant.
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

// RecordGroup inserts a group once on its repository and id and answers whether the call made
// the row: the second record of the same id answers false and leaves the first as it was, while
// the same id under another repository is a group of its own. Each field reads back as it was
// recorded, a group that left nothing out among them. A RecordGroup that wrote over a recorded
// group, or that answered true for it, fails the second step.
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

// LastGroup answers the newest accepted judgement, and false where none is.
// Reversed-clock and interleaved-write cases cover ordering independently.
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

// Each head keeps its first outcome, including two heads of one pull request. A bounded
// repository read preserves every outcome field and excludes other repositories.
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

// OutcomesBetween answers a repository's outcomes that ended in [from, to), oldest first,
// whatever order they were recorded in: an outcome at from is in, one at to is out, as are one a
// microsecond before from and another repository's outcome inside the window. A window whose end
// is included, whose start is excluded, that crosses repositories or that reads newest first,
// fails.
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

// DayGroups retains UTC bounds and repository isolation, returning accepted
// judgements oldest first. Reversed-clock ordering has its own control.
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

// insertQueueRead writes one queue read of repo begun at readAt, groups as the JSON the merge
// window's queue read writes (delivery.windowQueueReadGroup).
func insertQueueRead(t *testing.T, ctx context.Context, pool *store.Pool, repo string, readAt time.Time, groups string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into merge_bot_queue_reads (repo, read_at, groups) values ($1, $2, $3::jsonb)`, repo, readAt, groups); err != nil {
		t.Fatal(err)
	}
}

// DayQueueReads answers a repository's queue reads that began in the UTC day, oldest first, each
// with its entries by merge group as the queue read wrote them: the group GitHub builds no merge
// group for reads with no head commit, and an entry GitHub named no pull request for reads as
// number 0. Reads outside the day's bounds, and another repository's, are not read. A read with no
// repository filter, either bound moved, recording order, or a decoding that drops a member,
// fails.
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
