package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The measurement's opt-in and its configuration, each read once, by the test alone. It runs only
// where benchtime.DatabaseURLEnv names the restored, migrated and filled database and
// meaningSpeedModeEnv says what to do there; CI sets neither, so an ordinary run skips it.
const (
	// meaningSpeedModeEnv is prepare, which writes config.json, or sample, which times requests
	// by it.
	meaningSpeedModeEnv = "DISPATCH_MEANING_SPEED_MODE"
	// meaningSpeedOutEnv is an existing directory, which config.json and samples.jsonl are in.
	meaningSpeedOutEnv = "DISPATCH_MEANING_SPEED_OUT"
	// meaningSpeedScopeEnv is a sample's scope: project, a search naming config.json's project,
	// or all, a search naming none.
	meaningSpeedScopeEnv = "DISPATCH_MEANING_SPEED_SCOPE"
	// meaningSpeedRegimeEnv is a sample's cache regime: cold, one measured request, or warm, one
	// unmeasured request and meaningSpeedWarmRepetitions measured ones for each vector.
	meaningSpeedRegimeEnv = "DISPATCH_MEANING_SPEED_REGIME"
	// meaningSpeedVectorEnv is a cold sample's one vector, an index into config.json's vectors.
	meaningSpeedVectorEnv = "DISPATCH_MEANING_SPEED_VECTOR"
	// meaningSpeedVectorsEnv is how many of config.json's vectors a warm sample takes, from the
	// first; all of them when unset.
	meaningSpeedVectorsEnv = "DISPATCH_MEANING_SPEED_VECTORS"
	// meaningSpeedLabelEnv tags each record a sample writes.
	meaningSpeedLabelEnv = "DISPATCH_MEANING_SPEED_LABEL"
	// meaningSpeedDelayEnv, when set, is the milliseconds a sample's meaning transaction sleeps
	// before its statement (meaningSpeedDelayStatement): the negative control.
	meaningSpeedDelayEnv = "DISPATCH_MEANING_SPEED_DELAY_MS"
)

// The protocol's fixed numbers and the two files of the output directory.
const (
	// meaningSpeedConfigFile is what prepare writes and every sample reads.
	meaningSpeedConfigFile = "config.json"
	// meaningSpeedSamplesFile is what each sample appends one line to for each measured request.
	meaningSpeedSamplesFile = "samples.jsonl"
	// meaningSpeedVectorCount is how many stored vectors prepare selects.
	meaningSpeedVectorCount = 32
	// meaningSpeedDimensions is the width of embeddings.embedding, vector(1536) since migration
	// 0072, and of every vector cmd/dispatch-seed writes (embeddingDimensions).
	meaningSpeedDimensions = 1536
	// meaningSpeedWarmRepetitions is how many measured requests a warm sample makes of each
	// vector after its one unmeasured request.
	meaningSpeedWarmRepetitions = 5
)

// meaningSpeedScopeNames are the two scopes, in the order prepare resolves them.
var meaningSpeedScopeNames = []string{"project", "all"}

// meaningSpeedQueryCandidates are the query texts prepare tries, in order, taking the first the
// database proves matches nothing (meaningSpeedRun.proveNoMatch). Each is one token of letters
// with no vowel, which no word of cmd/dispatch-seed's vocabulary is (words.go: every word has a
// nucleus vowel), and no issue key form (searchKeyForms), so a search of it names no issue.
var meaningSpeedQueryCandidates = []string{"qzxjvkwp", "zqxvjkwb", "xjqzvkwf", "vkqzxjwb"}

// meaningSpeedSettingNames are the settings prepare reads from inside the build's own meaning
// transaction (beginMeaningScan): those searchMeaningScan and the bound set, and those of the
// server and session a plan's cost turns on.
var meaningSpeedSettingNames = []string{
	"statement_timeout", "client_connection_check_interval", "hnsw.ef_search", "hnsw.iterative_scan",
	"hnsw.max_scan_tuples", "jit", "work_mem", "shared_buffers", "effective_cache_size", "random_page_cost",
	"max_parallel_workers_per_gather", "plan_cache_mode",
}

// meaningSpeedCorpusSQL counts embeddings by kind and model: every row, the rows holding a vector,
// those vectors' smallest and largest vector_dims, and how many of them have a nonzero norm.
const meaningSpeedCorpusSQL = `select kind, coalesce(model, ''), count(*), count(embedding),
       coalesce(min(vector_dims(embedding)), 0), coalesce(max(vector_dims(embedding)), 0),
       count(*) filter (where vector_norm(embedding) > 0)
  from embeddings
 group by kind, model
 order by kind collate "C", coalesce(model, '') collate "C"`

// meaningSpeedSelectSQL is the protocol's selection: the $2 stored vectors of model $1 first by
// (md5(kind || ':' || id), kind, id), each with its text literal, its dimensions and its norm.
const meaningSpeedSelectSQL = `select e.kind, e.id, e.model, e.embedding::text, vector_dims(e.embedding), vector_norm(e.embedding)
  from embeddings e
 where e.model = $1 and e.embedding is not null
 order by md5(e.kind || ':' || e.id) collate "C", e.kind collate "C", e.id collate "C"
 limit $2`

// meaningSpeedRereadSQL reads one selected vector again by its kind and id: its text literal,
// whose digest config.json holds, and its values, the query vector a request binds.
const meaningSpeedRereadSQL = `select e.embedding::text, e.embedding::real[]
  from embeddings e
 where e.kind = $1 and e.id = $2 and e.model = $3 and e.embedding is not null`

// meaningSpeedProjectSQL is the protocol's project: the one with the most search_items rows, ties
// by its key, of the projects the projects table holds.
const meaningSpeedProjectSQL = `select si.project_key, count(*)
  from search_items si
  join projects p on p.key = si.project_key
 group by si.project_key
 order by count(*) desc, si.project_key collate "C"
 limit 1`

// meaningSpeedAssigneeSQL is project $1's default assignee where a people row holds that login:
// a person who has signed in (0068_people).
const meaningSpeedAssigneeSQL = `select p.default_assignee
  from projects p
 where p.key = $1 and exists (select 1 from people person where person.email = p.default_assignee)`

