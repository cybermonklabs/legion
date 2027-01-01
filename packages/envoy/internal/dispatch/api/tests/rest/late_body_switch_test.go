//go:build testhooks

package rest_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type lateComment struct {
	Issue string          `json:"issue"`
	Body  string          `json:"body"`
	Actor json.RawMessage `json:"actor"`
}

// A route with cases reads the body before it knows the case, and still asks at the body's end
// whether the credential holds, as the route of the case does.
//
// Control: a switch that reads the body outside the layer that asks again writes the comment.
func TestAWriteAtASwitchWhoseBodyEndsAfterItsSignInIsRefusedAsANewRequest(t *testing.T) {
	t.Parallel()
	pair := testserver.NewCheckPair(t, 0)
	pair.CreateSpec(t)
	entry := testserver.ServedRow(t, pair.B.Served, http.MethodPost, "/issues/{key}/comments")
	handler := testserver.BesideRows(pair.B.Served, pair.B.Handler, core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/made-up-comments", Versions: core.OnlyV2ForAPI, Shape: entry.Shape, List: entry.List,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: lateComment{}},
		Cases: core.Cases{"comment": {Entry: entry, Path: map[string]string{"key": "issue"}}},
	})
	const comments = `select count(*) from comments`
	pair.Cookie = apitest.SeedCheckCookie(t, pair.Database)
	write := func() *http.Request {
		request := httptest.NewRequest(http.MethodPost, "/api/v2/made-up-comments", strings.NewReader(`{"issue":"TEST-1","body":"Sent late."}`))
		request.Header = pair.Cookie.Clone()
		request.Header.Set("Content-Type", "application/json")
		return request
	}
	before := apitest.CountRows(t, pair.Database, comments)
	live := apitest.ServedBy(handler, endLate(t, write(), 1, func() { pair.B.Clock.Advance(apitest.RevokedWithin) }))
	if live.Code != http.StatusCreated || apitest.CountRows(t, pair.Database, comments) != before+1 {
		t.Fatalf("the write as late, its sign-in live: %d %s, want 201 and one more comment", live.Code, live.Body)
	}
	late := apitest.ServedBy(handler, endLate(t, write(), 1, func() {
		pair.A.SignOut(t)
		pair.B.Clock.Advance(apitest.RevokedWithin)
	}))
	if rows := apitest.CountRows(t, pair.Database, comments); rows != before+1 {
		t.Errorf("the write whose sign-in ended before its body did wrote %d comments, want none", rows-before-1)
	}
	requireAnsweredAsANewRequest(t, late, apitest.ServedBy(handler, write()), http.StatusUnauthorized, "NO_IDENTITY")
}
