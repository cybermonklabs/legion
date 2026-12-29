package mergebotstore

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storedrowstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var storedDay = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// asStoredReader runs read in one snapshot of a request of reader.
func asStoredReader(t *testing.T, request *store.Store, reader storedrowstest.Reader, public bool, read func(ctx context.Context, tx pgx.Tx)) {
	t.Helper()
	sight, _ := storedrowstest.SightOf(reader, public)
	ctx := store.WithViewer(t.Context(), store.Viewer{Sees: sight.Projects, EveryProject: sight.EveryProject, Open: sight.Open})
	tx, err := request.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	read(ctx, tx)
}

// storedBatches are the numbers of the subjects whose batch and whose queue read a Reader on q gives.
func storedBatches(t *testing.T, ctx context.Context, q store.Queryer, world *storedrowstest.World) map[string][]int {
	t.Helper()
	reader, read := NewReader(q), map[string][]int{}
	for _, repo := range slices.Sorted(maps.Keys(world.Repositories)) {
		groups, err := reader.DayGroups(ctx, repo, storedDay)
		if err != nil {
			t.Fatal(err)
		}
		for _, group := range groups {
			number, err := strconv.Atoi(group.ID.String()[24:])
			if err != nil {
				t.Fatal(err)
			}
			read["merge_bot_groups"] = append(read["merge_bot_groups"], number)
		}
		reads, err := reader.DayQueueReads(ctx, repo, storedDay)
		if err != nil {
			t.Fatal(err)
		}
		for _, queue := range reads {
			read["merge_bot_queue_reads"] = append(read["merge_bot_queue_reads"], storedrowstest.FirstNumber+int(queue.ReadAt.Sub(storedDay)/time.Second))
		}
	}
	for _, numbers := range read {
		slices.Sort(numbers)
	}
	return read
}

func storedBatchesOf(world *storedrowstest.World, reader storedrowstest.Reader, public bool) map[string][]int {
	want := map[string][]int{}
	for _, relation := range storedrowstest.BatchRelations {
		for _, number := range world.Held(relation) {
			if world.Gets(reader, relation, world.Subject(number), public) {
				want[relation] = append(want[relation], number)
			}
		}
	}
	return want
}

func TestEachReaderGetsTheBatchesThatTheirCasesGive(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	world, err := storedrowstest.Seed(t.Context(), database.Pool, storedrowstest.Shares...)
	if err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, database)
	for _, state := range []struct {
		name, statement string
		public          bool
	}{
		{"with HUSH private", `update projects set visibility = 'private' where key = 'HUSH'`, false},
		{"with every project public", `update projects set visibility = 'public'`, true},
	} {
		if _, err := database.Pool.Exec(t.Context(), state.statement); err != nil {
			t.Fatal(err)
		}
		for _, reader := range storedrowstest.Readers {
			asStoredReader(t, request, reader, state.public, func(ctx context.Context, tx pgx.Tx) {
				got, want := storedBatches(t, ctx, tx, world), storedBatchesOf(world, reader, state.public)
				for _, relation := range storedrowstest.BatchRelations {
					if !slices.Equal(got[relation], want[relation]) {
						t.Errorf("%s, %s reads %v of %s, want %v", state.name, reader, got[relation], relation, want[relation])
					}
				}
			})
		}
	}
	if got, want := storedBatches(t, t.Context(), database.Pool, world), storedBatchesOf(world, storedrowstest.MemberOfHidden, false); !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("the server itself reads %v, want every row: %v", got, want)
	}
}

func TestARequestThatNoPolicyJudgesGetsEveryBatch(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	world, err := storedrowstest.Seed(t.Context(), database.Pool, storedrowstest.Shares...)
	if err != nil {
		t.Fatal(err)
	}
	want := storedBatchesOf(world, storedrowstest.MemberOfHidden, false)
	for _, reader := range storedrowstest.Readers {
		asStoredReader(t, storetest.RequestAsOwner(t, database), reader, false, func(ctx context.Context, tx pgx.Tx) {
			if got := storedBatches(t, ctx, tx, world); !maps.EqualFunc(got, want, slices.Equal) {
				t.Errorf("%s reads %v, want every row: %v", reader, got, want)
			}
		})
	}
}