// meaningSpeedMatchesSQL is what a query text $1 matches outside the build's statements: its
// tsquery's node count and text, as every leg reads it (searchQOpener, websearch_to_tsquery), the
// rows of search_items that match it, and the rows of each of the five tables the keyword legs
// match it in (buildSearchKeywordLegs), with no filter of project, visibility or access.
const meaningSpeedMatchesSQL = `select numnode(websearch_to_tsquery('english', $1)), querytree(websearch_to_tsquery('english', $1)),
       (select count(*) from search_items si where si.search @@ websearch_to_tsquery('english', $1)),
       (select count(*) from issues i where i.search @@ websearch_to_tsquery('english', $1)),
       (select count(*) from document_search v where v.search @@ websearch_to_tsquery('english', $1)),
       (select count(*) from comments c where c.search @@ websearch_to_tsquery('english', $1)),
       (select count(*) from asks k where k.search @@ websearch_to_tsquery('english', $1)),
       (select count(*) from messages m where m.search @@ websearch_to_tsquery('english', $1))`

// meaningSpeedKeywordResultsSQL counts the results ($2 their kinds, $3 their ids) a keyword leg
// answered for query text $1: those whose own row matches the text in its kind's keyword source,
// the predicate each keyword arm selects its rows by (buildSearchKeywordLegs). A result of a kind
// outside the five counts as one, so a shape this does not know fails its record rather than
// passing it.
const meaningSpeedKeywordResultsSQL = `select count(*) from unnest($2::text[], $3::text[]) as r(kind, id)
 where case r.kind
   when 'issue' then exists (select 1 from issues i where i.key = r.id and i.search @@ websearch_to_tsquery('english', $1))
   when 'document' then exists (select 1 from document_search v where v.artifact_id = r.id::uuid and v.search @@ websearch_to_tsquery('english', $1))
   when 'comment' then exists (select 1 from comments c where c.id = r.id::uuid and c.search @@ websearch_to_tsquery('english', $1))
   when 'ask' then exists (select 1 from asks k where k.id = r.id::uuid and k.search @@ websearch_to_tsquery('english', $1))
   when 'message' then exists (select 1 from messages m where m.id = r.id::uuid and m.search @@ websearch_to_tsquery('english', $1))
   else true end`

// meaningSpeedIdentityReason is why each scope acts as the person meaningSpeedRun.resolveScopes
// chooses.
const meaningSpeedIdentityReason = "the chosen project's default assignee (projects.default_assignee), which a people row holds, " +
	"at a browser as optionalActor resolves a signed-in person (kind user, personCredential, proven): cmd/dispatch-seed writes " +
	"one person, seed@dispatch.invalid, as every seeded project's default assignee and the author of every row that is not a " +
	"session's (write_core.go, writeProjects), and writes no personal, broker or service-account credential, so that person's " +
	"browser cookie is the one credential the seeded corpus holds; both scopes act as that person, so they differ in the " +
	"project the search names alone, and each binds the viewer access.Resolve answers for it, as callerViewer does"

// meaningSpeedConfig is config.json: what prepare read and chose, and what every sample holds
// itself to.
type meaningSpeedConfig struct {
	Database   meaningSpeedDatabase         `json:"database"`
	Embeddings []meaningSpeedEmbeddings     `json:"embeddings"`
	Model      string                       `json:"model"`
	Vectors    []meaningSpeedVector         `json:"vectors"`
	Project    meaningSpeedProject          `json:"project"`
	Query      meaningSpeedQuery            `json:"query"`
	Scopes     map[string]meaningSpeedScope `json:"scopes"`
	Meaning    meaningSpeedSettings         `json:"meaning_transaction"`
}

// meaningSpeedDatabase is the server measured: its database, version() and every extension's
// version.
type meaningSpeedDatabase struct {
	Name       string            `json:"name"`
	Version    string            `json:"version"`
	Extensions map[string]string `json:"extensions"`
}

// meaningSpeedEmbeddings is one kind and model's count of embeddings (meaningSpeedCorpusSQL).
type meaningSpeedEmbeddings struct {
	Kind          string `json:"kind"`
	Model         string `json:"model"`
	Rows          int64  `json:"rows"`
	Vectors       int64  `json:"vectors"`
	MinDimensions int    `json:"min_dimensions"`
	MaxDimensions int    `json:"max_dimensions"`
	NonzeroNorms  int64  `json:"nonzero_norms"`
}

// meaningSpeedVector is one selected vector: its place in the selection, its kind, id and model,
// the SHA-256 of its text literal, its dimensions and its norm, never the vector itself.
type meaningSpeedVector struct {
	Index         int     `json:"index"`
	Kind          string  `json:"kind"`
	ID            string  `json:"id"`
	Model         string  `json:"model"`
	LiteralSHA256 string  `json:"literal_sha256"`
	Dimensions    int     `json:"dimensions"`
	Norm          float64 `json:"norm"`
}

// name is the vector's id as the protocol hashes and records it: its kind and id.
func (v meaningSpeedVector) name() string { return v.Kind + ":" + v.ID }

// meaningSpeedProject is the chosen project and its search_items rows.
type meaningSpeedProject struct {
	Key         string `json:"key"`
	SearchItems int64  `json:"search_items"`
}

// meaningSpeedIdentity is the person a scope acts as, the credential it presents and why.
type meaningSpeedIdentity struct {
	Kind       string   `json:"kind"`
	Login      string   `json:"login"`
	Proven     bool     `json:"proven"`
	Credential string   `json:"credential"`
	Scopes     []string `json:"scopes"`
	Reason     string   `json:"reason"`
}

