package api

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	// oneWordProject is the fixture's one project, which the reader (hiddenStepsReader) and the
	// author (oneWordAuthor) both read.
	oneWordProject = "ONEW"
	// oneWordAuthor writes every item of the fixture, the third comment among them; the reader
	// writes none.
	oneWordAuthor = "alice"
	// The two readable comments match the two-term query (hiddenStepsQuery, an AND). Each holds
	// four words and two distinct lexemes, and each holds the other's counts of the two query
	// words reversed, so a scorer that reads no other row ties them, and one that counts a third
	// row holding one of the words alone weighs that word below the other and orders them by it.
	oneWordMostlyAurora         = "aurora aurora aurora tidewater"
	oneWordMostlyTidewater      = "aurora tidewater tidewater tidewater"
	oneWordMostlyAuroraLabel    = "readable comment of three aurora and one tidewater"
	oneWordMostlyTidewaterLabel = "readable comment of one aurora and three tidewater"
)

// oneWordRoutes are the two routes the reader searches on, each with keywords_only=true.
var oneWordRoutes = []string{"/api/v1/search", "/api/v1/search/results"}

// oneWordRecency is the updated_at of the host issue of each readable comment, in the order of
// oneWordWorld.readable: the recency a comment's row is ordered by among rows of one score
// (coalesce(i.updated_at, c.created_at) in search's comment arm), then its id, a random uuid. A
// world and its twin set the same two times by hand once both comments are posted, so a tie of the
// two comments is broken the same way in both, and never by their ids: the comment of three aurora
// has the later host, and is listed first wherever the two tie.
var oneWordRecency = [2]time.Time{
	time.Date(2026, time.January, 2, 0, 0, 0, 0, time.UTC),
	time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC),
}

// oneWordWorld is one server of the one-word revocation and what its fixture wrote, over the
// hidden-rows steps' world (hiddenStepsWorld), whose labels, searches, visibility writer and index
// it reuses; it holds none of that world's other items.
type oneWordWorld struct {
	*hiddenStepsWorld
	// word is the one query word the third comment holds.
	word string
	// hosts are the three neutral issues the comments are posted on, one comment each: the comment
	// of three aurora's, the comment of three tidewater's and the third comment's. A post on one
	// moves no other's updated_at.
	hosts [3]string
	// readable is the comment of three aurora and the comment of three tidewater.
	readable [2]string
	// third is the one-word comment, empty in the twin and until it is posted.
	third string
}

// newOneWordWorld writes the fixture a world and its twin share: three neutral host issues, the
// two readable comments, one on each of the first two, and their hosts' recency (oneWordRecency);
// and brings every index up to date with it.
func newOneWordWorld(t *testing.T, word string) *oneWordWorld {
	t.Helper()
	embedder := hiddenRowsEmbedder{}
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	w := &oneWordWorld{word: word, hiddenStepsWorld: &hiddenStepsWorld{
		handler: handler, database: database, deps: deps, served: served, embedder: embedder,
		horizon: events.NewHorizon(database.Pool), labels: map[string]string{},
	}}
	// As newHiddenStepsWorld makes them.
	seedExec(t, database, "alice and bob, full members",
		`update people set member_kind = 'full' where email in ('alice', 'bob')`)
	w.hosts[0] = createInteractionIssue(t, handler, oneWordProject, "Neutral host alpha", "").Key
	w.hosts[1] = createIssueInExistingProject(t, handler, oneWordProject, "Neutral host bravo", "").Key
	w.hosts[2] = createIssueInExistingProject(t, handler, oneWordProject, "Neutral host charlie", "").Key
	w.name("issue", w.hosts[0], "the host of the "+oneWordMostlyAuroraLabel)
	w.name("issue", w.hosts[1], "the host of the "+oneWordMostlyTidewaterLabel)
	w.name("issue", w.hosts[2], "the host of the third comment")
	for index, readable := range []struct{ body, label string }{
		{oneWordMostlyAurora, oneWordMostlyAuroraLabel},
		{oneWordMostlyTidewater, oneWordMostlyTidewaterLabel},
	} {
		w.readable[index] = searchComment(t, handler, w.hosts[index], oneWordAuthor, readable.body)
		w.name("comment", w.readable[index], readable.label)
	}
	// A post's detached work lands before the recency is set, so none of it moves the recency
	// after.
	awaitBackgroundWrites(t, served)
	for index, recency := range oneWordRecency {
		seedExec(t, database, "the recency of "+w.label("issue", w.hosts[index]),
			`update issues set updated_at = $2 where key = $1`, w.hosts[index], recency)
	}
	w.index(t)
	return w
}

