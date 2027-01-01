//go:build testhooks

package routes_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

type childRollup struct {
	Key          string    `json:"key"`
	ActiveAt     time.Time `json:"active_at"`
	SubtreeDone  int       `json:"subtree_done"`
	SubtreeTotal int       `json:"subtree_total"`
}

func TestActiveAtOfAVisibleChildTakesNoTimeFromAHiddenIssue(t *testing.T) {
	t.Parallel()
	handler, database, settle := issuestest.NewIssueAtCutServer(t)
	for _, key := range []string{"ACTPUB", "ACTSEC"} {
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": key}, "alice")
	}
	issue := func(fields map[string]any) string { return apitest.AsOfIssue(t, handler, fields).Key }
	top := issue(map[string]any{"project": "ACTPUB", "title": "The issue that is read"})
	child := issue(map[string]any{"project": "ACTPUB", "title": "Its visible child", "parent": top})
	hidden := issue(map[string]any{"project": "ACTSEC", "title": "A hidden child of that child", "parent": child})
	below := issue(map[string]any{"project": "ACTPUB", "title": "A visible issue below the hidden one", "parent": hidden})
	apitest.SeedExec(t, database, "the hidden issue's project is made private",
		`update projects set owner = 'alice', visibility = 'private' where key = 'ACTSEC'`)
	settle()

	forms := []string{"/api/v2/issues/" + top + "?include=children", "/api/v2/issues/" + top + "/tree?kind=issue", "/api/v2/issues/" + top + "/map", "/api/v1/issues/" + top}
	read := func(login, target string) childRollup {
		t.Helper()
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
		if answer.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: %d %s", target, login, answer.Code, answer.Body)
		}
		body := apitest.DecodeBody[struct {
			Children []childRollup `json:"children"`
			Nodes    []struct {
				Child *childRollup `json:"child"`
			} `json:"nodes"`
			Lanes []struct {
				Head  *childRollup  `json:"head"`
				Cards []childRollup `json:"cards"`
			} `json:"lanes"`
		}](t, answer)
		for _, node := range body.Nodes {
			if node.Child != nil {
				body.Children = append(body.Children, *node.Child)
			}
		}
		for _, lane := range body.Lanes {
			if lane.Head != nil {
				body.Children = append(body.Children, *lane.Head)
				continue
			}
			body.Children = append(body.Children, lane.Cards...)
		}
		if len(body.Children) != 1 || body.Children[0].Key != child {
			t.Fatalf("GET %s as %s answers the children %+v, want %s alone: %s", target, login, body.Children, child, answer.Body)
		}
		return body.Children[0]
	}
	updatedAt := func(key string) time.Time {
		t.Helper()
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+key, nil, "alice")
		return apitest.DecodeBody[struct {
			UpdatedAt time.Time `json:"updated_at"`
		}](t, answer).UpdatedAt
	}
	change := func(key string, body map[string]any) {
		t.Helper()
		apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, body, "alice")
		settle()
	}
	require := func(when, login, target string, want childRollup) {
		t.Helper()
		want.Key = child
		if got := read(login, target); got != want {
			t.Errorf("%s, GET %s answers %s the child %+v, want %+v", when, target, login, got, want)
		}
	}
	if answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+hidden, nil, "bob"); answer.Code != http.StatusNotFound {
		t.Fatalf("bob reads the hidden issue: %d, want 404", answer.Code)
	}

	change(child, map[string]any{"title": "Its visible child, renamed"})
	childAt := updatedAt(child)
	change(hidden, map[string]any{"title": "A hidden child, renamed"})
	hiddenAt := updatedAt(hidden)
	if moved := updatedAt(child); !moved.Equal(childAt) || !hiddenAt.After(childAt) {
		t.Fatalf("the hidden issue's new title moved the visible child from %s to %s, and is itself at %s; want the child left alone", childAt, moved, hiddenAt)
	}
	cut := apitest.CutAfterSettling(t, database, settle)
	pastForms := []string{testserver.WithAsOf(t, "/api/v1/issues/"+top, cut), testserver.WithAsOf(t, "/api/v2/issues/"+top+"?include=children", cut)}
	bobThen, aliceThen := childRollup{ActiveAt: childAt, SubtreeTotal: 1}, childRollup{ActiveAt: hiddenAt, SubtreeTotal: 3}
	for _, form := range forms {
		require("after the hidden issue's new title", "bob", form, bobThen)
		require("after the hidden issue's new title", "alice", form, aliceThen)
	}

	change(hidden, map[string]any{"status": "done"})
	childAt, hiddenAt = updatedAt(child), updatedAt(hidden)
	newest := hiddenAt
	if childAt.After(hiddenAt) {
		newest = childAt
	}
	for _, form := range forms {
		require("after the hidden issue is done", "bob", form, childRollup{ActiveAt: childAt, SubtreeTotal: 1})
		require("after the hidden issue is done", "alice", form, childRollup{ActiveAt: newest, SubtreeDone: 1, SubtreeTotal: 3})
	}

	change(below, map[string]any{"status": "done"})
	belowAt := updatedAt(below)
	for _, form := range forms {
		require("after the visible issue below the hidden one is done", "bob", form, childRollup{ActiveAt: childAt, SubtreeTotal: 1})
		require("after the visible issue below the hidden one is done", "alice", form, childRollup{ActiveAt: belowAt, SubtreeDone: 2, SubtreeTotal: 3})
	}

	for _, past := range pastForms {
		require("at a time before both were done", "bob", past, bobThen)
		require("at a time before both were done", "alice", past, aliceThen)
	}
}
