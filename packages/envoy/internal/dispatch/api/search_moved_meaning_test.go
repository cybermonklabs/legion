package api

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// relatedWords is the meaning of relatedWordsEmbedder: each word of a group stands for the group's
// one axis, and the words of a group share no letter, so a text that holds one word of a group is
// near a query of another word of it with no word in common, and no keyword leg can find it.
var relatedWords = map[string]int{
	"lynx": 2, "bobcat": 2,
	"fjord": 3, "inlet": 3,
	"quiz": 4, "test": 4,
	"ocelot": 5,
}

// relatedWordsEmbedder is a stand-in embedder whose vector of a text is the unit sum of the axes
// of the relatedWords its words are (relatedWords), and axis 1, which no query of those words is
// near, for a text that holds none: a meaning hit of one of its queries comes from the meaning of
// a word, never from a word the text shares with the query.
type relatedWordsEmbedder struct {
	mu    sync.Mutex
	calls int
}

func (e *relatedWordsEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	e.mu.Lock()
	e.calls++
	e.mu.Unlock()
	vectors := make([][]float32, len(texts))
	for i, text := range texts {
		vectors[i] = relatedWordsVector(text)
	}
	return vectors, nil
}

func (e *relatedWordsEmbedder) called() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls
}

func (e *relatedWordsEmbedder) Identity() string     { return embed.BedrockModel }
func (e *relatedWordsEmbedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

func relatedWordsVector(text string) []float32 {
	vector := make([]float32, embed.Dimension)
	for _, word := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) }) {
		if axis, ok := relatedWords[word]; ok {
			vector[axis]++
		}
	}
	var norm float64
	for _, value := range vector {
		norm += float64(value) * float64(value)
	}
	if norm == 0 {
		vector[1] = 1
		return vector
	}
	for axis := range vector {
		vector[axis] = float32(float64(vector[axis]) / math.Sqrt(norm))
	}
	return vector
}

// movedMeaningRig is a server with the related-words embedder and one issue of a project of its
// own, on which the base writes moved posts by SQL and release 1 writes comments through its
// routes; it records each path the moved posts' arm reads a project by.
type movedMeaningRig struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	served   *server
	embedder *relatedWordsEmbedder
	bound    int
	project  string
	issue    string

	mu    sync.Mutex
	paths map[string]store.MovedCommentVectorPath
}

func newMovedMeaningRig(t *testing.T, options testServerOptions, project string) *movedMeaningRig {
	t.Helper()
	rig := &movedMeaningRig{embedder: &relatedWordsEmbedder{}, project: project}
	options.embedder = rig.embedder
	options.movedVectorPaths = rig.recordPaths
	rig.bound = options.movedVectorExactBound
	if rig.bound == 0 {
		rig.bound = store.MovedCommentVectorExactWindows
	}
	rig.handler, rig.database, rig.deps, rig.served = newRegisteredTestServer(t, options)
	rig.database.TextVersionsReachMargin = asOfReachMargin
	rig.issue = movedMeaningIssue(t, rig.database, project)
	return rig
}

func movedMeaningIssue(t *testing.T, database *store.Store, project string) string {
	t.Helper()
	issue := project + "-1"
	writeBaseIssue(t, database, project, issue)
	seedExec(t, database, "advance the project's issue number", `update projects set next_number = 2 where key = $1`, project)
	return issue
}

func (rig *movedMeaningRig) recordPaths(paths map[string]store.MovedCommentVectorPath) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.paths = paths
}

// path is the path the last meaning statement read project's moved posts by, "" for none.
func (rig *movedMeaningRig) path(project string) store.MovedCommentVectorPath {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return rig.paths[project]
}