// A control gives the outsider each batch that lists one pull request which it may read, and so the number of a hidden one.
func TestOneReadablePullRequestWouldShowTheHiddenOneBesideIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	world, err := storedrowstest.Seed(t.Context(), database.Pool, storedrowstest.Shares...)
	if err != nil {
		t.Fatal(err)
	}
	var mixed *storedrowstest.Subject
	for _, subject := range world.Subjects {
		if subject.Repo == storedrowstest.SharedRepo && subject.Kind == storedrowstest.ListsBothHoldsHidden {
			mixed = subject
		}
	}
	if mixed == nil {
		t.Fatal("the world holds no batch with a pull request of each project")
	}
	hidden := slices.DeleteFunc(slices.Clone(mixed.Members), func(number int) bool {
		return world.Gets(storedrowstest.Outsider, "pull_request_heads", world.Subject(number), false)
	})
	if len(hidden) != 1 || len(mixed.Members) != 2 {
		t.Fatalf("of the batch's %v the outsider may not read %v, want one of two", mixed.Members, hidden)
	}
	asStoredReader(t, storetest.Request(t, database), storedrowstest.Outsider, false, func(ctx context.Context, tx pgx.Tx) {
		sight, err := store.ReadPullRequestSight(ctx, tx, store.OwnerReadsMergeBatches, storedrowstest.SharedRepo)
		if err != nil {
			t.Fatal(err)
		}
		condition, args := sight.Admits(groupPullRequests, 2)
		membersOf := func(condition string) (members string) {
			t.Helper()
			if err := store.AsOwnerIn(ctx, tx, store.OwnerReadsMergeBatches, func(q store.Queryer) error {
				return q.QueryRow(ctx, `select coalesce(string_agg(members::text, ' '), '') from merge_bot_groups where repo = $1 and `+condition,
					append([]any{storedrowstest.SharedRepo}, args...)...).Scan(&members)
			}); err != nil {
				t.Fatal(err)
			}
			return members
		}
		if members := membersOf(condition); members == "" || strings.Contains(members, strconv.Itoa(hidden[0])) {
			t.Errorf("the outsider's batches hold %s, want some and none with #%d", members, hidden[0])
		}
		one, found := strings.CutPrefix(condition, "not ")
		one = strings.Replace(one, "<> $", "= $", 1)
		if !found || one == condition {
			t.Fatalf("the control does not turn the condition around: %s", condition)
		}
		if members := membersOf(one); !strings.Contains(members, strconv.Itoa(hidden[0])) {
			t.Errorf("where one readable pull request is enough the outsider's batches hold %s, want #%d", members, hidden[0])
		}
	})
}

// A reader's answers are those of a record that never held the rows left out, so no count, group or time tells of one.
func TestARowThatIsLeftOutChangesNoAnswer(t *testing.T) {
	t.Parallel()
	const repo = storedrowstest.SharedRepo
	database := storetest.Open(t)
	world, err := storedrowstest.Seed(t.Context(), database.Pool, storedrowstest.Shares...)
	if err != nil {
		t.Fatal(err)
	}
	numberOf := func(kind storedrowstest.Kind) int {
		t.Helper()
		for _, subject := range world.Subjects {
			if subject.Repo == repo && subject.Kind == kind && subject.PullRequest {
				return subject.Number
			}
		}
		t.Fatalf("the world holds no %s in %s", kind, repo)
		return 0
	}
	open, hidden := numberOf(storedrowstest.ClaimsOpen), numberOf(storedrowstest.ClaimsHidden)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`delete from merge_bot_groups where repo = $1`, repo)
	exec(`delete from merge_bot_queue_reads where repo = $1`, repo)
	entry := func(number int) string {
		return fmt.Sprintf(`{"number":%d,"head":"%040d","position":1}`, number, number)
	}
	for hour, listed := range [][]int{{open}, {open, hidden}, {hidden}, {}, {open, hidden}, {open}, {hidden}} {
		at := storedDay.Add(time.Duration(hour+1) * time.Hour)
		entries := make([]string, len(listed))
		for i, number := range listed {
			entries[i] = entry(number)
		}
		list := "[" + strings.Join(entries, ",") + "]"
		groups := "[]"
		if len(listed) != 0 {
			groups = `[{"group_sha":"group","entries":` + list + `}]`
		}
		exec(`insert into merge_bot_queue_reads (repo, read_at, groups, entries) values ($1, $2, $3::jsonb, $4::jsonb)`, repo, at, groups, list)
		exec(`insert into merge_bot_groups (repo, id, pass_at, judgement, base_sha, members, size, left_out, mode)
			values ($1, gen_random_uuid(), $2, $3, 'base', $4::jsonb, 5, '[]', 'print')`, repo, at, hour+1, list)
	}
	answers := func(reader storedrowstest.Reader) string {
		t.Helper()
		var answered []any
		asStoredReader(t, storetest.Request(t, database), reader, false, func(ctx context.Context, tx pgx.Tx) {
			reads := NewReader(tx)
			add := func(err error, values ...any) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
				answered = append(answered, values...)
			}
			groups, err := reads.DayGroups(ctx, repo, storedDay)
			add(err, groups)
			queues, err := reads.DayQueueReads(ctx, repo, storedDay)
			add(err, queues)
			var entries []map[string]any
			at, found, err := reads.LastQueueRead(ctx, repo, &entries)
			add(err, at.UTC(), found, entries)
			for hour := range 9 {
				moment := storedDay.Add(time.Duration(hour)*time.Hour + time.Minute)
				group, found, err := reads.GroupAtOrBefore(ctx, repo, moment, nil, []int{open})
				add(err, group, found)
				start, end, found, ambiguous, err := reads.QueueEntryStart(ctx, repo, open, fmt.Sprintf("%040d", open), moment)
				add(err, start, end, found, ambiguous)
			}
		})
		text, err := json.Marshal(answered)
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	outsider, member := answers(storedrowstest.Outsider), answers(storedrowstest.MemberOfHidden)
	if strings.Contains(outsider, strconv.Itoa(hidden)) || !strings.Contains(outsider, strconv.Itoa(open)) {
		t.Errorf("the outsider's answers hold #%d or lack #%d: %s", hidden, open, outsider)
	}
	exec(`delete from merge_bot_groups where repo = $1 and members @> jsonb_build_array(jsonb_build_object('number', $2::int))`, repo, hidden)
	// The mirror for the build before this one empties the entries of a repository's every read when the newest is deleted.
	exec(`alter table merge_bot_queue_reads disable trigger merge_bot_queue_reads_mirror`)
	exec(`delete from merge_bot_queue_reads where repo = $1 and entries @> jsonb_build_array(jsonb_build_object('number', $2::int))`, repo, hidden)
	if without := answers(storedrowstest.Outsider); without != outsider {
		t.Errorf("the rows left out change the outsider's answers:\nwith them\n%s\nwithout them\n%s", outsider, without)
	}
	if without := answers(storedrowstest.MemberOfHidden); without == member {
		t.Error("the member of HUSH, who reads them, gets the same answers without them, so this case shows nothing")
	}
}

