package refs

import (
	"context"
	"testing"
)

// decisions_documents() (migration 20261117093337) and DecisionsDocumentOf spell one predicate
// twice: the function as its body reads artifacts, and DecisionsDocumentOf over artifacts by its
// bare name, for a statement read at a past time. Over one document of each shape, each in a
// project and issue of its own, the function lists a document exactly where DecisionsDocumentOf
// names it the decisions document of an issue. A document of the role decisions, and a roleless
// one under the decisions document's slug, are one; a retired one, a file and a project's document
// under that slug are none. The test names each case's answer too, so a case whose rows hold no
// document of its shape fails rather than agreeing over nothing.
func TestDecisionsDocumentsAndDecisionsDocumentOfAnswerTheSameDocuments(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	ctx := context.Background()
	decisionsRole := "decisions"
	cases := []struct {
		name    string
		project string
		// ofProject is whether the document is its project's rather than its issue's.
		ofProject bool
		kind      string
		slug      string
		role      *string
		retired   bool
		want      bool
	}{
		{name: "a document of the role decisions", project: "ROLE", kind: "doc", slug: "choices", role: &decisionsRole, want: true},
		{name: "a roleless document under the decisions document's slug", project: "SLUG", kind: "doc", slug: RetiredDecisionsSlug, want: true},
		{name: "a retired document under the decisions document's slug", project: "RETIRED", kind: "doc", slug: RetiredDecisionsSlug, retired: true},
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
			if _, err := tx.Exec(ctx, `insert into artifact_retirements (artifact_id) values ($1::uuid)`, id); err != nil {
				t.Fatalf("%s: retire the document: %v", c.name, err)
			}
		}
		var listed, named bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from decisions_documents() d where d.id = $1::uuid)`, id).Scan(&listed); err != nil {
			t.Fatalf("%s: read decisions_documents(): %v", c.name, err)
		}
		if err := tx.QueryRow(ctx, `select exists (select 1 from issues i where (select a.id `+DecisionsDocumentOf("i.key")+`) = $1::uuid)`, id).Scan(&named); err != nil {
			t.Fatalf("%s: read DecisionsDocumentOf: %v", c.name, err)
		}
		switch {
		case listed != named:
			t.Errorf("%s: decisions_documents() lists it %t and DecisionsDocumentOf names it an issue's decisions document %t: the two copies of the predicate differ", c.name, listed, named)
		case listed != c.want:
			t.Errorf("%s: both copies answer %t, want %t: the case holds no document of its shape", c.name, listed, c.want)
		}
	}
}
