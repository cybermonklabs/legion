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
			_, _ = fmt.Fprint(w, `{"status":"pending","details":{"message":"Merge request enqueued.","uuid":"request-1","merge_method":"squash","merge_action":"default"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/pulls/8/merge-async/request-1":
			_, _ = fmt.Fprintf(w, `{"status":"merged","details":{"message":"Pull request was merged.","sha":%q}}`, other)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/stacks" && r.URL.Query().Get("pull_request") == "8":
			_, _ = fmt.Fprint(w, `[{"number":9,"base":{"ref":"main"},"open":true,"pull_requests":[{"number":7,"state":"open","merged_at":null},{"number":8,"state":"open","merged_at":null}]}]`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/stacks":
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprint(w, `{"number":9,"base":{"ref":"main"},"open":true,"pull_requests":[]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/stacks/9/add":
			_, _ = fmt.Fprint(w, `{"number":9,"base":{"ref":"main"},"open":true,"pull_requests":[]}`)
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
			_, err := w.PostCheck(t.Context(), repo, githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: head, Status: "completed", Conclusion: "success"}, nil)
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
			_, err := w.MergeStack(t.Context(), repo, 8, head, "", false)
			return err
		}},
		{"merge a stack that changes a workflow", brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS, func(w mergebotgithub.LandWrites) error {
			_, err := w.MergeStack(t.Context(), repo, 8, head, "", true)
			return err
		}},
		{"read a stack merge", brokertokens.GITHUB_MERGE_BOT_LAND, func(w mergebotgithub.LandWrites) error {
			_, err := w.StackMerge(t.Context(), repo, 8, "request-1")
			return err
		}},
		{"read the stack that holds a pull request", brokertokens.GITHUB_MERGE_BOT_LAND, func(w mergebotgithub.LandWrites) error {
			_, err := w.StackOf(t.Context(), repo, 8)
			return err
		}},
		{"make a stack that changes no workflow", brokertokens.GITHUB_MERGE_BOT_LAND, func(w mergebotgithub.LandWrites) error {
			_, err := w.CreateStack(t.Context(), repo, []int{7, 8}, false)
			return err
		}},
		{"make a stack that changes a workflow", brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS, func(w mergebotgithub.LandWrites) error {
			_, err := w.CreateStack(t.Context(), repo, []int{7, 8}, true)
			return err
		}},
		{"add to a stack layers that change no workflow", brokertokens.GITHUB_MERGE_BOT_LAND, func(w mergebotgithub.LandWrites) error {
			return w.AddToStack(t.Context(), repo, 9, []int{10}, false)
		}},
		{"add to a stack layers that change a workflow", brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS, func(w mergebotgithub.LandWrites) error {
			return w.AddToStack(t.Context(), repo, 9, []int{10}, true)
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