func TestBatchReferencesKeepHistoricalReadableIdentitiesAndOmitHiddenOnes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	world, err := storedrowstest.Seed(t.Context(), database.Pool, storedrowstest.Shares...)
	if err != nil {
		t.Fatal(err)
	}
	const repo = storedrowstest.SharedRepo
	var readable, hidden int
	for _, subject := range world.Subjects {
		if subject.Repo != repo || !subject.PullRequest {
			continue
		}
		if subject.Kind == storedrowstest.ClaimsOpen {
			readable = subject.Number
		}
		if subject.Kind == storedrowstest.ClaimsHidden {
			hidden = subject.Number
		}
	}
	if readable == 0 || hidden == 0 {
		t.Fatal("the world lacks the visible and hidden pull requests")
	}
	openID, hiddenID := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	for _, row := range []struct {
		id     uuid.UUID
		number int
		head   string
	}{
		{openID, readable, "historical-readable"},
		{hiddenID, hidden, "historical-hidden"},
	} {
		members := fmt.Sprintf(`[{"number":%d,"head":"head","position":1}]`, row.number)
		at := storedDay.Add(-48 * time.Hour)
		if _, err := database.Pool.Exec(t.Context(), `insert into merge_bot_groups
			(repo,id,pass_at,judgement,base_sha,members,size,left_out,mode)
			values($1,$2,$3,1,'base',$4::jsonb,2,'[]','print')`, repo, row.id, at, members); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(t.Context(), `insert into merge_bot_queue_reads(repo,read_at,groups)
			values($1,$2,jsonb_build_array(jsonb_build_object('group_sha',$3::text,'entries',$4::jsonb)))`,
			repo, at.Add(time.Duration(row.number)*time.Microsecond), row.head, members); err != nil {
			t.Fatal(err)
		}
	}
	for _, reader := range []storedrowstest.Reader{storedrowstest.Outsider, storedrowstest.MemberOfHidden} {
		asStoredReader(t, storetest.Request(t, database), reader, false, func(ctx context.Context, tx pgx.Tx) {
			groups, queues, err := ReadBatchReferences(ctx, tx, repo, []uuid.UUID{openID, hiddenID}, []string{"historical-readable", "historical-hidden"})
			if err != nil {
				t.Fatal(err)
			}
			if !groups[openID.String()] || !queues["historical-readable"] {
				t.Fatalf("the older readable references were lost: %v / %v", groups, queues)
			}
			all := reader == storedrowstest.MemberOfHidden
			if groups[hiddenID.String()] != all || queues["historical-hidden"] != all {
				t.Fatalf("%s's hidden references = %v / %v, want visible=%t", reader, groups, queues, all)
			}
		})
	}
}
