package refs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	specRequirement      = "5bec0000-0000-4000-8000-000000000001"
	specChildRequirement = "5bec0000-0000-4000-8000-000000000002"
	specCheck            = "5bec0000-0000-4000-8000-000000000003"
	specGoneRequirement  = "5bec0000-0000-4000-8000-000000000004"
	specPrivRequirement  = "5bec0000-0000-4000-8000-000000000005"
	specCrossCheck       = "5bec0000-0000-4000-8000-000000000006"
)

func seedRequirementsAndChecks(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	const alice = `'{"kind":"user","id":"alice"}'`
	node := func(kind, id, state, project string) string {
		return `('` + kind + `', '` + id + `', '` + kind + `', 'project', '` + state + `', now(), ` + alice + `, 0, '` + project + `')`
	}
	tuple := func(fromKind, fromID, kind, toKind, toID string) string {
		return `('` + fromKind + `', '` + fromID + `', '` + kind + `', '` + toKind + `', '` + toID + `', now(), ` + alice + `, 0, true)`
	}
	seedInOneTransaction(t, ctx, pool, "requirement and check fixture", []struct{ what, statement string }{
		{"write the people", `insert into people (email, member_kind) values ('alice', 'full'), ('bob', 'full')
			on conflict (email) do update set member_kind = excluded.member_kind`},
		{"create the projects", `insert into projects (key, name, default_assignee) values ('PUB', 'PUB', 'alice'), ('PRIV', 'PRIV', 'alice')`},
		{"make PRIV private", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`},
		{"create the issues", `insert into issues (key, project_key, number, title, created_by, rank) values
			('PUB-1', 'PUB', 1, 'An issue of PUB', ` + alice + `, 'U'),
			('PRIV-1', 'PRIV', 1, 'An issue of PRIV', ` + alice + `, 'U')`},
		{"store the requirements and checks", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key) values ` +
			strings.Join([]string{
				node(graphstore.KindRequirement, specRequirement, "live", "PUB"),
				node(graphstore.KindRequirement, specChildRequirement, "live", "PUB"),
				node(graphstore.KindCheck, specCheck, "live", "PUB"),
				node(graphstore.KindRequirement, specGoneRequirement, "gone", "PUB"),
				node(graphstore.KindRequirement, specPrivRequirement, "live", "PRIV"),
				node(graphstore.KindCheck, specCrossCheck, "live", "PUB"),
			}, ", ")},
		{"link them", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values ` +
			strings.Join([]string{
				tuple(graphstore.KindRequirement, specRequirement, graphstore.TupleOfIssue, "issue", "PUB-1"),
				tuple(graphstore.KindRequirement, specChildRequirement, graphstore.TuplePartOf, graphstore.KindRequirement, specRequirement),
				tuple(graphstore.KindCheck, specCheck, graphstore.TupleOfIssue, "issue", "PUB-1"),
				tuple(graphstore.KindCheck, specCheck, graphstore.TupleServes, graphstore.KindRequirement, specRequirement),
				tuple(graphstore.KindRequirement, specGoneRequirement, graphstore.TupleOfIssue, "issue", "PUB-1"),
				tuple(graphstore.KindRequirement, specPrivRequirement, graphstore.TupleOfIssue, "issue", "PRIV-1"),
				tuple(graphstore.KindCheck, specCrossCheck, graphstore.TupleOfIssue, "issue", "PUB-1"),
				tuple(graphstore.KindCheck, specCrossCheck, graphstore.TupleServes, graphstore.KindRequirement, specPrivRequirement),
			}, ", ")},
	})
}

type edgeRead struct {
	name  string
	who   model.Actor
	query Query
	want  []string
}

func (read edgeRead) check(t *testing.T, ctx context.Context, q BatchQueryer) {
	t.Helper()
	edges, err := Edges(ctx, q, read.who, read.query)
	if err != nil {
		t.Fatalf("%s: read the edges: %v", read.name, err)
	}
	got := make([]string, 0, len(edges))
	for _, edge := range edges {
		got = append(got, edge.Kind+" "+edge.Node.Kind+"/"+edge.Node.ID)
	}
	slices.Sort(got)
	want := slices.Sorted(slices.Values(read.want))
	if !slices.Equal(got, want) {
		t.Errorf("%s answers the edges %q, want %q", read.name, got, want)
	}
}

func requireNode(t *testing.T, ctx context.Context, q store.Queryer, who model.Actor, kind, id string, want bool) {
	t.Helper()
	node, found, err := Node(ctx, q, who, kind, id, false)
	if err != nil {
		t.Fatalf("resolve %s/%s for %s: %v", kind, id, who.ID, err)
	}
	if found != want {
		t.Fatalf("%s resolves %s/%s: %t, want %t", who.ID, kind, id, found, want)
	}
	if found && (node.Kind != kind || node.ID != id || node.State != graphstore.StateLive) {
		t.Errorf("%s resolves %s/%s as %s/%s in state %q, want it live", who.ID, kind, id, node.Kind, node.ID, node.State)
	}
}

// TestRequirementsAndChecksResolveAndLinkTheirIssue holds the graph's reads of a requirement and a
// check: each resolves as a node of its own kind, the issue lists both among its links in, a
// requirement lists the check that serves it and the requirement under it, a check lists its
// issue and the requirement it serves, and a gone requirement neither resolves nor links.
func TestRequirementsAndChecksResolveAndLinkTheirIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedRequirementsAndChecks(t, ctx, database.Pool)
	requireNode(t, ctx, database.Pool, accessOutsider, graphstore.KindRequirement, specRequirement, true)
	requireNode(t, ctx, database.Pool, accessOutsider, graphstore.KindCheck, specCheck, true)
	requireNode(t, ctx, database.Pool, accessInsider, graphstore.KindRequirement, specGoneRequirement, false)
	for _, read := range []edgeRead{
		{"the issue's links in", accessOutsider, Query{Direction: "in", Kind: "issue", ID: "PUB-1"}, []string{
			"of_issue check/" + specCheck, "of_issue check/" + specCrossCheck, "of_issue requirement/" + specRequirement,
		}},
		{"the requirement's links in", accessOutsider, Query{Direction: "in", Kind: graphstore.KindRequirement, ID: specRequirement}, []string{
			"part_of requirement/" + specChildRequirement, "serves check/" + specCheck,
		}},
		{"the requirement's links out", accessOutsider, Query{Direction: "out", Kind: graphstore.KindRequirement, ID: specRequirement}, []string{
			"of_issue issue/PUB-1",
		}},
		{"the check's links out", accessOutsider, Query{Direction: "out", Kind: graphstore.KindCheck, ID: specCheck}, []string{
			"of_issue issue/PUB-1", "serves requirement/" + specRequirement,
		}},
	} {
		read.check(t, ctx, database.Pool)
	}
}

// TestALinkWithItsEndsInTwoProjectsShowsOnlyToAReaderOfBoth holds one link, a check of a public
// project that serves a requirement of a private one, to the readers of its two ends: a reader of
// both projects reads it from either end, and a reader of the public project alone reads the
// check without the link and does not resolve the requirement.
func TestALinkWithItsEndsInTwoProjectsShowsOnlyToAReaderOfBoth(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedRequirementsAndChecks(t, ctx, database.Pool)
	requireNode(t, ctx, database.Pool, accessInsider, graphstore.KindRequirement, specPrivRequirement, true)
	requireNode(t, ctx, database.Pool, accessOutsider, graphstore.KindRequirement, specPrivRequirement, false)
	for _, read := range []edgeRead{
		{"the check's links out, for a reader of both projects", accessInsider,
			Query{Direction: "out", Kind: graphstore.KindCheck, ID: specCrossCheck}, []string{
				"of_issue issue/PUB-1", "serves requirement/" + specPrivRequirement,
			}},
		{"the requirement's links in, for a reader of both projects", accessInsider,
			Query{Direction: "in", Kind: graphstore.KindRequirement, ID: specPrivRequirement}, []string{
				"serves check/" + specCrossCheck,
			}},
		{"the private issue's links in, for a reader of both projects", accessInsider,
			Query{Direction: "in", Kind: "issue", ID: "PRIV-1"}, []string{
				"of_issue requirement/" + specPrivRequirement,
			}},
		{"the check's links out, for a reader of the public project alone", accessOutsider,
			Query{Direction: "out", Kind: graphstore.KindCheck, ID: specCrossCheck}, []string{
				"of_issue issue/PUB-1",
			}},
	} {
		read.check(t, ctx, database.Pool)
	}
}