// baseMovedPost writes body as a message of the rig's issue as a base process writes one, which
// the mirror carries to the comment with its id, and the version of it the base's keyword fill
// wrote (kind message, at its creation), and answers its id.
func (rig *movedMeaningRig) baseMovedPost(t *testing.T, body string) string {
	t.Helper()
	ctx := context.Background()
	var id string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}'::jsonb, $2) returning id::text`,
		rig.issue, body).Scan(&id); err != nil {
		t.Fatalf("write a base message: %v", err)
	}
	seedExec(t, rig.database, "the base's version of the message", `
		insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
		select 'message', m.id::text, m.issue_key, $2, 0, 0, m.created_at, m.body, 'event', search_vector('', search_text(m.body))
		  from messages m where m.id = $1::uuid`, id, rig.project)
	var moved bool
	if err := rig.database.Pool.QueryRow(ctx, `select moved from comments where id = $1::uuid`, id).Scan(&moved); err != nil || !moved {
		t.Fatalf("the comment of base message %s: moved=%t err=%v, want a moved post", id, moved, err)
	}
	return id
}

// baseDirectMessage writes body as a base direct message to a session, a moved post of no issue.
func (rig *movedMeaningRig) baseDirectMessage(t *testing.T, body string) string {
	t.Helper()
	var id string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}'::jsonb, $1, 'session:s-moved-meaning') returning id::text`,
		body).Scan(&id); err != nil {
		t.Fatalf("write a base direct message: %v", err)
	}
	return id
}

// comment writes body as a release-1 comment of the rig's issue as alice and answers its id.
func (rig *movedMeaningRig) comment(t *testing.T, body string) string {
	t.Helper()
	return decodeBody[model.Comment](t, asOfWrite(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
		map[string]any{"body": body}, "alice")).ID
}

// embed runs the block-index tick until no window is owed, then the embed queue to its end, so
// every post's windows hold the embedder's vectors, and a moved post's marked windows their copies.
func (rig *movedMeaningRig) embed(t *testing.T) {
	t.Helper()
	awaitBackgroundWrites(t, rig.served)
	windowOwedOwners(t, rig.deps)
	processAllPending(t, rig.database, rig.embedder)
}

// copyDone runs batches of the vector copy, as CopyMovedEmbeddings does, until one records the
// copy's end, then settles the copy at the rig's bound, the bound the server's index pass settles
// it at, and answers whether the copy is done. A batch a writer holds copies nothing, so a run
// beside one ends after copyBatches batches, not done.
func (rig *movedMeaningRig) copyDone(t *testing.T) bool {
	t.Helper()
	ctx := context.Background()
	for range copyBatches {
		tx, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin a batch of the copy of the moved posts' windows: %v", err)
		}
		ended, err := docs.CopyMovedEmbeddingsBatch(ctx, tx)
		if err == nil {
			err = tx.Commit(ctx)
		}
		if err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("run a batch of the copy of the moved posts' windows: %v", err)
		}
		if ended {
			break
		}
	}
	done, err := store.SettleMovedEmbeddingsCopy(ctx, rig.database.Pool, rig.bound)
	if err != nil {
		t.Fatalf("settle the copy of the moved posts' windows: %v", err)
	}
	return done
}

// copyBatches is more batches than a fixture of this file has windows to copy, three to a batch.
const copyBatches = 100

// indexPass runs one index pass at the rig's bound.
func (rig *movedMeaningRig) indexPass(t *testing.T) {
	t.Helper()
	runMeaningVectorIndexPass(context.Background(), rig.database, rig.bound)
}

// windowVectors is, for each window of post's owner key of kind (comment_block), whether it holds
// a vector and whether it is marked moved.
func (rig *movedMeaningRig) windowVectors(t *testing.T, post string) (windows, embedded, marked int) {
	t.Helper()
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select count(*), count(*) filter (where embedding is not null), count(*) filter (where moved)
		  from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1`, post).
		Scan(&windows, &embedded, &marked); err != nil {
		t.Fatalf("read the windows of %s: %v", post, err)
	}
	return windows, embedded, marked
}

// copies is how many copies of post's windows moved_comment_vectors holds.
func (rig *movedMeaningRig) copies(t *testing.T, post string) int {
	t.Helper()
	var copies int
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select count(*) from moved_comment_vectors where comment_id = $1::uuid`, post).Scan(&copies); err != nil {
		t.Fatalf("read the copies of %s: %v", post, err)
	}
	return copies
}

