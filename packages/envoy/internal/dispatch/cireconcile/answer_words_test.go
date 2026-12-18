package cireconcile

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redact/redacttest"
)

// TestAGraphQLRefusalNamesGitHubsErrorsAsTheRuleReadsThem: GitHub, or whatever answers in its
// place, refuses the query of CI rollups with an errors entry whose type and message quote a
// credential's URL and echo the installation token the query carried. The read's failure names the
// entry's type and message as the rule reads them, with the request's credentials redacted (each
// held as redact.RemoteText, decoded with the answer's record), and none of what the stand-in wrote.
// Captures cireconcile.answer-words/errors.
func TestAGraphQLRefusalNamesGitHubsErrorsAsTheRuleReadsThem(t *testing.T) {
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		echoed := r.Header.Get("Authorization")
		echoed = echoed[strings.LastIndex(echoed, " ")+1:]
		fmt.Fprintf(w, `{"data":null,"errors":[{"type":"%s","message":"token %s refused; %s"}]}`, redacttest.Code, echoed, redacttest.Words)
	}})
	_, pemText := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.cireconcile", PEM: pemText}, base)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	read := &rollupRead{classes: make([]rollupClass, 1)}
	batch := []rollupHead{{owner: "acme", name: "web", sha: strings.Repeat("a", 40)}}
	if _, goOn := (&Reconciler{GitHub: client}).queryRollups(context.Background(), redacttest.Token, "", batch, &counts{}, read); goOn || read.failure == nil {
		t.Fatal("the query GitHub refused answered no failure")
	}
	text := read.failure.Error()
	redacttest.RequireNone(t, "cireconcile.answer-words/errors", text)
	for _, want := range []string{"CI rollup query: " + redacttest.CodeShown + ": token", " refused; " + redacttest.Shown} {
		if !strings.Contains(text, want) {
			t.Errorf("the read's failure is %q, want %q in it", text, want)
		}
	}
}