// postThird posts the third comment on the third host as the author, holding the world's one
// word and nothing else, readable to every reader of the project, and brings every index up to
// date with it.
func (w *oneWordWorld) postThird(t *testing.T) {
	t.Helper()
	w.third = searchComment(t, w.handler, w.hosts[2], oneWordAuthor, w.word)
	w.name("comment", w.third, "the third comment, "+w.word+" alone")
	w.index(t)
}

// oneWordRequests are the reader's keyword search for the two-term query on each route of
// oneWordRoutes, each answered as hiddenStepsWorld.searchLine compares a search: its counts,
// whether it broadened, why it degraded, and its hits by label in their order.
func oneWordRequests() []hiddenStepsRequest {
	query := url.Values{"q": {hiddenStepsQuery}, "keywords_only": {"true"}}.Encode()
	requests := make([]hiddenStepsRequest, len(oneWordRoutes))
	for index, route := range oneWordRoutes {
		requests[index] = hiddenStepsRequest{name: "GET " + route + "?keywords_only=true", answer: func(t *testing.T, w *hiddenStepsWorld) string {
			return w.searchV1(t, route+"?"+query)
		}}
	}
	return requests
}

// twoTermAnswers is the reader's answer to each request of oneWordRequests, by name.
func (w *oneWordWorld) twoTermAnswers(t *testing.T) map[string]string {
	t.Helper()
	answers := map[string]string{}
	for _, request := range oneWordRequests() {
		answers[request.name] = request.answer(t, w.hiddenStepsWorld)
	}
	return answers
}

// requireTwoTermAnswers holds the reader's answer to each request of oneWordRequests to want's,
// which of names; where unordered, only in its set of hits, its total and its reachable
// (unorderedAnswer).
func (w *oneWordWorld) requireTwoTermAnswers(t *testing.T, want map[string]string, of string, unordered bool) {
	t.Helper()
	for _, request := range oneWordRequests() {
		t.Run(request.name, func(t *testing.T) {
			got := request.answer(t, w.hiddenStepsWorld)
			if unordered && unorderedAnswer(got) != unorderedAnswer(want[request.name]) {
				t.Errorf("%s answered, in its set of hits and its counts,\n  %s\nwant %s\n  %s", request.name, got, of, want[request.name])
			}
			if !unordered && got != want[request.name] {
				t.Errorf("%s answered\n  %s\nwant %s\n  %s", request.name, got, of, want[request.name])
			}
		})
	}
}

