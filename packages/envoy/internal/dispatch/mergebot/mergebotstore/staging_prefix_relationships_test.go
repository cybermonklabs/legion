package mergebotstore_test

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestStagingMemberPrefixesMatchRetainedIndex(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	staging := mergebot.Staging{
		Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), Group: uuid.Must(uuid.NewV7()), BaseSHA: "base",
		Members: []mergebot.Member{{Number: 7, Head: "first"}, {Number: 8, Head: "second"}, {Number: 9, Head: "third"}},
	}
	if started, err := s.StartStaging(t.Context(), staging, nil); err != nil || !started {
		t.Fatalf("start staging: %t, %v", started, err)
	}
	var keys int
	if err := pool.QueryRow(t.Context(), `select cardinality(merge_bot_member_keys(members)) from merge_bot_stagings where repo=$1 and id=$2`, staging.Repo, staging.ID).Scan(&keys); err != nil {
		t.Fatal(err)
	}
	retained := func() []string {
		t.Helper()
		var prefixes []string
		if err := pool.QueryRow(t.Context(), `select array_agg(prefix_key order by prefix_length) from merge_bot_staging_prefixes where repo=$1 and staging=$2`, staging.Repo, staging.ID).Scan(&prefixes); err != nil {
			t.Fatal(err)
		}
		return prefixes
	}
	if prefixes := retained(); keys != 3 || len(prefixes) != 0 {
		t.Fatalf("unbuilt staging has %d keys, retained %v; want three computed and none eligible", keys, prefixes)
	}
	lookup, err := store.StagingLookupForTest()
	if err != nil {
		t.Fatal(err)
	}
	beginningWith := func(members string) int {
		t.Helper()
		var found int
		if err := pool.QueryRow(t.Context(), "select count(*) from ("+lookup+") found", staging.Repo, members).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	const firstTwo = `[{"number":7,"head":"first"},{"number":8,"head":"second"}]`
	if found := beginningWith(firstTwo); found != 0 {
		t.Fatalf("unbuilt staging matches = %d; want none", found)
	}
	if built, err := s.RecordStagingBuild(t.Context(), staging.Repo, staging.ID, "commit", "tree", nil); err == nil || built {
		t.Fatalf("empty staging build = %t, %v; want refusal", built, err)
	}
	if built, err := s.RecordStagingBuild(t.Context(), staging.Repo, staging.ID, "commit", "tree", []string{"one", "two", "commit"}); err != nil || !built {
		t.Fatalf("build staging: %t, %v", built, err)
	}
	want := []string{`[[7, "first"]]`, `[[7, "first"], [8, "second"]]`, `[[7, "first"], [8, "second"], [9, "third"]]`}
	if prefixes := retained(); !reflect.DeepEqual(prefixes, want) {
		t.Fatalf("built staging retained %v; want %v", prefixes, want)
	}
	if found := beginningWith(firstTwo); found != 1 {
		t.Fatalf("built staging matches = %d; want one", found)
	}
	if found := beginningWith(`[{"number":8,"head":"second"},{"number":7,"head":"first"}]`); found != 0 {
		t.Fatalf("reordered member matches = %d; want none", found)
	}
	var empty []string
	if err := pool.QueryRow(t.Context(), `select merge_bot_member_keys('[]'::jsonb)`).Scan(&empty); err != nil || len(empty) != 0 {
		t.Fatalf("empty member prefixes = %v, %v; want none", empty, err)
	}
}

// batchOf is a batch of size pull requests whose heads are as long as commits. In a stack each member names the one
// below it, so the batch is one unit.
func batchOf(t *testing.T, repo string, size int, stack bool) mergebot.Staging {
	t.Helper()
	batch := mergebot.Staging{Repo: repo, ID: newID(t), Group: newID(t), BaseSHA: "base"}
	for number := 20001; number <= 20000+size; number++ {
		member := mergebot.Member{Number: number, Head: fmt.Sprintf("%x", sha256.Sum256([]byte(strconv.Itoa(number))))[:40]}
		if stack && number > 20001 {
			member.Lower = number - 1
		}
		batch.Members = append(batch.Members, member)
	}
	return batch
}

// storeBatch makes each write of batch from its start to its end with verdict, and names the one that fails.
func storeBatch(t *testing.T, s *mergebotstore.Store, batch mergebot.Staging, run int64, verdict mergebot.StagingVerdict) (string, error) {
	t.Helper()
	ctx := t.Context()
	commits := make([]string, len(batch.Members))
	for i, member := range batch.Members {
		commits[i] = member.Head
	}
	for _, write := range []struct {
		name string
		make func() (bool, error)
	}{
		{"start", func() (bool, error) { return s.StartStaging(ctx, batch, nil) }},
		{"build", func() (bool, error) {
			return s.RecordStagingBuild(ctx, batch.Repo, batch.ID, commits[len(commits)-1], "tree", commits)
		}},
		{"push", func() (bool, error) {
			return s.IntendPush(ctx, batch.Repo, batch.ID, 0, 0, mergebot.StagingPush{N: 1, Ref: "automation/merge-bot/" + batch.ID.String() + "/1", Reason: mergebot.PushFirst})
		}},
		{"sent", func() (bool, error) { return s.MarkPushSent(ctx, batch.Repo, batch.ID, 1) }},
		{"run", func() (bool, error) { return s.RecordStagingRun(ctx, batch.Repo, batch.ID, 1, run) }},
		{"end", func() (bool, error) {
			if verdict == mergebot.StagingUnknown {
				return s.EndUnknownStaging(ctx, batch.Repo, batch.ID, 1, run, "unexplained", mergebot.ModeStage)
			}
			return s.EndStaging(ctx, batch.Repo, batch.ID, 1, run, verdict, nil, nil, mergebot.ModeStage)
		}},
	} {
		if ok, err := write.make(); err != nil {
			return write.name, err
		} else if !ok {
			return write.name, errors.New("the store refused the write")
		}
	}
	return "", nil
}

