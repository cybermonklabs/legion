package attempts_test

import (
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	writesAnAttempt = regexp.MustCompile(`(?i)\b(?:insert\s+into|update|delete\s+from|merge\s+into)\s+(?:only\s+)?(?:public\.)?(?:comment_deliveries|delivery_intents|kept_delivery_expiries)\b`)
	namesAnOldTable = regexp.MustCompile(`\b(?:delivery_intents|kept_delivery_expiries)`)

	// writersOutside are the files outside this package that write an attempt or one of the old tables.
	writersOutside = []string{
		"internal/dispatch/api/conversations/agent_interrupts.go",
		"internal/dispatch/api/conversations/comment_delivery.go",
		"internal/dispatch/api/conversations/comment_delivery_reply.go",
		"internal/dispatch/api/conversations/delivery_sweep.go",
		"internal/dispatch/api/conversations/direct_post_take.go",
		"internal/dispatch/api/conversations/relay_comment_intent.go",
		"internal/dispatch/api/conversations/relay_intent.go",
		"internal/dispatch/api/core/conversationkit/delivery_intents.go",
		"internal/dispatch/outbox/intents_adoption.go",
		"internal/dispatch/outbox/intents_claims.go",
		"internal/dispatch/outbox/role_expiry_notices.go",
		"internal/dispatch/store/kept_delivery_expiries.go",
		// The copy before a server serves fills the attempts that stood before their columns send_*.
		"internal/dispatch/store/attempt_sends_copy.go",
		// The triggers of the old messages name the attempts that they write.
		"internal/dispatch/store/moved_post_writers.go",
	}

	// namersOfTheOldTables are the program's files that still name one of the tables that the attempt's row replaced.
	namersOfTheOldTables = []string{
		"cmd/dispatch-side-by-side/db.go",
		"internal/dispatch/api/conversations/comment_delivery.go",
		"internal/dispatch/api/conversations/delivery_intents.go",
		"internal/dispatch/api/conversations/relay_comment_intent.go",
		"internal/dispatch/api/conversations/relay_intent.go",
		"internal/dispatch/api/conversations/route_api_v1_agents_{session_id}_answers+get.go",
		"internal/dispatch/api/conversations/undelivered_post.go",
		"internal/dispatch/api/core/checkkit/task_dependent_notices.go",
		"internal/dispatch/api/core/conversationkit/delivery_attempt_times.go",
		"internal/dispatch/api/core/conversationkit/delivery_intent_wait.go",
		"internal/dispatch/api/core/conversationkit/delivery_intents.go",
		"internal/dispatch/api/core/legionkit/task_dependent_notices.go",
		"internal/dispatch/api/issues/task_launch_binding.go",
		"internal/dispatch/api/task_tester_wait_notices.go",
		"internal/dispatch/graphcensus/owed_copies.go",
		"internal/dispatch/model/delivery_intent.go",
		"internal/dispatch/model/posts_model.go",
		"internal/dispatch/outbox/backlog.go",
		"internal/dispatch/outbox/intents.go",
		"internal/dispatch/outbox/intents_adoption.go",
		"internal/dispatch/outbox/intents_claims.go",
		"internal/dispatch/outbox/intents_copy.go",
		"internal/dispatch/outbox/lease.go",
		"internal/dispatch/outbox/lookups.go",
		"internal/dispatch/outbox/oldest_unsent.go",
		"internal/dispatch/outbox/owed.go",
		"internal/dispatch/outbox/publisher.go",
		"internal/dispatch/outbox/role_expiry.go",
		"internal/dispatch/releaseonepin/base_senders.go",
		"internal/dispatch/releaseonepin/guard_skips.go",
		"internal/dispatch/sessionanswers/answer_sources.go",
		"internal/dispatch/sessionanswers/changes.go",
		"internal/dispatch/store/kept_delivery_expiries.go",
		"internal/dispatch/workflowstore/people_notices.go",
		// The copy before a server serves reads the rows that it brings to their attempts.
		"internal/dispatch/store/attempt_sends_copy.go",
		// Row security keeps the rules of a table for as long as the table exists, and its generated lists follow them.
		"internal/dispatch/store/row_security_classes.go",
		"internal/dispatch/store/row_security_content.go",
		"internal/dispatch/store/row_security_insert_pass.go",
		"internal/dispatch/store/row_security_one_plan.go",
		"internal/dispatch/store/row_security_stamp.go",
		"internal/dispatch/store/sqlfunctions_generated.go",
	}
)

func TestOnlyAttemptsWritesItsTables(t *testing.T) {
	t.Parallel()
	matchesExactly(t, "writes an attempt or its old tables outside internal/dispatch/attempts", writersOutside,
		func(name string, text []byte) bool {
			return path.Dir(name) != "internal/dispatch/attempts" && writesAnAttempt.Match(text)
		})
}

func TestNoProgramNamesTheOldTables(t *testing.T) {
	t.Parallel()
	matchesExactly(t, "names delivery_intents or kept_delivery_expiries", namersOfTheOldTables,
		func(_ string, text []byte) bool { return namesAnOldTable.Match(text) })
}

func matchesExactly(t *testing.T, what string, listed []string, matches func(name string, text []byte) bool) {
	t.Helper()
	programs := programFiles(t)
	for _, name := range slices.Sorted(maps.Keys(programs)) {
		switch found := matches(name, programs[name]); {
		case found && !slices.Contains(listed, name):
			t.Errorf("%s %s", name, what)
		case !found && slices.Contains(listed, name):
			t.Errorf("%s no longer %s: take it out of the list", name, what)
		}
	}
	for _, name := range listed {
		if programs[name] == nil {
			t.Errorf("%s is no file of the program: take it out of the list", name)
		}
	}
}

// programFiles are the Go files of packages/envoy that the server or one of its commands is built from.
func programFiles(t *testing.T) map[string][]byte {
	t.Helper()
	const root = "../../.."
	files := map[string][]byte{}
	if err := filepath.WalkDir(root, func(at string, found fs.DirEntry, err error) error {
		if err != nil || found.IsDir() || !strings.HasSuffix(at, ".go") || strings.HasSuffix(at, "_test.go") {
			return err
		}
		name, err := filepath.Rel(root, at)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(name)], err = os.ReadFile(at)
		return err
	}); err != nil {
		t.Fatalf("read the sources of packages/envoy: %v", err)
	}
	maps.DeleteFunc(files, func(name string, _ []byte) bool { return servesTests(name) })
	if len(files) < 1000 {
		t.Fatalf("read only %d sources of packages/envoy", len(files))
	}
	return files
}

func servesTests(name string) bool {
	return slices.ContainsFunc(strings.Split(path.Dir(name), "/"), func(directory string) bool {
		return directory == "apitest" || directory == "storetest"
	})
}
