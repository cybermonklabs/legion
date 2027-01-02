//go:build testhooks

package checks_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestALimitedMembersDeferredCarryUsesProjectNames(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", Settle: 20 * time.Millisecond})
	testserver.SeedMember(t, tree.Database, tree.Deps, apitest.AccessRestricted, "restricted", "")
	testserver.SeedMember(t, tree.Database, tree.Deps, apitest.NamedPersonAuthor, "full", "")
	apitest.NamedPersonStatus(t, "create a second visible project", apitest.DispatchRequest(t, tree.Handler,
		http.MethodPost, "/api/v1/projects", map[string]string{"key": "VISIBLE", "name": "Visible"}, "alice"), http.StatusCreated)
	apitest.NamedPersonStatus(t, "create an unseen project", apitest.DispatchRequest(t, tree.Handler,
		http.MethodPost, "/api/v1/projects", map[string]string{"key": "UNSEEN", "name": "Unseen"}, "alice"), http.StatusCreated)
	apitest.AccessWrite(t, tree.Database, "list a limited member", func(tx pgx.Tx) error {
		for _, project := range []string{"ACME", "VISIBLE"} {
			if _, _, err := access.AddPrincipal(t.Context(), tx, tree.Deps.Events, project, access.PrincipalPerson,
				apitest.AccessRestricted, model.Actor{Kind: "user", ID: "alice"}); err != nil {
				return err
			}
		}
		_, err := tx.Exec(t.Context(), `update projects set visibility = 'private' where key in ('VISIBLE', 'UNSEEN')`)
		return err
	})
	for _, row := range []struct {
		name, answerer, statement string
		want                      []int
	}{
		{"unknown name", apitest.AccessRestricted, "Dispatch names Yves Rivendell.", []int{1, 2}},
		{"known outside name", apitest.AccessRestricted, "Dispatch names Ada Lovelace.", []int{1, 2}},
		{"known project author", apitest.AccessRestricted, "Dispatch names Alice Harper.", []int{1}},
		{"bare key in another visible project", apitest.AccessRestricted, "Dispatch reads VISIBLE-1.", []int{1}},
		{"bare key in an unseen project", apitest.AccessRestricted, "Dispatch reads UNSEEN-1.", []int{1, 2}},
		{"open viewer control", "alice", "Dispatch names Ada Lovelace.", []int{1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			document := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, row.name, apitest.CarrySpec("Dispatch keeps each message."))
			comment := apitest.DispatchRequest(t, tree.Handler, http.MethodPost, "/api/v1/issues/"+document.Key+"/comments",
				map[string]string{"body": "These are the project notes."}, apitest.NamedPersonAuthor)
			apitest.NamedPersonStatus(t, "seed a visible author", comment, http.StatusCreated)
			uploadCopy := func() model.Artifact {
				return testserver.UploadFormDocument(t, tree.Handler, document.Key, "verification.md",
					"# Verification\n\n:::check{#person}\n"+row.statement+"\n:::\n\n"+testserver.DocumentMarkdown(t, tree.Handler, document.PrimaryArtifactID))
			}
			copy := uploadCopy()
			for _, approved := range []string{document.PrimaryArtifactID, copy.ID} {
				testserver.AwaitSettled(t, tree.Database, approved)
				apitest.ApproveVersion(t, tree.Handler, approved, row.answerer, 1)
			}
			asks := apitest.InsertDecisionBlocks(t, tree.Handler, document.Key, document.PrimaryArtifactID, apitest.CarryBlock(row.statement), 2,
				map[string]string{"which": "Which statement does this spec keep?"})
			uploadCopy()
			apitest.AwaitTextShows(t, tree.Handler, copy.ID, "its open source", apitest.Contains(`state="open" copied_from="`+asks["which"]+`"`), nil)
			testserver.AwaitSettled(t, tree.Database, copy.ID)
			apitest.ReparentFormIssue(t, tree.Handler, document.Key, tree.Root)
			apitest.AnswerDecisionBlock(t, tree.Handler, asks["which"], row.answerer, []string{"Keep it"}, "", nil)
			for what, artifactID := range map[string]string{"the spec": document.PrimaryArtifactID, "its copy": copy.ID} {
				testserver.AwaitSettled(t, tree.Database, artifactID)
				got := approvedVersions(t, tree, artifactID)
				slices.Sort(got)
				if !slices.Equal(got, row.want) {
					t.Errorf("approved versions of %s after the settlement of the answer: got %v, want %v", what, got, row.want)
				}
			}
		})
	}
}