// search is GET /api/v1/search/results for q in the rig's project as login, at cut where it is
// set, which must answer 200.
func (rig *movedMeaningRig) search(t *testing.T, q string, cut *asof.Cut, login string, extra url.Values) displaymodel.SearchResponse {
	t.Helper()
	query := url.Values{"q": {q}, "project": {rig.project}, "limit": {"50"}}
	for name, values := range extra {
		query[name] = values
	}
	target := "/api/v1/search/results?" + query.Encode()
	if cut != nil {
		target = withAsOf(t, target, *cut)
	}
	response := dispatchRequest(t, rig.handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
	}
	return decodeBody[displaymodel.SearchResponse](t, response)
}

// found is the hit of the comment id in answer, or nil.
func found(answer displaymodel.SearchResponse, id string) *displaymodel.SearchResult {
	for index := range answer.Results {
		if answer.Results[index].ID == id {
			return &answer.Results[index]
		}
	}
	return nil
}

// requireFoundByMeaning fails t unless the comment id is a hit of answer, as a comment, with the
// block a meaning hit names.
func requireFoundByMeaning(t *testing.T, what string, answer displaymodel.SearchResponse, id string) {
	t.Helper()
	hit := found(answer, id)
	switch {
	case hit == nil:
		t.Errorf("%s: the answer holds no hit of %s: %+v", what, id, answer.Results)
	case hit.Kind != "comment" || hit.BlockID == nil:
		t.Errorf("%s: the hit of %s is %+v, want a comment hit that names its block", what, id, *hit)
	}
}

// requireNotFound fails t if the comment id is a hit of answer.
func requireNotFound(t *testing.T, what string, answer displaymodel.SearchResponse, id string) {
	t.Helper()
	if hit := found(answer, id); hit != nil {
		t.Errorf("%s: the answer holds %+v, want no hit of %s", what, *hit, id)
	}
}

// cutAfter settles the writes so far, takes the database's clock as the cut and fills the keyword
// table past it.
func (rig *movedMeaningRig) cutAfter(t *testing.T) asof.Cut {
	t.Helper()
	awaitBackgroundWrites(t, rig.served)
	safeHorizon(t, rig.served)
	cut := databaseCut(t, rig.database)
	fillTextVersionsPast(t, rig.database, cut)
	return cut
}

