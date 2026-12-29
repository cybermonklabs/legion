package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAReferenceThatLeadsNowhereIsListedByItsText(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "CORE")
	createReferenceAPIProject(t, handler, "HIDE")
	const outsider, limited, member = "named-outsider@example.com", "named-limited@example.com", "named-member@example.com"
	seedMember(t, database, deps, outsider, "full", "")
	seedMember(t, database, deps, limited, "restricted", "CORE")
	seedMember(t, database, deps, member, "full", "HIDE")

	seen := createReferenceAPIIssue(t, handler, "CORE").Key
	hidden, bareHidden, storedHidden := createReferenceAPIIssue(t, handler, "HIDE").Key, createReferenceAPIIssue(t, handler, "HIDE").Key, createReferenceAPIIssue(t, handler, "HIDE").Key
	seenComment := createReferenceAPIComment(t, handler, seen, "A remark that every reader sees.").ID
	hiddenComment := createReferenceAPIComment(t, handler, hidden, "A remark that members see.").ID
	hiddenDocument := createProjectDocument(t, handler, "HIDE", "hidden-plan.md", "# The hidden plan\n")
	const (
		missing, bareMissing, storedMissing = "CORE-99", "CORE-98", "CORE-97"
		missingDocument                     = "CORE/missing"
		missingComment                      = "deadbeef-0000"
	)
	short := func(id string) string { return id[:13] }
	document := createProjectDocument(t, handler, "CORE", "links.md", fmt.Sprintf(
		"See dispatch://%s, dispatch://%s, dispatch://%s, dispatch://CORE/artifact/missing, dispatch://HIDE/artifact/%s, "+
			"dispatch://%s/comment/%s, dispatch://%s/comment/%s and dispatch://%s/comment/%s. %s and %s stand here without an address.\n",
		missing, hidden, seen, hiddenDocument.Slug, seen, short(seenComment), hidden, short(hiddenComment), seen, missingComment, bareHidden, bareMissing)).ID
	insertUnknownKindEdges(t, database, [][4]string{{"artifact", document, "issue", storedMissing}, {"artifact", document, "issue", storedHidden}})

	type mention struct{ kind, id, title string }
	read := func(t *testing.T, login string) (v1, v2 []mention) {
		t.Helper()
		first := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document+"/references", nil, login)
		requireTaken(t, "read the references as "+login, first, http.StatusOK)
		for _, reference := range decodeBody[model.ArtifactReferences](t, first).Outgoing {
			title := ""
			if reference.Artifact != nil {
				title = reference.Artifact.Name
			}
			v1 = append(v1, mention{reference.Kind, reference.ToID, title})
		}
		for offset := 0; ; offset += 4 {
			second := dispatchRequest(t, handler, http.MethodGet, fmt.Sprintf("/api/v2/artifacts/%s/references?direction=out&limit=4&offset=%d", document, offset), nil, login)
			requireTaken(t, "page the references as "+login, second, http.StatusOK)
			listed := decodeBody[page[artifactReferenceV2]](t, second)
			for _, reference := range listed.Items {
				title := ""
				if reference.Artifact != nil {
					title = reference.Artifact.Name
				}
				v2 = append(v2, mention{reference.Kind, reference.ToID, title})
			}
			if listed.Total != len(v1) {
				t.Errorf("%s: v2 counts %d references, want the %d of v1", login, listed.Total, len(v1))
			}
			if len(listed.Items) < 4 {
				return v1, v2
			}
		}
	}
	require := func(t *testing.T, state, login string, want []mention) {
		t.Helper()
		v1, v2 := read(t, login)
		if !slices.Equal(v1, want) || !slices.Equal(v2, want) {
			t.Errorf("%s, %s reads\n%v on v1 and\n%v on v2, want\n%v", state, login, v1, v2, want)
		}
	}
	inOrder := func(mentions ...mention) []mention {
		slices.SortFunc(mentions, func(left, right mention) int {
			return slices.Compare([]string{left.kind, left.id}, []string{right.kind, right.id})
		})
		return mentions
	}
	everything := inOrder(
		mention{"artifact", missingDocument, ""}, mention{"artifact", hiddenDocument.RefKey, hiddenDocument.Name},
		mention{"comment", seenComment, ""}, mention{"comment", hiddenComment, ""}, mention{"comment", missingComment, ""},
		mention{"issue", missing, ""}, mention{"issue", storedMissing, ""},
		mention{"issue", seen, ""}, mention{"issue", hidden, ""}, mention{"issue", bareHidden, ""}, mention{"issue", storedHidden, ""},
	)
	byItsText := inOrder(
		mention{"artifact", missingDocument, ""}, mention{"artifact", hiddenDocument.RefKey, ""},
		mention{"comment", seenComment, ""}, mention{"comment", short(hiddenComment), ""}, mention{"comment", missingComment, ""},
		mention{"issue", missing, ""}, mention{"issue", seen, ""}, mention{"issue", hidden, ""},
	)

	for _, login := range []string{outsider, member} {
		require(t, "with every project public", login, everything)
	}
	require(t, "with every project public", limited, byItsText)

	accessWrite(t, database, "make HIDE private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "HIDE", model.ProjectPrivate, model.BrowserActor("alice"))
		return err
	})
	for _, login := range []string{outsider, limited} {
		require(t, "with HIDE private", login, byItsText)
	}
	require(t, "with HIDE private", member, everything)
}