// meaningSpeedScope is one scope: the project its search names (empty for every project), who it
// acts as and the viewer that resolves to, how many of the projects that viewer reads, whether the
// embeddings project_key fill reads finished where the statement choice reads it, and the shape
// meaningStatementFor chooses.
type meaningSpeedScope struct {
	Project       string               `json:"project"`
	Identity      meaningSpeedIdentity `json:"identity"`
	Viewer        model.Viewer         `json:"resolved_viewer"`
	ProjectsSeen  int                  `json:"projects_seen"`
	ProjectsTotal int                  `json:"projects_total"`
	Filled        *bool                `json:"filled"`
	Shape         string               `json:"statement_shape"`
}

// meaningSpeedQuery is the chosen query text and each candidate prepare tried for it.
type meaningSpeedQuery struct {
	Text       string                       `json:"text"`
	Candidates []meaningSpeedQueryCandidate `json:"candidates"`
}

// meaningSpeedQueryCandidate is one query text's proof: its tsquery, what of the corpus matches
// it (meaningSpeedMatchesSQL), and, where nothing does, the issues it names by key and what the
// build's own keyword path answers for it in each scope.
type meaningSpeedQueryCandidate struct {
	Text        string                               `json:"text"`
	Nodes       int                                  `json:"tsquery_nodes"`
	Tsquery     string                               `json:"tsquery"`
	SearchItems int64                                `json:"search_items_matches"`
	Sources     map[string]int64                     `json:"keyword_source_matches"`
	OwnKeys     map[string][]string                  `json:"own_issue_keys,omitempty"`
	Keyword     map[string]meaningSpeedKeywordAnswer `json:"keyword_path,omitempty"`
	Chosen      bool                                 `json:"chosen"`
	Rejected    string                               `json:"rejected,omitempty"`
}

// meaningSpeedKeywordAnswer is what one keyword-only search answered: its counts and its results.
type meaningSpeedKeywordAnswer struct {
	Total     *int `json:"total"`
	Reachable *int `json:"reachable"`
	Results   int  `json:"results"`
}

// meaningSpeedSettings is what the meaning transaction runs under: the build's bound, the
// statements beginMeaningScan runs before its statement, and each of meaningSpeedSettingNames as
// that transaction reads it.
type meaningSpeedSettings struct {
	BoundMS    int64             `json:"bound_ms"`
	Statements []string          `json:"statements"`
	Actual     map[string]string `json:"actual"`
}

// meaningSpeedSample is one line of samples.jsonl: one measured request.
type meaningSpeedSample struct {
	Label          string  `json:"label"`
	Regime         string  `json:"regime"`
	Scope          string  `json:"scope"`
	VectorIndex    int     `json:"vector_index"`
	VectorID       string  `json:"vector_id"`
	Repetition     int     `json:"repetition"`
	StartedAt      string  `json:"started_at"`
	ElapsedMS      float64 `json:"elapsed_ms"`
	Outcome        string  `json:"outcome"`
	Error          *string `json:"error"`
	Total          *int    `json:"total"`
	Reachable      *int    `json:"reachable"`
	Results        *int    `json:"results"`
	KeywordResults *int    `json:"keyword_results"`
	StatementShape string  `json:"statement_shape"`
	DelayMS        int     `json:"delay_ms"`
}

// meaningSpeedPlan is what one sample's environment asks of it.
type meaningSpeedPlan struct {
	scope   string
	regime  string
	label   string
	indices []int
	delayMS int
}

// meaningSpeedCall is one call of runMeaningSearch: its answer, the shape it ran (its trace's),
// when it started, its wall time and its error.
type meaningSpeedCall struct {
	response model.SearchResponse
	shape    string
	started  time.Time
	elapsed  time.Duration
	err      error
}

// meaningSpeedRun is one run of the measurement on the database it opened.
type meaningSpeedRun struct {
	t        *testing.T
	ctx      context.Context
	out      string
	database *store.Store
	served   *server
}

// meaningSpeedEmbedder is the server's embedder for the measurement. Its identity is the stored
// model, which runMeaningSearch binds as $11 (searchMeaningQueryArguments), so the arms read the
// corpus's own vectors; it embeds nothing, since every query vector is a stored one. No helper of
// the package answers an identity other than embed.BedrockModel (fakeEmbedder), which no seeded
// vector carries.
type meaningSpeedEmbedder struct{ identity string }

func (meaningSpeedEmbedder) Embed(context.Context, []string, embed.InputType) ([][]float32, error) {
	return nil, errors.New("the meaning speed measurement requests no embedding: its query vectors are stored ones")
}

func (e meaningSpeedEmbedder) Identity() string { return e.identity }

func (meaningSpeedEmbedder) Limits() embed.Limits { return embed.Limits{} }

// TestMeasureMeaningSpeed times the build's own meaning search on a restored copy of a seeded
// snapshot, migrated to the build's schema with every fill finished, by the fixed speed protocol
// of dispatch://INFRA-7302 (plan v45, Verification v14). The same file runs
// unchanged over c7bab323 with its own search.go or with the exact candidate's: it uses nothing
// either of them alone defines.
//
// Each request is runMeaningSearch on a server built as the package's tests build one
// (directServer, Deps{Store: ...}), with searchParameters as GET /api/v1/search fills them for a
// default page - no filter, every kind, searchDefaultLimit, offset 0, the reading of the text and
// the words it excludes - acting as the scope's person with the viewer access.Resolve answers for
// them, a stored vector as the query vector, and the build's own transaction settings
// (searchMeaningScan), statement choice (meaningStatementFor) and bound (searchBounds). The time
// recorded is that one call's wall time; connecting, reading config.json, re-reading the vector
// and resolving the viewer come before it, and the checks of its answer after it.
//
// DISPATCH_MEANING_SPEED_MODE=prepare opens the database as it is, migrates and writes nothing,
// and writes config.json (meaningSpeedRun.prepare); sample reads config.json and times requests
// by it (meaningSpeedRun.sample), one line of samples.jsonl for each measured request.
func TestMeasureMeaningSpeed(t *testing.T) {
	// Not parallel: a sample given DISPATCH_MEANING_SPEED_DELAY_MS replaces searchMeaningScan, the package variable every meaning search's transaction takes, and each record is one call's wall time, which a test beside it would share.
	databaseURL, mode := os.Getenv(benchtime.DatabaseURLEnv), os.Getenv(meaningSpeedModeEnv)
	if databaseURL == "" || mode == "" {
		t.Skipf("set %s to the restored, migrated and filled database and %s to prepare or sample, with %s naming a directory, to run the meaning speed measurement",
			benchtime.DatabaseURLEnv, meaningSpeedModeEnv, meaningSpeedOutEnv)
	}
	if mode != "prepare" && mode != "sample" {
		t.Fatalf("%s is %q: want prepare or sample", meaningSpeedModeEnv, mode)
	}
	out := os.Getenv(meaningSpeedOutEnv)
	if info, err := os.Stat(out); out == "" || err != nil || !info.IsDir() {
		t.Fatalf("%s is %q, which names no existing directory (%v)", meaningSpeedOutEnv, out, err)
	}
	m := &meaningSpeedRun{t: t, ctx: t.Context(), out: out, database: benchtime.OpenStore(t, databaseURL)}
	if mode == "prepare" {
		m.prepare()
		return
	}
	m.sample()
}

