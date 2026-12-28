package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestAStatusCommentIsNamedAsItsReaderSeesIt(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "Parent of the change", nil)
	visible := rig.issue(t, brokerTestProject, "Visible issue of the change", nil)
	hidden := rig.issue(t, privateTestProject, "Other issue of the change", nil)
	document := decodeBody[model.Issue](t, rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+parent, nil)).PrimaryArtifactID
	tail := "\n\n- " + visible + " moved from `todo` to `done` (`include_children`)\n\nThe plan is dispatch://" + parent + "/spec."
	reopened := func(cut int) string {
		prefix, suffix := "Dispatch reopened "+visible+" because ", " with "
		return prefix + strings.Repeat("r", cut-len(prefix)-len(suffix)-2) + suffix + hidden + " still open." + tail
	}
	bodies := []string{
		"Dispatch changed the issues below.\n\n- " + hidden + " moved from `icebox` to `done` (`include_children`)" + tail,
		reopened(240),
		reopened(480),
		"Dispatch changed the issues below." + strings.Repeat("\n- "+hidden+" moved from `icebox` to `done` (`include_children`)", 40) + tail,
	}

	type words struct {
		ref   string
		whole string
		block bool
	}
	var comments, blocks []words
	for _, body := range bodies {
		id := storeLegacyStatusComment(t, rig, parent, body)
		ref := "dispatch://" + parent + "/comment/" + id
		comments = append(comments, words{ref: ref, whole: body})
		read := rig.asPerson(t, http.MethodGet, "/api/v1/comments/"+id+"/blocks", nil)
		requireTaken(t, "read the comment's blocks", read, http.StatusOK)
		naming := 0
		for _, block := range decodeBody[displaymodel.ItemBlocks](t, read).Blocks {
			blocks = append(blocks, words{ref: ref + "#b-" + block.ID, whole: block.Text, block: true})
			naming += strings.Count(block.Text, hidden)
		}
		if naming == 0 {
			t.Fatalf("no block of %q names %s", body, hidden)
		}
	}
	rig.makePrivate(t)
	origins := rig.served.deps.Origins

	for _, reader := range []struct {
		name   string
		viewer model.Viewer
	}{
		{"a reader of every project", *model.ServerReader.Viewer},
		{"a reader of one project", model.Viewer{Sees: []string{brokerTestProject}, AnyPrivate: true}},
	} {
		sees := func(project string) bool { return reader.viewer.All || slices.Contains(reader.viewer.Sees, project) }
		name := func(of words) string {
			shown, _ := contracts.RedactDispatchStatusComment(of.whole, sees)
			if of.block {
				return refs.BlockExcerpt(shown, origins)
			}
			return refs.ItemExcerpt(shown, origins)
		}
		requireNames := func(t *testing.T, answer []string, named []words) {
			t.Helper()
			for _, of := range named {
				if want := name(of); !slices.Contains(answer, want) {
					t.Errorf("no name of %s is %q", of.ref, want)
				}
			}
			for _, said := range answer {
				if !reader.viewer.All && (strings.Contains(said, hidden) || strings.Contains(said, "icebox")) {
					t.Errorf("the answer holds %q", said)
				}
			}
		}
		t.Run(reader.name, func(t *testing.T) {
			targets := url.Values{}
			for _, of := range slices.Concat(comments, blocks) {
				targets.Add("ref", of.ref)
			}
			for _, read := range []struct {
				path  string
				named []words
			}{
				{"/api/v1/reference-targets?" + targets.Encode(), slices.Concat(comments, blocks)},
				{"/api/v2/reference-targets?" + targets.Encode(), slices.Concat(comments, blocks)},
				{"/api/v1/issues/" + visible + "/references", comments},
				{"/api/v2/issues/" + visible + "/references?relation=linked_from", nil},
				{"/api/v1/artifacts/" + document + "/references", comments},
				{"/api/v2/artifacts/" + document + "/references", comments},
				{"/api/v1/references?to=" + url.QueryEscape("dispatch://"+visible), nil},
			} {
				path, _, _ := strings.Cut(read.path, "?")
				t.Run(path, func(t *testing.T) {
					var response *httptest.ResponseRecorder
					if reader.viewer.All {
						response = rig.asPerson(t, http.MethodGet, read.path, nil)
					} else {
						response = rig.send(t, scopedToken, http.MethodGet, read.path, nil)
					}
					requireTaken(t, "read the names", response, http.StatusOK)
					requireNames(t, jsonStrings(decodeBody[any](t, response)), read.named)
				})
			}
			t.Run("nodes", func(t *testing.T) {
				who := model.Actor{Kind: "user", ID: "alice", Viewer: &reader.viewer}
				var nodes []refs.Target
				for _, of := range slices.Concat(comments, blocks) {
					ref, ok := text.ParseRef(of.ref, origins)
					target, found := refs.TargetOf(ref)
					if !ok || !found {
						t.Fatalf("%s names no target", of.ref)
					}
					nodes = append(nodes, target)
				}
				named, err := refs.TargetNodes(t.Context(), rig.database.Pool, who, nodes, origins)
				if err != nil {
					t.Fatal(err)
				}
				excerpted, err := refs.ExcerptedNodes(t.Context(), rig.database.Pool, who, nodes, origins)
				if err != nil {
					t.Fatal(err)
				}
				texts, _, err := refs.BlockTexts(t.Context(), rig.database.Pool, who, nodes[len(comments):])
				if err != nil {
					t.Fatal(err)
				}
				for i, of := range blocks {
					want, _ := contracts.RedactDispatchStatusComment(of.whole, sees)
					if got := texts[nodes[len(comments)+i]]; got != want {
						t.Errorf("block %s reads %q, want %q", of.ref, got, want)
					}
				}
				for i, of := range slices.Concat(comments, blocks) {
					if got := named[nodes[i]].Name; got != name(of) {
						t.Errorf("node %s is named %q, want %q", of.ref, got, name(of))
					}
					if got := excerpted[nodes[i]].Excerpt; got == nil || got.Text != name(of) {
						t.Errorf("node %s has the excerpt %+v, want %q", of.ref, got, name(of))
					}
				}
			})
		})
	}
}

func jsonStrings(value any) []string {
	switch value := value.(type) {
	case string:
		return []string{value}
	case []any:
		var all []string
		for _, item := range value {
			all = append(all, jsonStrings(item)...)
		}
		return all
	case map[string]any:
		var all []string
		for _, item := range value {
			all = append(all, jsonStrings(item)...)
		}
		return all
	}
	return nil
}