// requireRecency holds each readable comment's host to the recency oneWordRecency gives it.
func (w *oneWordWorld) requireRecency(t *testing.T) {
	t.Helper()
	for index, want := range oneWordRecency {
		var updated time.Time
		if err := w.database.Pool.QueryRow(t.Context(), `select updated_at from issues where key = $1`, w.hosts[index]).Scan(&updated); err != nil {
			t.Fatalf("read the updated_at of %s: %v", w.label("issue", w.hosts[index]), err)
		}
		if !updated.Equal(want) {
			t.Errorf("%s was updated at %s, want %s", w.label("issue", w.hosts[index]), updated.UTC().Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
		}
	}
}

// readableMetadata is what search reads of each readable comment besides its rank: its body, when
// it was written and last edited, and the updated_at of the issue it is on, the recency its row is
// ordered by among rows of one score.
func (w *oneWordWorld) readableMetadata(t *testing.T) string {
	t.Helper()
	lines := make([]string, len(w.readable))
	for index, id := range w.readable {
		var body, host string
		var written, updated time.Time
		var edited *time.Time
		if err := w.database.Pool.QueryRow(t.Context(), `select c.body, c.created_at, c.edited_at, i.key, i.updated_at
  from comments c join issues i on i.key = c.issue_key
 where c.id::text = $1`, id).Scan(&body, &written, &edited, &host, &updated); err != nil {
			t.Fatalf("read the metadata of %s: %v", w.label("comment", id), err)
		}
		editedAt := "never"
		if edited != nil {
			editedAt = edited.UTC().Format(time.RFC3339Nano)
		}
		lines[index] = fmt.Sprintf("%s: body %q, written %s, edited %s, on %s updated %s", w.label("comment", id), body,
			written.UTC().Format(time.RFC3339Nano), editedAt, w.label("issue", host), updated.UTC().Format(time.RFC3339Nano))
	}
	return strings.Join(lines, "; ")
}

// thirdMarks counts the third comment's `keyword` marks that wait for the keyword worker.
func (w *oneWordWorld) thirdMarks(t *testing.T) int {
	t.Helper()
	var marks int
	if err := w.database.Pool.QueryRow(t.Context(),
		`select count(*) from search_upkeep_marks where source = 'keyword' and kind = 'comment' and key = $1`, w.third).Scan(&marks); err != nil {
		t.Fatalf("count the keyword marks of %s: %v", w.label("comment", w.third), err)
	}
	return marks
}

// requireThirdIndexed holds the keyword worker to have written the third comment's row of the
// search table, holding its word, and to have left no `keyword` mark of it waiting.
func (w *oneWordWorld) requireThirdIndexed(t *testing.T) {
	t.Helper()
	var rows int
	if err := w.database.Pool.QueryRow(t.Context(),
		`select count(*) from search_items where kind = 'comment' and id = $1 and search @@ plainto_tsquery('english', $2)`,
		w.third, w.word).Scan(&rows); err != nil {
		t.Fatalf("read the search table's row of %s: %v", w.label("comment", w.third), err)
	}
	if rows != 1 {
		t.Errorf("the search table holds %d rows of %s that hold %q, want 1", rows, w.label("comment", w.third), w.word)
	}
	if marks := w.thirdMarks(t); marks != 0 {
		t.Errorf("%d `keyword` marks of %s wait for the keyword worker after it ran, want none", marks, w.label("comment", w.third))
	}
}

// requireThirdReadBy holds login's keyword search for the world's one word alone, on each route of
// oneWordRoutes, to answer both readable comments, and the third comment where reads and not
// otherwise: the author's always, the reader's where readerReads.
func (w *oneWordWorld) requireThirdReadBy(t *testing.T, readerReads bool) {
	t.Helper()
	for _, route := range oneWordRoutes {
		for _, reader := range []struct {
			login string
			reads bool
		}{{oneWordAuthor, true}, {hiddenStepsReader, readerReads}} {
			t.Run(reader.login+"'s keyword search for "+w.word+" alone on GET "+route, func(t *testing.T) {
				target := route + "?" + url.Values{"q": {w.word}, "keywords_only": {"true"}}.Encode()
				response := dispatchRequest(t, w.handler, http.MethodGet, target, nil, reader.login)
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s as %s: status=%d body=%s", target, reader.login, response.Code, response.Body.String())
				}
				answer := decodeBody[model.SearchResponse](t, response)
				held := map[string]bool{}
				for _, hit := range answer.Results {
					held[hit.Kind+" "+hit.ID] = true
				}
				for _, id := range w.readable {
					if !held["comment "+id] {
						t.Errorf("%s's search for %s answered %s, want %s among them", reader.login, w.word, w.resultLabels(answer.Results), w.label("comment", id))
					}
				}
				if held["comment "+w.third] != reader.reads {
					t.Errorf("%s's search for %s answered %s: holding %s is %t, want %t",
						reader.login, w.word, w.resultLabels(answer.Results), w.label("comment", w.third), !reader.reads, reader.reads)
				}
			})
		}
	}
}

