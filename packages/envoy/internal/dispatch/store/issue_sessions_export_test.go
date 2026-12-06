package store

import (
	"context"
	"fmt"
	"testing"
	"time"
)

type issueSessionKey struct {
	issue   string
	session string
}

// Exported test-only aliases and helpers for external store_test tests in this package directory
// (which import events and storetest without creating an import cycle in package store).
type IssueSessionKey = issueSessionKey

func NewIssueSessionKeyForTest(issue, session string) IssueSessionKey {
	return issueSessionKey{issue: issue, session: session}
}

func OpenMigratedTestStoreForTest(t *testing.T, version int) *Store {
	t.Helper()
	return openMigratedTestStore(t, version)
}

func MigrationBeforeIssueSessionsForTest(t *testing.T) int {
	t.Helper()
	return migrationBefore(t, issueSessionsTable)
}

func LatestMigrationVersionForTest() int {
	return latestVersion
}

func ReadIssueSessionsForTest(t *testing.T, ctx context.Context, s *Store) map[IssueSessionKey]time.Time {
	t.Helper()
	return readIssueSessions(t, ctx, s)
}

func ReadMainIssueSessionsForTest(t *testing.T, ctx context.Context, s *Store) map[IssueSessionKey]time.Time {
	t.Helper()
	return readMainIssueSessions(t, ctx, s)
}

func RequireSameIssueSessionsForTest(t *testing.T, what string, got, want map[IssueSessionKey]time.Time) {
	t.Helper()
	requireSameIssueSessions(t, what, got, want)
}

func SameIssueSessionsForTest(got, want map[IssueSessionKey]time.Time) (bool, string) {
	return sameIssueSessions(got, want)
}

// readIssueSessions reads every row of issue_sessions into a map keyed by (issue_key, session_id).
func readIssueSessions(t *testing.T, ctx context.Context, s *Store) map[issueSessionKey]time.Time {
	t.Helper()
	return readPairs(t, ctx, s, `select issue_key, session_id, first_at from issue_sessions`)
}

// readMainIssueSessions reads main's group-by answer directly from events under legion's
// `sessionWrote` predicate (legion.sessionWrote).
func readMainIssueSessions(t *testing.T, ctx context.Context, s *Store) map[issueSessionKey]time.Time {
	t.Helper()
	return readPairs(t, ctx, s, `
		select issue_key, actor->>'id', min(created_at)
		  from events
		 where issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null
		 group by 1, 2
	`)
}

// readPairs reads the (issue_key, session_id, first_at) rows query answers into a map keyed by
// (issue_key, session_id).
func readPairs(t *testing.T, ctx context.Context, s *Store, query string) map[issueSessionKey]time.Time {
	t.Helper()
	rows, err := s.Pool.Query(ctx, query)
	if err != nil {
		t.Fatalf("read (issue_key, session_id, first_at) pairs: %v\n%s", err, query)
	}
	defer rows.Close()
	pairs := map[issueSessionKey]time.Time{}
	for rows.Next() {
		var key issueSessionKey
		var firstAt time.Time
		if err := rows.Scan(&key.issue, &key.session, &firstAt); err != nil {
			t.Fatalf("scan a (issue_key, session_id, first_at) pair: %v\n%s", err, query)
		}
		pairs[key] = firstAt
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate (issue_key, session_id, first_at) pairs: %v\n%s", err, query)
	}
	return pairs
}

func requireSameIssueSessions(t *testing.T, what string, got, want map[issueSessionKey]time.Time) {
	t.Helper()
	if ok, diff := sameIssueSessions(got, want); !ok {
		t.Fatalf("%s: %s", what, diff)
	}
}

// sameIssueSessions reports whether got and want hold the exact same (issue_key, session_id)
// pairs and first_at instants, and describes the first difference when they do not.
func sameIssueSessions(got, want map[issueSessionKey]time.Time) (bool, string) {
	if len(got) != len(want) {
		return false, fmt.Sprintf("got %d pairs %v, want %d pairs %v", len(got), got, len(want), want)
	}
	for k, wantAt := range want {
		gotAt, ok := got[k]
		if !ok {
			return false, fmt.Sprintf("missing pair %+v (want %s)", k, wantAt)
		}
		if !gotAt.Equal(wantAt) {
			return false, fmt.Sprintf("pair %+v first_at = %s, want %s", k, gotAt, wantAt)
		}
	}
	return true, ""
}
