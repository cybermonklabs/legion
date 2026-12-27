package githubapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	issue19Body  = `{"id":19,"number":19,"html_url":"https://github.com/acme/web/issues/19","state":"open","title":"Proven issue"}`
	pr6821Body   = `{"id":6821,"number":6821,"html_url":"https://github.com/acme/web/pull/6821","pull_request":{"url":"https://api.github.com/repos/acme/web/pulls/6821"},"state":"open","title":"Hidden PR"}`
	issue404Body = `{"message":"Not Found","documentation_url":"https://docs.github.com/rest/issues/issues#get-an-issue","status":"404"}`
	pull404Body  = `{"message":"Not Found","documentation_url":"https://docs.github.com/rest/pulls/pulls#get-a-pull-request","status":"404"}`

	transfer301Body = `{"message":"Moved Permanently","url":"https://api.github.com/repos/golang/go/issues/39354","documentation_url":"https://docs.github.com/rest/guides/best-practices-for-using-the-rest-api#follow-redirects"}`
	transfer200Body = `{"id":628880970,"number":39354,"url":"https://api.github.com/repos/golang/go/issues/39354","repository_url":"https://api.github.com/repos/golang/go","html_url":"https://github.com/golang/go/issues/39354","state":"closed","title":"x/tools/gopls: support post-fix completion snippets"}`
)

func unobservedItem(context.Context, string, api.RepositoryItem) (api.RepositoryItemUse, error) {
	return api.RepositoryItemUse{UnobservedKind: true}, nil
}

func wantMissingIssue(t *testing.T, what string, got *httptest.ResponseRecorder) {
	t.Helper()
	wantHeader := http.Header{
		"Content-Type": {"application/json; charset=utf-8"},
		SourceHeader:   {SourceGitHub},
	}
	if got.Code != http.StatusNotFound || got.Body.String() != issue404Body || !reflect.DeepEqual(got.Header(), wantHeader) {
		t.Errorf("%s: answered %d %v %s, want GitHub 404 %v %s", what, got.Code, got.Header(), got.Body.String(), wantHeader, issue404Body)
	}
}

func wantMissingPull(t *testing.T, what string, got *httptest.ResponseRecorder) {
	t.Helper()
	wantHeader := http.Header{
		"Content-Type": {"application/json; charset=utf-8"},
		SourceHeader:   {SourceGitHub},
	}
	if got.Code != http.StatusNotFound || got.Body.String() != pull404Body || !reflect.DeepEqual(got.Header(), wantHeader) {
		t.Errorf("%s: answered %d %v %s, want GitHub 404 %v %s", what, got.Code, got.Header(), got.Body.String(), wantHeader, pull404Body)
	}
}

