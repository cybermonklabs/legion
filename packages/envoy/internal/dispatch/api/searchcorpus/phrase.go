package searchcorpus

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// PhraseKey is the Key of the phrase corpus's template (PhraseFilled). It names the corpus's
// sizes, so a change to them is a new template on every server, and a server restored from an
// archive made before the change holds none of that name.
const PhraseKey = "searchcorpus phrase: 200 fillers of 1,500 characters, 40 posts and 1 needle of 30,000, 1 in 4 edited before the cut, 3 edits after (v1)"

// The phrase corpus's sizes (PhraseFull). A post's text holds the three words of PhraseWords:
// apart in each of the chaff, together in the needle. A post edited before the cut
// (PhraseReplacedEvery) has its first version replaced at the cut, and each edit after the cut
// starts a version no search at the cut may read, so most of the versions that hold the words are no
// version at the cut.
// Each word-bearing version is long enough to store its search vector out of line.
const (
	PhraseChaff         = 40
	PhraseNeedles       = 1
	PhraseChars         = 30000
	PhraseReplacedEvery = 4
	PhraseEditsAfter    = 3
	PhraseFiller        = 200
	PhraseFillerChars   = 1500
	PhraseSeed          = 3786
)

// PhraseWords are the words of the phrase the case searches for.
var PhraseWords = [3]string{"copper", "lantern", "whistle"}

// PhraseSizes is how much of the corpus a write writes: the full corpus (PhraseFull), or the race
// build's copy, which writes fewer of each.
type PhraseSizes struct {
	Chaff, Filler, EditsAfter int
}

// PhraseFull is the full corpus's sizes, the corpus PhraseKey names.
var PhraseFull = PhraseSizes{Chaff: PhraseChaff, Filler: PhraseFiller, EditsAfter: PhraseEditsAfter}

// PhraseHolds is how a text holds PhraseWords.
type PhraseHolds int

const (
	PhraseNone PhraseHolds = iota
	PhraseApart
	PhraseTogether
)

// PhraseText is a text of about chars characters of random four-letter words, a paragraph break
// each 400 words, that holds PhraseWords as holds says.
func PhraseText(random *rand.Rand, chars int, holds PhraseHolds) string {
	words := make([]string, 0, chars/5+len(PhraseWords))
	for range chars / 5 {
		word := make([]byte, 4)
		for index := range word {
			word[index] = byte('a' + random.IntN(26))
		}
		words = append(words, string(word))
	}
	switch holds {
	case PhraseApart:
		words[1], words[len(words)/2], words[len(words)-2] = PhraseWords[0], PhraseWords[1], PhraseWords[2]
	case PhraseTogether:
		words = slices.Insert(words, 1, PhraseWords[:]...)
	}
	var text strings.Builder
	for index, word := range words {
		switch {
		case index == 0:
		case index%400 == 0:
			text.WriteString("\n\n")
		default:
			text.WriteByte(' ')
		}
		text.WriteString(word)
	}
	return text.String()
}

// Phrase is what a write of the phrase corpus wrote and measured. The full corpus's is kept in the
// database as its census (CensusTable), so a case on a database cloned from the template reads it
// from there, whichever program wrote the template.
type Phrase struct {
	// Issue is the issue the posts are on, and Spec its spec's artifact.
	Issue string `json:"issue"`
	Spec  string `json:"spec"`
	// Posts are the chaff and the needles, in the order written, and Needles says of each whether
	// it holds the phrase (PhraseTogether).
	Posts   []string        `json:"posts"`
	Needles map[string]bool `json:"needles"`
	// Cut is the cut, asof.Cut's String: the database's clock once the writes before it had
	// settled.
	Cut string `json:"cut"`
	// Census is the corpus check's reading (CheckPhrase), and Relations the keyword table's pages
	// once the write settled them, which a restored copy must hold (CheckRestored).
	Census    PhraseCensus `json:"census"`
	Relations []Relation   `json:"relations"`
	// Digest covers the searched tables' rows, omitting the random and physical identifiers
	// named by the package's Digest function.
	Digest string `json:"digest"`
	// TextBytes is the bytes of the texts the posts were written and edited with, fillers included:
	// what the keyword table's fill reads from the event log.
	TextBytes int `json:"text_bytes"`
}

