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
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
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
	return mergebotstore.New(pool).WithProcess(processestest.RegisterProcess(t, pool, processes.MergeBotStopProtocol)), pool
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
			{Number: 11, Rank: mergewindow.DeliveryRank{Known: true}, Reason: mergebot.LeftOutWaitsForLayer, Behind: 10, NamesKnown: true},
			{Number: 12, Rank: mergewindow.DeliveryRank{Unread: "the Dispatch issue of #12"}, Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactRank, NamesKnown: true},
			{Number: 13, Rank: mergewindow.DeliveryRank{Known: true}, Reason: mergebot.LeftOutBeyondSize, NamesKnown: true},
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

func TestRecordGroupPrunesOnlyHistoryThatCannotAnswerTheShadowLookup(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	const repo = "acme/widgets"
	const other = "acme/gadgets"

	seed := func(repository string, age int, unread string) mergebot.Group {
		t.Helper()
		g := group(t, pool, repository, now.Add(-time.Duration(age)*24*time.Hour))
		if _, err := pool.Exec(ctx, `
			insert into merge_bot_groups (repo,id,pass_at,judgement,base_sha,members,size,left_out,mode)
			values ($1,$2,$3,$4,$5,'[]',4,$6::jsonb,'print')`,
			g.Repo, g.ID, g.PassAt, g.Judgement, g.BaseSHA, unread); err != nil {
			t.Fatal(err)
		}
		return g
	}
	bothUnread := `[{"number":7,"reason":"fact_not_read","fact":"queue"},{"number":8,"reason":"fact_not_read","fact":"queue"}]`
	for range 75 {
		seed(repo, 40, bothUnread)
	}
	both := seed(repo, 33, `[]`)
	seven := seed(repo, 32, `[{"number":8,"reason":"fact_not_read","fact":"queue"}]`)
	eight := seed(repo, 31, `[{"number":7,"reason":"fact_not_read","fact":"queue"}]`)
	recent := seed(repo, 29, bothUnread)
	foreign := seed(other, 40, `[]`)

	compareAt := now.Add(-24 * time.Hour)
	insertQueueRead(t, ctx, pool, repo, compareAt, `[{"entries":[{"number":7,"head":"head-7"},{"number":8,"head":"head-8"}]}]`)
	for _, member := range []struct {
		number int
		head   string
	}{{7, "head-7"}, {8, "head-8"}} {
		at, after, found, ambiguous, err := s.QueueEntryStart(ctx, repo, member.number, member.head, now)
		if err != nil || !found || ambiguous || !at.Equal(compareAt) || after != nil {
			t.Fatalf("queue entry for #%d = %v %v %t %t %v, want an unambiguous first read at %s",
				member.number, at, after, found, ambiguous, err, compareAt)
		}
	}
	checkAnswers := func() {
		t.Helper()
		for _, c := range []struct {
			members []int
			id      uuid.UUID
		}{
			{[]int{7}, seven.ID},
			{[]int{8}, eight.ID},
			{[]int{7, 8}, both.ID},
		} {
			got, found, err := s.GroupAtOrBefore(ctx, repo, compareAt, nil, c.members)
			if err != nil || !found || got.ID != c.id {
				t.Errorf("proposal for %v = %s, found %t, err %v, want %s", c.members, got.ID, found, err, c.id)
			}
		}
	}
	checkAnswers()
	record(t, s, group(t, pool, repo, now))
	checkAnswers()

	var oldCount int
	if err := pool.QueryRow(ctx, `select count(*) from merge_bot_groups where repo=$1 and pass_at < $2`,
		repo, now.Add(-30*24*time.Hour)).Scan(&oldCount); err != nil || oldCount != 3 {
		t.Errorf("pre-cutoff proposals = %d, err %v, want three proposals that still answer the shadow", oldCount, err)
	}
	for _, g := range []mergebot.Group{recent, foreign} {
		var found bool
		if err := pool.QueryRow(ctx, `select exists(select from merge_bot_groups where repo=$1 and id=$2)`, g.Repo, g.ID).Scan(&found); err != nil || !found {
			t.Errorf("proposal %s for %s found %t, err %v, want retained", g.ID, g.Repo, found, err)
		}
	}
}

