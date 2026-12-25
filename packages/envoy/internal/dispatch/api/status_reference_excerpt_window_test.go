package api

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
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
	defaultLine := "- " + hidden + " closed " + strings.Repeat("with its own long reason ", 6)
	repairLine := contracts.DispatchStatusCommentRepairPrefix + hidden + " is closed, so its parent closed too."
	reopenLine := "Dispatch reopened " + parent + " because " + strings.Repeat("a child reopened ", 4) + "with " + hidden + " still open."
	tail := "\n- " + visible + " moved from `in_progress` to `done` (`include_children`)"
	const itemWindow = 1265
	cut := func(prefix string, line string) string {
		head := []rune(prefix)
		need := itemWindow - len(head) - len("\n- ") - 2
		filler := lines(need/(len([]rune(line))+1), line)
		body := prefix + filler
		gap := itemWindow - len([]rune(body)) - len("\n- ") - 2
		return body + strings.Repeat(" ", max(gap, 0)) + "\n- " + hidden + " moved from `triage` to `done` (`include_children`)"
	}
	bodies := map[string]string{
		"moves past the window":            intro + "\n" + lines(40, moveLine) + tail,
		"unlinks past the window":          intro + "\n" + lines(40, unlinkLine) + tail,
		"long default bullets":             "Dispatch changed these issues.\n" + lines(30, defaultLine) + tail,
		"repair lines":                     lines(40, repairLine)[1:] + "\n" + visible + " stays open.",
		"reopen lines":                     lines(20, reopenLine)[1:] + "\n" + visible + " stays open.",
		"a hidden key cut at the window":   cut("Dispatch changed these issues.\n", defaultLine) + tail,
		"a move key cut at the window":     cut(intro+"\n", moveLine) + tail,
		"short intro and moves":            "Dispatch changed these issues.\n" + lines(40, moveLine) + tail,
		"visible key first, then hidden":   "Dispatch changed these issues, " + visible + " among them.\n" + lines(30, defaultLine),
		"visible move first, hidden after": intro + tail + lines(40, moveLine),
		"many default bullets, cut in key": cut("Dispatch changed these issues.\n", "- "+hidden+" closed") + tail,
	}
	ids := map[string]string{}
	for name, body := range bodies {
		if !strings.Contains(body, visible) {
			t.Fatalf("%s names no visible issue", name)
		}
		ids[storeLegacyStatusComment(t, rig, parent, body)] = name
	}
	rig.makePrivate(t)
	sees := func(project string) bool { return project != privateTestProject }
	path := "/api/v1/references?to=" + url.QueryEscape("dispatch://"+visible)
	restricted := rig.send(t, scopedToken, http.MethodGet, path, nil)
	requireTaken(t, "read the references without the private project", restricted, http.StatusOK)
	seen := map[string]bool{}
	for _, edge := range decodeBody[graphReferencesRead](t, restricted).Edges {
		var name, id string
		for candidate, label := range ids {
			if strings.Contains(edge.Node.ID, candidate) {
				name, id = label, candidate
			}
		}
		if name == "" || edge.Excerpt == nil {
			continue
		}
		seen[id] = true
		body := bodies[name]
		projected, _ := contracts.RedactDispatchStatusComment(body, sees)
		if edge.Excerpt.BlockID == "" {
			if want := refs.ItemExcerpt(projected, rig.served.deps.Origins); edge.Excerpt.Text != want {
				t.Errorf("%s: item excerpt\n got %q\nwant %q", name, edge.Excerpt.Text, want)
			}
		}
		for _, cutKey := range []string{"- P\n", "- PR\n", "- PRI\n", "- PRIV\n", "- PRIV-\n"} {
			if strings.Contains(edge.Excerpt.Text+"\n", cutKey) {
				t.Errorf("%s: excerpt shows a cut hidden key %q: %q", name, strings.TrimSpace(cutKey), edge.Excerpt.Text)
			}
		}
		if strings.Contains(edge.Excerpt.Text, hidden) {
			t.Errorf("%s: excerpt names the hidden issue: %q", name, edge.Excerpt.Text)
		}
	}
	for id, name := range ids {
		if !seen[id] {
			t.Errorf("%s: the references read gave no excerpt of the comment", name)
		}
	}
}
