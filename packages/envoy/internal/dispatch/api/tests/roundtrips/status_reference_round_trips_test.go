//go:build testhooks

package roundtrips_test

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func TestTheReferencesOfStatusCommentsLoadTheirFarEndsInOneRoundTripForOneAndAThousand(t *testing.T) {
	t.Parallel()
	type reading struct{ linked, mentioned [][]string }
	read := func(t *testing.T, n int) reading {
		t.Helper()
		sent := &storetest.SentStatements{}
		rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Store: storetest.SentStore(t, storetest.Open(t), sent), Settle: time.Hour})
		parent := rig.Issue(t, apitest.BrokerTestProject, "Visible parent", nil)
		visible := rig.Issue(t, apitest.BrokerTestProject, "Visible issue each status names", nil)
		hidden := rig.Issue(t, apitest.PrivateTestProject, "Private issue each status names", nil)
		reason := func(i int) []string { return []string{fmt.Sprintf("reason-%04d", i)} }
		body := "Dispatch changed these issues.\n- " + hidden + " closed " + reason(0)[0] + strings.Repeat(" with its own long reason", 60) +
			"\n- " + visible + " moved from `in_progress` to `done` (`include_children`)"
		ids := []string{testserver.StoreLegacyStatusComment(t, rig, parent, body)}
		storeRoundTripTrees(t, rig.Database, []texttrees.ModeText{{Mode: texttrees.ModeOfKind("comment"), Text: body}})
		for _, copied := range copyRoundTripUnit(t, rig.Database, roundTripUnit{ids: ids, tokens: reason(0)}, 1, n, reason) {
			ids = append(ids, copied.ids...)
		}
		var links strings.Builder
		links.WriteString("The statuses:")
		for index, id := range ids {
			if index%100 == 0 {
				links.WriteString("\n")
			}
			links.WriteString("\ndispatch://" + parent + "/comment/" + id)
		}
		linking := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+parent+"/comments", map[string]any{"body": links.String()})
		apitest.RequireTaken(t, "link the status comments", linking, http.StatusCreated)
		linkingID := apitest.DecodeBody[struct{ ID string }](t, linking).ID
		rig.MakePrivate(t)
		application := rig.Database.Pool.Config().ConnConfig.RuntimeParams["application_name"]
		warm := func(path string, items bool, kinds ...string) [][]string {
			t.Helper()
			var executed [][]string
			for _, pass := range []string{"cold", "warm"} {
				before := sent.RoundTripCount()
				response := rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
				apitest.RequireTaken(t, "read the references without the private project", response, http.StatusOK)
				excerpts := 0
				for _, edge := range apitest.DecodeBody[core.GraphReferencesRead](t, response).Edges {
					if !slices.ContainsFunc(ids, func(id string) bool { return strings.Contains(edge.Node.ID, id) }) {
						continue
					}
					if edge.Excerpt == nil || (edge.Excerpt.BlockID == "") != items || strings.Contains(edge.Excerpt.Text, hidden) {
						t.Fatalf("n=%d %s: the edge %s at %s answers the excerpt %+v, want one of an item (%t) that names no hidden issue", n, path, edge.Kind, edge.Node.ID, edge.Excerpt, items)
					}
					excerpts++
				}
				if excerpts != n {
					t.Fatalf("n=%d %s: %d excerpts of the status comments, want %d", n, path, excerpts, n)
				}
				trips := slices.DeleteFunc(sent.RoundTripsSince(before), func(trip storetest.RoundTrip) bool {
					return trip.ApplicationName != application || len(trip.Statements) == 0
				})
				loads := afterTheEdges(t, trips)
				if got := nodeLoadTrips(loads); !reflect.DeepEqual(got, [][]string{kinds}) {
					t.Errorf("n=%d %s, %s: the read loads its far ends in %d round trips, %v, want one of %v", n, path, pass, len(got), got, kinds)
				}
				executed = nil
				for _, trip := range loads {
					var statements []string
					for _, statement := range trip.Statements {
						statements = append(statements, statement.SQL)
					}
					if !slices.Equal(statements, []string{storetest.PoolPing}) {
						executed = append(executed, statements)
					}
				}
			}
			return executed
		}
		return reading{
			linked: warm("/api/v1/references?from="+url.QueryEscape("dispatch://"+parent+"/comment/"+linkingID), true,
				graphstore.KindComment, refs.ItemComment.BlockKind()),
			mentioned: warm("/api/v1/references?to="+url.QueryEscape("dispatch://"+visible), false, graphstore.KindArtifact, refs.ItemComment.BlockKind()),
		}
	}
	one, thousand := read(t, 1), read(t, 1000)
	if !reflect.DeepEqual(one, thousand) {
		t.Errorf("a warm read sends other round trips after its edges for 1,000 status comments than for one: %d and %d of the links, %d and %d of the mentions",
			len(thousand.linked), len(one.linked), len(thousand.mentioned), len(one.mentioned))
	}
}