func TestABatchOfTheLargestGroupIsStoredFromItsStartToItsEnd(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	run := int64(100)
	for _, size := range []int{8, 49, 64} {
		for _, stack := range []bool{false, true} {
			for _, verdict := range []mergebot.StagingVerdict{mergebot.StagingUnknown, mergebot.StagingCancelledThrice} {
				run++
				name := fmt.Sprintf("%d members, stack %t, %s", size, stack, verdict)
				batch := batchOf(t, fmt.Sprintf("acme/widgets-%d", run), size, stack)
				if write, err := storeBatch(t, s, batch, run, verdict); err != nil {
					t.Errorf("%s: the %s of the batch fails: %v", name, write, err)
					continue
				}
				var units, prefixes int
				if err := pool.QueryRow(t.Context(), `select unit_count, (select count(*) from merge_bot_staging_prefixes where repo=$1 and staging=$2)
					from merge_bot_stagings where repo=$1 and id=$2`, batch.Repo, batch.ID).Scan(&units, &prefixes); err != nil {
					t.Fatal(err)
				}
				if prefixes != size || (units == 1) != stack {
					t.Errorf("%s: the batch has %d retained prefixes and %d units", name, prefixes, units)
				}
				remembered := func(members []mergebot.Member) bool {
					t.Helper()
					hold, err := s.StagingHold(t.Context(), batch.Repo, members)
					if err != nil {
						t.Fatal(err)
					}
					cooldown, err := s.StagingCooldown(t.Context(), batch.Repo, members)
					if err != nil {
						t.Fatal(err)
					}
					return hold.Count == 1 || cooldown.Active
				}
				changed := slices.Clone(batch.Members)
				changed[size-1].Head = changed[0].Head
				if !remembered(batch.Members) || remembered(changed) {
					t.Errorf("%s: the end is remembered for the batch: %t, for the same numbers with another head: %t", name, remembered(batch.Members), remembered(changed))
				}
			}
		}
	}
}

func TestEachKeyThatNamesTheHeadsRefusesTheLargestGroup(t *testing.T) {
	t.Parallel()
	downFile := func(name string) string {
		t.Helper()
		text, err := fs.ReadFile(store.Migrations(), "migrations/"+name+".down.sql")
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	restoredByDownFile := func(_ *testing.T, _ *store.Pool, index string) string {
		for statement := range strings.SplitSeq(downFile("20261225193812_merge_bot_stagings_indexes"), ";") {
			if strings.HasPrefix(strings.TrimSpace(statement), "create index "+index+" ") {
				return "drop index " + index + ";" + statement
			}
		}
		return ""
	}
	for _, key := range []struct {
		index, write string
		stack        bool
		verdict      mergebot.StagingVerdict
		restore      func(*testing.T, *store.Pool, string) string
	}{
		{"merge_bot_stagings_unknown_unit", "end", false, mergebot.StagingUnknown, restoredByDownFile},
		{"merge_bot_stagings_unknown_prefix", "end", true, mergebot.StagingUnknown, restoredByDownFile},
		{"merge_bot_stagings_cooldown", "end", false, mergebot.StagingCancelledThrice, restoredByDownFile},
		{"merge_bot_stagings_unit_cooldown", "end", true, mergebot.StagingCancelledThrice, restoredByDownFile},
		{"merge_bot_staging_prefixes_pkey", "build", false, mergebot.StagingUnknown, func(*testing.T, *store.Pool, string) string {
			return downFile("20261225193813_merge_bot_staging_prefixes_key")
		}},
		{"merge_bot_stagings_member_prefixes", "build", false, mergebot.StagingUnknown, func(t *testing.T, pool *store.Pool, _ string) string {
			t.Helper()
			var definition string
			if err := pool.QueryRow(t.Context(), `select pg_get_functiondef('public.merge_bot_member_keys(jsonb)'::regprocedure)`).Scan(&definition); err != nil {
				t.Fatal(err)
			}
			unhashed := strings.Replace(definition, "md5(prefix)", "prefix", 1)
			if unhashed == definition {
				return ""
			}
			return unhashed
		}},
	} {
		t.Run(key.index, func(t *testing.T) {
			t.Parallel()
			s, pool := openStore(t)
			restore := key.restore(t, pool, key.index)
			if restore == "" {
				t.Fatal("nothing restores the key")
			}
			if _, err := pool.Exec(t.Context(), restore); err != nil {
				t.Fatal(err)
			}
			write, err := storeBatch(t, s, batchOf(t, "acme/widgets", 64, key.stack), 101, key.verdict)
			var refused *pgconn.PgError
			if write != key.write || !errors.As(err, &refused) || refused.Code != "54000" || !strings.Contains(refused.Message, `"`+key.index+`"`) {
				t.Errorf("the write %q fails with %v; want the %s refused by %s", write, err, key.write, key.index)
			}
		})
	}
}