// serve builds the server the requests run on, its embedder's identity the stored model.
func (m *meaningSpeedRun) serve(identity string) {
	m.served = directServer(Deps{Store: m.database, Embedder: meaningSpeedEmbedder{identity: identity}})
}

// meaningSpeedActor is login at a browser, as optionalActor resolves a signed-in person: a user
// holding the cookie's credential (personCredential), which proved them.
func meaningSpeedActor(login string) model.Actor {
	return model.Actor{Kind: "user", ID: login, Credential: personCredential, Proven: true}
}

// meaningSpeedParameters is a search of text as the search route fills its parameters for a
// default page naming project (empty for every project), and as runSearch adds the words the text
// excludes; who is the acting reader (actingReader) and viewer what it may read (callerViewer).
func meaningSpeedParameters(text, project string, who model.Actor, viewer model.Viewer) searchParameters {
	reading := readSearchQuery(text)
	return searchParameters{text: text, project: project, limit: searchDefaultLimit, reading: &reading,
		excluded: reading.excludedWords(), who: who, viewer: viewer}
}

// meaningSpeedDigest is the SHA-256 of a vector's text literal, in hex.
func meaningSpeedDigest(literal string) string {
	sum := sha256.Sum256([]byte(literal))
	return hex.EncodeToString(sum[:])
}

// meaningSpeedDelayStatement is the negative control's sleep, run after the build's own settings
// in the statements beginMeaningScan runs before the meaning statement, so it is inside the timed
// call.
func meaningSpeedDelayStatement(milliseconds int) string {
	return fmt.Sprintf("select pg_sleep(%d/1000.0)", milliseconds)
}

// prepare reads the database and writes config.json, once: it refuses an existing one, and any
// proof that fails fails the test before anything is written.
func (m *meaningSpeedRun) prepare() {
	path := filepath.Join(m.out, meaningSpeedConfigFile)
	switch _, err := os.Lstat(path); {
	case err == nil:
		m.t.Fatalf("%s already exists, and prepare never overwrites it", path)
	case !errors.Is(err, fs.ErrNotExist):
		m.t.Fatalf("look for %s: %v", path, err)
	}
	if delay := os.Getenv(meaningSpeedDelayEnv); delay != "" {
		m.t.Fatalf("%s is %q: the delay is a sample's negative control, and prepare records the build's own settings", meaningSpeedDelayEnv, delay)
	}
	config := meaningSpeedConfig{Database: m.readDatabase()}
	config.Embeddings, config.Model = m.readCorpus()
	config.Vectors = m.selectVectors(config.Model)
	config.Project = m.chooseProject()
	m.serve(config.Model)
	config.Scopes = m.resolveScopes(config.Project.Key)
	config.Query = m.chooseQuery(config.Scopes)
	config.Meaning = m.readMeaningSettings()
	m.writeConfig(path, config)
}