// CutAt is the corpus's cut.
func (p Phrase) CutAt() (asof.Cut, error) {
	cut, err := asof.ParseCut(p.Cut)
	if err != nil {
		return asof.Cut{}, fmt.Errorf("the phrase corpus's cut %q: %w", p.Cut, err)
	}
	return cut, nil
}

// CheckNeedles requires an expectation for every post the corpus wrote and for no other id, the
// sizes' count of posts and needles, and in database a comment on the corpus's issue for each post
// whose text holds the phrase's words, together where the post is a needle and apart where it is
// not.
func (p Phrase) CheckNeedles(ctx context.Context, database *store.Store, sizes PhraseSizes) error {
	count := 0
	for _, needle := range p.Needles {
		if needle {
			count++
		}
	}
	if posts := sizes.Chaff + PhraseNeedles; len(p.Posts) != posts || len(p.Needles) != posts || count != PhraseNeedles {
		return fmt.Errorf("the phrase corpus lists %d posts, %d expectations and %d needles; its sizes name %d posts and %d needles",
			len(p.Posts), len(p.Needles), count, posts, PhraseNeedles)
	}
	ids := make([]string, 0, len(p.Posts))
	needles := make([]bool, 0, len(p.Posts))
	for _, id := range p.Posts {
		needle, ok := p.Needles[id]
		if !ok {
			return fmt.Errorf("the phrase corpus's post %s has no expectation", id)
		}
		if slices.Contains(ids, id) {
			return fmt.Errorf("the phrase corpus lists its post %s twice", id)
		}
		ids, needles = append(ids, id), append(needles, needle)
	}
	var missing, misheld int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) filter (where c.id is null),
		       count(*) filter (where c.id is not null and (
		         not (c.body ~ ('\m' || $4 || '\M') and c.body ~ ('\m' || $5 || '\M') and c.body ~ ('\m' || $6 || '\M'))
		         or (strpos(c.body, $4 || ' ' || $5 || ' ' || $6) > 0) <> post.needle))
		  from unnest($1::uuid[], $2::bool[]) as post(id, needle)
		  left join public.comments c on c.id = post.id and c.issue_key = $3 and c.deleted_at is null`,
		ids, needles, p.Issue, PhraseWords[0], PhraseWords[1], PhraseWords[2]).Scan(&missing, &misheld); err != nil {
		return fmt.Errorf("read the phrase corpus's posts: %w", err)
	}
	if missing != 0 || misheld != 0 {
		return fmt.Errorf("of the phrase corpus's %d posts, %d are no live comment on %s and %d hold the phrase's words otherwise than their expectation says",
			len(ids), missing, p.Issue, misheld)
	}
	return nil
}

var phraseDigestTables = []string{
	"artifact_deletions", "artifact_versions", "artifacts", "asks", "comments", "document_blocks",
	"document_search", "events", "graph_nodes", "graph_tuples", "issues", "messages", "projects",
	"search_coverage_issues", "search_text_versions", "search_text_versions_fill", "search_text_versions_spec",
}

// CheckDigest compares the clone's keyword corpus with the census from the writer.
func (p Phrase) CheckDigest(ctx context.Context, database *store.Store) error {
	digest, err := Digest(ctx, database, phraseDigestTables)
	if err != nil {
		return err
	}
	if digest != p.Digest {
		return fmt.Errorf("the phrase corpus content digest is %s; the census names %q", digest, p.Digest)
	}
	return nil
}

// Server starts a Dispatch API server on database for a write's requests.
type Server func(ctx context.Context, database *store.Store) (API, error)

// API is a started server.
type API interface {
	http.Handler
	// Settle waits for the work the server's writes started beside their answers, and for the
	// server's event horizon to reach them, as the search-at-a-cut tests' world does before it
	// reads a cut or fills the keyword table (searchAtCutWorld.settle).
	Settle(ctx context.Context) error
	// Stop ends the server and waits until the work it started beside its answers has ended.
	Stop() error
}

// ReachMargin is the keyword table's reach margin the corpus is written and searched with
// (store.Store's TextVersionsReachMargin): the margin of the search-at-a-cut tests' stores.
const ReachMargin = 50 * time.Millisecond

// PhraseFilled is the full phrase corpus's template. A Bazel action writes it once, through
// server, on the stepped clock of its PostgreSQL server (cmd/buildsearchcorpus), and archives
// the template for the measured case to clone.
func PhraseFilled(server Server, clock Clock) storetest.Filled {
	return storetest.Filled{Key: PhraseKey, Snapshot: true, Fill: func(ctx context.Context, database *store.Store) error {
		corpus, err := WritePhrase(ctx, database, server, clock, PhraseFull)
		if err != nil {
			return err
		}
		corpus.Digest, err = Digest(ctx, database, phraseDigestTables)
		if err != nil {
			return err
		}
		return keepCensus(ctx, database, PhraseKey, corpus)
	}}
}

// ReadPhrase reads the census of the full phrase corpus from a database cloned from its
// template.
func ReadPhrase(ctx context.Context, database *store.Store) (Phrase, error) {
	var corpus Phrase
	err := readCensus(ctx, database, PhraseKey, &corpus)
	return corpus, err
}

// WritePhrase writes the phrase corpus of sizes on database, as alice, through servers that server
// starts, and settles it for the bound's reads. It fails on any write the server refuses or answers
// with no id, and where the corpus is not the one the bound is about (CheckPhrase).
//
// The writes before the cut run on one server, which it settles (API.Settle) and stops, so their
// background work has ended and the event log is safe up to them before it reads the cut from the
// database's clock. Once clock has moved past the cut, a second server writes the edits after it,
// and is settled and stopped too. Then the keyword table is filled to a reach at or past the cut,
// vacuumed and analyzed, and vacuumed again until an index-only count of it reads no row from its
// heap (SettleKeywordTable). clock ticks before each write, so each write's rows carry their own
// time.
func WritePhrase(ctx context.Context, database *store.Store, server Server, clock Clock, sizes PhraseSizes) (Phrase, error) {
	database.TextVersionsReachMargin = ReachMargin
	random := rand.New(rand.NewPCG(PhraseSeed, 1))
	before, err := server(ctx, database)
	if err != nil {
		return Phrase{}, fmt.Errorf("start the server of the writes before the cut: %w", err)
	}
	writes := &phraseWrites{ctx: ctx, api: before, database: database, clock: clock}
	corpus := Phrase{Needles: map[string]bool{}}
	text := func(chars int, holds PhraseHolds) string {
		written := PhraseText(random, chars, holds)
		corpus.TextBytes += len(written)
		return written
	}
	corpus.Issue, corpus.Spec = writes.issue("PHRASEB", "Survey the canal locks", "The lock keeper's log.")
	for range sizes.Filler {
		writes.comment(corpus.Issue, text(PhraseFillerChars, PhraseNone))
	}
	holds := map[string]PhraseHolds{}
	for index := range sizes.Chaff + PhraseNeedles {
		holding := PhraseApart
		if index >= sizes.Chaff {
			holding = PhraseTogether
		}
		id := writes.comment(corpus.Issue, text(PhraseChars, holding))
		if index%PhraseReplacedEvery == 0 {
			writes.edit(id, text(PhraseChars, holding))
		}
		corpus.Posts, holds[id], corpus.Needles[id] = append(corpus.Posts, id), holding, holding == PhraseTogether
	}
	if err := cmp.Or(writes.err, before.Settle(ctx), before.Stop()); err != nil {
		return Phrase{}, err
	}
	if _, err := events.NewHorizon(database.Pool).Await(ctx); err != nil {
		return Phrase{}, fmt.Errorf("await the event log's safe horizon before the cut: %w", err)
	}
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		return Phrase{}, fmt.Errorf("read the database's clock for the cut: %w", err)
	}
	cut := asof.CutAt(now)
	corpus.Cut = cut.String()
	if err := clock.Past(ctx, database, cut.Time()); err != nil {
		return Phrase{}, err
	}

	after, err := server(ctx, database)
	if err != nil {
		return Phrase{}, fmt.Errorf("start the server of the edits after the cut: %w", err)
	}
	writes.api = after
	for range sizes.EditsAfter {
		for _, id := range corpus.Posts {
			writes.edit(id, text(PhraseChars, holds[id]))
		}
	}
	if err := cmp.Or(writes.err, after.Settle(ctx), after.Stop()); err != nil {
		return Phrase{}, err
	}
	if err := fillPast(ctx, database, clock, cut); err != nil {
		return Phrase{}, err
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum analyze"); err != nil {
		return Phrase{}, fmt.Errorf("vacuum the database: %w", err)
	}
	if _, err := SettleKeywordTable(ctx, database); err != nil {
		return Phrase{}, err
	}
	if corpus.Census, err = CheckPhrase(ctx, database, cut, sizes); err != nil {
		return Phrase{}, err
	}
	if err := corpus.CheckNeedles(ctx, database, sizes); err != nil {
		return Phrase{}, err
	}
	if corpus.Relations, err = keywordRelations(ctx, database); err != nil {
		return Phrase{}, err
	}
	return corpus, nil
}

// fillAttempts bounds the keyword fills fillPast runs before it gives up on a reach at the cut.
const fillAttempts = 200

// fillPast moves clock past the cut by the store's reach margin, then fills the keyword table
// (textversions.FillToHorizon) until the reach it stores is at or past the cut, as a test's
// fillTextVersionsPast does.
func fillPast(ctx context.Context, database *store.Store, clock Clock, cut asof.Cut) error {
	if err := clock.Past(ctx, database, cut.Time().Add(cmp.Or(database.TextVersionsReachMargin, time.Second))); err != nil {
		return err
	}
	var stored *time.Time
	for range fillAttempts {
		if err := textversions.FillToHorizon(ctx, database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
			return fmt.Errorf("fill the keyword table: %w", err)
		}
		if err := database.Pool.QueryRow(ctx, `
			select (select reach from public.search_text_versions_fill where id = 1 and rules >= $1)
		`, store.TextVersionsRules).Scan(&stored); err != nil {
			return fmt.Errorf("read the keyword table's stored reach: %w", err)
		}
		if stored != nil && !stored.Before(cut.Time()) {
			return nil
		}
		if err := clock.Tick(ctx, database); err != nil {
			return err
		}
	}
	return fmt.Errorf("the keyword table's fill stored the reach %v after %d fills, short of the cut %s", stored, fillAttempts, cut)
}

// phraseWrites sends a write's requests as alice and keeps the first failure, so the write stops
// at it.
type phraseWrites struct {
	ctx      context.Context
	api      http.Handler
	database *store.Store
	clock    Clock
	err      error
}

func (w *phraseWrites) send(method, target string, body any, want int) *httptest.ResponseRecorder {
	if w.err != nil {
		return nil
	}
	if err := w.clock.Tick(w.ctx, w.database); err != nil {
		w.err = err
		return nil
	}
	data, err := json.Marshal(body)
	if err != nil {
		w.err = fmt.Errorf("encode the body of %s %s: %w", method, target, err)
		return nil
	}
	request := httptest.NewRequestWithContext(w.ctx, method, target, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	w.api.ServeHTTP(response, request)
	if want != 0 && response.Code != want || want == 0 && response.Code/100 != 2 {
		w.err = fmt.Errorf("%s %s as alice: status=%d body=%s", method, target, response.Code, response.Body.String())
		return nil
	}
	return response
}

// decode reads response's body into value where the request succeeded, and names what it lacks.
func (w *phraseWrites) decode(response *httptest.ResponseRecorder, what string, value any) {
	if response == nil {
		return
	}
	if err := json.Unmarshal(response.Body.Bytes(), value); err != nil {
		w.err = fmt.Errorf("decode %s %q: %w", what, response.Body.String(), err)
	}
}

func (w *phraseWrites) issue(project, title, spec string) (key, artifact string) {
	w.send(http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": project + " project"}, http.StatusCreated)
	var issue struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	w.decode(w.send(http.MethodPost, "/api/v1/issues", map[string]string{"project": project, "title": title, "spec": spec}, http.StatusCreated),
		"the created issue", &issue)
	if w.err == nil && (issue.Key == "" || issue.PrimaryArtifactID == "") {
		w.err = fmt.Errorf("the created issue names key %q and spec %q; want both", issue.Key, issue.PrimaryArtifactID)
	}
	return issue.Key, issue.PrimaryArtifactID
}

func (w *phraseWrites) comment(issue, body string) string {
	var comment model.Comment
	w.decode(w.send(http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body}, 0), "the posted comment", &comment)
	if w.err == nil && comment.ID == "" {
		w.err = fmt.Errorf("the comment posted on %s answers no id", issue)
	}
	return comment.ID
}

func (w *phraseWrites) edit(id, body string) {
	w.send(http.MethodPatch, "/api/v1/comments/"+id, map[string]any{"body": body}, 0)
}

// PhraseCensus is CheckPhrase's reading of the keyword table.
type PhraseCensus struct {
	// Versions is the table's rows and Pages its pages.
	Versions int `json:"versions"`
	Pages    int `json:"pages"`
	// Holding is the versions that hold the three words, After those of them that started after
	// the cut, Replaced those that a later version replaced at or before the cut, OutOfLine those
	// whose vector is stored out of line, and Size their vectors' mean size in bytes.
	Holding   int     `json:"holding"`
	After     int     `json:"after"`
	Replaced  int     `json:"replaced"`
	OutOfLine int     `json:"out_of_line"`
	Size      float64 `json:"size"`
}

func (c PhraseCensus) String() string {
	return fmt.Sprintf("the keyword table holds %d versions in %d pages; %d of them hold the phrase's words: %d started after the cut, %d were replaced before it, %d are versions at the cut; %d have their vector stored out of line, of %.0f bytes on average",
		c.Versions, c.Pages, c.Holding, c.After, c.Replaced, c.Holding-c.After-c.Replaced, c.OutOfLine, c.Size)
}

// CheckPhrase requires the word-bearing versions that sizes name and checks that their vectors
// are stored out of line.
func CheckPhrase(ctx context.Context, database *store.Store, cut asof.Cut, sizes PhraseSizes) (PhraseCensus, error) {
	var census PhraseCensus
	if err := database.Pool.QueryRow(ctx, `
		select count(*),
		       count(*) filter (where v.started_at > $1),
		       count(*) filter (where v.started_at <= $1 and exists (
		         select from public.search_text_versions l
		          where l.kind = v.kind and l.id = v.id and l.event_seq > v.event_seq and l.started_at <= $1)),
		       count(*) filter (where pg_column_toast_chunk_id(v.search) is not null),
		       coalesce(avg(pg_column_size(v.search)), 0),
		       (select count(*) from public.search_text_versions),
		       (select relpages from pg_class where oid = 'public.search_text_versions'::regclass)
		  from public.search_text_versions v
		 where v.search @@ to_tsquery('english', $2)`,
		cut.Time(), strings.Join(PhraseWords[:], " & ")).Scan(&census.Holding, &census.After, &census.Replaced, &census.OutOfLine,
		&census.Size, &census.Versions, &census.Pages); err != nil {
		return census, fmt.Errorf("read the keyword table's versions of the phrase's words: %w", err)
	}
	return census, census.check(sizes)
}

func (c PhraseCensus) check(sizes PhraseSizes) error {
	posts := sizes.Chaff + PhraseNeedles
	after := posts * sizes.EditsAfter
	replaced := (posts + PhraseReplacedEvery - 1) / PhraseReplacedEvery
	holding := posts + after + replaced
	if c.Holding != holding || c.After != after || c.Replaced != replaced || c.OutOfLine != holding {
		return fmt.Errorf("the phrase sizes name %d word-bearing versions, %d after the cut, %d replaced at or before the cut and %d stored out of line; %s",
			holding, after, replaced, holding, c)
	}
	return nil
}
