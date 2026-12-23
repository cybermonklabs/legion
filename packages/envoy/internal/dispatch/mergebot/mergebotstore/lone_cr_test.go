package mergebotstore_test

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// loneCRText is a form of free text that a store converts, GitHub's text a reason can hold or a
// build's log line, and the text a store keeps of it.
type loneCRText struct {
	name, text, stored string
}

// loneCRTexts are the forms of free text a reason or a log line can hold: each lone carriage
// return is stored as a line feed, one that the 512-rune cut of an answer's body
// (githubapp.StatusText) splits from its line feed among them, and every other form as given.
func loneCRTexts() []loneCRText {
	body := strings.Repeat("a", 511) + "\r\nb"
	return []loneCRText{
		{"interior lone CR", "Required status check \"pr-title\"\ris failing.", "Required status check \"pr-title\"\nis failing."},
		{"lone CR among CRLF and LF", "Required status check \"pr-title\"\r\nis failing.\rRead its run.\n", "Required status check \"pr-title\"\r\nis failing.\nRead its run.\n"},
		{"CRLF split by the cut", githubapp.StatusText(http.StatusMethodNotAllowed, body), "status 405: " + strings.Repeat("a", 511) + "\n… (514 bytes)"},
		{"ordinary", `Required status check "pr-title" is failing.`, `Required status check "pr-title" is failing.`},
		{"LF", "Required status check \"pr-title\"\nis failing.", "Required status check \"pr-title\"\nis failing."},
		{"CRLF", "Required status check \"pr-title\"\r\nis failing.", "Required status check \"pr-title\"\r\nis failing."},
		{"mixed LF and CRLF", "Required status check \"pr-title\"\r\nis failing.\nRead its run.", "Required status check \"pr-title\"\r\nis failing.\nRead its run."},
		{"literal backslash r", `Required status check "pr-title"\ris failing.`, `Required status check "pr-title"\ris failing.`},
	}
}

// landingStaging is a staging land started on repo, in flight.
func landingStaging(t *testing.T, s *mergebotstore.Store, repo string) mergebot.Staging {
	t.Helper()
	g := mergebot.Staging{Repo: repo, ID: newID(t), Group: newID(t), BaseSHA: "base", Members: []mergebot.Member{{Number: 1, Head: "head-1"}}, StartedMode: mergebot.ModeLand}
	if ok, err := s.StartStaging(t.Context(), g, nil); !ok || err != nil {
		t.Fatalf("StartStaging = %v, %v", ok, err)
	}
	return g
}

// stagingText is the column of g's row, "" where it is null.
func stagingText(t *testing.T, p *store.Pool, g mergebot.Staging, column string) string {
	t.Helper()
	var text string
	if err := p.QueryRow(t.Context(), `select coalesce(`+column+`,'') from merge_bot_stagings where repo=$1 and id=$2`, g.Repo, g.ID).Scan(&text); err != nil {
		t.Fatal(err)
	}
	return text
}

// DiscardStaging stores its reason, which can hold GitHub's text, with each lone carriage return a
// line feed, and every other form of the text as given.
func TestDiscardStagingStoresEachLoneCRAsALineFeed(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	for i, text := range loneCRTexts() {
		t.Run(text.name, func(t *testing.T) {
			g := landingStaging(t, s, fmt.Sprintf("acme/discard-%d", i))
			if ok, err := s.DiscardStaging(t.Context(), g.Repo, g.ID, text.text); !ok || err != nil {
				t.Fatalf("DiscardStaging = %v, %v", ok, err)
			}
			if got := stagingText(t, p, g, "discard_reason"); got != text.stored {
				t.Errorf("discard_reason = %q, want %q", got, text.stored)
			}
		})
	}
}

