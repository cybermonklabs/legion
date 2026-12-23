package mergebotgithub_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// brokerGrants is the broker's session as LandWrites sees it: each profile's grant carries the
// placeholder placeholder(profile), and asked keeps each profile asked for, in order.
type brokerGrants struct {
	mu    sync.Mutex
	asked []string
}

func (g *brokerGrants) Grant(_ context.Context, profile string) (brokertokens.Grant, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, profile)
	return brokertokens.Grant{Profile: profile, Placeholder: placeholder(profile)}, nil
}

func placeholder(profile string) string { return "agent-secrets-placeholder-" + profile }

// Each land write asks the broker for its profile's grant and carries the grant's placeholder: the
// merge-bot check GITHUB_DISPATCH_CHECKS, a merge GITHUB_MERGE_BOT_LAND, or its _WORKFLOWS profile
// for a unit that changes a workflow file, and the stack merge's read the plain land profile. No
// write mints a token of Dispatch's own App.
func TestLandWritesTakeEachWritesProfile(t *testing.T) {
	pool := storetest.Open(t).Pool
	var mu sync.Mutex
	var bearers []string
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		bearers = append(bearers, strings.TrimPrefix(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), "token "))
		mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/check-runs":
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprint(w, `{"id":501}`)
		case r.Method == http.MethodPut && r.URL.Path == "/repos/acme/widgets/pulls/7/merge":
			_, _ = fmt.Fprintf(w, `{"sha":%q,"merged":true}`, other)
		case r.Method == http.MethodPut && r.URL.Path == "/repos/acme/widgets/pulls/8/merge-async":
			w.WriteHeader(http.StatusAccepted)
			_, _ = fmt.Fprint(w, `{"status":"pending","uuid":"request-1"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/pulls/8/merge-async/request-1":
			_, _ = fmt.Fprintf(w, `{"status":"merged","details":{"message":"Pull request was merged.","sha":%q}}`, other)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	for _, write := range []struct {
		name, profile string
		do            func(mergebotgithub.LandWrites) error
	}{
		{"post the merge-bot check", brokertokens.GITHUB_DISPATCH_CHECKS, func(w mergebotgithub.LandWrites) error {
			_, err := w.PostCheck(t.Context(), repo, githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: head, Status: "completed", Conclusion: "success"})
			return err
		}},
		{"merge a unit that changes no workflow", brokertokens.GITHUB_MERGE_BOT_LAND, func(w mergebotgithub.LandWrites) error {
			_, err := w.SquashMerge(t.Context(), repo, 7, head, "", false)
			return err
		}},
		{"merge a unit that changes a workflow", brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS, func(w mergebotgithub.LandWrites) error {
			_, err := w.SquashMerge(t.Context(), repo, 7, head, "", true)
			return err
		}},
		{"merge a stack that changes no workflow", brokertokens.GITHUB_MERGE_BOT_LAND, func(w mergebotgithub.LandWrites) error {
			_, err := w.MergeStack(t.Context(), repo, 8, head, false)
			return err
		}},
		{"merge a stack that changes a workflow", brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS, func(w mergebotgithub.LandWrites) error {
			_, err := w.MergeStack(t.Context(), repo, 8, head, true)
			return err
		}},
		{"read a stack merge", brokertokens.GITHUB_MERGE_BOT_LAND, func(w mergebotgithub.LandWrites) error {
			_, err := w.StackMerge(t.Context(), repo, 8, "request-1")
			return err
		}},
	} {
		t.Run(write.name, func(t *testing.T) {
			grants := &brokerGrants{}
			mu.Lock()
			bearers = nil
			mu.Unlock()
			if err := write.do(mergebotgithub.NewLandWrites(client, pool, grants)); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(grants.asked, []string{write.profile}) || !slices.Equal(bearers, []string{placeholder(write.profile)}) {
				t.Fatalf("asked the broker for %v and sent %v; want one grant of %s and its placeholder", grants.asked, bearers, write.profile)
			}
		})
	}
}
