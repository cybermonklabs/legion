//go:build testhooks

package issuestate_test

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var roleHolderSetReads = []struct {
	version string
	path    func(issue string) string
}{
	{"v1", func(issue string) string { return "/api/v1/issues/" + issue + "/role-holders" }},
	{"v2", func(issue string) string { return "/api/v2/issues/" + issue + "/role-holder-set" }},
}

func answeredRevision(t *testing.T, what string, response *httptest.ResponseRecorder) int64 {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s, want 200", what, response.Code, response.Body.String())
	}
	answer := apitest.DecodeBody[struct {
		Revision *int64 `json:"revision"`
	}](t, response)
	if answer.Revision == nil {
		t.Fatalf("%s answered %s, which names no revision", what, response.Body.String())
	}
	return *answer.Revision
}

func storedRevisionRow(t *testing.T, database *store.Store, issue string) (int64, bool) {
	t.Helper()
	var revision int64
	err := database.Pool.QueryRow(context.Background(),
		`select revision from issue_role_holder_revisions where issue_key = $1`, issue).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("read the revision row of %s: %v", issue, err)
	}
	return revision, true
}

func execInOneTransaction(t *testing.T, database *store.Store, issue string, statements ...string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction of %q: %v", statements, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement, issue); err != nil {
			t.Fatalf("%s, with $1 %s: %v", strings.TrimSpace(statement), issue, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %q on %s: %v", statements, issue, err)
	}
}