// runOneWordRevocation runs the one-word revocation for word on a world that holds the third
// comment and on its twin, which makes every write of the world's but the third comment's: the
// same three hosts, the two readable comments and their hosts' recency.
//
// Both answer the reader's two-term search alike before the third comment is posted, and the twin
// answers the two readable comments tied, in their hosts' order of recency. Then the world posts
// the third comment on its own host, readable to the reader, and the keyword worker indexes it;
// posting it moves none of the readable comments' metadata. The fixture then seeds author-only
// visibility through graphseedtest.SeedAuthorOnly and writes an explicit keyword mark in the
// same transaction. This setup does not claim automatic production marking. The reader's
// two-term search on each route then equals the twin's in its set of hits, total and reachable
// before the keyword worker takes that mark and again after, since the keyword index's word
// statistics may still count the third comment until its scheduled rebuild (R2's exception);
// once the head's own scheduler has rebuilt the project's keyword index
// (requireScheduledKeywordRebuild), it equals the twin's in order too. At each moment the
// author's search for the one word answers the third comment and the reader's does not.
func runOneWordRevocation(t *testing.T, word string) {
	world := newOneWordWorld(t, word)
	twin := newOneWordWorld(t, word)
	never := twin.twoTermAnswers(t)

	t.Run("the twin answers the two readable comments, tied, in their hosts' order of recency", func(t *testing.T) {
		world.requireRecency(t)
		twin.requireRecency(t)
		want := fmt.Sprintf("total=2 reachable=2 broadened=false degraded=%q hits=[%s, %s]", "", oneWordMostlyAuroraLabel, oneWordMostlyTidewaterLabel)
		for _, request := range oneWordRequests() {
			if got := never[request.name]; got != want {
				t.Errorf("the twin's %s answered\n  %s\nwant\n  %s", request.name, got, want)
			}
		}
	})
	t.Run("before the third comment is posted, the world answers as the twin", func(t *testing.T) {
		world.requireTwoTermAnswers(t, never, "the twin's answer", false)
	})

	metadata := world.readableMetadata(t)
	world.postThird(t)
	t.Run("the third comment is readable and indexed before its access is taken away", func(t *testing.T) {
		world.requireThirdIndexed(t)
		world.requireThirdReadBy(t, true)
		answers := world.twoTermAnswers(t)
		for _, request := range oneWordRequests() {
			t.Logf("%s, the third comment readable: %s", request.name, answers[request.name])
			if hits := answers[request.name]; strings.Contains(hits, world.label("comment", world.third)) {
				t.Errorf("%s answered %s, which matches one word of the two-term query alone: %s", request.name, world.label("comment", world.third), hits)
			}
		}
	})
	t.Run("posting the third comment moves none of the readable comments' metadata", func(t *testing.T) {
		if got := world.readableMetadata(t); got != metadata {
			t.Errorf("the readable comments' metadata after the third comment was posted\n  %s\nwant the metadata before\n  %s", got, metadata)
		}
	})

	marksBefore := world.thirdMarks(t)
	world.writeVisibility(t, graphstore.KindComment, world.third, graphstore.VisibilityAuthor, "comment", world.third)
	marksAfter := world.thirdMarks(t)
	t.Run("access taken away, the seeded author-only comment has an explicit fixture keyword mark", func(t *testing.T) {
		if marksAfter <= marksBefore {
			t.Errorf("the fixture reserved %s but wrote no explicit keyword mark: %d marks before, %d after",
				world.label("comment", world.third), marksBefore, marksAfter)
		}
	})
	t.Run("access taken away, before the keyword worker takes the mark", func(t *testing.T) {
		world.requireTwoTermAnswers(t, never, "the answer on a fixture that never held the third comment", true)
		world.requireThirdReadBy(t, false)
	})

	world.index(t)
	t.Run("the keyword worker took the third comment's mark", func(t *testing.T) {
		if marks := world.thirdMarks(t); marks != 0 {
			t.Errorf("%d `keyword` marks of %s wait for the keyword worker after it ran, want none", marks, world.label("comment", world.third))
		}
	})
	t.Run("access taken away, after the keyword worker takes the mark", func(t *testing.T) {
		world.requireTwoTermAnswers(t, never, "the answer on a fixture that never held the third comment", true)
		world.requireThirdReadBy(t, false)
	})
	taken := time.Now()
	t.Run("access taken away, after the head's scheduler rebuilt the project's keyword index", func(t *testing.T) {
		requireScheduledKeywordRebuild(t, world.database, oneWordProject, taken)
		world.requireTwoTermAnswers(t, never, "the answer on a fixture that never held the third comment", false)
		world.requireThirdReadBy(t, false)
	})
	t.Run("taking the third comment's access away moves none of the readable comments' metadata", func(t *testing.T) {
		if got := world.readableMetadata(t); got != metadata {
			t.Errorf("the readable comments' metadata after the third comment was made author-only\n  %s\nwant the metadata before it was posted\n  %s", got, metadata)
		}
	})
}

// TestAOneWordCommentMadeAuthorOnlyChangesNoneOfTheReadersResults checks keyword-read isolation
// after a visibility-only revocation. Two readable comments have equal lengths and opposite
// counts of the query's two words. A third comment is indexed while readable, then made
// author-only. Both v1 routes must keep the twin's readable ids and counts before the worker
// takes the visibility mark and after it, and the twin's order too once the head's own scheduler
// has rebuilt the project's keyword index.
//
// Revoking a row that holds both words can move their document frequencies together without
// reversing result order. This fixture revokes a one-word row instead. Both words run because
// only one may reverse the chosen baseline order when the revoked row still counts.
func TestAOneWordCommentMadeAuthorOnlyChangesNoneOfTheReadersResults(t *testing.T) {
	t.Parallel()
	for _, word := range []string{"aurora", "tidewater"} {
		t.Run("the third comment holds "+word+" alone", func(t *testing.T) {
			t.Parallel()
			runOneWordRevocation(t, word)
		})
	}
}
