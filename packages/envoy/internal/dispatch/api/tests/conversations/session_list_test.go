//go:build testhooks

package conversations_test

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type sessionLists struct {
	unsubscribeRig
	paths []string
}

func newSessionLists(t *testing.T) sessionLists {
	t.Helper()
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{ListenerRosterUncached: true})
	return sessionLists{rig, []string{"/agents", strings.TrimPrefix(rig.places[0].path, "/api/v1"), strings.TrimPrefix(rig.places[1].path, "/api/v1")}}
}

func (lists sessionLists) beat(session string, at int64) {
	lists.leave(session)
	lists.Follow(session, lists.places[0].topic, lists.places[1].topic)
	lists.register(session, session, at)
}

func (lists sessionLists) leave(session string) {
	lists.listener.Mu.Lock()
	defer lists.listener.Mu.Unlock()
	delete(lists.listener.Interests, session)
	lists.listener.Sessions = slices.DeleteFunc(lists.listener.Sessions, func(held map[string]any) bool { return held["session_id"] == session })
}

type sessionPage struct {
	core.PageForTest[map[string]any]
	Next *string `json:"next"`
}

func (page sessionPage) following(first string, ids []string) *string {
	if strings.HasPrefix(first, "/api/v2/agents?") {
		return page.Next
	}
	if len(ids) < page.Limit {
		return nil
	}
	return new(first + "&after=" + ids[len(ids)-1])
}