// readDatabase reads the database's name, version() and extension versions.
func (m *meaningSpeedRun) readDatabase() meaningSpeedDatabase {
	database := meaningSpeedDatabase{Extensions: map[string]string{}}
	if err := m.database.Pool.QueryRow(m.ctx, `select current_database(), version()`).Scan(&database.Name, &database.Version); err != nil {
		m.t.Fatalf("read the database's version: %v", err)
	}
	rows, err := m.database.Pool.Query(m.ctx, `select extname, extversion from pg_extension`)
	if err != nil {
		m.t.Fatalf("read the extensions: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, version string
		if err := rows.Scan(&name, &version); err != nil {
			m.t.Fatalf("read an extension: %v", err)
		}
		database.Extensions[name] = version
	}
	if err := rows.Err(); err != nil {
		m.t.Fatalf("read the extensions: %v", err)
	}
	return database
}

// readCorpus counts embeddings by kind and model and answers the stored model: the one model that
// holds vectors. An empty corpus, a vector of other than meaningSpeedDimensions, and vectors of
// more than one model, or of none named, each fail the test: the protocol selects within the one
// stored model, and cmd/dispatch-seed writes one (embeddings.go, embeddingModel).
func (m *meaningSpeedRun) readCorpus() ([]meaningSpeedEmbeddings, string) {
	rows, err := m.database.Pool.Query(m.ctx, meaningSpeedCorpusSQL)
	if err != nil {
		m.t.Fatalf("count the embeddings: %v", err)
	}
	defer rows.Close()
	var counts []meaningSpeedEmbeddings
	for rows.Next() {
		var count meaningSpeedEmbeddings
		if err := rows.Scan(&count.Kind, &count.Model, &count.Rows, &count.Vectors, &count.MinDimensions, &count.MaxDimensions, &count.NonzeroNorms); err != nil {
			m.t.Fatalf("read a count of embeddings: %v", err)
		}
		counts = append(counts, count)
	}
	if err := rows.Err(); err != nil {
		m.t.Fatalf("count the embeddings: %v", err)
	}
	var models []string
	for _, count := range counts {
		if count.Vectors == 0 {
			continue
		}
		if count.MinDimensions != meaningSpeedDimensions || count.MaxDimensions != meaningSpeedDimensions {
			m.t.Fatalf("the %s vectors of model %q have %d to %d dimensions, not %d: %+v", count.Kind, count.Model,
				count.MinDimensions, count.MaxDimensions, meaningSpeedDimensions, counts)
		}
		if !slices.Contains(models, count.Model) {
			models = append(models, count.Model)
		}
	}
	if len(models) == 0 {
		m.t.Fatalf("the corpus holds no stored vector, so there is nothing to search by: %+v", counts)
	}
	if len(models) != 1 || models[0] == "" {
		m.t.Fatalf("vectors of models %q are stored, where the protocol selects within one named stored model: %+v", models, counts)
	}
	return counts, models[0]
}

// selectVectors selects the protocol's meaningSpeedVectorCount stored vectors of model identity
// (meaningSpeedSelectSQL) and fails the test unless there are that many, each of
// meaningSpeedDimensions with a nonzero norm.
func (m *meaningSpeedRun) selectVectors(identity string) []meaningSpeedVector {
	rows, err := m.database.Pool.Query(m.ctx, meaningSpeedSelectSQL, identity, meaningSpeedVectorCount)
	if err != nil {
		m.t.Fatalf("select the stored vectors: %v", err)
	}
	defer rows.Close()
	var vectors []meaningSpeedVector
	for rows.Next() {
		var vector meaningSpeedVector
		var literal string
		if err := rows.Scan(&vector.Kind, &vector.ID, &vector.Model, &literal, &vector.Dimensions, &vector.Norm); err != nil {
			m.t.Fatalf("read a selected vector: %v", err)
		}
		vector.Index, vector.LiteralSHA256 = len(vectors), meaningSpeedDigest(literal)
		vectors = append(vectors, vector)
	}
	if err := rows.Err(); err != nil {
		m.t.Fatalf("select the stored vectors: %v", err)
	}
	if len(vectors) != meaningSpeedVectorCount {
		m.t.Fatalf("selected %d stored vectors of model %q, want %d", len(vectors), identity, meaningSpeedVectorCount)
	}
	for _, vector := range vectors {
		if vector.Dimensions != meaningSpeedDimensions || !(vector.Norm > 0) {
			m.t.Fatalf("selected vector %d (%s) has %d dimensions and norm %v, want %d and a nonzero norm",
				vector.Index, vector.name(), vector.Dimensions, vector.Norm, meaningSpeedDimensions)
		}
	}
	return vectors
}

// chooseProject chooses the protocol's project (meaningSpeedProjectSQL).
func (m *meaningSpeedRun) chooseProject() meaningSpeedProject {
	var project meaningSpeedProject
	if err := m.database.Pool.QueryRow(m.ctx, meaningSpeedProjectSQL).Scan(&project.Key, &project.SearchItems); err != nil {
		m.t.Fatalf("choose the project with the most search_items rows: %v", err)
	}
	return project
}

// resolveScopes resolves both scopes' person (meaningSpeedIdentityReason) as the server resolves a
// caller, and holds each to what it must read: the project scope the chosen project, the scope of
// every project every project the projects table holds. Each records the shape meaningStatementFor
// chooses for it; the project scope's must be the one a finished embeddings project_key fill
// chooses, since the protocol times a copy with every fill finished.
func (m *meaningSpeedRun) resolveScopes(project string) map[string]meaningSpeedScope {
	var login string
	if err := m.database.Pool.QueryRow(m.ctx, meaningSpeedAssigneeSQL, project).Scan(&login); err != nil {
		m.t.Fatalf("read project %s's default assignee, a person who has signed in: %v", project, err)
	}
	projects := m.readProjects()
	actor := meaningSpeedActor(login)
	viewer, err := access.Resolve(m.ctx, m.database.Pool, actor)
	if err != nil {
		m.t.Fatalf("resolve what %s may read: %v", login, err)
	}
	reads := func(key string) bool { return viewer.All || slices.Contains(viewer.Sees, key) }
	seen := 0
	for _, key := range projects {
		if reads(key) {
			seen++
		}
	}
	identity := meaningSpeedIdentity{Kind: actor.Kind, Login: login, Proven: actor.Proven, Credential: "a signed-in browser's cookie (personCredential)",
		Scopes: actor.Credential.Scopes, Reason: meaningSpeedIdentityReason}
	scopes := map[string]meaningSpeedScope{}
	for _, name := range meaningSpeedScopeNames {
		named := project
		if name == "all" {
			named = ""
		}
		switch {
		case name == "project" && !reads(project):
			m.t.Fatalf("%s does not read project %s: %+v", login, project, viewer)
		case name == "all" && seen != len(projects):
			m.t.Fatalf("%s reads %d of the %d projects, so is no reader of every project: %+v", login, seen, len(projects), viewer)
		}
		scope := meaningSpeedScope{Project: named, Identity: identity, Viewer: viewer, ProjectsSeen: seen, ProjectsTotal: len(projects)}
		scope.Shape, scope.Filled = m.statementShape(meaningSpeedParameters("", named, actor.Recorded(), viewer))
		if name == "project" && (scope.Filled == nil || !*scope.Filled) {
			m.t.Fatalf("the embeddings project_key fill reads unfinished, so a search of project %s runs the %s statement: the protocol times a copy with every fill finished", project, scope.Shape)
		}
		scopes[name] = scope
	}
	return scopes
}

// readProjects is every project's key.
func (m *meaningSpeedRun) readProjects() []string {
	rows, err := m.database.Pool.Query(m.ctx, `select key from projects order by key collate "C"`)
	if err != nil {
		m.t.Fatalf("read the projects: %v", err)
	}
	defer rows.Close()
	var projects []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			m.t.Fatalf("read a project: %v", err)
		}
		projects = append(projects, key)
	}
	if err := rows.Err(); err != nil {
		m.t.Fatalf("read the projects: %v", err)
	}
	return projects
}

