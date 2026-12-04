package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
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

// issueReadsWritesSchemaDDL is the part of Dispatch's schema the writes' restores read and write
// (internal/dispatch/store/migrations: 0001_init's issues, artifacts and artifact_versions, the
// asks columns of 0001, 0007_ask_resolution with its checks, and 20261125163550_asks_node), with
// the columns they name and no other. A full Dispatch is not this package's to start
// (loopCheckSchemaDDL).
const issueReadsWritesSchemaDDL = `
create table public.issues (key text primary key, closed_at timestamptz);
create table public.artifacts (id uuid primary key, ref_key text not null unique);
create table public.artifact_versions (
  artifact_id uuid not null references public.artifacts(id), number integer not null, markdown text,
  authors jsonb not null default '[]', unique (artifact_id, number));
create table public.asks (
  id uuid primary key default gen_random_uuid(), block_artifact_id uuid references public.artifacts(id),
  block_id text, options jsonb not null, state text not null default 'open', answer jsonb, resolution jsonb,
  node_kind text, node_address text,
  constraint asks_state_check check (state in ('open', 'answered', 'resolved')),
  constraint asks_resolution_state_check check ((state = 'resolved') = (resolution is not null)),
  constraint asks_answer_state_check check ((state = 'answered') = (answer is not null)))`

// TestTheWritesRestoreWhatAnUploadCannotSet holds the writes to what they restore after their
// uploads, in the stack's database (dispatch://INFRA-7290/artifact/facts-contract-md §6), against
// a stub of the stack's upload route that stores each upload as the next version under the
// writer's credential and, as the settlement does after the upload commits, makes an ask of each
// of its ask blocks a second and a half later: the uploaded version takes the authors its shape
// plans for its number, and each ask of doc-1's three ask blocks the state captured of the block
// at its place, answered (its answer by a person of the run, selecting the first of its options,
// with words, its node cleared), resolved (a resolution, its node cleared) or open (untouched).
// Its negative control is doc-2, whose ask the stub never makes: the step fails naming doc-2 and
// not doc-1, whose asks it set, and doc-2's version, which its shape plans no authors for, keeps
// the upload's.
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
		fmt.Fprint(w, `{}`)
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
			Facts: &seedArtifactFacts{Authors: []seedAuthorsGroup{{N: 1, Authors: session("session-2")}, {N: 1, Authors: session("session-3", "session-4")}}}},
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
	for _, step := range []func(context.Context) error{w.resolveIDs, w.writeNewest, w.writeAuthors} {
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
		"uploaded ask blocks' asks set answered":                             1,
		"uploaded ask blocks' asks set resolved":                             1,
		"uploaded versions given the authors their shape plans":              1,
		"uploaded versions whose shape plans no authors (the upload's kept)": 1,
	} {
		if w.counts[name] != want {
			t.Errorf("the writes count %d %s, want %d", w.counts[name], name, want)
		}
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
					fmt.Fprint(w, `{"code":"ISSUE_CLOSED","error":"issue is closed"}`)
				case row.fail:
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprint(w, `{"code":"INTERNAL","error":"the upload failed"}`)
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
					fmt.Fprint(w, `{}`)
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