func (lists sessionLists) page(t *testing.T, target string) (page sessionPage, ids []string) {
	t.Helper()
	response := apitest.DispatchRequest(t, lists.handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	page = apitest.DecodeBody[sessionPage](t, response)
	for _, row := range page.Items {
		ids = append(ids, row["session_id"].(string))
	}
	return page, ids
}

func TestASessionListKeepsItsOrderAndTakesTheOrderOfTheIDs(t *testing.T) {
	t.Parallel()
	lists := newSessionLists(t)
	for session, at := range map[string]int64{"ses_a": 300, "ses_B": 500, "ses_c": 100, "ses_d": 200, "ses_e": 300} {
		lists.beat(session, at)
	}
	newestFirst := []string{"ses_B", "ses_a", "ses_e", "ses_d", "ses_c"}
	byID := []string{"ses_B", "ses_a", "ses_c", "ses_d", "ses_e"}
	reversed := func(ids []string) []string {
		ids = slices.Clone(ids)
		slices.Reverse(ids)
		return ids
	}
	for _, path := range lists.paths {
		resource := strings.Split(path, "/")[1]
		response := apitest.DispatchRequest(t, lists.handler, http.MethodGet, "/api/v1"+path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v1%s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		byDefault := newestFirst
		if resource == "agents" {
			byDefault = byID
		}
		if page, _ := lists.page(t, "/api/v2"+path+"?sort=-last_seen"); !reflect.DeepEqual(page.Items, apitest.DecodeBody[[]map[string]any](t, response)) {
			t.Errorf("GET /api/v2%s?sort=-last_seen holds %v, want the rows of GET /api/v1%s: %s", path, page.Items, path, response.Body.String())
		}
		type read struct {
			name, query string
			want        []string
		}
		reads := []read{
			{"no sort", "", byDefault},
			{"no sort, a second page", "limit=2&offset=2", byDefault[2:4]},
			{"newest heartbeat first", "sort=-last_seen", newestFirst},
			{"oldest heartbeat first", "sort=last_seen", reversed(newestFirst)},
			{"by id", "sort=session_id", byID},
			{"by id reversed", "sort=-session_id", reversed(byID)},
			{"by id, a second page", "sort=session_id&limit=2&offset=2", byID[2:4]},
		}
		if resource != "agents" {
			reads = append(reads,
				read{"an empty after", "sort=session_id&after=", byID},
				read{"by id, a page after a session", "sort=session_id&after=ses_B&limit=1", byID[1:2]},
				read{"after names no session", "sort=session_id&after=ses_aa", byID[2:]},
				read{"after beside an offset of 0", "sort=session_id&after=ses_a&limit=1&offset=0", byID[2:3]},
				read{"the page after a full last page", "sort=session_id&after=ses_e&limit=5", nil},
			)
		}
		for _, read := range reads {
			t.Run(resource+", "+read.name, func(t *testing.T) {
				target := "/api/v2" + path + "?" + read.query
				if page, ids := lists.page(t, target); !slices.Equal(ids, read.want) || page.Total != len(byID) {
					t.Errorf("GET %s holds %v of %d, want %v of %d", target, ids, page.Total, read.want, len(byID))
				}
			})
		}
		for _, limit := range []int{2, len(byID)} {
			t.Run(fmt.Sprintf("%s, read to its end in pages of %d", resource, limit), func(t *testing.T) {
				var held []string
				first := fmt.Sprintf("/api/v2%s?sort=session_id&limit=%d", path, limit)
				target := &first
				for pages := 0; target != nil && pages <= len(byID); pages++ {
					page, ids := lists.page(t, *target)
					if rows := min(limit, len(byID)-len(held)); len(ids) != rows {
						t.Errorf("GET %s holds %v behind %v, want %d rows", *target, ids, held, rows)
					}
					held, target = append(held, ids...), page.following(first, ids)
				}
				if !slices.Equal(held, byID) || target != nil {
					t.Errorf("the pages hold %v and another one follows %t, want %v and none", held, target != nil, byID)
				}
			})
		}
		refusals := map[string]apicode.Code{
			"sort=-last_seen&after=ses_a":             apicode.InvalidQuery,
			"sort=last_seen&after=ses_a":              apicode.InvalidQuery,
			"sort=-session_id&after=ses_a":            apicode.InvalidQuery,
			"sort=session_id&after=ses_a&after=ses_B": apicode.InvalidQuery,
			"sort=session_id&after=ses_a&offset=1":    apicode.InvalidQuery,
			"sort=title":                              apicode.InvalidQuery,
			"sort=session_id&before=ses_a":            apicode.QueryKeyUnknown,
			"after=ses_a":                             apicode.InvalidQuery,
			"after=":                                  apicode.InvalidQuery,
		}
		if resource == "agents" {
			refusals = map[string]apicode.Code{
				"sort=title":                   apicode.InvalidQuery,
				"sort=session_id&after=ses_a":  apicode.QueryKeyUnknown,
				"sort=session_id&before=ses_a": apicode.QueryKeyUnknown,
			}
		}
		for query, code := range refusals {
			t.Run(resource+" refuses "+query, func(t *testing.T) {
				target := "/api/v2" + path + "?" + query
				response := apitest.DispatchRequest(t, lists.handler, http.MethodGet, target, nil, "alice")
				if refused := apitest.DecodeBody[struct{ Code string }](t, response).Code; response.Code != http.StatusBadRequest || refused != code.Name() {
					t.Errorf("GET %s: status=%d body=%s, want 400 %s", target, response.Code, response.Body.String(), code.Name())
				}
			})
		}
	}
}

func TestAHeartbeatBetweenTwoPagesHidesNoSessionInTheOrderOfTheIDs(t *testing.T) {
	t.Parallel()
	for index, list := range []string{"agents", "issue subscribers", "document subscribers"} {
		for _, read := range []struct {
			name, beats, query string
			byOffset           bool
			want               []string
		}{
			{"newest heartbeat first by offset", "ses_a", "?sort=-last_seen&limit=2", true, []string{"ses_e", "ses_d", "ses_d", "ses_c", "ses_b"}},
			{"session_id by offset", "ses_e", "?sort=session_id&limit=2", true, []string{"ses_a", "ses_b", "ses_c", "ses_d", "ses_e"}},
			{"session_id by the place of the last session", "ses_e", "?sort=session_id&limit=2", false, []string{"ses_a", "ses_b", "ses_c", "ses_d", "ses_e"}},
		} {
			t.Run(list+", "+read.name, func(t *testing.T) {
				t.Parallel()
				lists := newSessionLists(t)
				for at, session := range []string{"ses_a", "ses_b", "ses_c", "ses_d", "ses_e"} {
					lists.beat(session, int64(at+1))
				}
				first := "/api/v2" + lists.paths[index] + read.query
				var held []string
				for target := &first; target != nil && len(held) < 5; {
					page, ids := lists.page(t, *target)
					if len(ids) == 0 {
						break
					}
					if len(held) == 0 {
						lists.beat(read.beats, 6)
					}
					held = append(held, ids...)
					target = page.following(first, ids)
					if read.byOffset {
						target = new(fmt.Sprintf("%s&offset=%d", first, len(held)))
					}
				}
				if !slices.Equal(held, read.want) {
					t.Errorf("the pages hold %v, want %v: %s beat after the first page, which did not hold it", held, read.want, read.beats)
				}
			})
		}
		t.Run(list+", sessions join and leave", func(t *testing.T) {
			t.Parallel()
			lists := newSessionLists(t)
			for at, session := range []string{"ses_a", "ses_b", "ses_c", "ses_d", "ses_e"} {
				lists.beat(session, int64(at+1))
			}
			first := "/api/v2" + lists.paths[index] + "?sort=session_id&limit=2"
			target := &first
			for at, want := range []struct {
				ids   []string
				total int
			}{{[]string{"ses_a", "ses_b"}, 5}, {[]string{"ses_c", "ses_d"}, 4}, {[]string{"ses_e"}, 4}} {
				if target == nil {
					t.Fatalf("no page follows the first %d, want one with %v", at, want.ids)
				}
				page, ids := lists.page(t, *target)
				if !slices.Equal(ids, want.ids) || page.Total != want.total {
					t.Errorf("page %d holds %v of %d, want %v of %d", at+1, ids, page.Total, want.ids, want.total)
				}
				if at == 0 {
					lists.leave("ses_a")
					lists.leave("ses_b")
					lists.beat("ses_0", 7)
				}
				target = page.following(first, ids)
			}
			if target != nil {
				t.Errorf("the page with the last session names a next page, %s", *target)
			}
		})
	}
}