// FailLanding records a landing's failure once. A failure stored earlier with a lone carriage
// return, and the discard stored with it, stay byte for byte through a second failure.
func TestFailLandingKeepsAFailureStoredEarlierByteForByte(t *testing.T) {
	t.Parallel()
	s, p, g := stagingFixture(t)
	const earlier = "GitHub refused the merge of #1: status 405: Required status check \"pr-title\"\ris failing."
	if _, err := p.Exec(t.Context(), `update merge_bot_stagings set landing_failure=$3,discarded_at=now(),discard_reason=$3 where repo=$1 and id=$2`, g.Repo, g.ID, earlier); err != nil {
		t.Fatal(err)
	}
	if err := s.FailLanding(t.Context(), g.Repo, g.ID, "GitHub refused the merge of #2: Pull Request\ris not mergeable"); err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{"landing_failure", "discard_reason"} {
		if got := stagingText(t, p, g, column); got != earlier {
			t.Errorf("%s = %q, want %q as stored", column, got, earlier)
		}
	}
}

// refusalRow is what a journal row records of its refusal; at is zero where refused_at is null.
type refusalRow struct {
	reason, kind string
	at           time.Time
}

func (r refusalRow) same(o refusalRow) bool {
	return r.reason == o.reason && r.kind == o.kind && r.at.Equal(o.at)
}

func (r refusalRow) String() string {
	at := "null"
	if !r.at.IsZero() {
		at = r.at.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("{reason %q, kind %q, refused_at %s}", r.reason, r.kind, at)
}

func refusalOf(t *testing.T, p *store.Pool, id int64) refusalRow {
	t.Helper()
	var r refusalRow
	var at *time.Time
	if err := p.QueryRow(t.Context(), `select refused_reason,refused_kind,refused_at from merge_bot_merges where id=$1`, id).Scan(&r.reason, &r.kind, &at); err != nil {
		t.Fatal(err)
	}
	if at != nil {
		r.at = *at
	}
	return r
}

// The merge journal's migrations around a refusal stored before the kind: the one that makes the
// journal, and the one that gives each row its refusal's kind, read from the words of a reason
// stored before it.
const (
	mergeBotMergesVersion   = 20261218172426
	mergeBotRefusalsVersion = 20261221010251
)

// refusalWords are the words each kind's writer puts before its refusal's reason, from which the
// kind migration reads the kind of a row refused before it: GitHub's refusal of the merge call as
// GitHub worded it, GitHub's failure of a stack merge, and a merge that is none of the bot's.
var refusalWords = map[string]string{
	mergebot.RefusedByGitHub:         "",
	mergebot.RefusedStackMergeFailed: "GitHub failed the stack merge of #3: ",
	mergebot.RefusedMergedOutside:    "merged outside the landing: ",
}

// openBeforeRefusals is a store on a database of the test's own as the release before the kind
// left it: migrated through the last migration before mergeBotRefusalsVersion, which comes after
// mergeBotMergesVersion.
func openBeforeRefusals(t *testing.T) *store.Store {
	t.Helper()
	db := storetest.OpenFrom(t, "mergebotstore-before-merge-bot-refusals", func(databaseURL string) error {
		entries, err := fs.ReadDir(store.Migrations(), "migrations")
		if err != nil {
			return err
		}
		before := 0
		for _, entry := range entries {
			digits, _, _ := strings.Cut(entry.Name(), "_")
			if version, err := strconv.Atoi(digits); err == nil && version < mergeBotRefusalsVersion && version > before {
				before = version
			}
		}
		if before < mergeBotMergesVersion {
			return fmt.Errorf("the last migration before %d is %d, not one at or after %d", mergeBotRefusalsVersion, before, mergeBotMergesVersion)
		}
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return err
		}
		defer database.Pool.Close()
		return database.MigrateThrough(ctx, before)
	})
	return db
}

