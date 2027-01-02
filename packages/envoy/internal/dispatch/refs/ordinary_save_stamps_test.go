package refs

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const fullWayRefused = "a stamp judges a row the full way"

// TestAnOrdinarySaveTakesTheShortWayOfEveryStamp saves the first version of a document whose blocks cite its issue and
// that of another project, on a database where the full way of each stamp that has a short one refuses the row. A
// condition of the short way that no ordinary row meets would leave the keys right and every save slow.
func TestAnOrdinarySaveTakesTheShortWayOfEveryStamp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := parentDatabase(t)
	writer := model.Actor{Kind: "user", ID: "alice"}
	neighbour := newParentDocument(t, database, "NEXT", "spec")
	save := func(name string, prepare func(parentDocument)) error {
		t.Helper()
		document := newParentDocument(t, database, name, "spec")
		blocks := []part{
			{"b1", "paragraph", "The first paragraph cites dispatch://" + document.issue + "."},
			{"b2", "paragraph", "The second paragraph cites dispatch://" + document.issue + " too."},
			{"b3", "paragraph", "The third paragraph cites dispatch://" + neighbour.issue + " of another project."},
		}
		markdown, cut := documentOf(blocks)
		record := document.writeVersion(t, 1, markdown, writer)
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			return graphstore.Write(ctx, tx, []graphstore.Node{
				graphstore.IssueNode(document.issue, parentProject(name), writer, record.at),
				graphstore.IssueNode(neighbour.issue, parentProject("NEXT"), writer, record.at),
				graphstore.ArtifactNode(document.refKey, parentProject(name), "", writer, record.at),
			}, nil)
		}); err != nil {
			t.Fatalf("write the nodes of the document %s: %v", document.refKey, err)
		}
		if prepare != nil {
			prepare(document)
		}
		located := text.ExtractAt(markdown, text.Origins{})
		return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			_, won, write, err := IndexBlocks(ctx, tx, versions.HeadForm, document.artifact, 1, record.at, markdown, cut, located, nil, text.Origins{}, TypedFacts{})
			if err != nil {
				return err
			}
			if !won {
				t.Fatalf("the first version of %s is not indexed", document.refKey)
			}
			if _, err := replaceRefs(ctx, tx, "artifact", document.artifact, text.Refs(located), &record.at, true); err != nil {
				return err
			}
			return graphstore.Caused(ctx, tx, write, record.event)
		})
	}

	const leaves = "\nend plain;\n"
	found, err := database.Pool.Query(ctx, `select proname, pg_get_functiondef(oid) from pg_proc
		where pronamespace = 'public'::regnamespace and strpos(prosrc, $1) > 0`, leaves)
	if err != nil {
		t.Fatalf("read the stamps with a short way: %v", err)
	}
	stamps := map[string]string{}
	var name, definition string
	if _, err := pgx.ForEachRow(found, []any{&name, &definition}, func() error {
		stamps[name] = definition
		return nil
	}); err != nil {
		t.Fatalf("read the stamps with a short way: %v", err)
	}
	for name, definition := range stamps {
		if _, err := database.Pool.Exec(ctx, strings.Replace(definition, leaves, leaves+"raise exception '"+fullWayRefused+" in "+name+"';\n", 1)); err != nil {
			t.Fatalf("let the full way of %s refuse its rows: %v", name, err)
		}
	}
	for _, table := range []string{"graph_nodes", "graph_tuples", "block_refs", "refs"} {
		if _, short := stamps[table+"_row_security_stamp"]; !short {
			t.Errorf("the save writes %s, whose stamp has no short way", table)
		}
	}
	if err := save("SHORT", nil); err != nil {
		t.Errorf("save an ordinary document: %v", err)
	}
	var nodes, mentions, links, references, abroad int
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from graph_nodes where kind = 'block' and id like 'BLKSHORT-1/%#%'),
		(select count(*) from graph_tuples where kind = 'mentions' and from_id like 'BLKSHORT-1/%#%'),
		(select count(*) from block_refs where to_id = 'BLKSHORT-1'),
		(select count(*) from refs where from_kind = 'artifact' and to_id = 'BLKSHORT-1'),
		(select count(*) from block_refs where to_id = $1 and project_key = 'BLKSHORT' and target_project_keys = '{BLKNEXT}')`, neighbour.issue).
		Scan(&nodes, &mentions, &links, &references, &abroad); err != nil {
		t.Fatal(err)
	}
	if nodes != 3 || mentions != 3 || links != 2 || references != 1 || abroad != 1 {
		t.Errorf("the save wrote %d nodes and %d mentions of its three blocks, %d links to its issue, %d of the document and %d to another project, want 3, 3, 2, 1 and 1",
			nodes, mentions, links, references, abroad)
	}
	if err := save("GONE", func(document parentDocument) {
		if _, err := database.Pool.Exec(ctx, `update graph_nodes set state = 'gone' where kind = 'artifact' and id = $1`, document.refKey); err != nil {
			t.Fatal(err)
		}
	}); err == nil || !strings.Contains(err.Error(), fullWayRefused) {
		t.Errorf("control: the save of a document whose node is gone answers %v, want the refusal of the full way", err)
	}
}
