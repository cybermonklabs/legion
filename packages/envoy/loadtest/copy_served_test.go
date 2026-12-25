package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// TestTheCopyedServerReadsAndWritesAReplica starts the server built at the head on the copy,
// reads a replica issue, comments on it and reads the comment back, and makes a new issue whose
// number is past the replicas'.
func TestTheCopyedServerReadsAndWritesAReplica(t *testing.T) {
	t.Parallel()
	database, facts := openCopiedFixture(t)
	handler := newCopyTestServer(t, database)
	source := facts.CrossLink.Issue
	project := projectOf(source)
	key := replicaKey(t, source, facts.NP[project], copyTestMultiple-1)
	get := func(path string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Dispatch-User", "alice")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s -> %d: %s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	if body := get("/api/v1/issues/" + key); !strings.Contains(body, `"key":"`+key+`"`) {
		t.Fatalf("GET /api/v1/issues/%s answered another issue: %.300s", key, body)
	}
	const words = "A comment written on a replica after the copy."
	copyTestPost(t, handler, "/api/v1/issues/"+key+"/comments", `{"body":"`+words+`"}`)
	if body := get("/api/v1/issues/" + key + "/comments"); !strings.Contains(body, words) {
		t.Fatalf("the comment on %s is not read back: %.300s", key, body)
	}
	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(copyTestPost(t, handler, "/api/v1/issues", `{"project":"`+project+`","title":"Written after the copy"}`), &created); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("%s-%d", project, copyTestMultiple*facts.NP[project]+1); created.Key != want {
		t.Fatalf("a new issue of %s after the copy is %s, want %s", project, created.Key, want)
	}
}

