package api

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheReferencesOfCutStatusCommentsSendTheSameRoundTripsForOneAndAThousand(t *testing.T) {
	t.Parallel()
	argumentRelease := map[string]bool{}
	for slots := 1; slots <= 64; slots++ {
		sql, _ := store.OverwriteArguments(slots)
		argumentRelease[sql] = true
	}
	type reading struct {
		linked, mentioned [][]string
	}
	read := func(t *testing.T, n int) reading {
		t.Helper()
		sent := &storetest.SentStatements{}
		rig := newPrivateProjectRig(t, testServerOptions{store: storetest.SentStore(t, storetest.Open(t), sent), settle: time.Hour})
		parent := rig.issue(t, brokerTestProject, "Visible parent", nil)
		visible := rig.issue(t, brokerTestProject, "Visible issue each status names", nil)
		hidden := rig.issue(t, privateTestProject, "Private issue each status names", nil)
		body := "Dispatch changed these issues." +
			strings.Repeat("\n- "+hidden+" closed "+strings.Repeat("with its own long reason ", 6), 20) +
			"\n- " + visible + " moved from `in_progress` to `done` (`include_children`)"
		ids := storeLegacyStatusComments(t, rig, parent, slices.Repeat([]string{body}, n))
		var links strings.Builder
		links.WriteString("The statuses:")
		for index, id := range ids {
			if index%100 == 0 {
				links.WriteString("\n")
			}
			links.WriteString("\ndispatch://" + parent + "/comment/" + id)
		}
		linking := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+parent+"/comments", map[string]any{"body": links.String()})
		requireTaken(t, "link the status comments", linking, http.StatusCreated)
		linkingID := decodeBody[struct{ ID string }](t, linking).ID
		rig.makePrivate(t)
		application := rig.database.Pool.Config().ConnConfig.RuntimeParams["application_name"]
		executing := func(path string, items bool) [][]string {
			t.Helper()
			var trips [][]string
			for lap := range 2 {
				before := sent.RoundTripCount()
				response := rig.send(t, scopedToken, http.MethodGet, path, nil)
				requireTaken(t, "read the references without the private project", response, http.StatusOK)
				excerpts := 0
				for _, edge := range decodeBody[graphReferencesRead](t, response).Edges {
					if !slices.ContainsFunc(ids, func(id string) bool { return strings.Contains(edge.Node.ID, id) }) {
						continue
					}
					if edge.Excerpt == nil || (edge.Excerpt.BlockID == "") != items || strings.Contains(edge.Excerpt.Text, hidden) {
						t.Fatalf("n=%d %s: edge %s at %s answers excerpt %+v, want an item excerpt %t that names no hidden issue", n, path, edge.Kind, edge.Node.ID, edge.Excerpt, items)
					}
					excerpts++
				}
				if excerpts != n {
					t.Fatalf("n=%d %s: %d excerpts of the status comments, want %d", n, path, excerpts, n)
				}
				if lap == 0 {
					continue
				}
				for _, trip := range sent.RoundTripsSince(before) {
					if len(trip.Statements) == 0 || trip.ApplicationName != application {
						continue
					}
					if first := trip.Statements[0]; len(trip.Statements) == 1 && (first.SQL == storetest.PoolPing || first.ConnectHook() || argumentRelease[first.SQL]) {
						continue
					}
					var statements []string
					for _, statement := range trip.Statements {
						statements = append(statements, statement.SQL)
					}
					trips = append(trips, statements)
				}
			}
			return trips
		}
		return reading{
			linked:    executing("/api/v1/references?from="+url.QueryEscape("dispatch://"+parent+"/comment/"+linkingID), true),
			mentioned: executing("/api/v1/references?to="+url.QueryEscape("dispatch://"+visible), false),
		}
	}
	one, thousand := read(t, 1), read(t, 1000)
	for _, compared := range []struct {
		name      string
		one, many [][]string
	}{
		{"the item links of the status comments", one.linked, thousand.linked},
		{"the mentions in the status comments", one.mentioned, thousand.mentioned},
	} {
		if !slices.EqualFunc(compared.one, compared.many, slices.Equal[[]string]) {
			heads := func(trips [][]string) string {
				var out strings.Builder
				for index, trip := range trips {
					fmt.Fprintf(&out, "\n  %d:", index+1)
					for _, sql := range trip {
						fmt.Fprintf(&out, " [%.90s]", strings.Join(strings.Fields(sql), " "))
					}
				}
				return out.String()
			}
			t.Errorf("%s: the warm read sends %d executing round trips at n=1 and %d at n=1,000, or other statements:\n n=1%s\n n=1,000%s",
				compared.name, len(compared.one), len(compared.many), heads(compared.one), heads(compared.many))
		}
	}
}
