package api

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func TestARedactedStatusCommentsExcerptIsTheExcerptOfItsWholeRedactedBody(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "Visible parent", nil)
	visible := rig.issue(t, brokerTestProject, "Visible issue named after the window", nil)
	hidden := rig.issue(t, privateTestProject, "Private issue named in the comment", nil)
	intro := fmt.Sprintf("Dispatch changed the issues below, because alice's status change of %s passed `include_children`. %s", parent, statusChangeRuleSentence)
	lines := func(n int, line string) string {
		return strings.Repeat("\n"+line, n)
	}
	moveLine := "- " + hidden + " moved from `triage` to `done` (`include_children`)"
	unlinkLine := "- " + hidden + " removed from " + parent + " (`unlink_children`)"
	unnamedLine := "- an issue moved from `triage` to `done` (`include_children`)"
	defaultLine := "- " + hidden + " closed " + strings.Repeat("with its own long reason ", 6)
	repairLine := contracts.DispatchStatusCommentRepairPrefix + hidden + " is closed, so its parent closed too."
	tail := "\n- " + visible + " moved from `in_progress` to `done` (`include_children`)"
	const itemWindow = 1265
	keyCutAt := func(shift int) string {
		body := "Dispatch changed these issues."
		for len([]rune(body+"\n"+defaultLine)) <= itemWindow-len([]rune("\n- "+hidden))+shift {
			body += "\n" + defaultLine
		}
		pad := max(itemWindow-len([]rune(body))-len([]rune("\n- "))-shift, 0)
		return body + strings.Repeat(" ", pad) + "\n" + defaultLine + tail
	}
	bodies := map[string]string{
		"moves past the window":        intro + "\n" + lines(40, moveLine) + tail,
		"unlinks past the window":      intro + "\n" + lines(40, unlinkLine) + tail,
		"today's moves of an issue":    intro + "\n" + lines(40, unnamedLine) + tail,
		"repair lines":                 lines(40, repairLine)[1:] + tail,
		"long default bullets":         "Dispatch changed these issues.\n" + lines(30, defaultLine) + tail,
		"visible move first":           intro + tail + lines(40, moveLine),
		"default bullets then a short": "Dispatch changed these issues." + lines(12, defaultLine) + lines(10, moveLine) + tail,
	}
	for shift := range 9 {
		bodies[fmt.Sprintf("a hidden key cut %d runes before the window's end", shift)] = keyCutAt(shift)
	}
	ids := map[string]string{}
	replies := map[string]string{}
	for name, body := range bodies {
		if !strings.Contains(body, visible) {
			t.Fatalf("%s names no visible issue", name)
		}
		id := storeLegacyStatusComment(t, rig, parent, body)
		ids[name] = id
		reply := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+parent+"/comments", map[string]any{"body": "A visible reply to the status.", "reply_to": id})
		requireTaken(t, "reply to the status comment", reply, http.StatusCreated)
		replies[name] = decodeBody[model.Comment](t, reply).ID
	}
	rig.makePrivate(t)
	sees := func(project string) bool { return project != privateTestProject }
	key := privateTestProject + "-"
	requireNoPartOfTheKey := func(name, text string) {
		t.Helper()
		if strings.Contains(text, hidden) {
			t.Errorf("%s: the excerpt names the hidden issue: %q", name, text)
		}
		for n := 1; n <= len(key); n++ {
			cut := "- " + key[:n]
			if strings.HasSuffix(strings.TrimRight(text, " "), cut) || strings.Contains(text, cut+"\n") {
				t.Errorf("%s: the excerpt shows %q of a hidden key: %q", name, cut, text)
			}
		}
	}
	excerpts := func(path string) []graphEdgeRead {
		t.Helper()
		response := rig.send(t, scopedToken, http.MethodGet, path, nil)
		requireTaken(t, "read the references without the private project", response, http.StatusOK)
		var found []graphEdgeRead
		for _, edge := range decodeBody[graphReferencesRead](t, response).Edges {
			if edge.Excerpt != nil {
				found = append(found, edge)
			}
		}
		return found
	}
	for name, id := range ids {
		var items []graphEdgeRead
		for _, edge := range excerpts("/api/v1/references?from=" + url.QueryEscape("dispatch://"+parent+"/comment/"+replies[name])) {
			if strings.Contains(edge.Node.ID, id) {
				items = append(items, edge)
			}
		}
		if len(items) != 1 || items[0].Excerpt.BlockID != "" {
			t.Errorf("%s: the reply's edge to the status comment gave %d excerpts, want one item excerpt: %+v", name, len(items), items)
			continue
		}
		projected, _ := contracts.RedactDispatchStatusComment(bodies[name], sees)
		if got, want := items[0].Excerpt.Text, refs.ItemExcerpt(projected, rig.served.deps.Origins); got != want {
			t.Errorf("%s: item excerpt\n got %q\nwant %q", name, got, want)
		}
		requireNoPartOfTheKey(name, items[0].Excerpt.Text)
	}
	blocks := 0
	for _, edge := range excerpts("/api/v1/references?to=" + url.QueryEscape("dispatch://"+visible)) {
		for name, id := range ids {
			if strings.Contains(edge.Node.ID, id) && edge.Excerpt.BlockID != "" {
				blocks++
				requireNoPartOfTheKey(name+" (block "+edge.Excerpt.BlockID+")", edge.Excerpt.Text)
			}
		}
	}
	if blocks == 0 {
		t.Error("the mentions of the visible issue gave no block excerpt of a status comment")
	}
}
