package api

import (
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// TestDisclosureHTTPNamesOnlyAnsweredRows observes the real naming calls of the temporary
// name-probe.patch build. Each HTTP page names its own rows once; counts and empty pages name none.
//
//nolint:paralleltest // The temporary probe observes the whole process, so no other test runs beside it.
func TestDisclosureHTTPNamesOnlyAnsweredRows(t *testing.T) {
	handler, _, key := referenceNamingFixture(t)
	whole := decodeBody[summaryTestWhole](t, summaryTestGet(t, handler, key, "", false))
	fixture := map[string]bool{}
	for _, row := range slices.Concat(whole.Links, whole.LinkedFrom) {
		fixture[summaryTestNode(t, row)] = true
	}
	var mu sync.Mutex
	var named []string
	probe := func(node model.GraphNode) {
		if !fixture[node.Kind+" "+node.ID] {
			return
		}
		mu.Lock()
		named = append(named, node.Kind+" "+node.ID)
		mu.Unlock()
	}
	refs.NameProbe.Store(&probe)
	defer refs.NameProbe.Store(nil)
	for _, trees := range []bool{false, true} {
		for _, versions := range []string{"", "versions=latest&"} {
			for _, direction := range []string{"out", "in"} {
				for _, class := range []string{"", "&kind_class=mentions", "&kind_class=deliberate"} {
					for _, order := range []string{"", "&order=newest"} {
						for _, window := range []struct{ limit, offset int }{{1, 0}, {2, 1}, {50, 1}, {200, 20}} {
							query := fmt.Sprintf("%sdirection=%s%s%s&limit=%d&offset=%d", versions, direction, class, order, window.limit, window.offset)
							t.Run(fmt.Sprintf("trees=%t/%s", trees, query), func(t *testing.T) {
								mu.Lock()
								named = nil
								mu.Unlock()
								response := summaryTestGet(t, handler, key, query, trees)
								page := decodeBody[page[summaryTestRow]](t, response)
								if window.offset == 0 && len(page.Items) != 1 {
									t.Fatalf("the fixture's first page is empty: %s", response.Body.String())
								}
								answered := summaryTestNodes(t, page.Items)
								for _, row := range page.Items {
									if summaryTestLink(t, row.Row).Name == "" {
										t.Errorf("the page did not name %s", summaryTestNode(t, row.Row))
									}
								}
								mu.Lock()
								got := slices.Clone(named)
								mu.Unlock()
								slices.Sort(got)
								slices.Sort(answered)
								if !slices.Equal(got, answered) {
									t.Errorf("named %v, want only the answered rows %v", got, answered)
								}
							})
						}
					}
				}
			}
			t.Run(fmt.Sprintf("trees=%t/%scounts", trees, versions), func(t *testing.T) {
				mu.Lock()
				named = nil
				mu.Unlock()
				response := summaryTestGet(t, handler, key, versions+"counts=only", trees)
				counts := decodeBody[issueReferenceCounts](t, response)
				if counts.ReferencesCount != 4 || counts.ReferencedByCount != 4 {
					t.Fatalf("counts=%+v, want 4 out and 4 in", counts)
				}
				mu.Lock()
				got := slices.Clone(named)
				mu.Unlock()
				if len(got) != 0 {
					t.Errorf("counts named %v, want no names", got)
				}
			})
		}
		for _, relation := range []string{"links", "members", "linked_from"} {
			for _, offset := range []int{0, 1, 20} {
				t.Run(fmt.Sprintf("trees=%t/v2/%s/%d", trees, relation, offset), func(t *testing.T) {
					mu.Lock()
					named = nil
					mu.Unlock()
					request := listRead(t, handler, fmt.Sprintf("/api/v2/issues/%s/references?relation=%s&limit=1&offset=%d", key, relation, offset), listReadOptions{trees: trees})
					if request.Code != http.StatusOK {
						t.Fatalf("status=%d body=%s", request.Code, request.Body.String())
					}
					page := decodeBody[page[referenceRowV2]](t, request)
					var answered []string
					for _, row := range page.Items {
						answered = append(answered, row.Node.Kind+" "+row.Node.ID)
						if row.Name == "" {
							t.Errorf("the page did not name %s %s", row.Node.Kind, row.Node.ID)
						}
					}
					mu.Lock()
					got := slices.Clone(named)
					mu.Unlock()
					slices.Sort(got)
					slices.Sort(answered)
					if !slices.Equal(got, answered) {
						t.Errorf("named %v, want only the answered rows %v", got, answered)
					}
				})
			}
		}
	}
}