func publishAsTheReleaseBefore(t *testing.T, database *store.Store, issue string, holders []issues.IssueRoleHolderForTest) {
	t.Helper()
	ctx := context.Background()
	roles, sessions := make([]string, len(holders)), make([]string, len(holders))
	for index, holder := range holders {
		roles[index], sessions[index] = holder.Role, holder.Session
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the release before's publication on %s: %v", issue, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`set local legion.role_holders_by_session = 'on'`, nil},
		{`with cleared_sessions as (
			delete from issue_role_session_holders where issue_key = $1
		)
		delete from issue_role_holders where issue_key = $1`, []any{issue}},
		{`with published as (
			insert into issue_role_session_holders (issue_key, role, session, recorded_at)
			select $1::text, u.role, u.session, clock_timestamp() from unnest($2::text[], $3::text[]) as u(role, session)
		)
		insert into issue_role_holders (issue_key, role, session, recorded_at)
		select $1::text, f.role, f.session, clock_timestamp() from unnest($2::text[], $3::text[]) as f(role, session)`, []any{issue, roles, sessions}},
	} {
		if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("the release before's publication on %s: %s: %v", issue, strings.TrimSpace(statement.sql), err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the release before's publication on %s: %v", issue, err)
	}
}

func seedRoleHoldersBeforeTheTriggers(t *testing.T, database *store.Store, issue string, holders []issues.IssueRoleHolderForTest) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed of %s: %v", issue, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local legion.role_holder_revision = 'on'`); err != nil {
		t.Fatalf("mark the seed of %s for the revision triggers: %v", issue, err)
	}
	for _, holder := range holders {
		if _, err := tx.Exec(ctx, `insert into issue_role_holders (issue_key, role, session) values ($1, $2, $3)`,
			issue, holder.Role, holder.Session); err != nil {
			t.Fatalf("seed %s %s on %s: %v", holder.Role, holder.Session, issue, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed of %s: %v", issue, err)
	}
}

func inRoleOrder(holders []issues.IssueRoleHolderForTest) []issues.IssueRoleHolderForTest {
	return slices.SortedFunc(slices.Values(holders), func(a, b issues.IssueRoleHolderForTest) int { return strings.Compare(a.Role, b.Role) })
}

// TestTheRoleHolderRevisionFollowsEveryChangeOfTheSet: the reads of an issue's role-holder
// set, at /api/v1 and at /api/v2, and its PUT answer the set's revision (issue_role_holder_revisions).
// This release's write raises it by one where it changes a pair of the fold it answers, and
// nothing else; the triggers on issue_role_holders and issue_role_session_holders raise it by one
// for every other transaction that changes a pair of either table. A set that no write changed
// reads 0, a set stored before the migration among them. Each other transaction that inserts or
// deletes a pair, or changes a pair's role or session, raises it by one, an update in place, which no
// build writes, included; a change of a by-session pair's claim, works_step or daemon_proven alone
// leaves it. Each /api/v1 publication of the release before this one, which knows no revision,
// deletes and inserts the whole set, so one that moves a row raises the revision by one, also with
// the stored pairs, and the read answers the pairs it stored; its publication of no holder over a
// fold whose copy in issue_role_holders is gone raises it by one too. A republication of the stored
// pairs by this release, a change of daemon_proven and an update that writes each pair as it was
// leave it. A role-holder publication that changes the answered fold where issue_role_holders does
// not move, as after a roll left a session in the by-session set alone, raises it by one too; a
// write of this release that repairs a copy left behind and keeps the answered fold leaves it,
// where the statement that left the copy behind, which changed a pair of issue_role_holders, raised
// it by one. A cleared set keeps its row, and an issue's delete takes the row with it and fails
// nothing. A PUT that names expected_revision stores only at the stored revision: at another it
// answers 409 ROLE_HOLDERS_CHANGED and stores nothing, also with the stored pairs, and of two PUTs
// at once that name one revision and each change the pairs, one stores and the other is refused.
func TestTheRoleHolderRevisionFollowsEveryChangeOfTheSet(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	daemon := rig.Credential(t, apitest.LegionDaemonToken)
	first := []issues.IssueRoleHolderForTest{{Role: "implementer", Session: "ses-implementer-1"}, {Role: "tester", Session: "ses-tester-1"}}
	second := []issues.IssueRoleHolderForTest{{Role: "implementer", Session: "ses-implementer-2"}, {Role: "tester", Session: "ses-tester-1"}}
	third := []issues.IssueRoleHolderForTest{{Role: "reviewer", Session: "ses-reviewer-3"}}
	swapped := []issues.IssueRoleHolderForTest{{Role: "implementer", Session: "ses-tester-1"}, {Role: "tester", Session: "ses-implementer-2"}}

	t.Run("an issue's delete takes its row with it and fails nothing", func(t *testing.T) {
		const issue = apitest.BrokerTestProject + "-9001"
		execInOneTransaction(t, rig.Database, issue,
			`insert into issues (key, project_key, number, title, created_by, rank)
			 values ($1, split_part($1, '-', 1), 9001, 'An issue to delete', '{"kind":"user","id":"alice"}', 'U9001')`)
		execInOneTransaction(t, rig.Database, issue, `insert into issue_role_holders (issue_key, role, session) values ($1, 'tester', 'ses-deleted')`)
		if revision, held := storedRevisionRow(t, rig.Database, issue); !held || revision != 1 {
			t.Fatalf("%s's revision row reads %d (held %t) after the insert of its first pair, want 1", issue, revision, held)
		}
		execInOneTransaction(t, rig.Database, issue, `delete from issues where key = $1`)
		if revision, held := storedRevisionRow(t, rig.Database, issue); held {
			t.Errorf("the deleted issue %s keeps its revision row at %d", issue, revision)
		}
		if stored := apitest.ReadStoredRoleHolders(t, rig.Database, issue); len(stored) != 0 {
			t.Errorf("the deleted issue %s keeps the pairs %+v", issue, stored)
		}
	})

	for _, route := range roleHolderSetReads {
		t.Run(route.version, func(t *testing.T) {
			put := func(t *testing.T, credential apitest.LegionCredential, issue string, holders []issues.IssueRoleHolderForTest, expected ...int64) *httptest.ResponseRecorder {
				t.Helper()
				body := map[string]any{"holders": holders}
				if len(expected) > 0 {
					body["expected_revision"] = expected[0]
				}
				return credential.Send(t, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-set", body)
			}
			read := func(t *testing.T, issue string) (int64, []issues.IssueRoleHolderForTest) {
				t.Helper()
				response := rig.AsPerson(t, http.MethodGet, route.path(issue), nil)
				revision := answeredRevision(t, "the read of "+issue, response)
				return revision, sortedPairs(apitest.DecodeBody[issues.IssueRoleHoldersForTest](t, response).Holders)
			}
			stores := func(t *testing.T, credential apitest.LegionCredential, issue string, holders []issues.IssueRoleHolderForTest, expected ...int64) int64 {
				t.Helper()
				what := fmt.Sprintf("the PUT of %v on %s", holders, issue)
				if len(expected) > 0 {
					what += fmt.Sprintf(" at expected_revision %d", expected[0])
				}
				revision := answeredRevision(t, what, put(t, credential, issue, holders, expected...))
				read, pairs := read(t, issue)
				if read != revision {
					t.Errorf("%s answered revision %d, and a read of the set answers %d", what, revision, read)
				}
				if want := inRoleOrder(holders); !slices.Equal(pairs, want) {
					t.Errorf("%s answered 200, and the issue stores %v, want %v", what, pairs, want)
				}
				return revision
			}
			requireRevision := func(t *testing.T, issue string, want int64, after string) {
				t.Helper()
				if got, _ := read(t, issue); got != want {
					t.Errorf("after %s, %s reads revision %d, want %d", after, issue, got, want)
				}
			}

			t.Run("a set never written reads 0", func(t *testing.T) {
				issue := rig.Issue(t, nil, "", "")
				if revision, pairs := read(t, issue); revision != 0 || len(pairs) != 0 {
					t.Errorf("a new issue reads revision %d with %v, want 0 with no pair", revision, pairs)
				}
				if revision, held := storedRevisionRow(t, rig.Database, issue); held {
					t.Errorf("a new issue holds a revision row at %d, want none before a write changes its set", revision)
				}
			})

			t.Run("each replacement moves it by one and answers the revision a read gives", func(t *testing.T) {
				issue := rig.Issue(t, nil, "", "")
				for want, holders := range [][]issues.IssueRoleHolderForTest{first, second, swapped} {
					if revision := stores(t, daemon, issue, holders); revision != int64(want+1) {
						t.Errorf("replacement %d, of %v, answered revision %d, want %d", want+1, holders, revision, want+1)
					}
				}
			})

			t.Run("a republication of the stored pairs and a change of daemon_proven leave it", func(t *testing.T) {
				issue := rig.Issue(t, nil, "", "")
				revision := stores(t, daemon, issue, first)
				reordered := slices.Clone(first)
				slices.Reverse(reordered)
				if again := stores(t, daemon, issue, reordered); again != revision {
					t.Errorf("the stored pairs again, in another order, answered revision %d, want %d", again, revision)
				}
				// Main's case, from pairs stored without proof, as a publication before this rule
				// stored them: the change of daemon_proven alone in the holders by session leaves the
				// revision, and the daemon's republication of the same pairs records its proof and
				// leaves it too.
				execInOneTransaction(t, rig.Database, issue, `update issue_role_session_holders set daemon_proven = false where issue_key = $1`)
				requireRevision(t, issue, revision, "an update of daemon_proven alone in the holders by session")
				if republished := stores(t, daemon, issue, first); republished != revision {
					t.Errorf("the stored pairs again on the daemon's own token, over pairs stored without proof, answered revision %d, want %d", republished, revision)
				}
				if unproven := apitest.CountRows(t, rig.Database, `select count(*) from issue_role_session_holders where issue_key = $1 and not daemon_proven`, issue); unproven != 0 {
					t.Errorf("after the daemon's republication %d holders by session hold no proof, want none: the republication records it", unproven)
				}
				testserver.RequireStoredRoleHolders(t, apitest.ReadStoredRoleHolders(t, rig.Database, issue), first)
				execInOneTransaction(t, rig.Database, issue, `update issue_role_holders set daemon_proven = not daemon_proven where issue_key = $1`)
				requireRevision(t, issue, revision, "an update of daemon_proven alone in the per-role fold")
			})

			t.Run("an update that writes each pair as it was leaves it, and a PUT naming the revision read before it stores", func(t *testing.T) {
				issue := rig.Issue(t, nil, "", "")
				revision := stores(t, daemon, issue, first)
				execInOneTransaction(t, rig.Database, issue, `update issue_role_holders set session = session, role = role where issue_key = $1`)
				requireRevision(t, issue, revision, "an update that sets each pair to itself")
				if next := stores(t, daemon, issue, second, revision); next != revision+1 {
					t.Errorf("the PUT naming revision %d answered revision %d, want %d", revision, next, revision+1)
				}
			})

			t.Run("each /api/v1 publication of the release before this one, which names no revision, moves it by one and is read back", func(t *testing.T) {
				issue := rig.Issue(t, nil, "", "")
				revision := stores(t, daemon, issue, first)
				for step, publication := range []struct {
					what    string
					holders []issues.IssueRoleHolderForTest
				}{
					{"a change of the implementer's session", second},
					{"a republication of the same pairs, which it deletes and inserts again", second},
				} {
					publishAsTheReleaseBefore(t, rig.Database, issue, publication.holders)
					want := revision + int64(step) + 1
					if got, pairs := read(t, issue); got != want || !slices.Equal(pairs, inRoleOrder(publication.holders)) {
						t.Errorf("after the release before's %s, %s reads revision %d with %v, want %d with %v",
							publication.what, issue, got, pairs, want, inRoleOrder(publication.holders))
					}
				}
			})

			t.Run("an update in place of a pair's session or role, which no build writes, raises the stored revision by one", func(t *testing.T) {
				issue := rig.Issue(t, nil, "", "")
				revision := stores(t, daemon, issue, first)
				for step, statement := range []string{
					`update issue_role_holders set session = 'ses-raw' where issue_key = $1 and role = 'tester'`,
					`update issue_role_holders set role = 'reviewer' where issue_key = $1 and role = 'tester'`,
				} {
					execInOneTransaction(t, rig.Database, issue, statement)
					if row, held := storedRevisionRow(t, rig.Database, issue); !held || row != revision+int64(step)+1 {
						t.Errorf("after %s, %s's revision row reads %d (held %t), want %d", statement, issue, row, held, revision+int64(step)+1)
					}
				}
			})

			t.Run("a clear and a repopulation of a surviving issue move it twice, and the issue keeps its row", func(t *testing.T) {
				issue := rig.Issue(t, nil, "", "")
				revision := stores(t, daemon, issue, first)
				cleared := stores(t, daemon, issue, []issues.IssueRoleHolderForTest{})
				if cleared != revision+1 {
					t.Errorf("the clear answered revision %d, want %d", cleared, revision+1)
				}
				if row, held := storedRevisionRow(t, rig.Database, issue); !held || row != cleared {
					t.Errorf("the cleared issue's revision row reads %d (held %t), want %d", row, held, cleared)
				}
				if again := stores(t, daemon, issue, first); again != revision+2 {
					t.Errorf("the repopulation answered revision %d, want %d", again, revision+2)
				}
			})

			t.Run("a write that changes the answered fold where its stored copy does not move raises it by one", func(t *testing.T) {
				issue := rig.Issue(t, nil, "", "")
				execInOneTransaction(t, rig.Database, issue, `
					insert into issue_role_session_holders (issue_key, role, session, claim, works_step, recorded_at)
					values ($1, 'tester', 'ses-o', '', false, now())`)
				revision, pairs := read(t, issue)
				if want := []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-o"}}; !slices.Equal(pairs, want) {
					t.Fatalf("the drifted set reads %v, want %v", pairs, want)
				}
				if cleared := stores(t, daemon, issue, []issues.IssueRoleHolderForTest{}, revision); cleared != revision+1 {
					t.Errorf("the PUT of no holder over the drifted fold answered revision %d, want %d", cleared, revision+1)
				}
				apitest.RequireRefused(t, put(t, daemon, issue, first, revision), http.StatusConflict, "ROLE_HOLDERS_CHANGED")
				requireRevision(t, issue, revision+1, "the refused PUT at the drifted fold's revision")
			})

			t.Run("an unmarked write of the stored copy raises it by one, and a repair of that copy that keeps the answered fold leaves it", func(t *testing.T) {
				issue := rig.Issue(t, nil, "", "")
				revision := stores(t, daemon, issue, first)
				execInOneTransaction(t, rig.Database, issue,
					`select pg_catalog.set_config('legion.role_holders_by_session', 'on', true), $1::text`,
					`delete from issue_role_holders where issue_key = $1 and role = 'tester'`)
				requireRevision(t, issue, revision+1, "the unmarked delete of the copy's tester")
				if _, pairs := read(t, issue); !slices.Equal(pairs, inRoleOrder(first)) {
					t.Fatalf("the answered fold after the copy's drift reads %v, want %v", pairs, first)
				}
				if repaired := stores(t, daemon, issue, first, revision+1); repaired != revision+1 {
					t.Errorf("the PUT of the answered fold over the drifted copy answered revision %d, want %d", repaired, revision+1)
				}
				testserver.RequireStoredRoleHolders(t, apitest.ReadStoredRoleHolders(t, rig.Database, issue), first)
				requireRevision(t, issue, revision+1, "the repair of the copy")
				if next := stores(t, daemon, issue, second, revision+1); next != revision+2 {
					t.Errorf("the PUT that changes a pair after the repair answered revision %d, want %d", next, revision+2)
				}
			})

			t.Run("the release before's publication of no holder over a fold whose copy is gone raises it by one", func(t *testing.T) {
				issue := rig.Issue(t, nil, "", "")
				execInOneTransaction(t, rig.Database, issue, `
					insert into issue_role_session_holders (issue_key, role, session, claim, works_step, recorded_at)
					values ($1, 'tester', 'ses-o', '', false, now())`)
				revision, _ := read(t, issue)
				publishAsTheReleaseBefore(t, rig.Database, issue, []issues.IssueRoleHolderForTest{})
				if cleared, pairs := read(t, issue); cleared != revision+1 || len(pairs) != 0 {
					t.Errorf("after the release before's publication of no holder, %s reads revision %d with %v, want %d with none", issue, cleared, pairs, revision+1)
				}
				apitest.RequireRefused(t, put(t, daemon, issue, first, revision), http.StatusConflict, "ROLE_HOLDERS_CHANGED")
			})

			t.Run("a change of a claim, of works_step or of daemon_proven alone in the by-session set leaves it", func(t *testing.T) {
				issue := rig.Issue(t, nil, "", "")
				revision := stores(t, daemon, issue, first)
				for _, statement := range []string{
					`update issue_role_session_holders set claim = 'claim-of-another', works_step = true where issue_key = $1`,
					`update issue_role_session_holders set claim = '', works_step = false where issue_key = $1`,
					`update issue_role_session_holders set daemon_proven = not daemon_proven where issue_key = $1`,
					`update issue_role_session_holders set role = role, session = session where issue_key = $1`,
				} {
					execInOneTransaction(t, rig.Database, issue, statement)
					requireRevision(t, issue, revision, statement)
				}
			})

			t.Run("a set stored before the migration reads 0", func(t *testing.T) {
				issue := rig.Issue(t, nil, "", "")
				seedRoleHoldersBeforeTheTriggers(t, rig.Database, issue, first)
				if revision, pairs := read(t, issue); revision != 0 || !slices.Equal(pairs, inRoleOrder(first)) {
					t.Errorf("a set stored before the migration reads revision %d with %v, want 0 with %v", revision, pairs, first)
				}
				if again := stores(t, daemon, issue, first); again != 0 {
					t.Errorf("the set stored before the migration, published again, answered revision %d, want 0", again)
				}
				if next := stores(t, daemon, issue, second, 0); next != 1 {
					t.Errorf("the PUT naming revision 0 answered revision %d, want 1", next)
				}
			})

			t.Run("a PUT naming another revision than the stored one answers 409 ROLE_HOLDERS_CHANGED and stores nothing", func(t *testing.T) {
				issue := rig.Issue(t, nil, "", "")
				stores(t, daemon, issue, first)
				revision := stores(t, daemon, issue, second, 1)
				if revision != 2 {
					t.Fatalf("the PUT naming the stored revision 1 answered revision %d, want 2", revision)
				}
				before := apitest.ReadStoredRoleHolders(t, rig.Database, issue)
				sequence := apitest.IssueLastSeq(t, rig.Database, issue)
				reordered := slices.Clone(second)
				slices.Reverse(reordered)
				for _, attempt := range []struct {
					name     string
					holders  []issues.IssueRoleHolderForTest
					expected int64
				}{
					{"other pairs at an older revision", first, revision - 1},
					{"the stored pairs at an older revision", second, revision - 1},
					{"the stored pairs in another order at an older revision", reordered, revision - 1},
					{"the stored pairs at a revision the set never had", second, revision + 1},
					{"other pairs at revision 0", third, 0},
				} {
					t.Run(attempt.name, func(t *testing.T) {
						apitest.RequireRefused(t, put(t, daemon, issue, attempt.holders, attempt.expected), http.StatusConflict, "ROLE_HOLDERS_CHANGED")
					})
				}
				if after := apitest.ReadStoredRoleHolders(t, rig.Database, issue); !sameStoredRoleHolders(after, before) {
					t.Errorf("the refused PUTs left %+v, want the set as it was: %+v", after, before)
				}
				requireRevision(t, issue, revision, "the refused PUTs")
				if after := apitest.IssueLastSeq(t, rig.Database, issue); after != sequence {
					t.Errorf("the refused PUTs moved %s's sequence from %d to %d, want no event", issue, sequence, after)
				}
			})

			t.Run("a negative expected_revision is 400 INVALID_ROLE_HOLDER", func(t *testing.T) {
				issue := rig.Issue(t, nil, "", "")
				revision := stores(t, daemon, issue, first)
				apitest.RequireRefused(t, put(t, daemon, issue, second, -1), http.StatusBadRequest, "INVALID_ROLE_HOLDER")
				if stored, pairs := read(t, issue); stored != revision || !slices.Equal(pairs, inRoleOrder(first)) {
					t.Errorf("after the refusal %s reads revision %d with %v, want %d with %v", issue, stored, pairs, revision, first)
				}
			})

			t.Run("of two PUTs at once that name one revision and each change the pairs, one stores and the other answers 409 ROLE_HOLDERS_CHANGED", func(t *testing.T) {
				issue := rig.Issue(t, nil, "", "")
				revision := stores(t, daemon, issue, first)
				apitest.AwaitNoSettlementOwed(t, rig.Database)
				ctx := context.Background()
				holding, err := rig.Database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the transaction that holds the issue's owner lock: %v", err)
				}
				defer func() { _ = holding.Rollback(ctx) }()
				if err := store.LockOwner(ctx, holding, store.IssueOwner(issue)); err != nil {
					t.Fatalf("take the issue's owner lock: %v", err)
				}
				sets := [][]issues.IssueRoleHolderForTest{second, third}
				answers := make([]*httptest.ResponseRecorder, len(sets))
				var done sync.WaitGroup
				for index, set := range sets {
					done.Add(1)
					go func() {
						defer done.Done()
						answers[index] = put(t, daemon, issue, set, revision)
					}()
				}
				type places struct{ AtLock, InMemory int }
				testwait.Until(t, "one PUT to wait for the issue's owner lock in Postgres, and the other behind it in memory", func() (places, bool) {
					atLock, err := storetest.LockWaiters(testwait.ReadingContext(t), holding)
					if err != nil {
						t.Fatalf("read who waits for the issue's owner lock: %v", err)
					}
					waiting := places{atLock, rig.Database.Pool.WritersInMemoryForTest()}
					return waiting, waiting == places{1, 1}
				})
				if err := holding.Rollback(ctx); err != nil {
					t.Fatalf("let the issue's owner lock go: %v", err)
				}
				done.Wait()
				stored := -1
				for index, answer := range answers {
					if answer.Code == http.StatusOK {
						if stored >= 0 {
							t.Fatalf("both PUTs naming revision %d stored: %s and %s", revision, answers[stored].Body.String(), answer.Body.String())
						}
						stored = index
						continue
					}
					apitest.RequireRefused(t, answer, http.StatusConflict, "ROLE_HOLDERS_CHANGED")
				}
				if stored < 0 {
					t.Fatalf("neither PUT naming revision %d stored: %s and %s", revision, answers[0].Body.String(), answers[1].Body.String())
				}
				if read, pairs := read(t, issue); read != revision+1 || !slices.Equal(pairs, inRoleOrder(sets[stored])) {
					t.Errorf("after the two PUTs %s reads revision %d with %v, want %d with %v, the set of the one that stored",
						issue, read, pairs, revision+1, sets[stored])
				}
			})
		})
	}
}
