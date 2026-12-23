package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestThePlannedAuthorsDealTheGroupsOverTheVersionsNoReadNames holds plannedAuthors to the dealing
// rule of dispatch://INFRA-7290/artifact/facts-contract-md §5 (Versions), the one the seed follows:
// of an artifact of versions 2 to 6, a version a read names with its own facts takes its read's
// authors (null where they are), and the others, 2, 5 (whose read gives no facts of its own) and
// 6, take the groups in ascending number, the first group's two first. Its negative control: a
// version outside the artifact's, one the groups run out before, and an artifact with no facts
// are planned nothing, so the upload keeps its own.
func TestThePlannedAuthorsDealTheGroupsOverTheVersionsNoReadNames(t *testing.T) {
	t.Parallel()
	session := func(id string) []actor { return []actor{{"kind": "session", "id": id}} }
	given := true
	a := seedArtifact{Name: "doc-1", Kind: "doc", Versions: 5, Newest: 6, Reads: []seedRead{
		{Number: 3, Representation: "markdown", Authors: new(session("read-3")), Summary: &given, Named: &given},
		{Number: 4, Representation: "markdown", Summary: &given, Named: &given},
		{Number: 5, Representation: "markdown"},
	}, Facts: &seedArtifactFacts{Authors: []seedAuthorsGroup{{N: 2, Authors: session("group-1")}, {N: 1, Authors: session("group-2")}}}}
	for _, row := range []struct {
		number  int
		authors []actor
		planned bool
	}{
		{1, nil, false},
		{2, session("group-1"), true},
		{3, session("read-3"), true},
		{4, nil, true},
		{5, session("group-1"), true},
		{6, session("group-2"), true},
		{7, nil, false},
	} {
		if authors, planned := plannedAuthors(a, row.number); planned != row.planned || !reflect.DeepEqual(authors, row.authors) {
			t.Errorf("version %d is planned %v (%t), want %v (%t)", row.number, authors, planned, row.authors, row.planned)
		}
	}
	short := a
	short.Facts = &seedArtifactFacts{Authors: []seedAuthorsGroup{{N: 2, Authors: session("group-1")}}}
	if authors, planned := plannedAuthors(short, 6); planned {
		t.Errorf("version 6, past the groups, is planned %v", authors)
	}
	bare := a
	bare.Facts = nil
	if authors, planned := plannedAuthors(bare, 2); planned {
		t.Errorf("version 2 of an artifact with no facts is planned %v", authors)
	}
}

// TestThePlannedSummariesDealTheFactsOverTheVersionsNoReadNames holds plannedSummary to the
// dealing rule of dispatch://INFRA-7290/artifact/facts-contract-md §5 (Versions), as the seed's
// rowFacts deals it: of an artifact of versions 2 to 6 whose facts give two summaries and one name,
// a version a read names with its own facts takes its read's summary and name (3 a summary, 4 the
// name alone), and the others, 2, 5 (whose read gives no facts of its own) and 6, at their places:
// 2 and 5 a summary, Version <n>, 2 alone the name, and 6 neither, null. Its negative control: a
// version outside the artifact's, and one no read names of an artifact with no facts, are planned
// nothing, so the upload keeps its own; a read's own facts stand without the artifact's.
func TestThePlannedSummariesDealTheFactsOverTheVersionsNoReadNames(t *testing.T) {
	t.Parallel()
	given, not := true, false
	a := seedArtifact{Name: "doc-1", Kind: "doc", Versions: 5, Newest: 6, Reads: []seedRead{
		{Number: 3, Representation: "markdown", Authors: new([]actor{}), Summary: &given, Named: &not},
		{Number: 4, Representation: "markdown", Summary: &not, Named: &given},
		{Number: 5, Representation: "markdown"},
	}, Facts: &seedArtifactFacts{versionFacts: versionFacts{Summaries: 2, Named: 1}}}
	summary := func(n int) *string { text := "Version " + strconv.Itoa(n); return &text }
	for _, row := range []struct {
		number  int
		summary *string
		named   bool
		planned bool
	}{
		{1, nil, false, false},
		{2, summary(2), true, true},
		{3, summary(3), false, true},
		{4, nil, true, true},
		{5, summary(5), false, true},
		{6, nil, false, true},
		{7, nil, false, false},
	} {
		got, named, planned := plannedSummary(a, row.number)
		if planned != row.planned || named != row.named || !reflect.DeepEqual(got, row.summary) {
			t.Errorf("version %d is planned the summary %s, named %t (%t), want %s, %t (%t)", row.number, textOrNone(got), named, planned,
				textOrNone(row.summary), row.named, row.planned)
		}
	}
	bare := a
	bare.Facts = nil
	if got, named, planned := plannedSummary(bare, 2); planned {
		t.Errorf("version 2 of an artifact with no facts is planned the summary %s, named %t", textOrNone(got), named)
	}
	_, _, outside := plannedSummary(a, 7)
	_, _, bareTwo := plannedSummary(bare, 2)
	t.Logf("negative control, version 7 outside the artifact's and version 2 of an artifact with no facts: planned %t and %t", outside, bareTwo)
	if got, _, planned := plannedSummary(bare, 3); !planned || !reflect.DeepEqual(got, summary(3)) {
		t.Errorf("version 3, whose read gives its own facts, of an artifact with no facts is planned %s (%t), want Version 3", textOrNone(got), planned)
	}
}

// textOrNone is *p, or "none" for nil, for test messages.
func textOrNone(p *string) string {
	if p == nil {
		return "none"
	}
	return strconv.Quote(*p)
}

// issueReadsWritesSchemaDDL is the part of Dispatch's schema the writes' restores read and write
// (internal/dispatch/store/migrations: 0001_init's issues, artifacts and artifact_versions with its
// summary and named, the asks columns of 0001, 0007_ask_resolution with its checks,
// 20261125163550_asks_node, and 0018_ask_blocks' asks_block_id_unique, which 0127 keys by the id's
// hash, one ask of a block of a document either way), with the columns they name and no other. A
// full Dispatch is not this package's to start (loopCheckSchemaDDL).
const issueReadsWritesSchemaDDL = `
create table public.issues (key text primary key, closed_at timestamptz);
create table public.artifacts (id uuid primary key, ref_key text not null unique);
create table public.artifact_versions (
  artifact_id uuid not null references public.artifacts(id), number integer not null, markdown text,
  authors jsonb not null default '[]', summary text, named boolean not null default false, unique (artifact_id, number));
create table public.asks (
  id uuid primary key default gen_random_uuid(), block_artifact_id uuid references public.artifacts(id),
  block_id text, options jsonb not null, state text not null default 'open', answer jsonb, resolution jsonb,
  node_kind text, node_address text,
  constraint asks_state_check check (state in ('open', 'answered', 'resolved')),
  constraint asks_resolution_state_check check ((state = 'resolved') = (resolution is not null)),
  constraint asks_answer_state_check check ((state = 'answered') = (answer is not null)));
create unique index asks_block_id_unique on public.asks (block_artifact_id, block_id) where block_id is not null`

