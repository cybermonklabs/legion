//go:build testhooks

package projects_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The broker's own client reads the route here, so this test reaches the broker's code and not its
// fake.
func TestTheBrokersProjectRepositoriesClientReadsThisRoute(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := projectRepositoriesServer(t, issuer, apitest.ProjectRepositoryReader)
	seedPrivateProjectIssues(t, rig.Handler, rig.Database)
	apitest.CreateTestProject(t, rig.Handler, "EMPTY")
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	tokenFile := func(token string) ciphertoken.Account {
		path := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
		return ciphertoken.NewAccountToken("BROKER_PROJECT_REPOSITORIES_TOKEN_FILE", path)
	}
	reader := ciphertest.NewProjectRepositoriesReader(server.URL, tokenFile(issuer.MintAs(t, apitest.ProjectRepositoryReader)), server.Client())
	ctx := t.Context()

	got, err := reader.Repositories(ctx, "PRIV")
	if want := []string{"acme/gadgets", "acme/widgets", "other/thing"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("the client read PRIV's repositories as %q, %v; want %q", got, err, want)
	}
	if got, err := reader.Repositories(ctx, "EMPTY"); err != nil || got == nil || len(got) != 0 {
		t.Errorf("the client read EMPTY's repositories as %#v, %v; want an empty list that is not nil", got, err)
	}
	if got, err := reader.Repositories(ctx, "GONE"); err == nil || got != nil || !strings.Contains(err.Error(), fmt.Sprint(http.StatusNotFound)) {
		t.Errorf("the client read a project Dispatch does not hold as %q, %v; want an error naming the 404", got, err)
	}
	unlisted := ciphertest.NewProjectRepositoriesReader(server.URL, tokenFile(issuer.MintMethod(t, apitest.ServiceTokenAudience)), server.Client())
	if got, err := unlisted.Repositories(ctx, "PRIV"); !errors.Is(err, ciphertest.ErrDispatchReadRefused) || got != nil {
		t.Errorf("an unlisted subject's client read PRIV's repositories as %q, %v; want ciphertest.ErrDispatchReadRefused", got, err)
	}
}