// statementShape is the shape meaningStatementFor chooses for parameters, read as runMeaningSearch
// reads it: the fill's progress (embeddingProjectKeysFilled) only where it can change the choice,
// an unfiltered search naming a project, and filled nil where it is not read.
func (m *meaningSpeedRun) statementShape(parameters searchParameters) (string, *bool) {
	filtered := parameters.filtered()
	var filled *bool
	if !filtered && parameters.project != "" {
		tx, err := m.database.Pool.Begin(m.ctx)
		if err != nil {
			m.t.Fatalf("open a transaction to read the embeddings project_key fill: %v", err)
		}
		done := embeddingProjectKeysFilled(m.ctx, tx)
		_ = tx.Rollback(context.WithoutCancel(m.ctx))
		filled = &done
	}
	_, shape := meaningStatementFor(parameters.kinds.statements(), parameters.project, filled != nil && *filled, filtered)
	return shape, filled
}

// chooseQuery takes the first of meaningSpeedQueryCandidates that matches nothing
// (proveNoMatch), and records every candidate it tried.
func (m *meaningSpeedRun) chooseQuery(scopes map[string]meaningSpeedScope) meaningSpeedQuery {
	var query meaningSpeedQuery
	for _, text := range meaningSpeedQueryCandidates {
		candidate := m.proveNoMatch(text, scopes)
		candidate.Chosen = candidate.Rejected == ""
		query.Candidates = append(query.Candidates, candidate)
		if candidate.Chosen {
			query.Text = text
			return query
		}
	}
	m.t.Fatalf("every query candidate matches something: %+v", query.Candidates)
	return query
}

// proveNoMatch holds text to the protocol's query: one token the search route takes, read as one
// plain word, that no row of search_items or of the five keyword sources matches, that names no
// issue by key, and for which the build's own keyword path (runKeywordSearch, under the build's
// bound) answers no row in either scope. A candidate that matches is rejected with the reason; a
// read that fails fails the test.
func (m *meaningSpeedRun) proveNoMatch(text string, scopes map[string]meaningSpeedScope) meaningSpeedQueryCandidate {
	candidate := meaningSpeedQueryCandidate{Text: text}
	if problem := searchTextProblem(text); problem != nil {
		m.t.Fatalf("query candidate %q is no text the search route takes: %s", text, problem.message)
	}
	if reading := readSearchQuery(text); !slices.Equal(reading.words, []string{text}) || len(reading.excluded) > 0 {
		m.t.Fatalf("query candidate %q is not read as one plain word: %+v", text, reading)
	}
	var issues, documents, comments, asks, messages int64
	if err := m.database.Pool.QueryRow(m.ctx, meaningSpeedMatchesSQL, text).Scan(&candidate.Nodes, &candidate.Tsquery, &candidate.SearchItems,
		&issues, &documents, &comments, &asks, &messages); err != nil {
		m.t.Fatalf("count what %q matches: %v", text, err)
	}
	candidate.Sources = map[string]int64{"issues": issues, "document_search": documents, "comments": comments, "asks": asks, "messages": messages}
	if candidate.Nodes != 1 {
		candidate.Rejected = fmt.Sprintf("its tsquery %q has %d nodes, not one token", candidate.Tsquery, candidate.Nodes)
		return candidate
	}
	if matched := candidate.SearchItems + issues + documents + comments + asks + messages; matched > 0 {
		candidate.Rejected = fmt.Sprintf("%d rows of search_items and the keyword sources match it", matched)
		return candidate
	}
	candidate.OwnKeys, candidate.Keyword = map[string][]string{}, map[string]meaningSpeedKeywordAnswer{}
	var rejected []string
	for _, name := range meaningSpeedScopeNames {
		scope := scopes[name]
		parameters := meaningSpeedParameters(text, scope.Project, meaningSpeedActor(scope.Identity.Login).Recorded(), scope.Viewer)
		keys, err := m.served.searchOwnIssueKeys(m.ctx, parameters)
		if err != nil {
			m.t.Fatalf("read the issues %q names by key: %v", text, err)
		}
		if keys == nil {
			keys = []string{}
		}
		candidate.OwnKeys[name] = keys
		response, err := m.served.runKeywordSearch(m.ctx, parameters, searchStatementBound)
		if err != nil {
			m.t.Fatalf("search %q by keyword alone in scope %s: %v", text, name, err)
		}
		answer := meaningSpeedKeywordAnswer{Total: response.Total, Reachable: response.Reachable, Results: len(response.Results)}
		candidate.Keyword[name] = answer
		if len(keys) > 0 || answer.Total == nil || *answer.Total != 0 || answer.Reachable == nil || *answer.Reachable != 0 || answer.Results != 0 {
			rejected = append(rejected, fmt.Sprintf("in scope %s it names issues %q and the keyword path answers %d results", name, keys, answer.Results))
		}
	}
	candidate.Rejected = strings.Join(rejected, "; ")
	return candidate
}

