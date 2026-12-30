//go:build testhooks

package delivery_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const journalRepo = "acme/widgets"

func landingStaging(t *testing.T, db *store.Store) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	apitest.SeedExec(t, db, "landing staging", `insert into merge_bot_stagings
 (repo,id,group_id,base_sha,members,sha,tree,commits,verdict)
 values ($1,$2,$3,'base','[{"number":5,"head":"head-5"},{"number":6,"head":"head-6"},{"number":7,"head":"head-7"}]','staging-sha','tree','[]','passed')`,
		journalRepo, id, uuid.Must(uuid.NewV7()))
	return id
}

func intendMerge(t *testing.T, bot *mergebotstore.Store, staging uuid.UUID, number int) int64 {
	t.Helper()
	id, err := bot.IntendMerge(t.Context(), journalRepo, staging, []mergebot.Member{{Number: number, Head: fmt.Sprintf("head-%d", number)}}, "main-1")
	if err != nil {
		t.Fatalf("journal the merge of #%d: %v", number, err)
	}
	return id
}

func writtenDaysAgo(t *testing.T, db *store.Store, id int64) {
	t.Helper()
	apitest.SeedExec(t, db, "an earlier write", `update merge_bot_merges set intended_at=intended_at - interval '2 days' where id=$1`, id)
}

func journalEntry(t *testing.T, handler http.Handler, staging uuid.UUID, number int, before, after time.Time) map[string]any {
	t.Helper()
	days := []string{before.UTC().Format(time.DateOnly)}
	if last := after.UTC().Format(time.DateOnly); last != days[0] {
		days = append(days, last)
	}
	for _, day := range days {
		if entry := dayEntry(t, handler, day, staging, number); entry != nil {
			return entry
		}
	}
	t.Fatalf("the journal of %v answers no entry of #%d", days, number)
	return nil
}

func dayEntry(t *testing.T, handler http.Handler, day string, staging uuid.UUID, number int) map[string]any {
	t.Helper()
	for _, entry := range dayEntries(t, handler, day) {
		layers, _ := entry["layers"].([]any)
		if entry["staging"] != staging.String() || len(layers) == 0 {
			continue
		}
		if bottom, _ := layers[0].(map[string]any); bottom["number"] == json.Number(strconv.Itoa(number)) {
			return entry
		}
	}
	return nil
}

func dayEntries(t *testing.T, handler http.Handler, day string) []map[string]any {
	t.Helper()
	return dayEntriesWith(t, handler, day, "")
}

func dayEntriesWith(t *testing.T, handler http.Handler, day, query string) []map[string]any {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/journal?repo="+journalRepo+"&day="+day+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("journal of %s = %d %s", day, response.Code, response.Body.String())
	}
	var answer struct {
		Entries []map[string]any `json:"entries"`
	}
	decoder := json.NewDecoder(bytes.NewReader(response.Body.Bytes()))
	decoder.UseNumber()
	if err := decoder.Decode(&answer); err != nil {
		t.Fatal(err)
	}
	return answer.Entries
}

func entryTime(t *testing.T, entry map[string]any, key string, before, after time.Time) time.Time {
	t.Helper()
	text, ok := entry[key].(string)
	if !ok {
		t.Fatalf("the entry answers %s as %#v, want a time: %v", key, entry[key], entry)
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("the entry's %s %q: %v", key, text, err)
	}
	if at.Before(before) || at.After(after) {
		t.Fatalf("the entry's %s is %s, want a time from %s to %s, around the write", key, at, before, after)
	}
	return at
}

func TestMergeBotJournalAnswersEachRowsID(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice")
	bot := mergebotstore.New(db.Pool)
	staging := landingStaging(t, db)
	before := apitest.DatabaseClock(t, db)
	first, second := intendMerge(t, bot, staging, 5), intendMerge(t, bot, staging, 6)
	after := apitest.DatabaseClock(t, db)
	for number, id := range map[int]int64{5: first, 6: second} {
		entry := journalEntry(t, handler, staging, number, before, after)
		if got := entry["id"]; got != json.Number(strconv.FormatInt(id, 10)) {
			t.Errorf("the entry of #%d answers id %#v, want %d, the id the journal wrote it with: %v", number, got, id, entry)
		}
	}
}

