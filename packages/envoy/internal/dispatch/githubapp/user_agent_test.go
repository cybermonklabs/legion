package githubapp

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

// A client built WithUserAgent sends its mark on every request: the installation lookup and the
// token mint its App JWT signs, a read its installation token makes, and a GraphQL query. The
// control, the same calls from a client built without it, sends no request with the mark, so the
// check can see a request that lacks it. Counting the client's calls on a githubrate.Counter wraps
// the transport too, so the mark must survive that wrapping.
func TestWithUserAgentMarksTheTokenMintAndTheRead(t *testing.T) {
	const mark = "envoy-dispatch-ci-backfill"
	for _, marked := range []bool{true, false} {
		t.Run(fmt.Sprintf("marked %v", marked), func(t *testing.T) {
			var mu sync.Mutex
			agents := map[string]string{}
			base := githubtest.Server(t, githubtest.Spec{
				Record: func(r *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					agents[r.Method+" "+r.URL.Path] = r.Header.Get("User-Agent")
				},
				Handle: func(w http.ResponseWriter, r *http.Request) {
					switch r.Method + " " + r.URL.Path {
					case "GET /repos/acme/widgets/installation":
						fmt.Fprint(w, `{"id":7,"app_slug":"dispatch-test","permissions":{"checks":"read","statuses":"read"}}`)
					case "POST /app/installations/7/access_tokens":
						w.WriteHeader(http.StatusCreated)
						fmt.Fprintf(w, `{"token":"ghs_marked","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
					case "GET /repos/acme/widgets/commits/abc/check-runs":
						fmt.Fprint(w, `{"total_count":0,"check_runs":[]}`)
					case "POST /graphql":
						fmt.Fprint(w, `{"data":{"viewer":{"login":"dispatch-test[bot]"}}}`)
					default:
						githubtest.Unexpected(t, w, r)
					}
				},
			})
			_, pemText := githubtest.Key(t)
			options := []Option{WithRateCounter(githubrate.NewCounter())}
			if marked {
				options = append(options, WithUserAgent(mark))
			}
			client, err := New(&auth.AppConfig{ClientID: "Iv1.marked", PEM: pemText}, base, options...)
			if err != nil {
				t.Fatalf("new client: %v", err)
			}
			ctx := context.Background()
			token, err := client.RepositoryToken(ctx, "acme", "widgets")
			if err != nil {
				t.Fatalf("mint the token: %v", err)
			}
			if _, status, _, err := client.Read(ctx, token, "/repos/acme/widgets/commits/abc/check-runs"); err != nil || status != http.StatusOK {
				t.Fatalf("read the check runs: %d, %v", status, err)
			}
			if _, _, _, err := client.GraphQL(ctx, token, `query{viewer{login}}`, nil); err != nil {
				t.Fatalf("send the query: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			want := []string{
				"GET /repos/acme/widgets/installation", "POST /app/installations/7/access_tokens",
				"GET /repos/acme/widgets/commits/abc/check-runs", "POST /graphql",
			}
			for _, request := range want {
				agent, sent := agents[request]
				switch {
				case !sent:
					t.Errorf("%s was never sent; the requests were %v", request, agents)
				case marked && agent != mark:
					t.Errorf("%s carried User-Agent %q, want %q", request, agent, mark)
				case !marked && agent == mark:
					t.Errorf("%s from a client built without the option carried %q", request, agent)
				}
			}
			if len(agents) != len(want) {
				got := make([]string, 0, len(agents))
				for request := range agents {
					got = append(got, request)
				}
				slices.Sort(got)
				t.Errorf("the requests were %v, want exactly %v", got, want)
			}
		})
	}
}
