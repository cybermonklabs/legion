//go:build testhooks

package api

import (
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// testStateQuery is GET /api/v1/_test/state's query: the kind of state read and the parameters
// that kind takes. A kind takes only its own (testStateParameters).
type testStateQuery struct {
	// Kind is the state read: inbox_unread or drain. A missing or unknown kind is 400
	// INVALID_QUERY.
	Kind string `query:"kind" enum:"inbox_unread,drain"`
	// Login is the person whose thread rows inbox_unread counts; it is required by that kind.
	Login string `query:"login"`
	// ArtifactID is the document drain reads the settlement, latest and indexed version and
	// forms owed of; absent, drain answers no artifact member.
	ArtifactID string `query:"artifact_id"`
	// Issues narrows the comment counts of drain to the comments of these issues, repeated; absent,
	// they count every comment.
	Issues []string `query:"issues"`
}

// testStateParameters is the query parameters each state kind takes beside kind itself. A later
// kind adds its own row, and the handler refuses every parameter no row of its kind names.
var testStateParameters = map[string][]string{
	"inbox_unread": {"login"},
	"drain":        {"artifact_id", "issues"},
}

// testStateAnswer is what GET /api/v1/_test/state answers: the kind read and its one member.
type testStateAnswer struct {
	Kind        string                `json:"kind"`
	InboxUnread *testStateInboxUnread `json:"inbox_unread,omitempty"`
	Drain       *testStateDrain       `json:"drain,omitempty"`
}

// testStateInboxUnread is the inbox_unread kind: how many thread rows the login holds unread, as
// the user_threads table the triggers keep counts them.
type testStateInboxUnread struct {
	Login  string `json:"login"`
	Unread int    `json:"unread"`
}

// testStateDrain is the drain kind: what the server still owes the rows a test wrote, read in one
// statement, so the counts are one snapshot.
type testStateDrain struct {
	// SettlementsPending is the documents owed a settlement (doc_settlements_pending), by
	// artifact id, sorted.
	SettlementsPending []string `json:"settlements_pending"`
	// DocumentVersionsOwed is the documents whose version the block index owes the blocks of
	// (document_block_versions with no version).
	DocumentVersionsOwed int `json:"document_versions_owed"`
	// CommentBlocksOwed is the comments that owe their own blocks (comment_block_state.owed_at),
	// of the issues the query names, or of every comment where it names none.
	CommentBlocksOwed int `json:"comment_blocks_owed"`
	// CommentsNamingNoNode is the comments whose row names no node (comments.node_kind), of the
	// issues the query names, or of every comment where it names none.
	CommentsNamingNoNode int `json:"comments_naming_no_node"`
	// RefsFormsOwed is the rows of the reference-forms queue (refs_forms_owed).
	RefsFormsOwed int `json:"refs_forms_owed"`
	// BlockIndexCursors is the rows of block_index_event_cursors: one for each build whose block
	// index has read an event.
	BlockIndexCursors int `json:"block_index_cursors"`
	// CheckResults and PullRequestHeads are the rows the check results and the pull request heads
	// tables hold.
	CheckResults     int `json:"check_results"`
	PullRequestHeads int `json:"pull_request_heads"`
	// OpenTransactions is the transactions open on the database in other client backends than the
	// one that answered.
	OpenTransactions int `json:"open_transactions"`
	// Artifact is the one document the query's artifact_id names; absent where it names none.
	Artifact *testStateDrainArtifact `json:"artifact,omitempty"`
}

// testStateDrainArtifact is what the server still owes one document: its settlements owed, its
// latest stored version with a text, the version its blocks were indexed at (null where the block
// index holds none), and the rows the reference-forms queue holds for it.
type testStateDrainArtifact struct {
	ID                 string `json:"id"`
	SettlementsPending int    `json:"settlements_pending"`
	LatestVersion      *int   `json:"latest_version"`
	IndexedVersion     *int   `json:"indexed_version"`
	FormsOwed          int    `json:"forms_owed"`
}

// testStateQueryRefusal is the refusal of a query string no state kind reads: 400 INVALID_QUERY
// naming the parameter and what it takes instead.
func testStateQueryRefusal(format string, args ...any) error {
	return errorf(apicode.InvalidQuery, format, args...)
}

// checkTestStateQuery reads the kind query names and refuses a query that is not exactly that
// kind's: kind given once and known, no parameter its kind does not take, each parameter but
// issues given once, and none empty.
func checkTestStateQuery(query map[string][]string) (string, error) {
	kinds := query["kind"]
	known := slices.Sorted(maps.Keys(testStateParameters))
	if len(kinds) != 1 || kinds[0] == "" {
		return "", testStateQueryRefusal("kind is required, given once: one of %s", strings.Join(known, ", "))
	}
	kind := kinds[0]
	allowed, ok := testStateParameters[kind]
	if !ok {
		return "", testStateQueryRefusal("kind takes one of %s; %q is none of them", strings.Join(known, ", "), kind)
	}
	for _, key := range slices.Sorted(maps.Keys(query)) {
		if key == "kind" {
			continue
		}
		if !slices.Contains(allowed, key) {
			return "", testStateQueryRefusal("the state kind %s takes %s; %q is none of them", kind, strings.Join(append([]string{"kind"}, allowed...), ", "), key)
		}
		if values := query[key]; key != "issues" && len(values) != 1 {
			return "", testStateQueryRefusal("%s is given %d times; it takes one value", key, len(values))
		}
		if slices.Contains(query[key], "") {
			return "", testStateQueryRefusal("%s must not be empty", key)
		}
	}
	return kind, nil
}

// getTestState is GET /api/v1/_test/state and GET /api/v2/_test/state. Test-only: mounted only
// under Deps.TestHooks.Enabled. It reads no body, which decodeJSONTestHook would refuse empty: the
// kind and its parameters are the query string's.
func (s *server) getTestState(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := r.URL.Query()
	kind, err := checkTestStateQuery(query)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer := testStateAnswer{Kind: kind}
	switch kind {
	case "inbox_unread":
		answer.InboxUnread, err = s.readInboxUnread(r, query.Get("login"))
	case "drain":
		answer.Drain, err = s.readDrain(r, query.Get("artifact_id"), query["issues"])
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) readInboxUnread(r *http.Request, login string) (*testStateInboxUnread, error) {
	if login == "" {
		return nil, testStateQueryRefusal("the state kind inbox_unread requires login")
	}
	read := testStateInboxUnread{Login: login}
	if err := s.deps.Store.Pool.QueryRow(r.Context(),
		`select count(*) from user_threads where login = $1 and unread`, login).Scan(&read.Unread); err != nil {
		return nil, errorf(apicode.TestHookFailed, "count %s's unread threads: %v", login, err)
	}
	return &read, nil
}

func (s *server) readDrain(r *http.Request, artifactID string, issues []string) (*testStateDrain, error) {
	var artifact any
	if artifactID != "" {
		parsed, err := uuid.Parse(artifactID)
		if err != nil {
			return nil, testStateQueryRefusal("artifact_id must be a UUID: %v", err)
		}
		artifact = parsed.String()
	}
	// One statement reads every count, so they are one snapshot of the database. Issues is never
	// nil, which an array's cardinality would read as no array.
	if issues == nil {
		issues = []string{}
	}
	drain := testStateDrain{}
	var settlements int
	var latest, indexed *int
	var forms int
	if err := s.deps.Store.Pool.QueryRow(r.Context(), `
		select coalesce((select array_agg(artifact_id::text order by artifact_id) from doc_settlements_pending), '{}'::text[]),
		       (select count(*) from document_block_versions where version is null),
		       (select count(*) from comment_block_state s join comments c on c.id = s.comment_id
		         where s.owed_at is not null and (cardinality($1::text[]) = 0 or c.issue_key = any($1::text[]))),
		       (select count(*) from comments
		         where node_kind is null and (cardinality($1::text[]) = 0 or issue_key = any($1::text[]))),
		       (select count(*) from refs_forms_owed),
		       (select count(*) from block_index_event_cursors),
		       (select count(*) from check_results),
		       (select count(*) from pull_request_heads),
		       (select count(*) from pg_stat_activity
		         where datname = current_database() and pid <> pg_backend_pid()
		           and backend_type = 'client backend' and xact_start is not null),
		       (select count(*) from doc_settlements_pending where artifact_id = $2::uuid),
		       (select max(number) from artifact_versions where artifact_id = $2::uuid and markdown is not null),
		       (select version from document_block_versions where artifact_id = $2::uuid),
		       (select count(*) from refs_forms_owed where kind = 'artifact' and id = $2::uuid)
	`, issues, artifact).Scan(
		&drain.SettlementsPending, &drain.DocumentVersionsOwed, &drain.CommentBlocksOwed, &drain.CommentsNamingNoNode,
		&drain.RefsFormsOwed, &drain.BlockIndexCursors, &drain.CheckResults, &drain.PullRequestHeads,
		&drain.OpenTransactions, &settlements, &latest, &indexed, &forms); err != nil {
		return nil, errorf(apicode.TestHookFailed, "read the drain state: %v", err)
	}
	if artifactID != "" {
		drain.Artifact = &testStateDrainArtifact{
			ID: artifact.(string), SettlementsPending: settlements, LatestVersion: latest, IndexedVersion: indexed, FormsOwed: forms,
		}
	}
	return &drain, nil
}