// readMeaningSettings reads what the meaning transaction runs under: the build's bound, the
// statements beginMeaningScan runs, and meaningSpeedSettingNames as a transaction it opened reads
// them.
func (m *meaningSpeedRun) readMeaningSettings() meaningSpeedSettings {
	bound, _ := m.served.searchBounds(m.ctx)
	settings := meaningSpeedSettings{BoundMS: bound.Milliseconds(), Statements: searchScanSettings(searchMeaningScan, bound), Actual: map[string]string{}}
	tx, err := m.served.beginMeaningScan(m.ctx)
	if err != nil {
		m.t.Fatalf("open the build's meaning transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(m.ctx)) }()
	rows, err := tx.Query(m.ctx, `select setting.name, coalesce(current_setting(setting.name, true), '') from unnest($1::text[]) as setting(name)`,
		meaningSpeedSettingNames)
	if err != nil {
		m.t.Fatalf("read the meaning transaction's settings: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			m.t.Fatalf("read a setting of the meaning transaction: %v", err)
		}
		settings.Actual[name] = value
	}
	if err := rows.Err(); err != nil {
		m.t.Fatalf("read the meaning transaction's settings: %v", err)
	}
	return settings
}

// writeConfig writes config to path, which it creates and never replaces; a write that fails
// removes what it created.
func (m *meaningSpeedRun) writeConfig(path string, config meaningSpeedConfig) {
	encoded, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		m.t.Fatalf("encode %s: %v", path, err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		m.t.Fatalf("create %s, which prepare never overwrites: %v", path, err)
	}
	_, err = file.Write(append(encoded, '\n'))
	if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
		_ = os.Remove(path)
		m.t.Fatalf("write %s: %v", path, err)
	}
	m.t.Logf("wrote %s: model %s, %d vectors, project %s with %d search_items rows, query %q, shapes %s and %s",
		path, config.Model, len(config.Vectors), config.Project.Key, config.Project.SearchItems, config.Query.Text,
		config.Scopes["project"].Shape, config.Scopes["all"].Shape)
}

// sample times the requests its environment asks for (readPlan) by config.json: it re-reads each
// vector it takes and refuses one whose literal digest differs, resolves the scope's person again
// and refuses a viewer other than config.json's, and only then times anything. Each measured
// request is one line of samples.jsonl. A warm sample's five measured requests of one vector run
// one after another, its answers checked and written once all five have run. A timeout or an error
// is a record and never stops the run.
func (m *meaningSpeedRun) sample() {
	config := m.readConfig()
	plan := m.readPlan()
	scope, ok := config.Scopes[plan.scope]
	if !ok {
		m.t.Fatalf("config.json holds no scope %q", plan.scope)
	}
	m.serve(config.Model)
	values := make([][]float32, len(plan.indices))
	for i, index := range plan.indices {
		values[i] = m.reread(config.Vectors[index])
	}
	actor := meaningSpeedActor(scope.Identity.Login)
	viewer, err := access.Resolve(m.ctx, m.database.Pool, actor)
	if err != nil {
		m.t.Fatalf("resolve what %s may read: %v", scope.Identity.Login, err)
	}
	got, err := json.Marshal(viewer)
	if err != nil {
		m.t.Fatalf("encode %s's viewer: %v", scope.Identity.Login, err)
	}
	want, err := json.Marshal(scope.Viewer)
	if err != nil {
		m.t.Fatalf("encode config.json's viewer: %v", err)
	}
	if !bytes.Equal(got, want) {
		m.t.Fatalf("%s now resolves to %s, where config.json holds %s", scope.Identity.Login, got, want)
	}
	parameters := meaningSpeedParameters(config.Query.Text, scope.Project, actor.Recorded(), viewer)
	if plan.delayMS > 0 {
		original := searchMeaningScan
		searchMeaningScan = slices.Concat(original, []string{meaningSpeedDelayStatement(plan.delayMS)})
		defer func() { searchMeaningScan = original }()
	}
	path := filepath.Join(m.out, meaningSpeedSamplesFile)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		m.t.Fatalf("open %s: %v", path, err)
	}
	defer func() {
		if err := errors.Join(file.Sync(), file.Close()); err != nil {
			m.t.Errorf("close %s: %v", path, err)
		}
	}()
	for i, index := range plan.indices {
		vector := config.Vectors[index]
		repetitions := 1
		if plan.regime == "warm" {
			repetitions = meaningSpeedWarmRepetitions
			warming := m.call(parameters, values[i])
			m.t.Logf("unmeasured request of vector %d (%s): shape %s, %v, error %v", index, vector.name(), warming.shape, warming.elapsed, warming.err)
		}
		calls := make([]meaningSpeedCall, repetitions)
		for repetition := range calls {
			calls[repetition] = m.call(parameters, values[i])
		}
		for repetition, call := range calls {
			m.write(file, m.record(plan, scope, vector, repetition+1, call, config.Query.Text))
		}
	}
}

// readConfig reads config.json and holds it to the shape prepare writes.
func (m *meaningSpeedRun) readConfig() meaningSpeedConfig {
	path := filepath.Join(m.out, meaningSpeedConfigFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		m.t.Fatalf("read %s, which prepare writes: %v", path, err)
	}
	var config meaningSpeedConfig
	if err := json.Unmarshal(raw, &config); err != nil {
		m.t.Fatalf("decode %s: %v", path, err)
	}
	if config.Model == "" || config.Query.Text == "" || len(config.Vectors) != meaningSpeedVectorCount {
		m.t.Fatalf("%s names model %q, query %q and %d vectors, want a model, a query and %d vectors",
			path, config.Model, config.Query.Text, len(config.Vectors), meaningSpeedVectorCount)
	}
	for index, vector := range config.Vectors {
		if vector.Index != index {
			m.t.Fatalf("%s holds vector %d at place %d", path, vector.Index, index)
		}
	}
	return config
}

// readPlan reads what the sample's environment asks of it, refusing a value outside the
// contract: the scope, the regime with its vector or its count of vectors, a label, and the delay.
func (m *meaningSpeedRun) readPlan() meaningSpeedPlan {
	plan := meaningSpeedPlan{scope: os.Getenv(meaningSpeedScopeEnv), regime: os.Getenv(meaningSpeedRegimeEnv), label: os.Getenv(meaningSpeedLabelEnv)}
	if !slices.Contains(meaningSpeedScopeNames, plan.scope) {
		m.t.Fatalf("%s is %q: want one of %q", meaningSpeedScopeEnv, plan.scope, meaningSpeedScopeNames)
	}
	if plan.label == "" {
		m.t.Fatalf("%s is unset: every record of a sample carries its label", meaningSpeedLabelEnv)
	}
	vector, vectors := os.Getenv(meaningSpeedVectorEnv), os.Getenv(meaningSpeedVectorsEnv)
	switch plan.regime {
	case "cold":
		if vectors != "" {
			m.t.Fatalf("%s is %q: a cold sample takes one vector, %s", meaningSpeedVectorsEnv, vectors, meaningSpeedVectorEnv)
		}
		plan.indices = []int{m.envNumber(meaningSpeedVectorEnv, vector, 0, meaningSpeedVectorCount-1)}
	case "warm":
		if vector != "" {
			m.t.Fatalf("%s is %q: a warm sample takes the first %s vectors", meaningSpeedVectorEnv, vector, meaningSpeedVectorsEnv)
		}
		count := meaningSpeedVectorCount
		if vectors != "" {
			count = m.envNumber(meaningSpeedVectorsEnv, vectors, 1, meaningSpeedVectorCount)
		}
		for index := range count {
			plan.indices = append(plan.indices, index)
		}
	default:
		m.t.Fatalf("%s is %q: want cold or warm", meaningSpeedRegimeEnv, plan.regime)
	}
	if delay := os.Getenv(meaningSpeedDelayEnv); delay != "" {
		plan.delayMS = m.envNumber(meaningSpeedDelayEnv, delay, 1, int(searchStatementBound.Milliseconds()))
	}
	return plan
}

