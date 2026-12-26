package storetest

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The reads of the rows of a post, by table, that LaterReleaseRows takes. Each answers the name it
// is read under and the rows of the posts $1 names as JSON in a fixed order, or a count of them, so
// two readings of unchanged rows are equal and a change to any column of them shows.
var (
	// PostCommentSideReads read a post's comment, its mentions, its comment attempts and the
	// comment.delivery receipts of them.
	PostCommentSideReads = []string{
		`select 'comments', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.id), '') from comments r
		 where r.id = any($1::uuid[])`,
		`select 'comment_mentions', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.comment_id, r.target), '')
		 from comment_mentions r where r.comment_id = any($1::uuid[])`,
		`select 'comment_deliveries', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.comment_id, r.target, r.attempt), '')
		 from comment_deliveries r where r.comment_id = any($1::uuid[])`,
		`select 'comment receipts', count(*)::text from events
		 where type = 'comment.delivery' and payload ->> 'comment_id' = any($1::text[])`,
	}
	// PostFallbackCopiesRead counts the fallback copies held of a post's comment.
	PostFallbackCopiesRead = `select 'fallback copies', count(*)::text from comment_fallback_copies where comment_id = any($1::uuid[])`
	// PostMessageSideReads read a post's message, its message attempts, the delivery intents of
	// either side and the message.delivery receipts.
	PostMessageSideReads = []string{
		`select 'messages', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.id), '') from messages r
		 where r.id = any($1::uuid[])`,
		`select 'message_deliveries', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.message_id, r.attempt), '')
		 from message_deliveries r where r.message_id = any($1::uuid[])`,
		`select 'delivery_intents', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.post_kind, r.post_id, r.target, r.attempt), '')
		 from delivery_intents r where r.post_id = any($1::uuid[])`,
		`select 'message receipts', count(*)::text from events
		 where type = 'message.delivery' and payload ->> 'message_id' = any($1::text[])`,
	}
)

// LaterReleaseRows is what each of reads answers of posts, by the name it answers first. While a
// rolling release serves one database with two builds, rows only the later build writes are that
// build's to deliver: a test of this build reads them before and after the code under test runs,
// and compares the two readings (LaterReleaseDiff).
func LaterReleaseRows(t testing.TB, database *store.Store, posts []string, reads ...string) map[string]string {
	t.Helper()
	rows := map[string]string{}
	for _, read := range reads {
		var name, held string
		if err := database.Pool.QueryRow(context.Background(), read, posts).Scan(&name, &held); err != nil {
			t.Fatalf("read the later release's rows: %v\n%s", err, read)
		}
		rows[name] = held
	}
	return rows
}

// LaterReleaseDiff names each table whose rows differ between two readings of LaterReleaseRows,
// before and after, with both readings.
func LaterReleaseDiff(before, after map[string]string) string {
	var diff []string
	for _, name := range slices.Sorted(maps.Keys(before)) {
		if before[name] != after[name] {
			diff = append(diff, fmt.Sprintf("%s before:\n%s\n%s after:\n%s", name, before[name], name, after[name]))
		}
	}
	return strings.Join(diff, "\n")
}

// RequireNoScanOfPosts fails t where plan, the plan of the read name, reads comments, messages or
// events whole, or by no index condition: those tables grow with every post, so such a read costs
// more as they grow. Each failure shows shown, lines that name the read such as its SQL, and then
// the plan's outline. The caller makes the plan where a scan is no cheaper than a read by key -
// with sequential scans off, or over those tables brought to a plan test's size - since over a
// handful of rows a scan is the cheapest read of each, however the statement is written.
func RequireNoScanOfPosts(t testing.TB, name string, plan json.RawMessage, shown ...string) {
	t.Helper()
	described := func() string {
		return strings.Join(append(slices.Clone(shown), explaintest.Outline(t, plan)), "\n")
	}
	for _, relation := range []string{"comments", "messages", "events"} {
		if explaintest.SeqScansRelation(t, plan, relation) {
			t.Errorf("%s scans %s whole:\n%s", name, relation, described())
		}
		if unkeyed := explaintest.ScansWithoutIndexCondOf(t, plan, relation); len(unkeyed) > 0 {
			t.Errorf("%s reads %s by no index condition (%v):\n%s", name, relation, unkeyed, described())
		}
	}
}