// TestTheWritesRestoreWhatAnUploadCannotSet holds the writes to what they restore after their
// uploads, in the stack's database (dispatch://INFRA-7290/artifact/facts-contract-md §6), against
// a stub of the stack's upload route that stores each upload as the next version under the
// writer's credential, of no summary and no name, and, as the settlement does after the upload
// commits, makes an ask of each of its ask blocks a second and a half later: the uploaded version
// takes the authors, the summary (Version <n>) and the name its shape plans for its number
// (§5 Versions), and each ask of doc-1's three ask blocks the state captured of the block at its
// place, answered (its answer by a person of the run, selecting the first of its options, with
// words, its node cleared), resolved (a resolution, its node cleared) or open (untouched). Its
// negative control is doc-2, whose ask the stub never makes: the step fails naming doc-2 and not
// doc-1, whose asks it set, and doc-2's version, which its shape plans no authors, summary or name
// for, keeps the upload's.
func TestTheWritesRestoreWhatAnUploadCannotSet(t *testing.T) {
	pool := loopTestDB(t)
	ctx := context.Background()
	const doc1, doc2 = "1a1a1a1a-0000-4000-8000-000000000001", "1a1a1a1a-0000-4000-8000-000000000002"
	if _, err := pool.Exec(ctx, issueReadsWritesSchemaDDL); err != nil {
		t.Fatal(err)
	}
	// The SQL seed's rows: the two documents and their versions before the uploads.
	for _, statement := range []string{
		`insert into public.artifacts values ($1, 'PRJA-1/doc-1'), ($2, 'PRJA-1/doc-2')`,
		`insert into public.artifact_versions (artifact_id, number, markdown) values ($1, 1, 'x'), ($1, 2, 'x'), ($2, 1, 'x')`,
	} {
		if _, err := pool.Exec(ctx, statement, doc1, doc2); err != nil {
			t.Fatal(err)
		}
	}
	const uploader = `[{"kind": "session", "id": "loadgen-issue-reads-writes"}]`
	askBlock := regexp.MustCompile(`:::ask\{#([^\s}]+)`)
	var settled sync.WaitGroup
	t.Cleanup(settled.Wait)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name    string `json:"name"`
			Content string `json:"content"`
		}
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/issues/PRJA-1/artifacts" || json.NewDecoder(r.Body).Decode(&body) != nil {
			http.NotFound(w, r)
			return
		}
		ref := "PRJA-1/" + body.Name
		if _, err := pool.Exec(r.Context(), `insert into public.artifact_versions (artifact_id, number, markdown, authors)
			select a.id, coalesce((select max(number) from public.artifact_versions where artifact_id = a.id), 0) + 1, $2, $3::jsonb
			from public.artifacts a where a.ref_key = $1`, ref, body.Content, uploader); err != nil {
			t.Errorf("store the upload of %s: %v", ref, err)
		}
		if body.Name != "doc-2" {
			settled.Go(func() {
				time.Sleep(1500 * time.Millisecond)
				for _, match := range askBlock.FindAllStringSubmatch(body.Content, -1) {
					if _, err := pool.Exec(context.Background(), `insert into public.asks (block_artifact_id, block_id, options, node_kind, node_address)
						select a.id, $2, '[{"label": "Yes", "description": "one"}, {"label": "No", "description": "two"}]', 'ask', gen_random_uuid()::text
						from public.artifacts a where a.ref_key = $1`, ref, match[1]); err != nil {
						t.Errorf("make the ask of block %s of %s: %v", match[1], ref, err)
					}
				}
			})
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()

	session := func(ids ...string) []actor {
		out := []actor{}
		for _, id := range ids {
			out = append(out, actor{"kind": "session", "id": id})
		}
		return out
	}
	given := true
	shapes := []seedShape{{Key: "PRJA-1", Artifacts: []seedArtifact{
		{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Primary: true, Versions: 3, Bytes: 1500, TextTarget: true,
			Reads: []seedRead{{Number: 1, Representation: "markdown", Bytes: 100, Authors: new(session("session-1")), Summary: &given, Named: &given}},
			Facts: &seedArtifactFacts{Authors: []seedAuthorsGroup{{N: 1, Authors: session("session-2")}, {N: 1, Authors: session("session-3", "session-4")}},
				versionFacts: versionFacts{Summaries: 2, Named: 2}}},
		{Name: "doc-2", Filename: "doc-2.md", Kind: "doc", Versions: 2, Bytes: 700, TextTarget: true},
	}}}
	writes := writesFile{Documents: []writesDocument{
		{Artifact: "doc-1", OwnerKind: "issue", Owner: "PRJA-1",
			Newest: writesText{Number: 3, Bytes: 850, Blocks: []writesBlock{{Type: "paragraph", Bytes: 400}, {Type: "ask", Bytes: 150}, {Type: "ask", Bytes: 150}, {Type: "ask", Bytes: 150}}},
			Asks:   []writesAsk{{State: "answered", Selected: 1, Answer: true, AnsweredBy: true}, {State: "resolved"}, {State: "open"}}},
		{Artifact: "doc-2", OwnerKind: "issue", Owner: "PRJA-1",
			Newest: writesText{Number: 2, Bytes: 550, Blocks: []writesBlock{{Type: "paragraph", Bytes: 400}, {Type: "ask", Bytes: 150}}},
			Asks:   []writesAsk{{State: "answered", Selected: 1, AnsweredBy: true}}},
	}}
	w := &issueReadsWriter{api: newAPI(srv.URL, "token", 1), pool: pool, shapes: shapes, writes: writes,
		artifacts: shapeArtifacts(shapes), ids: map[artifactRef]string{}, counts: map[string]int{}, askWait: 3 * time.Second}
	for _, step := range []func(context.Context) error{w.resolveIDs, w.writeNewest, w.writeAuthors, w.writeSummaries} {
		if err := step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	err := w.writeAskStates(ctx)
	if err == nil || !strings.Contains(err.Error(), "PRJA-1/doc-2") || strings.Contains(err.Error(), "PRJA-1/doc-1") {
		t.Fatalf("the ask states = %v, want a failure naming PRJA-1/doc-2 alone, whose asks never came", err)
	}
	t.Logf("negative control, a document whose asks the settlement never makes: %v", err)

	authorsOf := func(artifact string, number int) []actor {
		t.Helper()
		var raw []byte
		if err := pool.QueryRow(ctx, `select authors from public.artifact_versions where artifact_id = $1 and number = $2`, artifact, number).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var authors []actor
		if err := json.Unmarshal(raw, &authors); err != nil {
			t.Fatal(err)
		}
		return authors
	}
	planned, _ := plannedAuthors(shapes[0].Artifacts[0], 3)
	if got := authorsOf(doc1, 3); !reflect.DeepEqual(got, session("session-3", "session-4")) || !reflect.DeepEqual(got, planned) {
		t.Errorf("doc-1's uploaded version 3 holds the authors %v, want the shape's plan %v", got, planned)
	}
	if got := authorsOf(doc2, 2); !reflect.DeepEqual(got, session("loadgen-issue-reads-writes")) {
		t.Errorf("doc-2's uploaded version 2, which its shape plans no authors for, holds %v, want the upload's", got)
	}
	summaryOf := func(artifact string, number int) (*string, bool) {
		t.Helper()
		var summary *string
		var named bool
		if err := pool.QueryRow(ctx, `select summary, named from public.artifact_versions where artifact_id = $1 and number = $2`, artifact, number).Scan(&summary, &named); err != nil {
			t.Fatal(err)
		}
		return summary, named
	}
	plannedText, plannedNamed, _ := plannedSummary(shapes[0].Artifacts[0], 3)
	if summary, named := summaryOf(doc1, 3); summary == nil || *summary != "Version 3" || !named || !reflect.DeepEqual(summary, plannedText) || named != plannedNamed {
		t.Errorf("doc-1's uploaded version 3 holds the summary %s and named %t, want the shape's plan, Version 3 and named", textOrNone(summary), named)
	}
	summary, named := summaryOf(doc2, 2)
	if summary != nil || named {
		t.Errorf("doc-2's uploaded version 2, which its shape plans no summary for, holds the summary %s and named %t, want the upload's, none", textOrNone(summary), named)
	}
	t.Logf("negative control, doc-2's version 2, whose shape plans no summary: the upload's summary %s, named %t", textOrNone(summary), named)

	type asked struct {
		State  string
		Answer *struct {
			User     string
			Selected []string
			Text     *string
			At       time.Time
		}
		Resolved *struct {
			Kind, Reason string
			Actor        actor
			At           time.Time
		}
		NodeKind *string
	}
	rows, err := pool.Query(ctx, `select block_id, state, answer, resolution, node_kind from public.asks where block_artifact_id = $1 order by block_id`, doc1)
	if err != nil {
		t.Fatal(err)
	}
	asks := map[string]asked{}
	for rows.Next() {
		var block string
		var a asked
		var answer, resolution []byte
		if err := rows.Scan(&block, &a.State, &answer, &resolution, &a.NodeKind); err != nil {
			t.Fatal(err)
		}
		if answer != nil {
			if err := json.Unmarshal(answer, &a.Answer); err != nil {
				t.Fatal(err)
			}
		}
		if resolution != nil {
			if err := json.Unmarshal(resolution, &a.Resolved); err != nil {
				t.Fatal(err)
			}
		}
		asks[block] = a
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(asks) != 3 {
		t.Fatalf("doc-1 holds the asks %+v, want one of each of its three ask blocks", asks)
	}
	answered, resolved, open := asks["t2"], asks["t3"], asks["t4"]
	if answered.State != "answered" || answered.Answer == nil || answered.Answer.User != "person-1@example.com" ||
		!reflect.DeepEqual(answered.Answer.Selected, []string{"Yes"}) || answered.Answer.Text == nil || answered.Answer.At.IsZero() || answered.NodeKind != nil {
		t.Errorf("the first ask block's ask is %+v (answer %+v), want it answered by person-1@example.com selecting Yes, with words and no node", answered, answered.Answer)
	}
	if resolved.State != "resolved" || resolved.Answer != nil || resolved.Resolved == nil || resolved.Resolved.Kind != "resolved" ||
		resolved.Resolved.Actor["kind"] != "session" || resolved.NodeKind != nil {
		t.Errorf("the second ask block's ask is %+v (resolution %+v), want it resolved, of kind resolved, by a session, with no node", resolved, resolved.Resolved)
	}
	if open.State != "open" || open.Answer != nil || open.Resolved != nil || open.NodeKind == nil || *open.NodeKind != "ask" {
		t.Errorf("the third ask block's ask is %+v, want it open and its node kept", open)
	}
	for name, want := range map[string]int{
		"uploaded ask blocks' asks set answered":                                      1,
		"uploaded ask blocks' asks set resolved":                                      1,
		"uploaded versions given the authors their shape plans":                       1,
		"uploaded versions whose shape plans no authors (the upload's kept)":          1,
		"uploaded versions given the summary and the name their shape plans":          1,
		"uploaded versions whose shape plans no summary and name (the upload's kept)": 1,
	} {
		if w.counts[name] != want {
			t.Errorf("the writes count %d %s, want %d", w.counts[name], name, want)
		}
	}
}

// reviewHashDDL is the part of Dispatch's schema writeReviewHashes reads and writes beside
// issueReadsWritesSchemaDDL's: 0014_artifact_reviews' artifact_reviews with 0120's event_seq, the
// columns docs.ReviewOrder orders by and no other. The test runs migration
// 20261105084017_artifact_review_content_sha256 itself on it, its hash columns and its triggers.
const reviewHashDDL = `
create table public.artifact_reviews (
  id uuid primary key default gen_random_uuid(), artifact_id uuid not null references public.artifacts(id),
  version integer not null, created_at timestamptz not null default now(), event_seq bigint)`

// TestTheWritesHashTheReviewsOfTheVersionsTheyUpload holds writeReviewHashes to the hash of a
// review whose version the writes upload, against the insert and update triggers of migration
// 20261105084017 and a stub of the stack's upload route that stores each upload as the next
// version: doc-1's latest review, which production hashed, names version 3, which the seed left to
// the writes, so the insert trigger found no row and stored null; once the writes upload version 3,
// the step hashes it (source backfill) and counts it, and leaves its earlier review's insert hash as
// it was. Its negative controls: the same review after the upload and without the step holds no
// hash; doc-2, whose latest review names a version nobody wrote, fails the step, named, and doc-1
// does not; doc-3, whose review production did not hash (a bytes version), is left without one.
func TestTheWritesHashTheReviewsOfTheVersionsTheyUpload(t *testing.T) {
	pool := loopTestDB(t)
	ctx := context.Background()
	migration, err := os.ReadFile(filepath.Join("..", "internal", "dispatch", "store", "migrations", "20261105084017_artifact_review_content_sha256.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	for _, ddl := range []string{issueReadsWritesSchemaDDL, reviewHashDDL, string(migration)} {
		if _, err := pool.Exec(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	const doc1, doc2, doc3 = "7b7b7b7b-0000-4000-8000-000000000001", "7b7b7b7b-0000-4000-8000-000000000002", "7b7b7b7b-0000-4000-8000-000000000003"
	// The SQL seed's rows: the versions it wrote, then the reviews, the insert trigger hashing each
	// that names a Markdown version it wrote (doc-1's of version 2) and no other.
	for _, statement := range []string{
		`insert into public.artifacts values ($1, 'PRJA-1/doc-1'), ($2, 'PRJA-1/doc-2'), ($3, 'PRJA-1/doc-3')`,
		`insert into public.artifact_versions (artifact_id, number, markdown) values ($1, 1, 'x'), ($1, 2, 'y'), ($2, 1, 'z'), ($3, 1, null)`,
		`insert into public.artifact_reviews (artifact_id, version, event_seq) values ($1, 2, 1), ($1, 3, 2), ($2, 4, 1), ($3, 1, 1)`,
	} {
		if _, err := pool.Exec(ctx, statement, doc1, doc2, doc3); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name    string `json:"name"`
			Content string `json:"content"`
		}
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/issues/PRJA-1/artifacts" || json.NewDecoder(r.Body).Decode(&body) != nil {
			http.NotFound(w, r)
			return
		}
		if _, err := pool.Exec(r.Context(), `insert into public.artifact_versions (artifact_id, number, markdown)
			select a.id, (select max(number) from public.artifact_versions where artifact_id = a.id) + 1, $2
			from public.artifacts a where a.ref_key = $1`, "PRJA-1/"+body.Name, body.Content); err != nil {
			t.Errorf("store the upload of %s: %v", body.Name, err)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()

	hashed := func(sha256 bool) *seedArtifactFacts {
		return &seedArtifactFacts{Approval: &seedApproval{Reviews: 1, Latest: &seedReview{reviewFacts: reviewFacts{State: "approved", SHA256: sha256}}}}
	}
	shapes := []seedShape{{Key: "PRJA-1", Artifacts: []seedArtifact{
		{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Primary: true, Versions: 3, Bytes: 900, TextTarget: true, Facts: hashed(true)},
		{Name: "doc-2", Filename: "doc-2.md", Kind: "doc", Versions: 1, Bytes: 100, Facts: hashed(true)},
		{Name: "doc-3", Filename: "doc-3.md", Kind: "doc", Versions: 1, Bytes: 100, Facts: hashed(false)},
	}}}
	writes := writesFile{Documents: []writesDocument{{Artifact: "doc-1", OwnerKind: "issue", Owner: "PRJA-1",
		Newest: writesText{Number: 3, Bytes: 400, Blocks: []writesBlock{{Type: "paragraph", Bytes: 400}}}}}}
	w := &issueReadsWriter{api: newAPI(srv.URL, "token", 1), pool: pool, shapes: shapes, writes: writes,
		artifacts: shapeArtifacts(shapes), ids: map[artifactRef]string{}, counts: map[string]int{}}
	for _, step := range []func(context.Context) error{w.resolveIDs, w.writeNewest} {
		if err := step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	type hash struct{ sum, source *string }
	hashOf := func(artifact string, version int) hash {
		t.Helper()
		var h hash
		if err := pool.QueryRow(ctx, `select content_sha256, content_sha256_source from public.artifact_reviews where artifact_id = $1 and version = $2`,
			artifact, version).Scan(&h.sum, &h.source); err != nil {
			t.Fatal(err)
		}
		return h
	}
	if h := hashOf(doc1, 3); h.sum != nil {
		t.Fatalf("doc-1's review of version 3 holds the hash %s before the step, want none: the seed wrote it before the upload", *h.sum)
	}
	t.Logf("negative control, doc-1's review of its uploaded version 3 without the step: content_sha256 %s", textOrNone(hashOf(doc1, 3).sum))

	err = w.writeReviewHashes(ctx)
	if err == nil || !strings.Contains(err.Error(), "PRJA-1/doc-2") || strings.Contains(err.Error(), "PRJA-1/doc-1") {
		t.Fatalf("the reviews' hashes = %v, want a failure naming PRJA-1/doc-2 alone, whose reviewed version nobody wrote", err)
	}
	t.Logf("negative control, a latest review whose version nobody wrote: %v", err)
	var want string
	if err := pool.QueryRow(ctx, `select encode(sha256(convert_to(markdown, 'UTF8')), 'hex') from public.artifact_versions where artifact_id = $1 and number = 3`,
		doc1).Scan(&want); err != nil {
		t.Fatal(err)
	}
	if h := hashOf(doc1, 3); h.sum == nil || *h.sum != want || h.source == nil || *h.source != "backfill" {
		t.Errorf("doc-1's review of its uploaded version 3 holds the hash %s from %s, want %s from backfill", textOrNone(h.sum), textOrNone(h.source), want)
	}
	if h := hashOf(doc1, 2); h.sum == nil || h.source == nil || *h.source != "insert" {
		t.Errorf("doc-1's review of seeded version 2 holds the hash %s from %s, want the insert trigger's", textOrNone(h.sum), textOrNone(h.source))
	}
	if h := hashOf(doc3, 1); h.sum != nil {
		t.Errorf("doc-3's review, which production did not hash, holds the hash %s, want none", *h.sum)
	}
	if got := w.counts["reviews given the hash of the version they name (backfill)"]; got != 1 {
		t.Errorf("the writes count %d reviews hashed, want 1 (doc-1's of version 3)", got)
	}
}

// TestTheWritesUploadToAClosedIssueWithItOpen holds the writes to keeping a closed issue open
// across its documents' uploads and writeAskStates, against a stub of the stack's upload route
// that refuses 409 ISSUE_CLOSED while closed_at is set (api's refuseClosed) and whose asynchronous
// settlement makes an ask of an uploaded ask block only while the issue is still open (docs'
// reconcileAskBlocks): the writes upload the newest version of the closed issue's document, its
// ask block's ask is made and set answered, and closed_at is restored to the value it held
// afterwards. Where the stub fails the upload once the issue is open (500), the step fails with
// that answer, not the refusal, and closed_at is restored all the same. Its negative control
// closes the issue right after the upload, before the settlement runs: the settlement makes no
// ask, and writeAskStates fails naming the document.
func TestTheWritesUploadToAClosedIssueWithItOpen(t *testing.T) {
	pool := loopTestDB(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, issueReadsWritesSchemaDDL); err != nil {
		t.Fatal(err)
	}
	askBlock := regexp.MustCompile(`:::ask\{#([^\s}]+)`)
	closedAt := time.Date(2026, 3, 4, 5, 6, 7, 123456000, time.UTC)
	for _, row := range []struct {
		name, issue string
		// fail is whether the stub fails the upload, 500, once the issue is open.
		fail bool
		// closeAfterUpload closes the issue right after writeNewest, before settlement runs.
		closeAfterUpload bool
	}{
		{name: "an upload the route takes", issue: "PRJC-1"},
		{name: "an upload the route fails", issue: "PRJC-2", fail: true},
		{name: "negative control: closed right after the upload", issue: "PRJC-3", closeAfterUpload: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ref := row.issue + "/doc-1"
			// The SQL seed's rows: the closed issue, its document and its version before the upload.
			if _, err := pool.Exec(ctx, `insert into public.issues values ($1, $2)`, row.issue, closedAt); err != nil {
				t.Fatal(err)
			}
			var docID string
			if err := pool.QueryRow(ctx, `with document as (insert into public.artifacts values (gen_random_uuid(), $1) returning id),
				version as (insert into public.artifact_versions (artifact_id, number, markdown) select id, 1, 'x' from document)
				select id::text from document`, ref).Scan(&docID); err != nil {
				t.Fatal(err)
			}
			var settled sync.WaitGroup
			defer settled.Wait()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Content string `json:"content"`
				}
				if r.Method != http.MethodPost || r.URL.Path != "/api/v1/issues/"+row.issue+"/artifacts" || json.NewDecoder(r.Body).Decode(&body) != nil {
					http.NotFound(w, r)
					return
				}
				var open bool
				if err := pool.QueryRow(r.Context(), `select closed_at is null from public.issues where key = $1`, row.issue).Scan(&open); err != nil {
					t.Errorf("read whether %s is open: %v", row.issue, err)
				}
				switch {
				case !open:
					w.WriteHeader(http.StatusConflict)
					_, _ = fmt.Fprint(w, `{"code":"ISSUE_CLOSED","error":"issue is closed"}`)
				case row.fail:
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = fmt.Fprint(w, `{"code":"INTERNAL","error":"the upload failed"}`)
				default:
					if _, err := pool.Exec(r.Context(), `insert into public.artifact_versions (artifact_id, number, markdown)
						select a.id, (select max(number) from public.artifact_versions where artifact_id = a.id) + 1, $2
						from public.artifacts a where a.ref_key = $1`, ref, body.Content); err != nil {
						t.Errorf("store the upload of %s: %v", ref, err)
					}
					// As docs' reconcileAskBlocks does after the upload commits, settlement opens
					// an ask for each ask block only while the owner issue is open.
					settled.Go(func() {
						time.Sleep(300 * time.Millisecond)
						var stillOpen bool
						if err := pool.QueryRow(context.Background(), `select closed_at is null from public.issues where key = $1`, row.issue).Scan(&stillOpen); err != nil {
							t.Errorf("read whether %s is open for settlement: %v", row.issue, err)
							return
						}
						if !stillOpen {
							return
						}
						for _, match := range askBlock.FindAllStringSubmatch(body.Content, -1) {
							if _, err := pool.Exec(context.Background(), `insert into public.asks (block_artifact_id, block_id, options, node_kind, node_address)
								select a.id, $2, '[{"label": "Yes", "description": "one"}]', 'ask', gen_random_uuid()::text
								from public.artifacts a where a.ref_key = $1`, ref, match[1]); err != nil {
								t.Errorf("make the ask of block %s of %s: %v", match[1], ref, err)
							}
						}
					})
					w.WriteHeader(http.StatusCreated)
					_, _ = fmt.Fprint(w, `{}`)
				}
			}))
			defer srv.Close()

			shapes := []seedShape{{Key: row.issue, Artifacts: []seedArtifact{
				{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Versions: 2, Bytes: 700, TextTarget: true}}}}
			writes := writesFile{Documents: []writesDocument{{Artifact: "doc-1", OwnerKind: "issue", Owner: row.issue,
				Newest: writesText{Number: 2, Bytes: 550, Blocks: []writesBlock{{Type: "paragraph", Bytes: 400}, {Type: "ask", Bytes: 150}}},
				Asks:   []writesAsk{{State: "answered", Selected: 1, Answer: true, AnsweredBy: true}}}}}
			askWait := 3 * time.Second
			if row.closeAfterUpload {
				askWait = time.Second
			}
			w := &issueReadsWriter{api: newAPI(srv.URL, "token", 1), pool: pool, shapes: shapes, writes: writes,
				artifacts: shapeArtifacts(shapes), ids: map[artifactRef]string{}, counts: map[string]int{}, askWait: askWait}
			if err := w.resolveIDs(ctx); err != nil {
				t.Fatal(err)
			}
			err := w.withClosedIssuesOpen(ctx, func() error {
				if err := w.writeNewest(ctx); err != nil {
					return err
				}
				if row.closeAfterUpload {
					if err := w.closeReopenedIssues(ctx); err != nil {
						return err
					}
				}
				return w.writeAskStates(ctx)
			})
			settled.Wait()
			switch {
			case row.fail:
				if err == nil || !strings.Contains(err.Error(), "upload "+ref+": 500 ") {
					t.Errorf("the upload to closed %s the route fails = %v, want its 500, sent with the issue open", row.issue, err)
				}
			case row.closeAfterUpload:
				if err == nil || !strings.Contains(err.Error(), ref) {
					t.Errorf("writeAskStates after closing %s right after the upload = %v, want a failure naming %s", row.issue, err, ref)
				}
				t.Logf("negative control, closed right after the upload: %v", err)
				var made int
				if err := pool.QueryRow(ctx, `select count(*) from public.asks where block_artifact_id = $1`, docID).Scan(&made); err != nil {
					t.Fatal(err)
				}
				if made != 0 {
					t.Errorf("%s holds %d asks after closing right after the upload, want 0", ref, made)
				}
			default:
				if err != nil {
					t.Errorf("the upload and ask states of closed %s = %v, want them taken with the issue open", row.issue, err)
				}
				var state string
				var answer []byte
				var nodeKind *string
				if err := pool.QueryRow(ctx, `select state, answer, node_kind from public.asks where block_artifact_id = $1 and block_id = 't2'`,
					docID).Scan(&state, &answer, &nodeKind); err != nil {
					t.Fatalf("read the ask of %s's ask block: %v", ref, err)
				}
				if state != "answered" || len(answer) == 0 || nodeKind != nil {
					t.Errorf("the ask of %s's ask block is state=%q answer=%s node_kind=%v, want answered with an answer and no node", ref, state, answer, nodeKind)
				}
				if got := w.counts["uploaded ask blocks' asks set answered"]; got != 1 {
					t.Errorf("the writes count %d asks set answered, want 1", got)
				}
			}
			var held *time.Time
			if err := pool.QueryRow(ctx, `select closed_at from public.issues where key = $1`, row.issue).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if held == nil || !held.Equal(closedAt) {
				t.Errorf("%s's closed_at after the writes is %v, want the %s it held", row.issue, held, closedAt)
			}
			if got := w.counts["closed issues reopened for their documents' uploads and closed again"]; got != 1 {
				t.Errorf("the writes count %d closed issues reopened, want 1", got)
			}
		})
	}
}

// liveStateDDL is the part of Dispatch's schema writeLive reads and writes beside
// issueReadsWritesSchemaDDL's (0001_init's projects, docs' stored history: doc_updates,
// doc_checkpoints, doc_snapshots and doc_compaction_owed), with the columns it names and no other.
const liveStateDDL = `
create table public.projects (key text primary key);
create table public.doc_updates (artifact_id uuid not null, version bigint not null, update bytea not null, content_changed boolean not null default true);
create table public.doc_checkpoints (artifact_id uuid not null, ceiling bigint);
create table public.doc_snapshots (artifact_id uuid not null);
create table public.doc_compaction_owed (artifact_id uuid not null);
create table public.document_block_versions (artifact_id uuid primary key, version integer, store_owed_at timestamptz, store_owed_rule integer not null default 0)`

// TestTheLiveTextKeepsTheSpecsRequirementsAndItsAsks holds writeLive to a live text that is no
// version (live none), against a stub of the stack's upload route that stores the scratch
// document's upload as its version and its stored history: a coverage target's spec's live text
// names its requirement blocks r1, r2 (the ids its serving blocks name), each its text of the
// captured text_bytes, 30 and 45 bytes; and the asks the upload of each document's newest made of
// its ask blocks, in the states writeAskStates set, name the live text's ask blocks in document
// order (the first, answered, the live text's first ask block; the second, resolved, its second),
// so the text read answers each live ask block's ask; no ask is left on the newest's ask blocks,
// and the live text's third ask block, past the asks, is no ask's. Each scratch document is recorded
// as a document the writes added (targets.json's added), by the id and the slug its upload
// answered. Its negative control is doc-2, no spec, whose live text's requirement block takes the
// id every typed block takes (l1), not r1.
func TestTheLiveTextKeepsTheSpecsRequirementsAndItsAsks(t *testing.T) {
	pool := loopTestDB(t)
	ctx := context.Background()
	// The scratch documents' project is the seed's (ensureScratchProject makes none).
	for _, ddl := range []string{issueReadsWritesSchemaDDL, liveStateDDL, `insert into public.projects values ('SRC')`} {
		if _, err := pool.Exec(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	const spec, notes = "3c3c3c3c-0000-4000-8000-000000000001", "3c3c3c3c-0000-4000-8000-000000000002"
	// The SQL seed's rows and the writes' uploads of the newest versions, with the asks of each
	// newest's ask blocks as writeAskStates set them: doc-1's first answered, its second resolved,
	// doc-2's one open.
	for _, statement := range []string{
		`insert into public.artifacts values ($1, 'PRJA-1/doc-1'), ($2, 'PRJA-1/doc-2')`,
		`insert into public.artifact_versions (artifact_id, number, markdown) values ($1, 1, 'x'), ($1, 2, 'x'), ($2, 1, 'x')`,
		`insert into public.asks (block_artifact_id, block_id, options, state, answer, resolution) values
			($1, 't3', '[]', 'answered', '{"user": "person-1@example.com"}', null),
			($1, 't5', '[]', 'resolved', null, '{"kind": "resolved"}'),
			($2, 't2', '[]', 'open', null, null)`,
	} {
		if _, err := pool.Exec(ctx, statement, spec, notes); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	uploads := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name    string `json:"name"`
			Content string `json:"content"`
		}
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/projects/SRC/artifacts" || json.NewDecoder(r.Body).Decode(&body) != nil {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		uploads[body.Name] = body.Content
		mu.Unlock()
		var id string
		if err := pool.QueryRow(r.Context(), `with document as (insert into public.artifacts values (gen_random_uuid(), 'SRC/' || $1) returning id),
			version as (insert into public.artifact_versions (artifact_id, number, markdown) select id, 1, $2 from document)
			insert into public.doc_updates (artifact_id, version, update) select id, 1, convert_to($2, 'UTF8') from document
			returning artifact_id::text`, body.Name, body.Content).Scan(&id); err != nil {
			t.Errorf("store the upload of %s: %v", body.Name, err)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"artifact":{"id":%q,"slug":%q},"version":{"number":1}}`, id, body.Name)
	}))
	defer srv.Close()

	shapes := []seedShape{{Key: "PRJA-1", Artifacts: []seedArtifact{
		{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Primary: true, Versions: 2, Bytes: 1000, TextTarget: true},
		{Name: "doc-2", Filename: "doc-2.md", Kind: "doc", Versions: 1, Bytes: 500, TextTarget: true},
	}}}
	newest := []writesBlock{{Type: "requirement", Bytes: 120}, {Type: "requirement", Bytes: 140}, {Type: "ask", Bytes: 150}, {Type: "paragraph", Bytes: 300}, {Type: "ask", Bytes: 150}}
	writes := writesFile{
		Coverage: []writesCoverage{{Issue: "PRJA-1", Requirements: []writesRequirement{{Checks: 1, TextBytes: 30}, {Checks: 1, TextBytes: 45}}}},
		Documents: []writesDocument{
			{Artifact: "doc-1", OwnerKind: "issue", Owner: "PRJA-1", Newest: writesText{Number: 2, Bytes: 860, Blocks: newest},
				Live: writesLive{Matches: "none", Bytes: 1110, Blocks: append(slices.Clone(newest), writesBlock{Type: "ask", Bytes: 150})}},
			{Artifact: "doc-2", OwnerKind: "issue", Owner: "PRJA-1", Newest: writesText{Number: 1, Bytes: 400, Blocks: []writesBlock{{Type: "ask", Bytes: 400}}},
				Live: writesLive{Matches: "none", Bytes: 400, Blocks: []writesBlock{{Type: "requirement", Bytes: 150}, {Type: "ask", Bytes: 250}}}},
		}}
	w := &issueReadsWriter{api: newAPI(srv.URL, "token", 1), pool: pool, shapes: shapes, writes: writes,
		artifacts: shapeArtifacts(shapes), ids: map[artifactRef]string{}, counts: map[string]int{},
		asked: []askedDocument{
			{ref: artifactRef{"issue", "PRJA-1", "doc-1"}, id: spec, blocks: []string{"t3", "t5"}},
			{ref: artifactRef{"issue", "PRJA-1", "doc-2"}, id: notes, blocks: []string{"t2"}},
		}}
	if err := w.resolveIDs(ctx); err != nil {
		t.Fatal(err)
	}
	if err := w.writeLive(ctx); err != nil {
		t.Fatal(err)
	}
	var owed int
	if err := pool.QueryRow(ctx, `select count(*) from public.document_block_versions
		where version is null and store_owed_at is not null and store_owed_rule > 0`).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	if owed != 2 {
		t.Errorf("%d replaced documents owe their canonical block index, want 2", owed)
	}

	requirements := func(markdown string) (ids []string, sizes []int) {
		t.Helper()
		doc, err := pmdoc.Parse(markdown)
		if err != nil {
			t.Fatal(err)
		}
		for _, block := range doc.Children {
			if block.Type == "requirement" {
				ids = append(ids, block.ID())
			}
		}
		for _, text := range requirementTexts(t, markdown) {
			sizes = append(sizes, len(text))
		}
		return ids, sizes
	}
	if ids, sizes := requirements(uploads["live-prja-1-doc-1"]); !slices.Equal(ids, []string{"r1", "r2"}) || !slices.Equal(sizes, []int{30, 45}) {
		t.Errorf("the spec's live text names the requirements %q of %v bytes, want r1 and r2 of 30 and 45", ids, sizes)
	}
	ids, _ := requirements(uploads["live-prja-1-doc-2"])
	if !slices.Equal(ids, []string{"l1"}) {
		t.Errorf("doc-2's live text, no spec's, names the requirements %q, want l1", ids)
	}
	t.Logf("negative control, the live text of a document that is no spec: its requirement block is %q", ids)

	asks := map[string]string{}
	rows, err := pool.Query(ctx, `select a.ref_key || '#' || k.block_id, k.state from public.asks k join public.artifacts a on a.id = k.block_artifact_id`)
	if err != nil {
		t.Fatal(err)
	}
	var block, state string
	if _, err := pgx.ForEachRow(rows, []any{&block, &state}, func() error { asks[block] = state; return nil }); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"PRJA-1/doc-1#l3": "answered", "PRJA-1/doc-1#l5": "resolved", "PRJA-1/doc-2#l2": "open"}
	if !maps.Equal(asks, want) {
		t.Errorf("the asks are %v, want %v: each live ask block, in document order, the ask of the newest's at its place", asks, want)
	}
	for name, count := range map[string]int{
		"live texts' ask blocks given the newest's asks":            3,
		"live texts' ask blocks past the newest's asks (unindexed)": 1,
		"live states stored directly (none)":                        2,
	} {
		if w.counts[name] != count {
			t.Errorf("the writes count %d %s, want %d", w.counts[name], name, count)
		}
	}
	var added []string
	for _, a := range w.added {
		if a.OwnerKind != "project" || a.Owner != "SRC" || a.Slug != a.Name || a.ID == "" {
			t.Errorf("the writes record the scratch document %+v as added, want one of project SRC by its slug and its id", a)
		}
		added = append(added, a.Name)
	}
	if !slices.Equal(added, []string{"live-prja-1-doc-1", "live-prja-1-doc-2"}) {
		t.Errorf("the writes record %q as added, want the two scratch documents they created", added)
	}
}

// TestTheLiveAsksMoveUnderTheUniqueIndex holds liveAsks to asks_block_id_unique, one ask of a
// block of a document: two asks that trade their blocks (the newest's b1 and b2 the live text's
// b2 and b1) move in one transaction, each to the other's block, where one update would meet the
// other's row. Its negative control is a live ask block another ask of the document already
// names: the move fails, naming the live text's ask blocks, and leaves every ask where it was.
func TestTheLiveAsksMoveUnderTheUniqueIndex(t *testing.T) {
	pool := loopTestDB(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, issueReadsWritesSchemaDDL); err != nil {
		t.Fatal(err)
	}
	const document = "4d4d4d4d-0000-4000-8000-000000000001"
	for _, statement := range []string{
		`insert into public.artifacts values ($1, 'PRJA-1/doc-1')`,
		`insert into public.asks (block_artifact_id, block_id, options, state, answer) values
			($1, 'b1', '[]', 'answered', '{}'), ($1, 'b2', '[]', 'open', null), ($1, 'b9', '[]', 'open', null)`,
	} {
		if _, err := pool.Exec(ctx, statement, document); err != nil {
			t.Fatal(err)
		}
	}
	states := func() map[string]string {
		t.Helper()
		rows, err := pool.Query(ctx, `select block_id, state from public.asks where block_artifact_id = $1`, document)
		if err != nil {
			t.Fatal(err)
		}
		held := map[string]string{}
		var block, state string
		if _, err := pgx.ForEachRow(rows, []any{&block, &state}, func() error { held[block] = state; return nil }); err != nil {
			t.Fatal(err)
		}
		return held
	}
	w := &issueReadsWriter{pool: pool, counts: map[string]int{}}
	d := askedDocument{ref: artifactRef{"issue", "PRJA-1", "doc-1"}, id: document, blocks: []string{"b1", "b2"}}
	if err := w.liveAsks(ctx, d, []string{"b2", "b1"}); err != nil {
		t.Fatalf("the asks of b1 and b2 moved to b2 and b1 = %v, want them moved", err)
	}
	traded := map[string]string{"b1": "open", "b2": "answered", "b9": "open"}
	if got := states(); !maps.Equal(got, traded) {
		t.Errorf("after the trade the asks are %v, want %v", got, traded)
	}
	err := w.liveAsks(ctx, askedDocument{ref: d.ref, id: document, blocks: []string{"b1"}}, []string{"b9"})
	if err == nil || !strings.Contains(err.Error(), "live text's ask blocks") {
		t.Fatalf("the ask of b1 moved to b9, which another ask names = %v, want a failure", err)
	}
	t.Logf("negative control, a live ask block another ask names: %v", err)
	if got := states(); !maps.Equal(got, traded) {
		t.Errorf("after the failed move the asks are %v, want them where they were, %v", got, traded)
	}
}

// TestTheStepsWritesSendTheAnswersAndTheRating holds writeSteps to what the capture records of a
// step beside its row (captureSteps), against a stub of the daemon's routes that records each
// write: a step's answers go in its step write as captured, each model's placeholder and calls
// (answers [] for a run whose agent made no call, and none for a step production answered null);
// a rated retro's rating goes through the rating route (api's putIssueStepRating) with a reason
// of words of its rating_reason's size, at most the reason's limit (2,000), and an unrated step
// sends no rating. Its negative control is a stack that refuses the rating: the step fails naming
// the rating of the step.
func TestTheStepsWritesSendTheAnswersAndTheRating(t *testing.T) {
	t.Parallel()
	type sent struct {
		path string
		body map[string]json.RawMessage
	}
	steps := writesSteps{Issue: "PRJA-1", Tasks: []writesTask{{Task: "task-1", Planned: []string{"implementation", "retro"}, Steps: []writesStep{
		{Step: 1, Kind: "step", Role: "implementation", Type: "implementation", Generation: 1, Answers: &[]writesAnswer{{Model: "model-2", Calls: 3}, {Model: "model-3", Calls: 1}}},
		{Step: 2, Kind: "retro", Role: "retro", Generation: 1, Answers: &[]writesAnswer{}, Rating: new(4), RatingReason: &writesBytes{Bytes: 37}},
		{Step: 2, Kind: "retro", Role: "retro", Generation: 1, Rating: new(2), RatingReason: &writesBytes{Bytes: 2500}},
		{Step: 1, Kind: "step", Role: "implementation", Generation: 1},
	}}}}
	for _, refuse := range []bool{false, true} {
		var mu sync.Mutex
		var writes []sent
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]json.RawMessage
			if r.Method != http.MethodPut || json.NewDecoder(r.Body).Decode(&body) != nil {
				http.NotFound(w, r)
				return
			}
			mu.Lock()
			writes = append(writes, sent{r.URL.Path, body})
			mu.Unlock()
			if refuse && strings.HasSuffix(r.URL.Path, "/rating") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprintf(w, `{"code":%q,"error":"rating is the rating a retro gives its plan"}`, contracts.StepInputCode)
				return
			}
			_, _ = fmt.Fprint(w, `{}`)
		}))
		w := &issueReadsWriter{api: newAPI(srv.URL, "token", 1), writes: writesFile{Steps: []writesSteps{steps}}, counts: map[string]int{}}
		err := w.writeSteps(context.Background())
		srv.Close()
		if refuse {
			if err == nil || !strings.Contains(err.Error(), "the rating of step 2 of task task-1 of PRJA-1: 400") {
				t.Fatalf("the steps writes against a stack that refuses the rating = %v, want the rating's failure", err)
			}
			t.Logf("negative control, a stack that refuses the rating: %v", err)
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var rows, ratings []sent
		for _, s := range writes {
			switch {
			case strings.HasSuffix(s.path, "/rating"):
				ratings = append(ratings, s)
			case strings.Contains(s.path, "/steps/"):
				rows = append(rows, s)
			}
		}
		if len(rows) != 4 || len(ratings) != 2 {
			t.Fatalf("the writes sent %d step writes and %d ratings, want 4 and 2: %v", len(rows), len(ratings), writes)
		}
		for index, want := range []string{`[{"calls":3,"model":"model-2"},{"calls":1,"model":"model-3"}]`, `[]`, "", ""} {
			if got := string(rows[index].body["answers"]); compactJSON(t, got) != want {
				t.Errorf("step write %d sends the answers %s, want %s", index+1, got, want)
			}
		}
		for index, want := range []struct {
			rating, reason int
		}{{4, 37}, {2, 2000}} {
			var rating int
			var reason string
			if json.Unmarshal(ratings[index].body["rating"], &rating) != nil || json.Unmarshal(ratings[index].body["rating_reason"], &reason) != nil ||
				rating != want.rating || len(reason) != want.reason || strings.TrimSpace(reason) == "" || ratings[index].path != rows[index+1].path+"/rating" {
				t.Errorf("rating %d is %s of a reason of %d bytes at %s, want %d of %d bytes at %s/rating", index+1, ratings[index].body["rating"], len(reason),
					ratings[index].path, want.rating, want.reason, rows[index+1].path)
			}
		}
		if w.counts["step ratings written"] != 2 {
			t.Errorf("the writes count %d step ratings written, want 2", w.counts["step ratings written"])
		}
	}
}

// TestTheStepsWritesPlanOnlyTheTasksProductionsPlanHolds holds writeSteps to production's plan,
// against a stub of the daemon's routes that records each write: the plan of PRJA-1 holds its
// tasks that writes.json gives planned (production's plan holds them), each with exactly those
// steps and its needs, in order; task-2, which the steps read answered no planned of (model.StepTask:
// a task the plan does not hold) and needs null, stays out of it; PRJA-2, none of whose tasks is
// planned, gets no plan; and every task's step rows are written, task-2's and PRJA-2's among them.
// Its negative control is the planned tasks themselves, which the plan holds where task-2 is not.
func TestTheStepsWritesPlanOnlyTheTasksProductionsPlanHolds(t *testing.T) {
	t.Parallel()
	step := func(n int, role string) writesStep {
		return writesStep{Step: n, Kind: "step", Role: role, Type: role, Generation: 2}
	}
	steps := []writesSteps{
		{Issue: "PRJA-1", Tasks: []writesTask{
			{Task: "task-1", Needs: &[]string{}, Planned: []string{"implementation", "review"}, Steps: []writesStep{step(1, "implementation")}, Plan: &writesPlanID{Generation: 2}},
			{Task: "task-2", Steps: []writesStep{step(1, "implementation"), step(2, "review")}, Plan: &writesPlanID{Generation: 2}},
			{Task: "task-3", Needs: &[]string{"task-1"}, Planned: []string{"implementation"}, Steps: []writesStep{}},
		}},
		{Issue: "PRJA-2", Tasks: []writesTask{
			{Task: "task-1", Steps: []writesStep{step(1, "implementation")}, Plan: &writesPlanID{Generation: 2}},
		}},
	}
	var mu sync.Mutex
	plans := map[string]string{}
	rows := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		if r.Method != http.MethodPut || json.NewDecoder(r.Body).Decode(&body) != nil {
			http.NotFound(w, r)
			return
		}
		issue, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/v1/issues/"), "/")
		mu.Lock()
		switch {
		case strings.Contains(r.URL.Path, "/plans/"):
			plans[issue] = string(body["tasks"])
		case strings.Contains(r.URL.Path, "/steps/"):
			var task string
			_ = json.Unmarshal(body["task"], &task)
			rows[issue+" "+task]++
		}
		mu.Unlock()
		_, _ = fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()
	w := &issueReadsWriter{api: newAPI(srv.URL, "token", 1), writes: writesFile{Steps: steps}, counts: map[string]int{}}
	if err := w.writeSteps(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := `[{"id":"task-1","needs":[],"steps":["implementation","review"]},{"id":"task-3","needs":["task-1"],"steps":["implementation"]}]`
	if len(plans) != 1 || compactJSON(t, plans["PRJA-1"]) != want {
		t.Fatalf("the writes put the plans %v, want PRJA-1's alone, of its planned tasks %s", plans, want)
	}
	t.Logf("negative control, the planned tasks the plan of PRJA-1 holds: %s", compactJSON(t, plans["PRJA-1"]))
	if wantRows := map[string]int{"PRJA-1 task-1": 1, "PRJA-1 task-2": 2, "PRJA-2 task-1": 1}; !maps.Equal(rows, wantRows) {
		t.Errorf("the writes put the step rows %v, want %v", rows, wantRows)
	}
	if got := w.counts["tasks production's plan does not hold (step rows alone)"]; got != 2 {
		t.Errorf("the writes count %d tasks production's plan does not hold, want 2", got)
	}
}

// compactJSON is raw compacted with its object keys sorted, "" for none, for comparing bodies.
func compactJSON(t *testing.T, raw string) string {
	t.Helper()
	if raw == "" {
		return ""
	}
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// newWritesStack is Dispatch's API in process, as the stack the writes run on, and a pool on its
// database for the writes: a database of the test's own on $LEGION_TEST_PG_DSN's server
// (loopTestDBAt) carrying every migration of this tree, under a document service whose
// settlement runs 20 ms after an upload, so an uploaded ask block makes its ask as the stack's
// settlement makes it (docs' createAskBlock), served on a test server that takes the shared agent
// token agent-token and alice through the identity header, as the seed's read server is built
// (seed-issue-shape's newReadServer). No block-index duty runs on it.
func newWritesStack(t *testing.T) (*api, *pgxpool.Pool, *docs.Service) {
	t.Helper()
	ctx := t.Context()
	pool, dsn := loopTestDBAt(t)
	database, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open the stack's database: %v", err)
	}
	t.Cleanup(database.Pool.Close)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the stack's database: %v", err)
	}
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	if err := people.Record(ctx, "alice"); err != nil {
		t.Fatalf("record alice: %v", err)
	}
	caller := identity.HeaderIdentity{People: people}
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Identity: caller, Origins: text.NewOrigins(srv.URL), Settle: 20 * time.Millisecond})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut down the document service: %v", err)
		}
	})
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	if err != nil {
		t.Fatal(err)
	}
	deps, err := dispatchapi.NewDeps(dispatchapi.DepsInput{Store: database, Identity: caller, AgentTokens: tokens, ServerURL: srv.URL,
		Docs: documents, Events: broker})
	if err != nil {
		t.Fatalf("build the API's dependencies: %v", err)
	}
	t.Cleanup(dispatchapi.Register(mux, ctx, deps).Wait)
	return newAPI(srv.URL, "agent-token", 4), pool, documents
}

// writesStackIssue writes, through the stack's API, project PRJA, its issue PRJA-1 and the
// issue's document doc-1 at version 1, as the seed leaves an issue one of whose documents the
// writes upload the newest version of; and three comments of the issue's own, as the seed writes
// them (the shape's own_comments less its asks' replies).
func writesStackIssue(t *testing.T, stack *api, pool *pgxpool.Pool) {
	t.Helper()
	ctx := t.Context()
	for _, write := range []struct {
		path string
		as   who
		body map[string]any
	}{
		{"/api/v1/projects", who{person: "alice"}, map[string]any{"key": "PRJA", "name": "PRJA"}},
		{"/api/v1/issues", who{person: "alice"}, map[string]any{"project": "PRJA", "title": "The issue the writes upload to"}},
		{"/api/v1/issues/PRJA-1/artifacts", who{}, map[string]any{"name": "doc-1", "content": "The seed's version of the document.\n",
			"actor": sessionActor("session-seed")}},
	} {
		if res := stack.call(ctx, http.MethodPost, write.path, write.as, write.body); !res.ok() {
			t.Fatalf("POST %s: %d %s", write.path, res.status, res.body)
		}
	}
	if _, err := pool.Exec(ctx, `insert into public.comments (issue_key, author, body)
		select 'PRJA-1', '{"kind": "session", "id": "session-seed"}', 'Comment ' || n || ' on the shaped issue.' from generate_series(1, 3) n`); err != nil {
		t.Fatalf("write the issue's own comments: %v", err)
	}
}

// stackOpenAsk is an open ask as the stack's GET /api/v1/issues/{key} answers it, as much as the
// writes' tests read of it.
type stackOpenAsk struct {
	ID      string  `json:"id"`
	BlockID *string `json:"block_id"`
	Author  struct {
		Kind   string `json:"kind"`
		ID     string `json:"id"`
		Origin *struct {
			Host string `json:"host"`
			Cwd  string `json:"cwd"`
		} `json:"origin"`
	} `json:"author"`
	Options []struct {
		ID    string `json:"id"`
		Label string `json:"label"`
	} `json:"options"`
	Multiple  bool      `json:"multiple"`
	Urgency   string    `json:"urgency"`
	CreatedAt time.Time `json:"created_at"`
	EditedAt  *string   `json:"edited_at"`
	Revision  int       `json:"revision"`
	LastReply *struct {
		Author struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"author"`
		CreatedAt string `json:"created_at"`
	} `json:"last_reply"`
}

// readStackIssue is PRJA-1 as the stack's GET /api/v1/issues/{key} answers it: its open asks by
// their block (the ask's id for an ask of no block) and its comment count.
func readStackIssue(t *testing.T, stack *api) (map[string]stackOpenAsk, int) {
	t.Helper()
	res := stack.call(t.Context(), http.MethodGet, "/api/v1/issues/PRJA-1", who{}, nil)
	if !res.ok() {
		t.Fatalf("GET /api/v1/issues/PRJA-1: %d %s", res.status, res.body)
	}
	var issue struct {
		CommentCount int            `json:"comment_count"`
		OpenAsks     []stackOpenAsk `json:"open_asks"`
	}
	if err := json.Unmarshal(res.body, &issue); err != nil {
		t.Fatalf("decode GET /api/v1/issues/PRJA-1: %v", err)
	}
	asks := map[string]stackOpenAsk{}
	for _, ask := range issue.OpenAsks {
		key := ask.ID
		if ask.BlockID != nil {
			key = *ask.BlockID
		}
		asks[key] = ask
	}
	return asks, issue.CommentCount
}

// TestTheBlockAsksTakeTheirGroupsAuthorEditAndReplies holds writeBlockAskFacts to what the stack's
// GET /api/v1/issues/{key} answers of an ask an uploaded ask block made whose block took a census
// ask group, on Dispatch's API in process (newWritesStack): the writes upload doc-1's newest
// (writeNewest), whose first ask block took a group of an author with an origin, three options,
// multiple, high, edited, with two replies, the last by a session in the agent's turn, and whose
// second took none; the stack's settlement makes an ask of each (writeAskStates). After the step,
// the first block's ask answers the group's author, an edited_at after its creation and a
// last_reply by the group's last reply actor two minutes after its creation, two of the issue's
// three own comments made its replies, so the issue's comment count stays 3; its options,
// multiple and urgency are the group's, as the settlement read them from its block; and the
// second block's ask keeps the upload's author, no edit and no reply. Its negative control is the
// read before the step: the first block's ask answers the upload's author, no edited_at and no
// last_reply.
func TestTheBlockAsksTakeTheirGroupsAuthorEditAndReplies(t *testing.T) {
	stack, pool, _ := newWritesStack(t)
	writesStackIssue(t, stack, pool)
	ctx := t.Context()
	author := materialiseActor(signature{"kind": "session", "id": "string", "origin": map[string]any{"host": "string", "cwd": "string"}}, 7)
	replier := materialiseActor(signature{"kind": "session", "id": "string"}, 8)
	turn := "agent"
	group := &seedAskGroup{askGroupFacts: askGroupFacts{N: 1, State: "open", Kind: "question", Block: true, Options: 3, Multiple: true,
		Urgency: "high", Edited: true, Replies: 2, LastTurn: &turn}, Author: author, LastReply: replier}
	shapes := []seedShape{{Key: "PRJA-1", OpenAsks: 1, OwnComments: 3, Artifacts: []seedArtifact{
		{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Versions: 2, Bytes: 1000, TextTarget: true, BlockAsks: []*seedAskGroup{group, nil}},
	}}}
	writes := writesFile{Documents: []writesDocument{{Artifact: "doc-1", OwnerKind: "issue", Owner: "PRJA-1",
		Newest: writesText{Number: 2, Bytes: 900, Blocks: []writesBlock{{Type: "paragraph", Bytes: 300}, {Type: "ask", Bytes: 300}, {Type: "ask", Bytes: 300}}},
		Asks:   []writesAsk{{State: "open"}, {State: "open"}}}}}
	w := &issueReadsWriter{api: stack, pool: pool, shapes: shapes, writes: writes,
		artifacts: shapeArtifacts(shapes), ids: map[artifactRef]string{}, counts: map[string]int{}, askWait: 30 * time.Second}
	for _, step := range []func(context.Context) error{w.resolveIDs, w.writeNewest, w.writeAskStates} {
		if err := step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	before, _ := readStackIssue(t, stack)
	if grouped, held := before["t2"]; !held || grouped.Author.ID != writesActor || grouped.EditedAt != nil || grouped.LastReply != nil {
		t.Fatalf("before the step the first block's ask is %+v (held %t), want the upload's author, no edited_at and no last_reply", grouped, held)
	}
	t.Logf("negative control, before the step: the first block's ask's author %s, edited_at %v, last_reply %v",
		before["t2"].Author.ID, before["t2"].EditedAt, before["t2"].LastReply)

	if err := w.writeBlockAskFacts(ctx); err != nil {
		t.Fatal(err)
	}
	after, comments := readStackIssue(t, stack)
	grouped, other := after["t2"], after["t3"]
	if grouped.Author.Kind != "session" || grouped.Author.ID != author["id"] || grouped.Author.Origin == nil ||
		grouped.Author.Origin.Host != "host-7" || grouped.Author.Origin.Cwd != "cwd-7" {
		t.Errorf("the first block's ask answers the author %+v (origin %+v), want the group's, %v", grouped.Author, grouped.Author.Origin, author)
	}
	if grouped.EditedAt == nil {
		t.Errorf("the first block's ask answers no edited_at, want a time after its creation, %s", grouped.CreatedAt)
	} else if edited, err := time.Parse(time.RFC3339Nano, *grouped.EditedAt); err != nil || !edited.After(grouped.CreatedAt) {
		t.Errorf("the first block's ask answers edited_at %s (%v), created %s; want a time after its creation", *grouped.EditedAt, err, grouped.CreatedAt)
	}
	if reply := grouped.LastReply; reply == nil || reply.Author.ID != replier["id"] {
		t.Errorf("the first block's ask answers the last reply %+v, want one by the group's last reply actor %v", reply, replier)
	} else if at, err := time.Parse(time.RFC3339Nano, reply.CreatedAt); err != nil || !at.Equal(grouped.CreatedAt.Add(2*time.Minute)) {
		t.Errorf("the first block's ask's last reply is of %s, want two minutes after its creation, %s", reply.CreatedAt, grouped.CreatedAt.Add(2*time.Minute))
	}
	if len(grouped.Options) != 3 || !grouped.Multiple || grouped.Urgency != "high" {
		t.Errorf("the first block's ask offers %d options, multiple %t, urgency %q; want the group's 3, true, high", len(grouped.Options), grouped.Multiple, grouped.Urgency)
	}
	if other.Author.ID != writesActor || other.EditedAt != nil || other.LastReply != nil || len(other.Options) != 2 {
		t.Errorf("the second block's ask, of no group, is %+v; want the upload's author, no edit, no reply and two options", other)
	}
	if comments != 3 {
		t.Errorf("the issue answers comment_count %d, want its 3 still, two of them the ask's replies", comments)
	}
	var replies int
	if err := pool.QueryRow(ctx, `select count(*) from public.comments where ask_id = $1::uuid`, grouped.ID).Scan(&replies); err != nil {
		t.Fatal(err)
	}
	if replies != 2 {
		t.Errorf("the first block's ask holds %d replies, want the group's 2", replies)
	}
	for name, want := range map[string]int{
		"uploaded ask blocks' asks given their group's author":                       1,
		"uploaded ask blocks' asks given their group's edit":                         1,
		"uploaded ask blocks' asks' replies made of their issue's own comments":      2,
		"uploaded ask blocks' asks' replies written past their issue's own comments": 0,
	} {
		if w.counts[name] != want {
			t.Errorf("the writes count %d %s, want %d", w.counts[name], name, want)
		}
	}
}

// TestTheSeededItemsAreIndexedAndAsksAnswerTheirRevision holds writeItemIndex to the revision the
// stack's GET /api/v1/issues/{key} answers of an ask the seed wrote, and to the index of the
// comments the seed wrote, on Dispatch's API in process (newWritesStack): the seed writes an
// item's row alone, so its block index stands as the insert trigger leaves it, a state row owed
// with no block (for an ask at revision 0, as api's seedAskPartIndex puts it back), and no
// block-index duty indexed it before the read, as PRJD-4's seeded open ask in full run 14 and
// rehearsal 9, and the 137,572 items rehearsal 9's stack still owed. After the step the ask
// answers its revision and an id of each option, and no comment and no ask is owed its index. Its
// negative control is the read before the step: the ask answers no revision and no option id.
func TestTheSeededItemsAreIndexedAndAsksAnswerTheirRevision(t *testing.T) {
	stack, pool, _ := newWritesStack(t)
	writesStackIssue(t, stack, pool)
	ctx := t.Context()
	res := stack.call(ctx, http.MethodPost, "/api/v1/issues/PRJA-1/asks", who{}, map[string]any{
		"question": "Question 1 of the shaped issue?", "options": []map[string]string{{"label": "Option 1"}, {"label": "Option 2"}},
		"actor": sessionActor("session-seed")})
	if !res.ok() {
		t.Fatalf("open the ask: %d %s", res.status, res.body)
	}
	var opened struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res.body, &opened); err != nil || opened.ID == "" {
		t.Fatalf("the ask's answer names no id (%v): %s", err, res.body)
	}
	for _, statement := range []string{
		`delete from public.ask_block_refs where ask_id = $1::uuid`,
		`delete from public.ask_block_texts where ask_id = $1::uuid`,
		`delete from public.ask_blocks where ask_id = $1::uuid`,
		`update public.ask_block_state set revision = 0, next_block = 1, body_sha256 = null, owed_at = now() where ask_id = $1::uuid`,
	} {
		if _, err := pool.Exec(ctx, statement, opened.ID); err != nil {
			t.Fatalf("leave the ask's part index as the seed leaves it: %v", err)
		}
	}
	before, _ := readStackIssue(t, stack)
	if seeded, held := before[opened.ID]; !held || seeded.Revision != 0 || len(seeded.Options) != 2 || seeded.Options[0].ID != "" {
		t.Fatalf("before the step the seeded ask is %+v (held %t), want no revision and no option id", seeded, held)
	}
	t.Logf("negative control, before the step: the seeded ask answers revision %d and option ids %+v", before[opened.ID].Revision, before[opened.ID].Options)

	w := &issueReadsWriter{api: stack, pool: pool, counts: map[string]int{}}
	if err := w.writeItemIndex(ctx); err != nil {
		t.Fatal(err)
	}
	after, _ := readStackIssue(t, stack)
	seeded := after[opened.ID]
	if seeded.Revision < 1 || len(seeded.Options) != 2 || seeded.Options[0].ID == "" || seeded.Options[1].ID == "" {
		t.Errorf("after the step the seeded ask answers revision %d and the options %+v, want a revision and an id of each option", seeded.Revision, seeded.Options)
	}
	for _, kind := range []struct{ state, item string }{{"comment_block_state", "comment"}, {"ask_block_state", "ask"}} {
		var owed int
		if err := pool.QueryRow(ctx, `select count(*) from public.`+kind.state+` where owed_at is not null`).Scan(&owed); err != nil {
			t.Fatal(err)
		}
		if owed != 0 {
			t.Errorf("after the step %d %ss are owed their index, want 0", owed, kind.item)
		}
	}
	if got := w.counts["asks whose blocks the writes indexed"]; got != 1 {
		t.Errorf("the writes count %d asks indexed, want 1", got)
	}
	if got := w.counts["comments whose blocks the writes indexed"]; got != 3 {
		t.Errorf("the writes count %d comments indexed, want the 3 writesStackIssue wrote", got)
	}
}

// TestTheLiveStatesIndexTheRequirementsCoverageReads runs the real upload, live-copy, the writes'
// index of each live state, document index duty and coverage API. LOADTEST_LIVE_WRITES may name
// the captured writes.json: only the three named documents are used, retaining their exact
// structures, sizes, asks and version counts. The ordinary fixture keeps the same live sizes and
// requirement counts without that private input.
// A fourth document exercises an older live version. The read-back's actual exit decision is
// exercised before and after removing an indexed requirement while coverage still lists it.
func TestTheLiveStatesIndexTheRequirementsCoverageReads(t *testing.T) {
	stack, pool, documents := newWritesStack(t)
	ctx := t.Context()
	captured := writesFile{}
	if path := os.Getenv("LOADTEST_LIVE_WRITES"); path != "" {
		if err := readJSONFile(path, &captured); err != nil {
			t.Fatal(err)
		}
	}
	writes := writesFile{}
	shapes := []seedShape{}
	wantCounts := map[string]int{}
	for _, row := range []struct {
		key, name          string
		requirements, size int
	}{
		{"PRJA-50", "doc-66074", 5, 18757},
		{"PRJC-2864", "doc-21212", 10, 39242},
		{"PRJC-89", "doc-194", 44, 199873},
		{"PRJA-51", "doc-older", 2, 1200},
	} {
		blocks := make([]writesBlock, 0, row.requirements+2)
		for range row.requirements {
			blocks = append(blocks, writesBlock{Type: "requirement", Bytes: 120})
		}
		blocks = append(blocks, writesBlock{Type: "ask", Bytes: 180}, writesBlock{Type: "paragraph", Bytes: row.size - row.requirements*120 - 180})
		d := writesDocument{Artifact: row.name, OwnerKind: "issue", Owner: row.key,
			Newest: writesText{Number: 2, Bytes: row.size + 100, Blocks: blocks},
			Live:   writesLive{Matches: "none", Bytes: row.size, Blocks: blocks},
			Asks:   []writesAsk{{State: "answered", Selected: 1, Answer: true, AnsweredBy: true}}}
		if len(captured.Documents) > 0 && row.name != "doc-older" {
			found := false
			for _, recorded := range captured.Documents {
				if recorded.Owner == row.key && recorded.Artifact == row.name {
					d, found = recorded, true
					break
				}
			}
			if !found {
				t.Fatalf("the capture holds no %s/%s", row.key, row.name)
			}
		}
		if row.name == "doc-older" {
			d.Live.Matches, d.Live.Distance = "older", 1
		}
		project, number, _ := strings.Cut(row.key, "-")
		next, err := strconv.Atoi(number)
		if err != nil {
			t.Fatal(err)
		}
		var exists bool
		if err := pool.QueryRow(ctx, `select exists(select 1 from public.projects where key = $1)`, project).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if !exists {
			if res := stack.call(ctx, http.MethodPost, "/api/v1/projects", who{person: "alice"},
				map[string]any{"key": project, "name": project}); !res.ok() {
				t.Fatalf("create %s: %d %s", project, res.status, res.body)
			}
		}
		if _, err := pool.Exec(ctx, `update public.projects set next_number = $2 where key = $1`, project, next); err != nil {
			t.Fatal(err)
		}
		if res := stack.call(ctx, http.MethodPost, "/api/v1/issues", who{person: "alice"},
			map[string]any{"project": project, "title": "The live-index fixture " + row.key}); !res.ok() {
			t.Fatalf("create %s: %d %s", row.key, res.status, res.body)
		}
		if res := stack.call(ctx, http.MethodPost, "/api/v1/issues/"+row.key+"/artifacts", who{},
			map[string]any{"name": row.name, "content": "", "actor": sessionActor(writesActor)}); !res.ok() {
			t.Fatalf("create %s: %d %s", row.name, res.status, res.body)
		}
		// Finish the fixture's create before installing SQL-seeded history. Otherwise its
		// still-armed settlement could version the old seed text over those historical rows.
		testwait.Eventually(t, "the fixture's initial document settlement", func() bool {
			var pending bool
			if err := pool.QueryRow(ctx, `select exists(select 1 from public.doc_settlements_pending p
				join public.artifacts a on a.id = p.artifact_id where a.ref_key = $1)`, row.key+"/"+row.name).Scan(&pending); err != nil {
				t.Fatal(err)
			}
			return !pending
		})
		if _, err := pool.Exec(ctx, `update public.artifacts set is_primary = false where issue_key = $1`, row.key); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `update public.artifacts set is_primary = true where ref_key = $1`, row.key+"/"+row.name); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into public.artifact_versions (artifact_id, number, markdown, authors)
			select a.id, n, 'The historical version ' || n || '.', '[]'::jsonb
			from public.artifacts a cross join generate_series(2, $2::integer - 1) n where a.ref_key = $1`, row.key+"/"+row.name, d.Newest.Number); err != nil {
			t.Fatal(err)
		}
		writes.Documents = append(writes.Documents, d)
		shapes = append(shapes, seedShape{Key: row.key, Artifacts: []seedArtifact{
			{Name: row.name, Filename: row.name + ".md", Kind: "doc", Primary: true, Versions: d.Newest.Number, TextTarget: true},
		}})
		wantCounts[row.key] = row.requirements
	}
	w := &issueReadsWriter{api: stack, pool: pool, shapes: shapes, writes: writes,
		artifacts: shapeArtifacts(shapes), ids: map[artifactRef]string{}, counts: map[string]int{}, askWait: 30 * time.Second}
	for _, step := range []func(context.Context) error{w.resolveIDs, w.writeNewest, w.writeAskStates} {
		if err := step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	heads := map[string]int64{}
	newest := map[string]string{}
	// Except for the older version's replaced markdown and the search vector its update trigger
	// derives from it, every stored column must survive, including numbers and source classifications.
	history := func(id string, older int) string {
		t.Helper()
		var sum string
		if err := pool.QueryRow(ctx, `select md5(string_agg(
			(case when number = $2 then (to_jsonb(v) - 'markdown' - 'search') ||
				jsonb_build_object('markdown_present', markdown is not null) else to_jsonb(v) end)::text,
			',' order by number)) from public.artifact_versions v where artifact_id = $1`, id, older).Scan(&sum); err != nil {
			t.Fatal(err)
		}
		return sum
	}
	histories := map[string]string{}
	for _, d := range writes.Documents {
		id := w.ids[artifactRef{d.OwnerKind, d.Owner, d.Artifact}]
		var head int64
		var markdown string
		if err := pool.QueryRow(ctx, `select (select max(version) from public.doc_updates where artifact_id = $1),
			(select markdown from public.artifact_versions where artifact_id = $1 and number = $2)`, id, d.Newest.Number).Scan(&head, &markdown); err != nil {
			t.Fatal(err)
		}
		heads[id], newest[id] = head, markdown
		older := 0
		if d.Live.Matches == "older" {
			older = d.Newest.Number - d.Live.Distance
		}
		histories[id] = history(id, older)
		// Warm the read cache before replacing a history that may have the same update numbers.
		if res := stack.call(ctx, http.MethodGet, "/api/v1/artifacts/"+id+"/text", who{}, nil); !res.ok() {
			t.Fatalf("warm %s: %d %s", d.Owner, res.status, res.body)
		}
	}
	for _, step := range []func(context.Context) error{w.writeLive, w.indexLive} {
		if err := step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// Drive the same duty seed-finish waits for: it must find no live state still owed or live ahead.
	cursors := docs.BlockIndexCursors{}
	for {
		tick, err := documents.ReconcileBlockIndex(ctx, cursors, nil)
		if err != nil {
			t.Fatal(err)
		}
		if tick.LiveAhead > 0 {
			t.Fatalf("the copied live state is fenced as live ahead: %+v", tick)
		}
		t.Logf("DOCUMENT_INDEX_DUTY documents=%d owed=%d live_ahead=%d full=%t", tick.Documents, tick.OwedDocuments, tick.LiveAhead, tick.Full)
		cursors = tick.Cursor
		if !tick.Full {
			break
		}
	}
	var stillOwed int
	if err := pool.QueryRow(ctx, sqlBlockIndexOwed).Scan(&stillOwed); err != nil {
		t.Fatal(err)
	}
	if stillOwed != 0 {
		t.Fatalf("seed-finish's block-index gate still counts %d owed", stillOwed)
	}
	coverageBodies := map[string][]byte{}
	for _, d := range writes.Documents {
		id := w.ids[artifactRef{d.OwnerKind, d.Owner, d.Artifact}]
		var count int
		var low int64
		var latest string
		if err := pool.QueryRow(ctx, `select (select count(*) from public.artifact_versions where artifact_id = $1),
			(select min(version) from public.doc_updates where artifact_id = $1),
			(select markdown from public.artifact_versions where artifact_id = $1 and number = $2)`, id, d.Newest.Number).Scan(&count, &low, &latest); err != nil {
			t.Fatal(err)
		}
		if count != d.Newest.Number || low <= heads[id] || latest != newest[id] {
			t.Errorf("%s: versions=%d low=%d old-head=%d latest-unchanged=%t", d.Owner, count, low, heads[id], latest == newest[id])
		}
		older := 0
		if d.Live.Matches == "older" {
			older = d.Newest.Number - d.Live.Distance
		}
		if after := history(id, older); after != histories[id] {
			t.Fatalf("%s stored version history or sources changed: before=%s after=%s", d.Owner, histories[id], after)
		}
		var indexed []string
		var wrongAddresses int
		if err := pool.QueryRow(ctx, `select array_agg(block_id order by block_id) filter (where type = 'requirement'),
			count(*) filter (where node_id <> $2::text || '#' || block_id or node_address is distinct from node_id)
			from public.document_blocks where artifact_id = $1`, id, d.Owner+"/"+d.Artifact).Scan(&indexed, &wrongAddresses); err != nil {
			t.Fatal(err)
		}
		var expectedIDs []string
		for i, block := range d.Live.Blocks {
			if block.Type == "requirement" {
				attrs, _ := typedIDs("l")(i, block)
				expectedIDs = append(expectedIDs, strings.TrimPrefix(attrs, "#"))
			}
		}
		slices.Sort(expectedIDs)
		if !slices.Equal(expectedIDs, indexed) {
			t.Fatalf("%s stored live state's requirement IDs=%q, indexed IDs=%q", d.Owner, expectedIDs, indexed)
		}
		res := stack.call(ctx, http.MethodGet, "/api/v1/artifacts/"+id+"/text", who{}, nil)
		var live struct {
			Markdown  string `json:"markdown"`
			Unsettled bool   `json:"unsettled"`
			Version   int    `json:"version"`
		}
		if !res.ok() || json.Unmarshal(res.body, &live) != nil {
			t.Fatalf("read %s live text: %d %s", d.Owner, res.status, res.body)
		}
		wantVersion := d.Newest.Number
		if d.Live.Matches == "older" {
			wantVersion -= d.Live.Distance
		}
		if len(live.Markdown) != d.Live.Bytes || live.Unsettled != (d.Live.Matches == "none") || live.Version != wantVersion {
			t.Fatalf("%s: live bytes=%d unsettled=%t version=%d; want %d %s at %d", d.Owner, len(live.Markdown), live.Unsettled, live.Version, d.Live.Bytes, d.Live.Matches, wantVersion)
		}
		for place, block := range askBlockIDs(live.Markdown) {
			if place >= len(d.Asks) {
				break
			}
			var state string
			if err := pool.QueryRow(ctx, `select state from public.asks where block_artifact_id = $1 and block_id = $2`, id, block).Scan(&state); err != nil {
				t.Fatal(err)
			}
			want := d.Asks[place].State
			if want != "answered" && want != "resolved" {
				want = "open"
			}
			if state != want {
				t.Errorf("%s#%s ask state=%s, want %s", d.Owner, block, state, want)
			}
		}
		res = stack.call(ctx, http.MethodGet, "/api/v1/issues/"+d.Owner+"/coverage", who{}, nil)
		var coverage struct {
			Requirements []struct {
				BlockID string `json:"block_id"`
			} `json:"requirements"`
		}
		if !res.ok() || json.Unmarshal(res.body, &coverage) != nil || len(coverage.Requirements) != wantCounts[d.Owner] {
			t.Fatalf("%s coverage: %d %s", d.Owner, res.status, res.body)
		}
		coverageBodies[d.Owner] = res.body
		ids := make([]string, len(coverage.Requirements))
		for i, r := range coverage.Requirements {
			ids[i] = r.BlockID
		}
		slices.Sort(ids)
		if !slices.Equal(ids, indexed) || wrongAddresses != 0 {
			t.Fatalf("%s live IDs=%q indexed IDs=%q wrong target addresses=%d", d.Owner, ids, indexed, wrongAddresses)
		}
		if dir := os.Getenv("LOADTEST_LIVE_EVIDENCE"); dir != "" {
			if err := os.WriteFile(filepath.Join(dir, d.Owner+".coverage.json"), res.body, 0600); err != nil {
				t.Fatal(err)
			}
			if err := writeJSONOut(filepath.Join(dir, d.Owner+".index.json"), map[string]any{
				"artifact": d.Owner + "/" + d.Artifact, "spec_id": id, "live_ids": ids, "indexed_ids": indexed,
				"wrong_block_addresses": wrongAddresses, "version_count": count, "live_version": live.Version,
				"live_matches": d.Live.Matches, "live_bytes": len(live.Markdown), "old_head": heads[id],
				"replacement_low": low, "unchanged_history_checksum": histories[id],
			}, false); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("REAL_API %s/%s live=%s bytes=%d versions=%d old_head=%d new_low=%d requirements=%d live_ids=%q indexed_ids=%q",
			d.Owner, d.Artifact, d.Live.Matches, len(live.Markdown), count, heads[id], low, len(ids), ids, indexed)
	}
	// A serving document must resolve the live ID and its count must reach that requirement alone.
	var coverage struct {
		Requirements []struct {
			BlockID   string `json:"block_id"`
			Checks    int    `json:"checks"`
			PlanTasks int    `json:"plan_tasks"`
		} `json:"requirements"`
	}
	if err := json.Unmarshal(coverageBodies["PRJA-50"], &coverage); err != nil {
		t.Fatal(err)
	}
	served := coverage.Requirements[0].BlockID
	pointer := "dispatch://PRJA-50/artifact/doc-66074#b-" + served
	if err := w.upload(ctx, artifactRef{"issue", "PRJA-50", "serving"},
		fmt.Sprintf(":::check{#check-live serves=%q surface=\"cli\" run=\"true\"}\nThe check.\n:::\n\n:::plan_task{#task-live serves=%q}\nThe task.\n:::\n", pointer, pointer), 0); err != nil {
		t.Fatal(err)
	}
	res := stack.call(ctx, http.MethodGet, "/api/v1/issues/PRJA-50/coverage", who{}, nil)
	if !res.ok() || json.Unmarshal(res.body, &coverage) != nil {
		t.Fatalf("read serving counts: %d %s", res.status, res.body)
	}
	for _, requirement := range coverage.Requirements {
		want := 0
		if requirement.BlockID == served {
			want = 1
		}
		if requirement.Checks != want || requirement.PlanTasks != want {
			t.Fatalf("live requirement %s has checks=%d tasks=%d, want %d", requirement.BlockID, requirement.Checks, requirement.PlanTasks, want)
		}
	}
	t.Logf("REAL_API PRJA-50#%s checks=1 plan_tasks=1; other live requirements checks=0 plan_tasks=0", served)
	// None of the three captured issues is in writes.coverage. Cohort and weighted coverage targets
	// must both be checked, and neither the skeleton nor the moved comparator may hide index drift.
	workload := issueReadsWorkload{Cohort: []string{"PRJA-50", "PRJC-89"}, Variants: []workloadVariant{
		{Name: "v1-issue-coverage", Route: coverageRoute, Weights: []targetWeight{
			{Target: readTarget{Issue: "PRJC-2864"}, Weight: 1},
		}},
	}}
	readbackWrites := writesFile{Coverage: []writesCoverage{{Issue: "PRJA-51"}}}
	skeletonPath := filepath.Join(t.TempDir(), "skeletons.json")
	if err := writeJSONOut(skeletonPath, skeletonsFile{Entries: []skeletonEntry{{
		Variant: "v1-issue-coverage", Route: coverageRoute, Path: coverageRoute, TargetKind: targetIssue,
		Credential: credentialAgent, Target: readTarget{Issue: "PRJC-89"}, ExpectedStatus: http.StatusOK,
		From: "production", Skeleton: testSkeletonOf(t, string(coverageBodies["PRJC-89"]), 0),
	}}}, false); err != nil {
		t.Fatal(err)
	}
	r := &readbackRun{api: stack, pool: pool, workload: workload, writes: readbackWrites}
	if err := r.run(ctx, skeletonPath, nil, nil); err != nil {
		t.Fatalf("consistent pre-clock read-back: %v; %q", err, r.differences)
	}
	if r.reads != 5 {
		t.Fatalf("read-back made %d reads, want every coverage target plus one skeleton (5)", r.reads)
	}
	// When given the separately built loadgen, also exercise its process exit, flags and guard.
	// The guard's listener is a stand-in; uploads, coverage, text, indexes and Postgres are real.
	runBinary := func(stale bool) {
		t.Helper()
		binary := os.Getenv("LOADTEST_LIVE_LOADGEN")
		if binary == "" {
			return
		}
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path != "/v1/sessions" {
				http.NotFound(w, req)
			} else if req.Header.Get("Authorization") != "Bearer listener-token" {
				w.WriteHeader(http.StatusUnauthorized)
			} else {
				_, _ = fmt.Fprint(w, "[]")
			}
		}))
		defer listener.Close()
		dir := t.TempDir()
		for name, value := range map[string]any{
			"shapes.json": []seedShape{}, "writes.json": readbackWrites,
			"targets.json": issueReadsTargets{}, "workload.json": workload,
		} {
			if err := writeJSONOut(filepath.Join(dir, name), value, false); err != nil {
				t.Fatal(err)
			}
		}
		for name, value := range map[string]string{
			"pg": pool.Config().ConnConfig.ConnString(), "token": "agent-token", "listener-token": "listener-token",
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.CommandContext(ctx, binary, "issue-reads-readback",
			"-allow-foreign", "-url", stack.base, "-listener", listener.URL,
			"-nats", "nats://127.0.0.1:1", "-nats-mon", listener.URL, "-pprof", listener.URL,
			"-pg-file", filepath.Join(dir, "pg"), "-token-file", filepath.Join(dir, "token"),
			"-listener-token-file", filepath.Join(dir, "listener-token"),
			"-shapes", filepath.Join(dir, "shapes.json"), "-writes", filepath.Join(dir, "writes.json"),
			"-targets", filepath.Join(dir, "targets.json"), "-workload", filepath.Join(dir, "workload.json"),
			"-skeletons", skeletonPath)
		output, err := cmd.CombinedOutput()
		if stale {
			exit, ok := err.(*exec.ExitError)
			if !ok || exit.ExitCode() != 1 || !strings.Contains(string(output), ".requirements index") {
				t.Fatalf("stale-index command: %v\n%s", err, output)
			}
		} else if err != nil {
			t.Fatalf("consistent command: %v\n%s", err, output)
		}
		t.Logf("LOADGEN_PROCESS stale=%t exit=%d\n%s", stale, cmd.ProcessState.ExitCode(), output)
	}
	runBinary(false)
	id := w.ids[artifactRef{"issue", "PRJC-89", "doc-194"}]
	var deleted string
	if err := pool.QueryRow(ctx, `delete from public.document_blocks where artifact_id = $1 and block_id =
		(select min(block_id) from public.document_blocks where artifact_id = $1 and type = 'requirement') returning block_id`, id).Scan(&deleted); err != nil {
		t.Fatal(err)
	}
	r = &readbackRun{api: stack, pool: pool, workload: workload, writes: readbackWrites}
	err := r.run(ctx, skeletonPath, nil, nil)
	if err == nil || len(r.differences) != 1 || !strings.Contains(r.differences[0], "PRJC-89") || !strings.Contains(r.differences[0], ".requirements index") {
		t.Fatalf("stale-index read-back exit decision=%v differences=%q, want the one cohort-only index failure", err, r.differences)
	}
	t.Logf("NEGATIVE_CONTROL deleted PRJC-89#%s; coverage skeleton still lists 44; pre-clock command returns %v", deleted, err)
	runBinary(true)
}
