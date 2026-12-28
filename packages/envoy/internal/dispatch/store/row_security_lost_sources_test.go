package store

import (
	"fmt"
	"testing"
)

type lostSource struct {
	kind, id string
	read     bool
}

const lostItem = "6e000000-0000-4000-8000-00000000000f"

// lostSources holds, for each table whose link can lose the item that it starts at, an insert of a link from the item $1 $2
// to the issue $3, and items of which some stand, some are lost and one has a kind that no code knows.
var lostSources = map[string]struct {
	insert  string
	sources []lostSource
}{
	"graph_tuples": {
		insert: `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ($1, $2, 'mentions', 'issue', $3, now(), '{"kind":"user","id":"carol"}', 0)`,
		sources: []lostSource{{"comment", linkingPost, true}, {"person", "dave", true}, {"comment", lostItem, false}, {"later_kind", "later", false}},
	},
	"priority_tuples": {
		insert: `insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ($1, $2, 'above', 'issue', $3, now(), '{"kind":"user","id":"carol"}', 0)`,
		sources: []lostSource{{"issue", "OPEN-1", true}, {"list", "standing", true}, {"issue", "OPEN-404", false}, {"later_kind", "later", false}},
	},
	"refs": {
		insert: `insert into refs (from_kind, from_id, to_kind, to_id) values ($1, $2, 'issue', $3)`,
		sources: []lostSource{
			{"artifact", linkingDocument, true}, {"ask", linkingAsk, true}, {"comment", linkingPost, true}, {"message", linkingMessage, true}, {"issue", "OPEN-1", true},
			{"artifact", lostItem, false}, {"ask", lostItem, false}, {"comment", lostItem, false}, {"message", lostItem, false}, {"issue", "OPEN-404", false},
			{"later_kind", "later", false},
		},
	},
}

// TestALinkWhoseSourceNobodyFindsIsReadByNobody: a link takes its project from the item that it starts at. Without that item
// it would fall to an owner, and every full member would read it.
func TestALinkWhoseSourceNobodyFindsIsReadByNobody(t *testing.T) {
	t.Parallel()
	database, classes := openLateLinkStore(t)
	changeRow(t, database, `insert into priority_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('list', 'standing', 'list', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`)
	for table, links := range lostSources {
		for place, source := range links.sources {
			target := fmt.Sprintf("OPEN-%d", 900+place)
			changeRow(t, database, links.insert, source.kind, source.id, target)
			want := lateLinkState{agrees: true, outside: source.read, member: source.read}
			if state := readLateLink(t, database, classes, table, "issue", target); state != want {
				t.Errorf("a row of %s from the %s %s: %+v, want %+v", table, source.kind, source.id, state, want)
			}
		}
	}
}

// TestTheNodeOfARemovedDocumentStaysInItsProject: a removal deletes the document and leaves its node, whose address still
// names the project.
func TestTheNodeOfARemovedDocumentStaysInItsProject(t *testing.T) {
	t.Parallel()
	database, classes := openLateLinkStore(t)
	metadata, err := RowSecurityMetadataFor(classes, "graph_nodes")
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `insert into artifacts (project_key, slug, name, kind, created_by) values ('HIDE', 'plan', 'Hidden', 'doc', '{"kind":"user","id":"dave"}')`)
	changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select 'artifact', id, 'artifact', 'project', 'live', now(), '{"kind":"user","id":"dave"}', 0 from unnest(array['HIDE/plan', 'HIDE-7/notes']) id`)
	changeRow(t, database, `delete from artifacts where ref_key = 'HIDE/plan'`)
	contentWant(t, database, `select string_agg(id || ' ' || coalesce(subject_project, 'no project') || ' '
			|| case when (`+metadata.Complete+`) and not (`+rowSecurityExpectedKeyDifferenceSQL(metadata)+`) then 'agrees' else 'differs' end, ', ' order by id collate "C")
		from graph_nodes t where kind = 'artifact'`, "HIDE-7/notes HIDE agrees, HIDE/plan HIDE agrees")
}
