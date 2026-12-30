//go:build testhooks

package conversations_test

import (
	"bytes"
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestAStartingServerWarmsTheCommentListsOfActiveLargeIssues(t *testing.T) {
	t.Parallel()
	world, _ := testserver.NewAsOfThreadWorld(t, "WARMC")
	handler, served := world.Handler, world.Served
	comment := func(key, body string) {
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": body}, "alice")
	}
	large := world.Issue
	small := apitest.AsOfIssue(t, handler, map[string]any{"project": "WARMC", "title": "One comment"}).Key
	quiet := apitest.AsOfIssue(t, handler, map[string]any{"project": "WARMC", "title": "No recent event"}).Key
	for _, body := range []string{"First.", "Second.", "Third, with <markup> & an ampersand."} {
		comment(large, body)
		comment(quiet, body)
	}
	comment(small, "Only.")
	world.Settle(t)
	if _, err := api.ServerDepsForTest(served).System.Pool.Exec(context.Background(),
		`update issues set last_event_at = now() - interval '2 hours' where key = $1`, quiet); err != nil {
		t.Fatalf("age the quiet issue's newest event: %v", err)
	}
	system := api.ServerDepsForTest(served).System
	testserver.SeedMember(t, system, *api.ServerDepsForTest(served), "carol", "restricted", "")
	apitest.SeedExec(t, system, "a default assignee whose reads nobody shares", `update projects set default_assignee = 'carol' where key = 'WARMC'`)
	apitest.SeedExec(t, system, "issues that name no assignee", `update issues set assignee = null where project_key = 'WARMC'`)

	api.ServerWarmCommentListsForTest(served, (*api.ServerLifetimeForTest(served)), *api.NewCommentListWarmPlanForTest(api.CommentListWarmPlanFieldsForTest{Active: time.Hour, MinComments: 2, Lists: 10}))
	for key, want := range map[string]bool{large: true, small: false, quiet: false} {
		kept := core.CommentListCacheGetForTest((*api.ServerCommentListsForTest(served)), *core.NewCommentListKeyForTest(core.CommentListKeyFieldsForTest{Owner: key, Trees: true})) != nil
		if kept != want {
			t.Fatalf("after the warm-up, the list of %s is kept: %t, want %t", key, kept, want)
		}
	}

	target := apitest.CommentListOf(large)
	key := *core.NewCommentListKeyForTest(core.CommentListKeyFieldsForTest{Owner: large, Trees: true})
	warmed := core.CommentListCacheGetForTest((*api.ServerCommentListsForTest(served)), key)
	warm := testserver.CommentListBody(t, testserver.ListRead(t, handler, target, apitest.BrowserListRead), "GET "+target+" after the warm-up")
	if !sharesRows(warmed, core.CommentListCacheGetForTest((*api.ServerCommentListsForTest(served)), key)) {
		t.Fatalf("the first read of %s after the warm-up was built whole, not from the list the warm-up kept", target)
	}
	if whole := wholeCommentList(t, served, apitest.PrivateNodeAuthor(), core.IssueOwnerForTest(large), "", true); !bytes.Equal(warm, whole) {
		t.Fatalf("the read after the warm-up answers other bytes than the list read whole:\n\twarm:  %s\n\twhole: %s", abbreviate(warm), abbreviate(whole))
	}
}
