package refs

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// An issue of PUB whose parent is an issue of PRIV names that parent to a reader of PRIV and to no
// other, at the issue's own address and at the address of a document of it that was retired, which
// answers the issue.
func TestAnIssuesParentIsNamedOnlyToAReaderOfTheParentsProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedNodeAccess(t, ctx, database.Pool)
	seedInOneTransaction(t, ctx, database.Pool, "issue with a parent of PRIV", []struct{ what, statement string }{
		{"place PUB-1 under PRIV-1", `update issues set parent_key = 'PRIV-1' where key = '` + accessIssue + `'`},
		{"retire PUB-1's document", `insert into artifact_retirements (artifact_id) values ('` + accessPublicDocument + `')`},
	})
	for _, address := range []struct{ kind, id string }{{graphstore.KindIssue, accessIssue}, {graphstore.KindArtifact, "PUB-1/open"}} {
		for _, reader := range []struct {
			who    model.Actor
			parent string
		}{{accessOutsider, ""}, {accessInsider, "PRIV-1"}, {openOutsider, "PRIV-1"}} {
			node, found, err := Node(ctx, database.Pool, reader.who, address.kind, address.id, true)
			if err != nil || !found || node.Kind != graphstore.KindIssue || node.ID != accessIssue {
				t.Fatalf("%s reads the %s %s as %+v (found %t, %v), want the issue %s", reader.who.ID, address.kind, address.id, node, found, err, accessIssue)
			}
			parent := ""
			if node.Parent != nil {
				parent = node.Parent.ID
			}
			if parent != reader.parent {
				t.Errorf("%s reads the parent %q at the %s %s, want %q", reader.who.ID, parent, address.kind, address.id, reader.parent)
			}
		}
	}
}

// A lens of PUB that stands on the result an issue of PRIV recorded against PUB-1's check reaches
// PUB-1's key through that result alone. A reader who may not read the result reads the lens, its
// finding and its risk with no issue key, and the lens with no parent.
func TestALensOnAHiddenResultNamesNoIssueItReachesThroughTheResult(t *testing.T) {
	t.Parallel()
	ctx := WithResultNodes(context.Background())
	database := storetest.Open(t)
	seedNodeAccess(t, ctx, database.Pool)
	finding := graphstore.FindingID(accessPublicLens, "finding")
	const alice = `now(), '{"kind":"user","id":"alice"}', 0`
	seedInOneTransaction(t, ctx, database.Pool, "lens on a result of PRIV", []struct{ what, statement string }{
		{"place the lens, its finding and its risk", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
			('lens', '` + accessPublicLens + `', 'part_of', 'result', '` + accessResultOnPrivate + `', ` + alice + `),
			('block', '` + finding + `', 'part_of', 'lens', '` + accessPublicLens + `', ` + alice + `),
			('risk', '` + accessPublicRisk + `', 'part_of', 'lens', '` + accessPublicLens + `', ` + alice + `)`},
	})
	for _, placed := range []struct{ kind, id, parent string }{
		{graphstore.KindLens, accessPublicLens, accessResultOnPrivate},
		{graphstore.KindLensBlock, finding, accessPublicLens},
		{graphstore.KindRisk, accessPublicRisk, accessPublicLens},
	} {
		for _, reader := range []struct {
			who    model.Actor
			reads  bool
			parent string
		}{{accessOutsider, false, placed.parent}, {accessInsider, true, placed.parent}, {openOutsider, true, placed.parent}} {
			if !reader.reads && placed.kind == graphstore.KindLens {
				reader.parent = ""
			}
			node, found, err := Node(ctx, database.Pool, reader.who, placed.kind, placed.id, true)
			if err != nil || !found {
				t.Fatalf("%s reads the %s %s: found %t, %v", reader.who.ID, placed.kind, placed.id, found, err)
			}
			key, parent := "", ""
			if node.IssueKey != nil {
				key = *node.IssueKey
			}
			if node.Parent != nil {
				parent = node.Parent.ID
			}
			wantKey := ""
			if reader.reads {
				wantKey = accessIssue
			}
			if key != wantKey || parent != reader.parent {
				t.Errorf("%s reads the %s with the issue key %q and the parent %q, want %q and %q", reader.who.ID, placed.kind, key, parent, wantKey, reader.parent)
			}
		}
	}
}