// envNumber is the integer value of the variable name, which must lie from low to high.
func (m *meaningSpeedRun) envNumber(name, value string, low, high int) int {
	number, err := strconv.Atoi(value)
	if err != nil || number < low || number > high {
		m.t.Fatalf("%s is %q: want an integer from %d to %d", name, value, low, high)
	}
	return number
}

// reread reads one selected vector again by its kind and id (meaningSpeedRereadSQL) and refuses it
// when its literal's digest is not config.json's.
func (m *meaningSpeedRun) reread(vector meaningSpeedVector) []float32 {
	var literal string
	var values []float32
	if err := m.database.Pool.QueryRow(m.ctx, meaningSpeedRereadSQL, vector.Kind, vector.ID, vector.Model).Scan(&literal, &values); err != nil {
		m.t.Fatalf("re-read vector %d (%s): %v", vector.Index, vector.name(), err)
	}
	if digest := meaningSpeedDigest(literal); digest != vector.LiteralSHA256 {
		m.t.Fatalf("vector %d (%s) now has literal digest %s, where config.json holds %s", vector.Index, vector.name(), digest, vector.LiteralSHA256)
	}
	if len(values) != meaningSpeedDimensions {
		m.t.Fatalf("vector %d (%s) reads as %d values, want %d", vector.Index, vector.name(), len(values), meaningSpeedDimensions)
	}
	return values
}

// call runs one request: runMeaningSearch, timed alone, on a context carrying a search trace as
// runSearch's does, from which the shape the call ran is read.
func (m *meaningSpeedRun) call(parameters searchParameters, vector []float32) meaningSpeedCall {
	trace := newSearchTrace()
	ctx := withSearchTrace(m.ctx, trace)
	started := time.Now()
	response, err := m.served.runMeaningSearch(ctx, parameters, vector)
	elapsed := time.Since(started)
	return meaningSpeedCall{response: response, shape: trace.shape, started: started, elapsed: elapsed, err: err}
}

// record is call's line of samples.jsonl. Its outcome is ok for an answer, timeout where Postgres
// ended the statement at the build's bound (endedSearchStatement), and error otherwise; an ok or
// timeout record turns error where an answer holds a result a keyword leg answered, where that
// count cannot be read, or where the call ran another shape than config.json names for the scope.
func (m *meaningSpeedRun) record(plan meaningSpeedPlan, scope meaningSpeedScope, vector meaningSpeedVector, repetition int, call meaningSpeedCall, text string) meaningSpeedSample {
	sample := meaningSpeedSample{Label: plan.label, Regime: plan.regime, Scope: plan.scope, VectorIndex: vector.Index, VectorID: vector.name(),
		Repetition: repetition, StartedAt: call.started.UTC().Format(time.RFC3339Nano), ElapsedMS: float64(call.elapsed.Microseconds()) / 1000,
		StatementShape: call.shape, DelayMS: plan.delayMS}
	var messages, problems []string
	var ended *endedSearchStatement
	switch {
	case call.err == nil:
		sample.Outcome = "ok"
		results := len(call.response.Results)
		sample.Total, sample.Reachable, sample.Results = call.response.Total, call.response.Reachable, &results
		keyword, err := m.keywordResults(text, call.response.Results)
		if err != nil {
			problems = append(problems, "count the results a keyword leg answered: "+err.Error())
		} else {
			sample.KeywordResults = &keyword
			if keyword > 0 {
				problems = append(problems, fmt.Sprintf("%d of the %d results hold the query text, so a keyword leg answered them", keyword, results))
			}
		}
	case errors.As(call.err, &ended):
		sample.Outcome = "timeout"
		messages = append(messages, call.err.Error())
	default:
		sample.Outcome = "error"
		messages = append(messages, call.err.Error())
	}
	if (call.err == nil || call.shape != "") && call.shape != scope.Shape {
		problems = append(problems, fmt.Sprintf("the call ran the %q statement, where config.json names %q for scope %s", call.shape, scope.Shape, plan.scope))
	}
	if len(problems) > 0 {
		messages = append(messages, fmt.Sprintf("an outcome of %s made error: %s", sample.Outcome, strings.Join(problems, "; ")))
		sample.Outcome = "error"
	}
	if len(messages) > 0 {
		joined := strings.Join(messages, "; ")
		sample.Error = &joined
	}
	return sample
}

// keywordResults counts the results a keyword leg answered for text
// (meaningSpeedKeywordResultsSQL).
func (m *meaningSpeedRun) keywordResults(text string, results []model.SearchResult) (int, error) {
	if len(results) == 0 {
		return 0, nil
	}
	kinds, ids := make([]string, len(results)), make([]string, len(results))
	for i, result := range results {
		kinds[i], ids[i] = result.Kind, result.ID
	}
	var count int
	err := m.database.Pool.QueryRow(m.ctx, meaningSpeedKeywordResultsSQL, text, kinds, ids).Scan(&count)
	return count, err
}

// write appends sample to samples.jsonl as one line and logs it.
func (m *meaningSpeedRun) write(file *os.File, sample meaningSpeedSample) {
	line, err := json.Marshal(sample)
	if err != nil {
		m.t.Fatalf("encode a sample: %v", err)
	}
	if _, err := file.Write(append(line, '\n')); err != nil {
		m.t.Fatalf("append a sample to %s: %v", file.Name(), err)
	}
	m.t.Logf("sample %s", line)
}
