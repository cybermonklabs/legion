package githubfake_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

// TestTheServersRepositoryScopedMintsTakeTheFakesToken: each mint of a token for one repository
// that the server makes (the merge window's check token and the contents token, which name the
// repository by its id, and the merge-group cancel's tokens, which name it by its name) takes the
// fake's answer, a token of that repository alone, as it takes GitHub's; and a mint naming a
// repository the installation does not hold is refused, as GitHub refuses it.
func TestTheServersRepositoryScopedMintsTakeTheFakesToken(t *testing.T) {
	t.Parallel()
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	ctx := t.Context()
	client := appClient(t, base)
	if token, _, err := client.RepositoryChecksToken(ctx, "acme", "widgets"); err != nil || token == "" {
		t.Errorf("the server's check token mint of acme/widgets: token %q, %v", token, err)
	}
	if token, _, err := client.RepositoryContentsToken(ctx, "acme", "widgets"); err != nil || token == "" {
		t.Errorf("the server's contents token mint of acme/widgets: token %q, %v", token, err)
	}
	_, pemText := githubtest.Key(t)
	cancel, err := githubapp.NewCancelClient(&auth.AppConfig{ID: 4343, ClientID: "Iv1.githubfakecancel", PEM: pemText}, base)
	if err != nil {
		t.Fatalf("githubapp.NewCancelClient: %v", err)
	}
	if _, err := cancel.ReadToken(ctx, "acme", "widgets"); err != nil {
		t.Errorf("the merge-group cancel's read token mint of acme/widgets: %v", err)
	}

	id := installationOf(t, base, "acme/widgets")
	response, body := call(t, http.MethodPost, base+"/app/installations/"+strconv.FormatInt(id, 10)+"/access_tokens", appJWT,
		map[string]any{"repositories": []string{"plant"}, "permissions": map[string]string{"contents": "read"}}, nil)
	if response.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "not accessible to the parent installation") {
		t.Errorf("a mint on acme's installation naming plant, which it does not hold, answered %d %s; want 422 naming the repository as not accessible", response.StatusCode, body)
	}
}
