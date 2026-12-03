package refs

import (
	"context"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// The function and DecisionsDocumentOf agree on present reads of every document shape. At a past
// cut the lookup omits the stored update and checkpoint tests, because neither table keeps a
// history the cut can read, and it reads a version by the version mark where the shadow of the
// retirement answers one. The test names each expected answer so agreement on no rows is not
// enough.
func TestDecisionsDocumentsAndDecisionsDocumentOfAnswerTheSameDocuments(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	ctx := context.Background()
	decisionsRole := "decisions"
	var at time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&at); err != nil {
		t.Fatalf("read the transaction time: %v", err)
	}
	const updatesThrough = 1
	cases := []struct {
		name    string
		project string
		// ofProject is whether the document is its project's rather than its issue's.
		ofProject bool
		kind      string
		slug      string
		role      *string
		retired   bool
		// versionOffset is microseconds from the latest retirement, or nil for no version.
		versionOffset *int
		// versionsThrough is the retirement's version mark: 1 where the version is the
		// retirement's own, written in its transaction, and 0 where the version followed it.
		versionsThrough int
		updateVersion   int
		contentChange   bool
		checkpoint      int
		want            bool
		// namedAtCut is what the lookup at a cut of the transaction's time answers, read for the
		// update and checkpoint cases, which the cut cannot see, and for the case it reads by the
		// version mark.
		namedAtCut bool
	}{
		{name: "a document of the role decisions", project: "ROLE", kind: "doc", slug: "choices", role: &decisionsRole, want: true},
		{name: "a roleless document under the decisions document's slug", project: "SLUG", kind: "doc", slug: RetiredDecisionsSlug, want: true},
		{name: "a retired document under the decisions document's slug", project: "RETIRED", kind: "doc", slug: RetiredDecisionsSlug, retired: true},
		{name: "a retired document with a version written at retirement", project: "SAME", kind: "doc", slug: RetiredDecisionsSlug, retired: true, versionOffset: new(0), versionsThrough: 1},
		{name: "a retired document with a version written after retirement", project: "LATER", kind: "doc", slug: RetiredDecisionsSlug, retired: true, versionOffset: new(1), want: true},
		{name: "a retired document with a version numbered after retirement and dated before it", project: "EARLIER", kind: "doc", slug: RetiredDecisionsSlug, retired: true, versionOffset: new(-1_000_000), want: true, namedAtCut: true},
		{name: "a content-changing update past the mark", project: "UPDATES", kind: "doc", slug: RetiredDecisionsSlug, retired: true, updateVersion: 2, contentChange: true, want: true},
		{name: "a content-changing update covered by the mark", project: "COVERED", kind: "doc", slug: RetiredDecisionsSlug, retired: true, updateVersion: 1, contentChange: true},
		{name: "an update that did not change content", project: "NOCHANGE", kind: "doc", slug: RetiredDecisionsSlug, retired: true, updateVersion: 2},
		{name: "a checkpoint past the mark without update rows", project: "PRUNED", kind: "doc", slug: RetiredDecisionsSlug, retired: true, checkpoint: 2, want: true},
		{name: "a checkpoint covered by the mark", project: "OLDPRUNE", kind: "doc", slug: RetiredDecisionsSlug, retired: true, checkpoint: 1},
		{name: "a file under the decisions document's slug", project: "FILE", kind: "file", slug: RetiredDecisionsSlug},
		{name: "a project's document under the decisions document's slug", project: "PROJECT", ofProject: true, kind: "doc", slug: RetiredDecisionsSlug},
	}
	for _, c := range cases {
		createReferenceProject(t, tx, c.project)
		issue := c.project + "-1"
		createReferenceIssue(t, tx, issue, c.project)
		owner := &issue
		if c.ofProject {
			owner = nil
		}
		var id string
		if err := tx.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, role, created_by)
			values ($1, $2, $3, $3, $4, $5, '{"kind":"user","id":"alice"}')
			returning id::text
		`, owner, c.project, c.slug, c.kind, c.role).Scan(&id); err != nil {
			t.Fatalf("%s: store the document: %v", c.name, err)
		}
		if c.retired {
			if _, err := tx.Exec(ctx, `
				insert into artifact_retirements (artifact_id, retired_at, last_retired_at, updates_through, versions_through)
				values ($1::uuid, now() - interval '1 second', now(), $2, $3)
			`, id, updatesThrough, c.versionsThrough); err != nil {
				t.Fatalf("%s: retire the document: %v", c.name, err)
			}
		}
		if c.versionOffset != nil {
			if _, err := tx.Exec(ctx, `
				insert into artifact_versions (artifact_id, number, markdown, created_at)
				values ($1, 1, 'A decision.', (select last_retired_at from artifact_retirements where artifact_id = $1)
					+ $2::int * interval '1 microsecond')
			`, id, *c.versionOffset); err != nil {
				t.Fatalf("%s: write the document's version: %v", c.name, err)
			}
		}
		if c.updateVersion != 0 {
			if _, err := tx.Exec(ctx, `
				insert into doc_updates (artifact_id, version, update, content_changed, created_at)
				values ($1, $2, $3, $4, now() + interval '1 second')
			`, id, c.updateVersion, crdt.EncodeStateAsUpdateV1(crdt.New(), nil), c.contentChange); err != nil {
				t.Fatalf("%s: store the update: %v", c.name, err)
			}
		}
		if c.checkpoint != 0 {
			if _, err := tx.Exec(ctx, `insert into doc_checkpoints (artifact_id, ceiling) values ($1, $2)`, id, c.checkpoint); err != nil {
				t.Fatalf("%s: store the checkpoint: %v", c.name, err)
			}
		}
		var listed, named bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from decisions_documents() d where d.id = $1::uuid)`, id).Scan(&listed); err != nil {
			t.Fatalf("%s: read decisions_documents(): %v", c.name, err)
		}
		if err := tx.QueryRow(ctx, `select exists (select 1 from issues i where (select a.id `+DecisionsDocumentOf("i.key", false)+`) = $1::uuid)`, id).Scan(&named); err != nil {
			t.Fatalf("%s: read DecisionsDocumentOf: %v", c.name, err)
		}
		switch {
		case listed != named:
			t.Errorf("%s: decisions_documents() lists it %t and DecisionsDocumentOf names it an issue's decisions document %t: the two copies of the predicate differ", c.name, listed, named)
		case listed != c.want:
			t.Errorf("%s: both copies answer %t, want %t: the case holds no document of its shape", c.name, listed, c.want)
		}
		if c.updateVersion != 0 || c.checkpoint != 0 || c.namedAtCut {
			atCut, err := asof.Bind(`select coalesce((select a.id `+DecisionsDocumentOf("$2", true)+`) = $1::uuid, false)`, asof.CutAt(at))
			if err != nil {
				t.Fatalf("%s: bind the past decisions lookup: %v", c.name, err)
			}
			var namedAtCut bool
			if err := tx.QueryRow(ctx, atCut, id, issue).Scan(&namedAtCut); err != nil || namedAtCut != c.namedAtCut {
				t.Errorf("%s: the past lookup names the document %t (%v), want %t: at the cut it reads no update or checkpoint, and a version by the mark the shadow of its retirement answers",
					c.name, namedAtCut, err, c.namedAtCut)
			}
		}
	}
}