func TestProxyDecidesAnUnobservedLinkedNumberFromGitHubsIssueAnswer(t *testing.T) {
	t.Parallel()

	t.Run("proven issue is served and never queued", func(t *testing.T) {
		t.Parallel()
		client, fake := newProxyRig(t)
		fake.read = answering(issue19Body)
		cache := newResponseCache()
		var queued []string
		queue := func(_ context.Context, repository string, number int) error {
			queued = append(queued, fmt.Sprintf("%s#%d", repository, number))
			return nil
		}

		res := httptest.NewRecorder()
		proxyREST(res, httptest.NewRequest(http.MethodGet, Prefix+"repos/acme/web/issues/19", nil), client, nil, namedByNobody, unobservedItem, cache, queue)
		if res.Code != http.StatusOK || res.Header().Get(SourceHeader) != SourceGitHub || res.Body.String() != issue19Body {
			t.Fatalf("proven issue answered %d %v %s, want 200 %s", res.Code, res.Header(), res.Body.String(), issue19Body)
		}
		if len(queued) != 0 {
			t.Errorf("proven issue queued %q, want nothing", queued)
		}
	})

	t.Run("pull request on issues path answers as missing and queues read", func(t *testing.T) {
		t.Parallel()
		client, fake := newProxyRig(t)
		fake.read = answering(pr6821Body)
		cache := newResponseCache()
		var queued []string
		queue := func(_ context.Context, repository string, number int) error {
			queued = append(queued, fmt.Sprintf("%s#%d", repository, number))
			return nil
		}

		res := httptest.NewRecorder()
		proxyREST(res, httptest.NewRequest(http.MethodGet, Prefix+"repos/acme/web/issues/6821", nil), client, nil, namedByNobody, unobservedItem, cache, queue)
		wantMissingIssue(t, "unobserved PR on /issues/N", res)
		if !slices.Equal(queued, []string{"acme/web#6821"}) {
			t.Errorf("unobserved PR queued %q, want [acme/web#6821]", queued)
		}
	})

	t.Run("pulls path answers as missing without asking GitHub", func(t *testing.T) {
		t.Parallel()
		client, fake := newProxyRig(t)
		fake.read = answering(pr6821Body)
		cache := newResponseCache()

		res := httptest.NewRecorder()
		proxyREST(res, httptest.NewRequest(http.MethodGet, Prefix+"repos/acme/web/pulls/19", nil), client, nil, namedByNobody, unobservedItem, cache)
		wantMissingPull(t, "unobserved item on /pulls/N", res)
		if seen := fake.seen(); len(seen) != 0 {
			t.Errorf("unobserved /pulls/N asked GitHub %q, want no read", seen)
		}
	})

	for _, tc := range []struct {
		name, path, etag, body string
		wantPR                 bool
		wantQueued             []string
	}{
		{"issue with a cached body", "repos/acme/web/issues/19", `W/"issue-19"`, issue19Body, false, nil},
		{"pull request with a cached body", "repos/acme/web/issues/6821", `W/"pr-6821"`, pr6821Body, true, []string{"acme/web#6821"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client, fake := newProxyRig(t)
			var mu sync.Mutex
			var seenETags []string
			var statuses []int
			failStatus := 0
			fake.read = func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				seenETags = append(seenETags, r.Header.Get("If-None-Match"))
				failing := failStatus
				mu.Unlock()
				if failing != 0 {
					mu.Lock()
					statuses = append(statuses, failing)
					mu.Unlock()
					if failing == http.StatusForbidden {
						githubtest.WriteSecondaryLimit(w, "30")
					} else {
						w.WriteHeader(failing)
					}
					return
				}
				if r.Header.Get("If-None-Match") == tc.etag {
					mu.Lock()
					statuses = append(statuses, http.StatusNotModified)
					mu.Unlock()
					w.Header().Set("ETag", tc.etag)
					w.WriteHeader(http.StatusNotModified)
					return
				}
				mu.Lock()
				statuses = append(statuses, http.StatusOK)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.Header().Set("ETag", tc.etag)
				fmt.Fprint(w, tc.body)
			}
			cache := newResponseCache()

			warm := httptest.NewRecorder()
			proxyREST(warm, httptest.NewRequest(http.MethodGet, Prefix+tc.path, nil), client, nil, namedByNobody, allowItem, cache)
			if warm.Code != http.StatusOK {
				t.Fatalf("warm read answered %d %s, want 200", warm.Code, warm.Body.String())
			}

			var queued []string
			queue := func(_ context.Context, repository string, number int) error {
				queued = append(queued, fmt.Sprintf("%s#%d", repository, number))
				return nil
			}
			res := httptest.NewRecorder()
			proxyREST(res, httptest.NewRequest(http.MethodGet, Prefix+tc.path, nil), client, nil, namedByNobody, unobservedItem, cache, queue)
			mu.Lock()
			etags := append([]string(nil), seenETags...)
			gotStatuses := append([]int(nil), statuses...)
			mu.Unlock()
			if len(etags) != 2 || etags[1] != tc.etag || len(gotStatuses) != 2 || gotStatuses[1] != http.StatusNotModified {
				t.Errorf("fresh cached %s sent If-None-Match %q with upstream statuses %v, want conditional %q -> 304", tc.name, etags, gotStatuses, tc.etag)
			}
			if tc.wantPR {
				wantMissingIssue(t, "cached PR revalidated with 304 for unobserved reader", res)
			} else if res.Code != http.StatusOK || res.Body.String() != tc.body {
				t.Errorf("cached issue revalidated answered %d %s, want 200 %s", res.Code, res.Body.String(), tc.body)
			}
			if !slices.Equal(queued, tc.wantQueued) {
				t.Errorf("cached %s queued %q, want %q", tc.name, queued, tc.wantQueued)
			}

			for _, failure := range []struct {
				upstream, want int
			}{
				{http.StatusBadGateway, http.StatusBadGateway},
				{http.StatusForbidden, http.StatusServiceUnavailable},
			} {
				mu.Lock()
				failStatus = failure.upstream
				mu.Unlock()
				failed := httptest.NewRecorder()
				proxyREST(failed, httptest.NewRequest(http.MethodGet, Prefix+tc.path, nil), client, nil, namedByNobody, unobservedItem, cache, queue)
				if failed.Code != failure.want || failed.Header().Get("Age") != "" {
					t.Errorf("upstream %d with cached %s answered %d %v %s, want %d without kept Age", failure.upstream, tc.name, failed.Code, failed.Header(), failed.Body.String(), failure.want)
				}
			}
		})
	}

	t.Run("transferred issue uses captured 301-to-200 shape and enforces destination rules", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			destRepo   refs.RepositoryUse
			destItem   api.RepositoryItemUse
			wantServed bool
		}{
			{"destination repository hidden", refs.RepositoryUse{Used: true, Readable: false}, api.RepositoryItemUse{}, false},
			{"destination item hidden", refs.RepositoryUse{Used: true, Readable: true}, api.RepositoryItemUse{Hidden: true}, false},
			{"destination repository and item visible", refs.RepositoryUse{Used: true, Readable: true}, api.RepositoryItemUse{}, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				client, fake := newProxyRig(t)
				fake.installations["golang/vscode-go"] = 44
				fake.read = func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/repos/golang/vscode-go/issues/144":
						w.Header().Set("Content-Type", "application/json; charset=utf-8")
						w.Header().Set("Location", githubtest.URL(r, "/repos/golang/go/issues/39354"))
						w.Header().Set("Vary", "Accept-Encoding, Accept, X-Requested-With")
						w.Header().Set("X-GitHub-Media-Type", "github.v3; format=json")
						w.WriteHeader(http.StatusMovedPermanently)
						fmt.Fprint(w, transfer301Body)
					case "/repos/golang/go/issues/39354":
						w.Header().Set("Content-Type", "application/json; charset=utf-8")
						w.Header().Set("ETag", `W/"7606743501b0b2324fd979c22fa629f52fce21aaeaaff88dd4a0c429c28f526b"`)
						w.Header().Set("Vary", "Accept,Accept-Encoding, Accept, X-Requested-With")
						w.Header().Set("X-GitHub-Media-Type", "github.v3; format=json")
						fmt.Fprint(w, transfer200Body)
					default:
						http.NotFound(w, r)
					}
				}
				gate := func(_ context.Context, repository string) (refs.RepositoryUse, error) {
					if strings.EqualFold(repository, "golang/go") {
						return tc.destRepo, nil
					}
					return refs.RepositoryUse{Used: true, Readable: true}, nil
				}
				itemGate := func(_ context.Context, repository string, item api.RepositoryItem) (api.RepositoryItemUse, error) {
					if strings.EqualFold(repository, "golang/go") && item.Kind == api.RepositoryItemNumber && item.ID == "39354" {
						return tc.destItem, nil
					}
					return api.RepositoryItemUse{UnobservedKind: true}, nil
				}
				cache := newResponseCache()

				res := httptest.NewRecorder()
				proxyREST(res, httptest.NewRequest(http.MethodGet, Prefix+"repos/golang/vscode-go/issues/144", nil), client, nil, gate, itemGate, cache)
				if tc.wantServed {
					if res.Code != http.StatusOK || res.Header().Get(SourceHeader) != SourceGitHub || res.Body.String() != transfer200Body {
						t.Fatalf("visible transferred issue answered %d %v %s, want 200 %s", res.Code, res.Header(), res.Body.String(), transfer200Body)
					}
				} else {
					wantMissingIssue(t, "hidden transferred issue ("+tc.name+")", res)
				}
			})
		}
	})

	for _, body := range []struct {
		name, answer string
	}{
		{"malformed JSON", `{"html_url":`},
		{"no html_url", `{"number":19}`},
		{"lookalike GitHub host", `{"html_url":"https://github.com.evil.test/acme/web/issues/19"}`},
		{"http html_url", `{"html_url":"http://github.com/acme/web/issues/19"}`},
		{"PR marker on issue address", `{"html_url":"https://github.com/acme/web/issues/19","pull_request":null}`},
	} {
		t.Run(body.name, func(t *testing.T) {
			t.Parallel()
			client, fake := newProxyRig(t)
			fake.read = answering(body.answer)
			res := httptest.NewRecorder()
			proxyREST(res, httptest.NewRequest(http.MethodGet, Prefix+"repos/acme/web/issues/19", nil), client, nil, namedByNobody, unobservedItem, newResponseCache())
			wantMissingIssue(t, body.name, res)
		})
	}

	t.Run("a link added after a cache hit forces a GitHub read", func(t *testing.T) {
		t.Parallel()
		client, fake := newProxyRig(t)
		fake.read = answering(pr6821Body)
		cache := newResponseCache()
		path := Prefix + "repos/acme/web/issues/6821"
		warm := httptest.NewRecorder()
		proxyREST(warm, httptest.NewRequest(http.MethodGet, path, nil), client, nil, namedByNobody, allowItem, cache)
		if warm.Code != http.StatusOK {
			t.Fatalf("warm read answered %d %s, want 200", warm.Code, warm.Body.String())
		}
		calls := 0
		itemGate := func(context.Context, string, api.RepositoryItem) (api.RepositoryItemUse, error) {
			calls++
			if calls == 1 {
				return api.RepositoryItemUse{}, nil
			}
			return api.RepositoryItemUse{UnobservedKind: true}, nil
		}
		before := len(fake.seen())
		res := httptest.NewRecorder()
		proxyREST(res, httptest.NewRequest(http.MethodGet, path, nil), client, nil, namedByNobody, itemGate, cache)
		wantMissingIssue(t, "a linked item after an earlier cache hit", res)
		if reads := len(fake.seen()) - before; reads != 1 {
			t.Errorf("newly linked item made %d GitHub reads, want 1", reads)
		}
	})

	for _, cold := range []struct {
		name string
		path string
	}{
		{"issue while GitHub fails", "repos/acme/web/issues/19"},
		{"pull request while GitHub fails", "repos/acme/web/issues/6821"},
	} {
		t.Run(cold.name, func(t *testing.T) {
			t.Parallel()
			client, fake := newProxyRig(t)
			fake.read = func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
			}
			res := httptest.NewRecorder()
			proxyREST(res, httptest.NewRequest(http.MethodGet, Prefix+cold.path, nil), client, nil, namedByNobody, unobservedItem, newResponseCache())
			if res.Code != http.StatusBadGateway || res.Header().Get("Age") != "" {
				t.Errorf("cold upstream failure answered %d %v %s, want 502 without Age", res.Code, res.Header(), res.Body.String())
			}
		})
	}

	for _, changed := range []struct {
		name  string
		use   api.RepositoryItemUse
		reads bool
	}{
		{"the last link removed during the read", api.RepositoryItemUse{}, true},
		{"a hidden link added during the read", api.RepositoryItemUse{Hidden: true}, false},
	} {
		t.Run(changed.name, func(t *testing.T) {
			t.Parallel()
			client, fake := newProxyRig(t)
			entered, release := make(chan struct{}), make(chan struct{})
			fake.read = func(w http.ResponseWriter, _ *http.Request) {
				close(entered)
				<-release
				answering(issue19Body)(w, nil)
			}
			var mu sync.Mutex
			currentUse := api.RepositoryItemUse{UnobservedKind: true}
			itemGate := func(context.Context, string, api.RepositoryItem) (api.RepositoryItemUse, error) {
				mu.Lock()
				defer mu.Unlock()
				return currentUse, nil
			}
			cache := newResponseCache()
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				res := httptest.NewRecorder()
				proxyREST(res, httptest.NewRequest(http.MethodGet, Prefix+"repos/acme/web/issues/19", nil), client, nil, namedByNobody, itemGate, cache)
				done <- res
			}()
			testwait.Receive(t, "the unobserved issue read to reach GitHub", entered)
			mu.Lock()
			currentUse = changed.use
			mu.Unlock()
			close(release)
			res := testwait.Receive(t, "the unobserved issue read to finish", done)
			if changed.reads {
				if res.Code != http.StatusOK || res.Body.String() != issue19Body {
					t.Errorf("issue after its last link was removed answered %d %s, want 200 %s", res.Code, res.Body.String(), issue19Body)
				}
			} else {
				wantMissingIssue(t, "issue hidden during read", res)
			}
		})
	}
}