// RefuseMerge stores the reason of a refusal of each kind, which can hold GitHub's text, with each
// lone carriage return a line feed, and every other form of the reason as given. Its guard reads a
// stored reason with each lone carriage return a line feed too, so a reason stored raw before that
// conversion takes a retry of the same refusal, which RefuseMerge converts: the row then holds the
// converted reason and the kind, and keeps refused_at, null where the earlier release left none.
// The reason was stored by a release before the kind, between the journal's migration and the
// kind's, which then sets that row's kind from its words alone and keeps the reason as stored; by
// that release after the kind's migration ran (refused_kind empty, refused_at null); or by a release
// with the kind. A reason that differs from the stored one only in a lone carriage return against
// a line feed is the same refusal. A second retry takes the row again and changes nothing; another
// reason, or another kind over the kinded row, takes none. RefuseMerge answers nil only where its
// update took one row.
//
// Each call is recorded, beside the rows, in identifier_tree_refuse_merge_calls: its row, the
// refusal the test stored on that row, the call's kind and reason, and its answer. The tree
// comparison of this test's run on B with its run on H judges a difference between two rows by
// the calls that left them (cmd/dispatch's identifierTreeRefusalGuard). Every call runs before the
// checks of its row, so a run on a tree whose guard answers otherwise makes the same calls. The
// rows seeded before the kind's migration are kept, as the migrations left them and before any
// retry, in identifier_tree_refuse_merge_seeds, which the comparison compares value by value.
func TestRefuseMergeStoresEachLoneCRAsALineFeedAndTakesARetryOfAReasonStoredRaw(t *testing.T) {
	t.Parallel()
	db := openBeforeRefusals(t)
	p := db.Pool
	var version int
	if err := p.QueryRow(t.Context(), `select coalesce(max(version),0)::bigint from schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version < mergeBotMergesVersion || version >= mergeBotRefusalsVersion {
		t.Fatalf("the seed's database is at migration %d, not between %d and %d", version, mergeBotMergesVersion, mergeBotRefusalsVersion)
	}
	earlier := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	number := 0
	journalRow := func(t *testing.T, stored refusalRow, kinded bool) int64 {
		t.Helper()
		number++
		layers := fmt.Sprintf(`[{"number":%d,"head":"head-%d","commit":""}]`, number, number)
		var id int64
		if !kinded {
			if err := p.QueryRow(t.Context(), `insert into merge_bot_merges(repo,action,layers,refused_reason,intended_at) values('acme/widgets','success_posted',$1::jsonb,$2,$3) returning id`,
				layers, stored.reason, earlier).Scan(&id); err != nil {
				t.Fatal(err)
			}
			return id
		}
		var at any
		if !stored.at.IsZero() {
			at = stored.at
		}
		if err := p.QueryRow(t.Context(), `insert into merge_bot_merges(repo,action,layers,refused_kind,refused_reason,refused_at,intended_at) values('acme/widgets','success_posted',$1::jsonb,$2,$3,$4,$5) returning id`,
			layers, stored.kind, stored.reason, at, earlier).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	type retryRow struct{ kind, form, seed, retry string }
	beforeKind := map[retryRow]int64{}
	for _, kind := range mergebot.RefusalKinds {
		for _, text := range loneCRTexts() {
			for _, seed := range []struct{ name, reason string }{{"raw", refusalWords[kind] + text.text}, {"converted", refusalWords[kind] + text.stored}} {
				for _, retry := range []string{"as given", "converted"} {
					beforeKind[retryRow{kind, text.name, seed.name, retry}] = journalRow(t, refusalRow{reason: seed.reason}, false)
				}
			}
		}
	}
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exec(t.Context(), `create table identifier_tree_refuse_merge_seeds (
		id bigint primary key references merge_bot_merges(id),
		refused_kind text not null, refused_reason text not null, refused_at timestamptz, layers jsonb not null)`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exec(t.Context(), `insert into identifier_tree_refuse_merge_seeds select id,refused_kind,refused_reason,refused_at,layers from merge_bot_merges`); err != nil {
		t.Fatal(err)
	}
	// The run window of the tree comparison's dump opens after the migrations and the rows stored
	// before the kind's migration, so each time they wrote lies before it; every row the test stores
	// takes its times from the test, so only the refusals mint times in the window.
	storetest.DumpDatabaseOnCleanup(t, p)
	if _, err := p.Exec(t.Context(), `create table identifier_tree_refuse_merge_calls (
		call bigint generated always as identity primary key,
		merge_id bigint not null references merge_bot_merges(id),
		stored_reason text not null, stored_kind text not null, kind text not null, reason text not null, answer text not null)`); err != nil {
		t.Fatal(err)
	}
	s := mergebotstore.New(p)
	refuse := func(t *testing.T, id int64, stored refusalRow, kind, reason string) error {
		t.Helper()
		err := s.RefuseMerge(t.Context(), id, kind, reason)
		answer := ""
		if err != nil {
			answer = err.Error()
		}
		if _, recordErr := p.Exec(t.Context(), `insert into identifier_tree_refuse_merge_calls(merge_id,stored_reason,stored_kind,kind,reason,answer) values($1,$2,$3,$4,$5,$6)`,
			id, stored.reason, stored.kind, kind, reason, answer); recordErr != nil {
			t.Fatal(recordErr)
		}
		return err
	}
	for k, kind := range mergebot.RefusalKinds {
		other := mergebot.RefusalKinds[(k+1)%len(mergebot.RefusalKinds)]
		t.Run(kind, func(t *testing.T) {
			for _, form := range loneCRTexts() {
				text := loneCRText{form.name, refusalWords[kind] + form.text, refusalWords[kind] + form.stored}
				t.Run(text.name, func(t *testing.T) {
					t.Run("first refusal", func(t *testing.T) {
						id := journalRow(t, refusalRow{}, true)
						if err := refuse(t, id, refusalRow{}, kind, text.text); err != nil {
							t.Errorf("RefuseMerge(%s, %q) = %v; want it recorded", kind, text.text, err)
						}
						if got := refusalOf(t, p, id); got.reason != text.stored || got.kind != kind || got.at.IsZero() {
							t.Errorf("the row records %v, want reason %q, kind %s and a time", got, text.stored, kind)
						}
					})
					for _, seed := range []struct {
						name, before string
						stored       refusalRow
					}{
						{"stored raw before the kind's migration", "raw", refusalRow{text.text, kind, time.Time{}}},
						{"stored converted before the kind's migration", "converted", refusalRow{text.stored, kind, time.Time{}}},
						{"stored raw before the kind", "", refusalRow{text.text, "", time.Time{}}},
						{"stored raw with the kind", "", refusalRow{text.text, kind, earlier}},
						{"stored converted before the kind", "", refusalRow{text.stored, "", time.Time{}}},
						{"stored converted with the kind", "", refusalRow{text.stored, kind, earlier}},
					} {
						for _, retry := range []struct{ name, reason string }{{"as given", text.text}, {"converted", text.stored}} {
							t.Run("retry "+retry.name+" over a reason "+seed.name, func(t *testing.T) {
								var id int64
								if seed.before != "" {
									id = beforeKind[retryRow{kind, form.name, seed.before, retry.name}]
									if got := refusalOf(t, p, id); !got.same(seed.stored) {
										t.Errorf("after the kind's migration the row records %v, want %v: its reason as stored and the kind its words name", got, seed.stored)
									}
								} else {
									id = journalRow(t, seed.stored, true)
								}
								want := refusalRow{text.stored, kind, seed.stored.at}
								var retried [2]error
								var afterRetry [2]refusalRow
								for i := range retried {
									retried[i] = refuse(t, id, seed.stored, kind, retry.reason)
									afterRetry[i] = refusalOf(t, p, id)
								}
								refusedCalls := []struct{ kind, reason string }{{kind, "status 405: Pull Request is not mergeable"}, {other, retry.reason}}
								refused := make([]error, len(refusedCalls))
								for i, call := range refusedCalls {
									refused[i] = refuse(t, id, seed.stored, call.kind, call.reason)
								}
								final := refusalOf(t, p, id)
								for i, err := range retried {
									if err != nil {
										t.Errorf("retry %d: RefuseMerge(%s, %q) over %v = %v; want it recorded", i+1, kind, retry.reason, seed.stored, err)
									} else if !afterRetry[i].same(want) {
										t.Errorf("after retry %d of %q over %v the row records %v, want %v", i+1, retry.reason, seed.stored, afterRetry[i], want)
									}
								}
								for i, call := range refusedCalls {
									if refused[i] == nil {
										t.Errorf("RefuseMerge(%s, %q) was recorded over %v", call.kind, call.reason, want)
									}
								}
								if !final.same(want) {
									t.Errorf("after the refused refusals the row records %v, want %v", final, want)
								}
							})
						}
					}
				})
			}
		})
	}
}

// EndStaging stores each departure's test as the staging gave it: a failed target, cancelled works
// or a conflict's file paths, each an exact copy of a name, so a lone carriage return in a
// conflicting path stays one.
func TestEndStagingStoresAConflictingPathByteForByte(t *testing.T) {
	t.Parallel()
	s, p, g := stagingFixture(t)
	const files = "pkg/a\rb.go, pkg/c.go"
	left := []mergebot.StagingLeft{{Repo: g.Repo, Staging: g.ID, Number: 1, Head: "head-1", Reason: mergebot.LeftConflict, Test: files}}
	if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 0, 0, mergebot.StagingConflict, left, nil, mergebot.ModeLand); !ok || err != nil {
		t.Fatalf("EndStaging = %v, %v", ok, err)
	}
	var test string
	if err := p.QueryRow(t.Context(), `select test from merge_bot_staging_left where repo=$1 and staging=$2 and number=1`, g.Repo, g.ID).Scan(&test); err != nil {
		t.Fatal(err)
	}
	if test != files {
		t.Errorf("merge_bot_staging_left.test = %q, want %q as given", test, files)
	}
}

// departureLog is the log line of g's departure of #1 as merge_bot_staging_left stores it, and as
// UntoldLeft reads it back for R8's comment.
func departureLog(t *testing.T, s *mergebotstore.Store, p *store.Pool, g mergebot.Staging) (stored, untold string) {
	t.Helper()
	if err := p.QueryRow(t.Context(), `select log from merge_bot_staging_left where repo=$1 and staging=$2 and number=1`, g.Repo, g.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	left, err := s.UntoldLeft(t.Context(), g.Repo, 10)
	if err != nil || len(left) != 1 {
		t.Fatalf("UntoldLeft = %+v, %v; want the one departure", left, err)
	}
	return stored, left[0].Log
}

// logLineTexts are the forms of a failed build's log line that a departure can carry, each with the
// text a store keeps of it: loneCRTexts' forms, and a line whose 500-byte cut (bazel-cache's
// logLine, which trims a line before it cuts it) ends in a lone carriage return.
func logLineTexts() []loneCRText {
	cut := strings.Repeat("a", 499)
	return append(loneCRTexts(), loneCRText{"lone CR at the end of the cut", cut + "\r", cut + "\n"})
}

// RecordLandingDeparture stores a departure's log line, a build's free text, with each lone
// carriage return a line feed, and every other form of the line as given, as EndStaging stores the
// log line of a member that leaves a staging on its own failure. The landing's own departure
// carries no log line, so the test calls the write itself.
func TestRecordLandingDepartureStoresEachLoneCRInItsLogLineAsALineFeed(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	for i, text := range logLineTexts() {
		t.Run(text.name, func(t *testing.T) {
			g := landingStaging(t, s, fmt.Sprintf("acme/landing-log-%d", i))
			left := mergebot.StagingLeft{Repo: g.Repo, Staging: g.ID, Number: 1, Head: "head-1", Reason: mergebot.LeftOwnFailure, Run: 100, Test: "//pkg:x_test", Log: text.text}
			if err := s.RecordLandingDeparture(t.Context(), left); err != nil {
				t.Fatal(err)
			}
			if stored, untold := departureLog(t, s, p, g); stored != text.stored || untold != text.stored {
				t.Errorf("log = %q, UntoldLeft's Log = %q; want %q", stored, untold, text.stored)
			}
		})
	}
}