// TestAMovedPostIsFoundByMeaningAlone holds the moved posts' arm (searchMovedCommentArm and
// searchAsOfMovedCommentArm) to finding a post that was a message by meaning, with the
// related-words embedder, whose meaning hits share no word with their query: at the present and
// at a cut, read exactly and through its project's index; and to finding no release-1 comment and
// no post of no project by meaning, though each holds the embedder's vector. A moved post that
// shares a word with the query takes one meaning place, and none of the own-window legs' window
// budget. A moved post a release-1 edit gives a new window is found by that window's meaning, and
// a moved post deleted by either build is found by neither its words nor its meaning, and keeps no
// copy. TestAMovedPostIsFoundAtACutBeforeTheCopyAndTheCopyRecordsDone holds the copy's cut and its
// done record.
func TestAMovedPostIsFoundByMeaningAlone(t *testing.T) {
	t.Parallel()

	t.Run("exactly", func(t *testing.T) {
		t.Parallel()
		rig := newMovedMeaningRig(t, testServerOptions{}, "MOVX")
		moved := rig.baseMovedPost(t, "The bobcat crossed the survey line at dawn.")
		comment := rig.comment(t, "A bobcat was seen near the camp.")
		direct := rig.baseDirectMessage(t, "Look for the bobcat tracks.")
		rig.embed(t)
		if windows, embedded, _ := rig.windowVectors(t, comment); windows == 0 || embedded != windows {
			t.Fatalf("release-1 comment %s holds %d windows, %d of them embedded, want each embedded before the searches", comment, windows, embedded)
		}
		if rig.copies(t, moved) == 0 {
			t.Fatalf("moved post %s has no copy of its windows", moved)
		}
		if copies := rig.copies(t, direct); copies != 0 {
			t.Fatalf("the direct post %s has %d copies, want none", direct, copies)
		}
		if !rig.copyDone(t) {
			t.Fatal("the vector copy did not record itself done")
		}
		requireNotFound(t, "the keyword legs alone", rig.search(t, "lynx", nil, "alice", url.Values{"keywords_only": {"true"}}), moved)
		cut := rig.cutAfter(t)
		for _, at := range []*asof.Cut{nil, &cut} {
			when := "at the present"
			if at != nil {
				when = "at " + at.String()
			}
			answer := rig.search(t, "lynx", at, "alice", nil)
			if answer.Degraded != "" {
				t.Errorf("%s: degraded %q, want none", when, answer.Degraded)
			}
			requireFoundByMeaning(t, when, answer, moved)
			requireNotFound(t, when+", the release-1 comment", answer, comment)
			requireNotFound(t, when+", the direct post", answer, direct)
			if path := rig.path(rig.project); path != store.MovedCommentVectorExact {
				t.Errorf("%s: the arm read %s by %q, want exact", when, rig.project, path)
			}
		}
	})

	t.Run("through the index", func(t *testing.T) {
		t.Parallel()
		rig := newMovedMeaningRig(t, testServerOptions{movedVectorExactBound: 1}, "MOVI")
		moved := rig.baseMovedPost(t, "The bobcat crossed the survey line at dawn.")
		other := rig.baseMovedPost(t, "The tripod legs were packed.")
		rig.embed(t)
		if rig.copies(t, moved)+rig.copies(t, other) <= rig.bound {
			t.Fatalf("the project holds no more copies than the bound %d", rig.bound)
		}
		// The rig's tick ran the copy before its windows held vectors, which no base database
		// does, since its moved windows hold theirs at the migration, so the copy starts again
		// over the embedded windows.
		seedExec(t, rig.database, "start the copy again", `update embeddings_copy set cursor = null, ended = false, done = false`)
		if rig.copyDone(t) {
			t.Fatal("the vector copy recorded itself done while the project above the bound has no index")
		}
		rig.indexPass(t)
		if !rig.copyDone(t) {
			t.Fatal("the vector copy is not done once the index pass built the project's index")
		}
		cut := rig.cutAfter(t)
		for _, at := range []*asof.Cut{nil, &cut} {
			when := "at the present"
			if at != nil {
				when = "at " + at.String()
			}
			answer := rig.search(t, "lynx", at, "alice", nil)
			requireFoundByMeaning(t, when, answer, moved)
			if path := rig.path(rig.project); path != store.MovedCommentVectorIndex {
				t.Errorf("%s: the arm read %s by %q, want index", when, rig.project, path)
			}
		}
	})

	t.Run("one meaning place, and none of the own windows' budget", func(t *testing.T) {
		t.Parallel()
		var legs observedLegs
		rig := newMovedMeaningRig(t, testServerOptions{statementObserved: legs.observe}, "MOVP")
		var long strings.Builder
		for index := range searchOwnWindowCommentWindows + 1 {
			long.WriteString("# Ocelot " + strings.Repeat("i", index+1) + "\n\nOcelot ocelot.\n\n")
		}
		moved := rig.baseMovedPost(t, long.String())
		filler := strings.Repeat("Routine notes of the survey repeated at length. ", 60)
		comment := rig.comment(t, filler+"\n\nOcelot.\n\n"+filler)
		rig.embed(t)
		if windows, _, _ := rig.windowVectors(t, moved); windows <= searchOwnWindowCommentWindows {
			t.Fatalf("moved post %s holds %d windows, want more than the comments' budget of %d", moved, windows, searchOwnWindowCommentWindows)
		}
		answer := rig.search(t, "ocelot", nil, "alice", nil)
		if found(answer, moved) == nil || found(answer, comment) == nil {
			t.Fatalf("the search of ocelot = %+v, want both posts", answer.Results)
		}
		if rows := legs.meaningRows(t, moved); rows != 1 {
			t.Errorf("the moved post %s holds %d meaning rows in the statement's legs, want 1, the moved posts' arm's", moved, rows)
		}
		if rows := legs.meaningRows(t, comment); rows != 1 {
			t.Errorf("the release-1 comment %s holds %d meaning rows in the statement's legs, want 1, its own windows' row in the budget the moved post leaves it", comment, rows)
		}
	})

	t.Run("a release-1 edit's new window", func(t *testing.T) {
		t.Parallel()
		rig := newMovedMeaningRig(t, testServerOptions{}, "MOVE")
		moved := rig.baseMovedPost(t, "Alpha notes on the mounting bracket.")
		rig.embed(t)
		asOfWrite(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+moved,
			map[string]any{"body": "Alpha notes on the mounting bracket.\n\n# Shore\n\nThe inlet was calm."}, "alice")
		rig.embed(t)
		if _, embedded, marked := rig.windowVectors(t, moved); embedded < 2 || marked != embedded {
			t.Fatalf("moved post %s holds %d embedded windows, %d marked, want its new window embedded and marked", moved, embedded, marked)
		}
		cut := rig.cutAfter(t)
		for _, at := range []*asof.Cut{nil, &cut} {
			requireFoundByMeaning(t, "after the edit", rig.search(t, "fjord", at, "alice", nil), moved)
		}
		asOfWrite(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+moved,
			map[string]any{"body": "Alpha notes on the mounting bracket.\n\n# Shore\n\nThe inlet was calm and grey."}, "alice")
		rig.embed(t)
		requireFoundByMeaning(t, "after the window is embedded again", rig.search(t, "fjord", nil, "alice", nil), moved)
	})

	t.Run("deleted by either build", func(t *testing.T) {
		t.Parallel()
		for _, bound := range []int{0, 1} {
			rig := newMovedMeaningRig(t, testServerOptions{movedVectorExactBound: bound}, "MOVD"+string(rune('A'+bound)))
			byBase := rig.baseMovedPost(t, "The bobcat crossed the survey line at dawn.")
			byRelease := rig.baseMovedPost(t, "A bobcat was heard at night.")
			kept := rig.baseMovedPost(t, "The tripod legs were packed.")
			alsoKept := rig.baseMovedPost(t, "The level was packed too.")
			rig.embed(t)
			if bound == 1 {
				rig.copyDone(t)
				rig.indexPass(t)
			}
			before := rig.cutAfter(t)
			tx, err := rig.database.Pool.Begin(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			for _, statement := range []string{
				`update messages set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'::jsonb, body = '' where id = $1::uuid`,
				`delete from embeddings where kind = 'message_block' and split_part(id, '#', 1) = 'message/' || $1`,
			} {
				if _, err := tx.Exec(context.Background(), statement, byBase); err != nil {
					t.Fatalf("delete %s as a base process does: %v", byBase, err)
				}
			}
			if err := tx.Commit(context.Background()); err != nil {
				t.Fatal(err)
			}
			if response := dispatchRequest(t, rig.handler, http.MethodDelete, "/api/v1/comments/"+byRelease, nil, "alice"); response.Code != http.StatusOK {
				t.Fatalf("delete %s through the comment route: status=%d body=%s", byRelease, response.Code, response.Body.String())
			}
			for _, post := range []string{byBase, byRelease} {
				if _, _, marked := rig.windowVectors(t, post); marked != 0 {
					t.Errorf("bound %d: deleted post %s keeps %d marked windows", bound, post, marked)
				}
				if copies := rig.copies(t, post); copies != 0 {
					t.Errorf("bound %d: deleted post %s keeps %d copies", bound, post, copies)
				}
			}
			if rig.copies(t, kept) == 0 || rig.copies(t, alsoKept) == 0 {
				t.Fatalf("bound %d: the post that stands has no copy", bound)
			}
			after := rig.cutAfter(t)
			for _, at := range []*asof.Cut{nil, &before, &after} {
				answer := rig.search(t, "lynx", at, "alice", nil)
				for _, post := range []string{byBase, byRelease} {
					requireNotFound(t, "a deleted post", answer, post)
				}
			}
			want := store.MovedCommentVectorExact
			if bound == 1 {
				want = store.MovedCommentVectorIndex
			}
			if path := rig.path(rig.project); path != want {
				t.Errorf("bound %d: the arm read %s by %q, want %q", bound, rig.project, path, want)
			}
		}
	})
}

// TestAMovedPostIsFoundAtACutBeforeTheCopyAndTheCopyRecordsDone: a window the base embedded before
// release 1's migrations keeps its embedded_at through the copy, so a cut between that embedding
// and the copy finds the post by meaning; and while a writer holds the last owner's key the copy is
// not done, the post has no copy and is not found by meaning, until the writer commits and the next
// run copies it and records done. It is a test of its own, beside TestAMovedPostIsFoundByMeaningAlone,
// since it alone clones the database of a release that ran the first text of 20261204090404
// (storetest.OpenAtSendRequestKeyColumn), whose template its part makes alone.
func TestAMovedPostIsFoundAtACutBeforeTheCopyAndTheCopyRecordsDone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.OpenAtSendRequestKeyColumn(t)
	const project, issue, body = "MOVC", "MOVC-1", "The bobcat crossed the survey line at dawn."
	seedExec(t, database, "the project", `insert into projects (key, name, default_assignee) values ($1, 'Moved cut', 'alice')`, project)
	seedExec(t, database, "the issue", `insert into issues (key, project_key, number, title, status, created_by, rank)
		values ($1, $2, 1, 'Survey gear', 'todo', '{"kind":"user","id":"alice"}', 'U')`, issue, project)
	var moved string
	if err := database.Pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}'::jsonb, $2) returning id::text`,
		issue, body).Scan(&moved); err != nil {
		t.Fatalf("write the message as the base writes it: %v", err)
	}
	seedExec(t, database, "the base's version of the message", `
		insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
		select 'message', m.id::text, m.issue_key, $2, 0, 0, m.created_at, m.body, 'event', search_vector('', search_text(m.body))
		  from messages m where m.id = $1::uuid`, moved, project)
	seedExec(t, database, "the message's window, embedded at T0 as the base embeds it", `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		values ('message_block', 'message/' || $1 || '#b1/1', $2, 'h', 'h', $3, $4::vector, now(), array['message/' || $1 || '#b1'], $5)`,
		moved, body, embed.BedrockModel, embed.Literal(relatedWordsVector(body)), project)
	t1 := databaseCut(t, database)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("run release 1's migrations: %v", err)
	}
	storetest.CopyMovedPosts(t, database)
	rig := &movedMeaningRig{embedder: &relatedWordsEmbedder{}, bound: store.MovedCommentVectorExactWindows, project: project, issue: issue}
	rig.handler, rig.database, rig.deps, rig.served = newRegisteredTestServer(t,
		testServerOptions{store: database, embedder: rig.embedder, movedVectorPaths: rig.recordPaths})
	rig.database.TextVersionsReachMargin = asOfReachMargin
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.Background()) }()
	if _, err := writer.Exec(ctx, `select pg_advisory_xact_lock_shared(hashtextextended('meaning_vectors:message_block/message/' || $1, 0))`, moved); err != nil {
		t.Fatalf("hold the moved post's message-side key as a writer: %v", err)
	}
	if rig.copyDone(t) {
		t.Error("the vector copy recorded itself done while a writer held the last owner's key")
	}
	var done bool
	if err := database.Pool.QueryRow(ctx, `select done from embeddings_copy`).Scan(&done); err != nil || done {
		t.Errorf("embeddings_copy.done is %t (%v) while the last owner's post has no copy, want unset", done, err)
	}
	if copies := rig.copies(t, moved); copies != 0 {
		t.Fatalf("moved post %s has %d copies while a writer holds its key, want none", moved, copies)
	}
	requireNotFound(t, "before the last owner is copied", rig.search(t, "lynx", nil, "alice", nil), moved)
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the writer: %v", err)
	}
	if !rig.copyDone(t) {
		t.Fatal("the vector copy did not record itself done once the writer committed")
	}
	if copies := rig.copies(t, moved); copies != 1 {
		t.Fatalf("moved post %s has %d copies after the copy, want its one window's", moved, copies)
	}
	if found(rig.search(t, "lynx", nil, "alice", nil), moved) == nil {
		t.Errorf("once the copy is done the search does not find the moved post %s by meaning", moved)
	}
	fillTextVersionsPast(t, rig.database, t1)
	if found(rig.search(t, "lynx", &t1, "alice", nil), moved) == nil {
		t.Errorf("a search at %s, after the window was embedded and before the migrations and the copy, does not find the moved post %s by meaning", t1, moved)
	}
}