func TestRecordGroupKeepsWholeUTCDaysTheAPIStillServes(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	ctx := t.Context()
	const repo = "acme/widgets"
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	firstServedDay := now.Add(-30 * 24 * time.Hour).Truncate(24 * time.Hour)
	expiredDay := firstServedDay.AddDate(0, 0, -1)
	var proposals []mergebot.Group
	for k, at := range []time.Time{
		expiredDay.Add(time.Hour), expiredDay.Add(2 * time.Hour),
		firstServedDay.Add(time.Hour), firstServedDay.Add(2 * time.Hour),
	} {
		proposal := group(t, pool, repo, at)
		proposal.Size += k
		record(t, s, proposal)
		proposals = append(proposals, proposal)
	}
	record(t, s, group(t, pool, repo, now))

	served, err := s.DayGroups(ctx, repo, firstServedDay)
	if err != nil || len(served) != 2 || served[0].ID != proposals[2].ID || served[1].ID != proposals[3].ID {
		t.Fatalf("first served UTC day returned %d proposals, err %v; want both original proposals", len(served), err)
	}
	expired, err := s.DayGroups(ctx, repo, expiredDay)
	if err != nil || len(expired) != 1 || expired[0].ID != proposals[1].ID {
		t.Fatalf("expired UTC day returned %d proposals, err %v; want only the one that can answer later reads", len(expired), err)
	}
}