// TestAReindexOfACopiedTextKeepsTheReplicasBacklinks runs the server's reference rebuild over the
// copy (every comment and document text read again by refs.RebuildAll, which replaces the edges a
// text no longer names) and finds each replica's backlinks as its source's, and the replica
// comment's text within 10% of its source's bytes.
func TestAReindexOfACopiedTextKeepsTheReplicasBacklinks(t *testing.T) {
	t.Parallel()
	database, facts := openCopiedFixture(t)
	ctx := context.Background()
	link := facts.CrossLink
	comment := replicaUUID(t, ctx, database.Pool, link.Comment, 1)
	if _, err := refs.ReindexOwed(ctx, database.Pool, refs.Owed{Queue: refs.RefsGrammarOwed, Kind: "comment", ID: comment}, text.Origins{}); err != nil {
		t.Fatalf("re-index replica comment %s: %v", comment, err)
	}
	if _, err := refs.RebuildAll(ctx, database.Pool, text.Origins{}); err != nil {
		t.Fatalf("rebuild every reference of the copy: %v", err)
	}
	after, err := readCopyIssueFacts(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	failures := 0
	for key, src := range facts.Issues {
		for r := range copyTestMultiple {
			rk := replicaKey(t, key, facts.NP[src.Project], r)
			if got := after[rk].Backlinks; got != src.Backlinks {
				t.Errorf("after the rebuild %s holds %d backlinks, its source %s %d", rk, got, key, src.Backlinks)
				if failures++; failures > 20 {
					t.FailNow()
				}
			}
		}
	}
	var sourceBytes, replicaBytes int
	if err := database.Pool.QueryRow(ctx, `select octet_length(a.body), octet_length(b.body) from comments a, comments b where a.id = $1::uuid and b.id = $2::uuid`, link.Comment, comment).Scan(&sourceBytes, &replicaBytes); err != nil {
		t.Fatal(err)
	}
	if replicaBytes*10 > sourceBytes*11 || replicaBytes*10 < sourceBytes*9 {
		t.Errorf("replica comment %s holds %d bytes, its source %d", comment, replicaBytes, sourceBytes)
	}
}

// TestTheServersBootFillGivesEachCopiedDocumentItsVersionCount finds the copy's
// artifact_version_counts empty (copyRules omits it), and after the fill a server's boot runs
// (store.FillVersionCounts) one row for every artifact of the multiplied tables, replicas among
// them, holding that artifact's count of versions.
func TestTheServersBootFillGivesEachCopiedDocumentItsVersionCount(t *testing.T) {
	t.Parallel()
	database, _ := openCopiedFixture(t)
	ctx := context.Background()
	if kept := countTable(t, ctx, database.Pool, "artifact_version_counts"); kept != 0 {
		t.Fatalf("the copy left %d rows in artifact_version_counts; want none, for the server's boot fill to store", kept)
	}
	filled, err := store.FillVersionCounts(ctx, database.Pool)
	if err != nil {
		t.Fatalf("FillVersionCounts over the copy: %v", err)
	}
	if artifacts := countTable(t, ctx, database.Pool, "artifacts"); filled != artifacts {
		t.Errorf("the boot fill stored %d rows; want one for each of the copy's %d artifacts", filled, artifacts)
	}
	var replicas, wrong int64
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from artifacts where id in (select md5(id::text || ':1')::uuid from artifacts)),
			(select count(*)
			   from artifacts a
			   left join artifact_version_counts c on c.artifact_id = a.id
			   left join (select artifact_id, count(*) as n from artifact_versions group by artifact_id) v on v.artifact_id = a.id
			  where c.version_count is distinct from coalesce(v.n, 0))`).Scan(&replicas, &wrong); err != nil {
		t.Fatalf("compare each artifact's stored count with its versions: %v", err)
	}
	if replicas == 0 || wrong != 0 {
		t.Errorf("after the boot fill, %d artifacts' stored counts differ from their versions (%d replicas of replica number 1 read); want none, over at least one replica", wrong, replicas)
	}
}

// TestAReplicaDocumentOpensWithItsVersionsText opens the room of a replica document whose text
// the copy rewrote and of one it left as it was, and finds each holding its newest version's
// markdown, with no version more than its source.
func TestAReplicaDocumentOpensWithItsVersionsText(t *testing.T) {
	t.Parallel()
	database, _ := openCopiedFixture(t)
	ctx := context.Background()
	persist := docs.NewPgVersioned(database)
	rows, err := database.Pool.Query(ctx, `
		with newest as (
			select distinct on (artifact_id) artifact_id, markdown from artifact_versions order by artifact_id, number desc
		)
		select ra.id::text, sa.id::text, rn.markdown, rn.markdown = sn.markdown,
			(select count(*) from artifact_versions where artifact_id = ra.id),
			(select count(*) from artifact_versions where artifact_id = sa.id)
		from artifacts sa
		join artifacts ra on ra.id = md5(sa.id::text || ':1')::uuid
		join newest sn on sn.artifact_id = sa.id
		join newest rn on rn.artifact_id = ra.id
		where sa.kind = 'doc' and (rn.markdown <> sn.markdown or exists (select 1 from doc_updates u where u.artifact_id = sa.id))
		order by rn.markdown = sn.markdown, sa.id`)
	if err != nil {
		t.Fatal(err)
	}
	type room struct {
		replica, source, markdown string
		same                      bool
		versions, sourceVersions  int
	}
	var rewritten, kept *room
	for rows.Next() {
		var x room
		if err := rows.Scan(&x.replica, &x.source, &x.markdown, &x.same, &x.versions, &x.sourceVersions); err != nil {
			t.Fatal(err)
		}
		if !x.same && rewritten == nil {
			rewritten = &x
		}
		if x.same && kept == nil {
			kept = &x
		}
	}
	rows.Close()
	if rewritten == nil || kept == nil {
		t.Fatalf("the copy holds no replica document both rewritten (%v) and kept (%v)", rewritten != nil, kept != nil)
	}
	for _, x := range []*room{rewritten, kept} {
		if x.versions != x.sourceVersions {
			t.Errorf("replica document %s holds %d versions, its source %d", x.replica, x.versions, x.sourceVersions)
		}
		loaded, err := persist.Load(ctx, x.replica)
		if err != nil {
			t.Fatalf("open the room of %s: %v", x.replica, err)
		}
		doc := crdt.New()
		if err := crdt.ApplyUpdateV1(doc, loaded.Update, nil); err != nil {
			t.Fatalf("apply the room of %s: %v", x.replica, err)
		}
		tree, err := pmdoc.Read(doc.GetXmlFragment("prosemirror"))
		if err != nil {
			t.Fatal(err)
		}
		got, err := pmdoc.Render(tree)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := pmdoc.ParseRendering(x.markdown)
		if err != nil {
			t.Fatal(err)
		}
		want, err := pmdoc.Render(parsed)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("the room of replica document %s (rewritten %v) holds\n%q\nnot its newest version's\n%q", x.replica, !x.same, got, want)
		}
	}
}