// observedLegs reads, through the statement observer, the legs CTE of each meaning statement a
// search runs, before the statement runs, in its own transaction.
type observedLegs struct {
	mu   sync.Mutex
	rows map[string]int
	err  error
}

func (o *observedLegs) observe(ctx context.Context, tx pgx.Tx, statement string, arguments []any) {
	rows, err := readSearchCTE(ctx, tx, statement, arguments, `select id, count(*)::text from legs where kind = 'comment' and list = 'meaning' group by id`)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.rows, o.err = map[string]int{}, err
	for _, row := range rows {
		count, _ := strconv.Atoi(row[1])
		o.rows[row[0]] += count
	}
}

func (o *observedLegs) meaningRows(t *testing.T, id string) int {
	t.Helper()
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err != nil {
		t.Fatalf("read the statement's legs: %v", o.err)
	}
	return o.rows[id]
}

// searchPageSelect is how the final select of every search statement starts
// (searchPageAndTailReading).
const searchPageSelect = "\nselect p.total, p.reachable, p.kind, p.owner_kind,"

func searchCTEStatement(statement, query string) (string, error) {
	at := strings.LastIndex(statement, searchPageSelect)
	if at < 0 {
		return "", fmt.Errorf("the statement holds no final select of a search's page: %.200s", statement)
	}
	return statement[:at] + ",\nobserved_page as (" + statement[at:] + ")\n" + query, nil
}

// readSearchCTE runs query, a select over the CTEs of statement, a meaning statement of search or
// of the related-item check, in tx with statement's arguments, and answers its rows as text:
// statement's final select (searchPageSelect) becomes a CTE of its own that query need not read,
// so every parameter keeps the type statement gives it. It reads under a savepoint it rolls back,
// so a failure leaves tx as the statement needs it.
func readSearchCTE(ctx context.Context, tx pgx.Tx, statement string, arguments []any, query string) ([][]string, error) {
	asked, err := searchCTEStatement(statement, query)
	if err != nil {
		return nil, err
	}
	read, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = read.Rollback(ctx) }()
	rows, err := read.Query(ctx, asked, arguments...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) ([]string, error) {
		values, err := row.Values()
		text := make([]string, len(values))
		for i, value := range values {
			text[i] = fmt.Sprint(value)
		}
		return text, err
	})
}