func TestRecordGroupKeepsAnUntoldDepartureUntilItsReceipt(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	const repo = "acme/widgets"
	old := group(t, pool, repo, now.Add(-32*24*time.Hour))
	floor := group(t, pool, repo, now.Add(-31*24*time.Hour))
	for _, g := range []mergebot.Group{old, floor} {
		if _, err := pool.Exec(ctx, `
			insert into merge_bot_groups (repo,id,pass_at,judgement,base_sha,members,size,left_out,mode)
			values ($1,$2,$3,$4,$5,'[]',4,'[]','stage')`, repo, g.ID, g.PassAt, g.Judgement, g.BaseSHA); err != nil {
			t.Fatal(err)
		}
	}
	left := mergebot.StagingLeft{Repo: repo, Staging: newID(t), Number: 7, Head: "head", IssueKey: "ACME-7", Reason: mergebot.LeftConflict}
	if _, err := pool.Exec(ctx, `
		insert into merge_bot_stagings (repo,id,group_id,base_sha,members,commits,started_at,ended_at,verdict)
		values ($1,$2,$3,'base','[]','[]',$4,$4,'leaves')`, repo, left.Staging, old.ID, old.PassAt); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into merge_bot_staging_left (repo,staging,number,head,issue_key,reason,run,test)
		values ($1,$2,$3,$4,$5,$6,0,'path')`, repo, left.Staging, left.Number, left.Head, left.IssueKey, left.Reason); err != nil {
		t.Fatal(err)
	}

	current := group(t, pool, repo, now)
	record(t, s, current)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if mode, err := mergebotstore.StagingModeTx(ctx, tx, left); err != nil || mode != "stage" {
		t.Fatalf("mode for the untold departure = %q, %v, want stage", mode, err)
	}
	if inserted, err := mergebotstore.InsertTellTx(ctx, tx, left, "comment-7"); err != nil || !inserted {
		t.Fatalf("write the tell receipt = %t, %v, want inserted", inserted, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for _, base := range []string{current.BaseSHA, "a conflicting retry"} {
		retry := current
		retry.BaseSHA = base
		if recorded, err := s.RecordGroup(ctx, retry); err != nil || recorded {
			t.Fatalf("retry with base %q = %t, %v, want no insert", base, recorded, err)
		}
		var found bool
		if err := pool.QueryRow(ctx, `select exists(select from merge_bot_groups where repo=$1 and id=$2)`, repo, old.ID).Scan(&found); err != nil || !found {
			t.Fatalf("old proposal after retry with base %q = %t, %v, want retained", base, found, err)
		}
	}
	record(t, s, group(t, pool, repo, now.Add(time.Second)))

	var found bool
	if err := pool.QueryRow(ctx, `select exists(select from merge_bot_groups where repo=$1 and id=$2)`, repo, old.ID).Scan(&found); err != nil || found {
		t.Errorf("dominated proposal with a told departure found %t, err %v, want pruned", found, err)
	}
}

func TestRecordGroupKeepsFirstReadinessEvidenceAfterPruningItsProposals(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	const repo = "acme/widgets"
	const storedRepo = "Acme/Widgets"
	unread := group(t, pool, repo, now.Add(-33*24*time.Hour))
	unread.Members = nil
	unread.LeftOut = []mergebot.LeftOut{{Number: 7, Reason: mergebot.LeftOutFactNotRead, Fact: "checks"}}
	record(t, s, unread)
	first := group(t, pool, repo, now.Add(-32*24*time.Hour))
	first.Members, first.LeftOut = first.Members[:1], nil
	record(t, s, first)
	floor := group(t, pool, repo, now.Add(-31*24*time.Hour))
	floor.Members, floor.LeftOut = nil, nil
	record(t, s, floor)
	if _, err := pool.Exec(ctx, `
		insert into pull_request_heads (repo,number,head_sha,state,closed_at)
		values ($1,7,'head-7','closed',$2)`, storedRepo, now.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	current := group(t, pool, repo, now)
	current.Members[0].Rank.BoardRank = "later"
	record(t, s, current)

	var oldRows int
	if err := pool.QueryRow(ctx, `select count(*) from merge_bot_groups where repo=$1 and id in ($2,$3)`,
		repo, unread.ID, first.ID).Scan(&oldRows); err != nil || oldRows != 0 {
		t.Fatalf("expired proposals still present: %d, %v", oldRows, err)
	}
	var readyAt, unknownAt time.Time
	var readyID, unknownID uuid.UUID
	var boardRank, reason string
	err := pool.QueryRow(ctx, `
		select first_ready_at,first_ready_group,rank->>'board_rank',first_unknown_at,first_unknown_group,first_unknown_reason
		from merge_bot_first_readiness where repo=$1 and number=7`, repo).Scan(&readyAt, &readyID, &boardRank, &unknownAt, &unknownID, &reason)
	if err != nil || !readyAt.Equal(first.PassAt) || readyID != first.ID || boardRank != "a0" ||
		!unknownAt.Equal(unread.PassAt) || unknownID != unread.ID || reason != "fact_not_read" {
		t.Fatalf("retained first readiness = %s %s %q, unknown %s %s %q, err %v", readyAt, readyID, boardRank, unknownAt, unknownID, reason, err)
	}
	// The pull request is open again: its one row keeps a closed_at over 30 days old, so only its
	// state keeps its first readiness from expiring.
	if _, err := pool.Exec(ctx, `update pull_request_heads set state='open',closed_at=$2 where repo=$1 and number=7`,
		storedRepo, now.Add(-31*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	record(t, s, group(t, pool, repo, now.Add(time.Second)))
	held, err := s.FirstReadiness(ctx, repo, []int{7})
	if err != nil || len(held) != 1 || held[0].ReadyAt == nil || held[0].HistoryIncomplete {
		t.Fatalf("readiness while the pull request is open again = %+v, err %v; want complete readiness", held, err)
	}
	// A close stamps closed_at with the time of the write (pull_request_heads_closed_at), so the
	// close and its time over 30 days ago are two writes.
	if _, err := pool.Exec(ctx, `update pull_request_heads set state='closed' where repo=$1 and number=7`, storedRepo); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set closed_at=$2 where repo=$1 and number=7`,
		storedRepo, now.Add(-31*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	record(t, s, group(t, pool, repo, now.Add(2*time.Second)))
	var expired bool
	if err := pool.QueryRow(ctx, `select not exists(select from merge_bot_first_readiness where repo=$1 and number=7)`, repo).Scan(&expired); err != nil || !expired {
		t.Errorf("first readiness for a pull request closed over 30 days ago expired=%t, err %v", expired, err)
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set state='open',opened_at=$2 where repo=$1 and number=7`,
		storedRepo, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	record(t, s, group(t, pool, repo, now.Add(3*time.Second)))
	var incomplete, newReady bool
	if err := pool.QueryRow(ctx, `
		select p.merge_bot_readiness_history_incomplete,r.first_ready_at is not null
		from pull_request_heads p left join merge_bot_first_readiness r on r.repo=$2 and r.number=p.number
		where p.repo=$1 and p.number=7`, storedRepo, repo).Scan(&incomplete, &newReady); err != nil || !incomplete || newReady {
		t.Errorf("reopened first readiness: incomplete=%t newly ready=%t err=%v, want incomplete without a fresh timestamp", incomplete, newReady, err)
	}
	readiness, err := s.FirstReadiness(ctx, repo, []int{7})
	if err != nil || len(readiness) != 1 || !readiness[0].HistoryIncomplete || readiness[0].ReadyAt != nil {
		t.Errorf("reopened readiness under normalised spelling = %+v, err %v; want incomplete without a fresh timestamp", readiness, err)
	}
}