func TestMergeBotJournalAnswersWhenARowsFailureWentOut(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice")
	bot := mergebotstore.New(db.Pool)
	staging := landingStaging(t, db)
	today, earlier := intendMerge(t, bot, staging, 5), intendMerge(t, bot, staging, 6)
	writtenDaysAgo(t, db, earlier)
	before := apitest.DatabaseClock(t, db)
	for number, id := range map[int]int64{5: today, 6: earlier} {
		if err := bot.PostedFailure(t.Context(), id, []mergebot.MergeLayer{{Number: number, Head: fmt.Sprintf("head-%d", number)}}); err != nil {
			t.Fatalf("record #%d's failure posted: %v", number, err)
		}
	}
	after := apitest.DatabaseClock(t, db)
	for _, number := range []int{5, 6} {
		entry := journalEntry(t, handler, staging, number, before, after)
		if entry["action"] != mergebot.MergeFailurePosted {
			t.Fatalf("the entry of #%d is %v, want %s", number, entry["action"], mergebot.MergeFailurePosted)
		}
		entryTime(t, entry, "failure_posted_at", before, after)
	}
}

func TestMergeBotJournalAnswersEachDrainedRowsDrainID(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		owed bool
	}{{name: "with the drain id index built"}, {name: "while the drain id index is owed", owed: true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler, db := testserver.NewTestHandlerWithStore(t)
			owable, err := db.OwableIndexes()
			if err != nil {
				t.Fatalf("read the owable indexes: %v", err)
			}
			var migration string
			for _, index := range owable {
				if index.Schema == "public" && index.Table == "merge_bot_merges" && index.Index == "merge_bot_merges_drain_id" {
					migration = index.Migration
					break
				}
			}
			if migration == "" {
				t.Fatal("merge_bot_merges_drain_id is not in the store's current owable indexes")
			}
			statement, err := fs.ReadFile(store.Migrations(), "migrations/"+migration)
			if err != nil {
				t.Fatalf("read %s: %v", migration, err)
			}
			if _, err := db.Pool.Exec(t.Context(), string(statement)); err != nil {
				t.Fatalf("run %s: %v", migration, err)
			}
			if row.owed {
				apitest.SeedExec(t, db, "drop the drain id index", `drop index merge_bot_merges_drain_id`)
			}
			apitest.SeedPeople(t, db, "alice")
			bot := mergebotstore.New(db.Pool)
			staging := landingStaging(t, db)
			before := apitest.DatabaseClock(t, db)
			intendMerge(t, bot, staging, 5)
			if err := bot.JournalDrained(t.Context(), journalRepo, "rollback-1"); err != nil {
				t.Fatalf("journal the first drain: %v", err)
			}
			reapplied := apitest.DatabaseClock(t, db)
			for _, drain := range []string{"rollback-1", "rollback-2"} {
				if err := bot.JournalDrained(t.Context(), journalRepo, drain); err != nil {
					t.Fatalf("journal the drained row of %s: %v", drain, err)
				}
			}
			if err := bot.JournalDrained(t.Context(), journalRepo, "rollback-1"); err == nil {
				t.Error("the journal accepted a completed drain's id after a different drain")
			}
			after := apitest.DatabaseClock(t, db)
			days := []string{before.UTC().Format(time.DateOnly)}
			if last := after.UTC().Format(time.DateOnly); last != days[0] {
				days = append(days, last)
			}
			var drains []any
			for _, day := range days {
				for _, entry := range dayEntries(t, handler, day) {
					if id, carried := entry["drain_id"]; carried {
						t.Errorf("the journal answers drain_id %#v to a caller that did not ask for it: %v", id, entry)
					}
				}
				for _, entry := range dayEntriesWith(t, handler, day, "&drain_ids=true") {
					id, carried := entry["drain_id"]
					if entry["action"] != mergebot.MergeDrained {
						if carried {
							t.Errorf("the journal answers drain_id %#v on a row that is not drained: %v", id, entry)
						}
						continue
					}
					if id == "rollback-1" {
						entryTime(t, entry, "intended_at", before, reapplied)
					}
					drains = append(drains, id)
				}
			}
			if len(drains) != 2 || drains[0] != "rollback-1" || drains[1] != "rollback-2" {
				t.Fatalf("the journal answers the drained rows' drain ids %v, want [rollback-1 rollback-2]", drains)
			}
		})
	}
}
