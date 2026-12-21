package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Review reproduction for #11195 at d3e6306e: one process holds a query in flight for as many
// installations as its lane pool has connections, each its installation's only query. A read for
// one more installation, which no other query of its own installation holds up, is then asked in
// the same process and, as the control, in a second process. Fails where the read in the same
// process waits for the other installations' queries: the lane pool caps a process's queries
// across all installations, not only one installation's.
func TestReviewAnotherInstallationsReadWaitsForTheLanePool(t *testing.T) {
	for _, lane := range []GraphQLLane{GraphQLTargeted, GraphQLBulk} {
		t.Run(fmt.Sprintf("bulk=%t", bool(lane)), func(t *testing.T) {
			fake := &limitGitHub{installationID: 7}
			hold := make(chan struct{})
			var once sync.Once
			release := func() { once.Do(func() { close(hold) }) }
			t.Cleanup(release)
			held := make(chan string, 16)
			fake.server = githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/graphql" {
					fake.serve(w, r)
					return
				}
				var request struct{ Query string }
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
					return
				}
				if strings.HasPrefix(request.Query, "query Hold") {
					held <- request.Query
					select {
					case <-hold:
					case <-r.Context().Done():
						return
					}
				}
				_, _ = fmt.Fprint(w, `{"data":{"viewer":{"login":"dispatch"}}}`)
			}})
			database, a, b := twoProcesses(t, fake)
			ctx := testwait.Context(t)
			sizes := database.Pool.Sizes()
			connections := int(sizes.GitHubGraphQLTargeted)
			if lane == GraphQLBulk {
				connections = int(sizes.GitHubGraphQLBulk)
			}
			done := make(chan error, connections)
			for i := range connections {
				token, err := a.Token(ctx, int64(7+i))
				if err != nil {
					t.Fatal(err)
				}
				go func() {
					_, _, _, _, err := a.GraphQLTimed(ctx, token, fmt.Sprintf("query Hold%d { viewer { login } }", i), nil, lane)
					done <- err
				}()
				testwait.Receive(t, "a held query of its own installation reaching GitHub", held)
			}
			other := int64(7 + connections)
			ask := func(client *Client, what string) (GraphQLTimes, error) {
				token, err := client.Token(ctx, other)
				if err != nil {
					t.Fatal(err)
				}
				short, cancel := context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
				began := time.Now()
				_, _, _, times, err := client.GraphQLTimed(short, token, "query Other { viewer { login } }", nil, lane)
				t.Logf("%s: installation %d's read answered %v after %s (slot wait %s, sent %t)", what, other, err, time.Since(began).Round(time.Millisecond), times.Wait.Round(time.Millisecond), times.Sent)
				return times, err
			}
			_, controlErr := ask(b, "control, a second process")
			times, err := ask(a, fmt.Sprintf("the process holding %d other installations' queries", connections))
			if controlErr != nil {
				t.Fatalf("control: the second process's read failed: %v", controlErr)
			}
			if err != nil || !times.Sent {
				t.Errorf("with %d connections in the lane, installation %d's read waited for %d other installations' queries in flight and did not reach GitHub in 3s: %v", connections, other, connections, err)
			}
			release()
			for range connections {
				if err := testwait.Receive(t, "a held query ending", done); err != nil {
					t.Error(err)
				}
			}
		})
	}
}
