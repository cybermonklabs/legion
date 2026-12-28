package api

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestALimitedMembersDeferredCarryUsesProjectNames(t *testing.T) {
	t.Parallel()
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", settle: 20 * time.Millisecond})
	seedMember(t, tree.database, tree.deps, accessRestricted, "restricted", "")
	seedMember(t, tree.database, tree.deps, namedPersonAuthor, "full", "")
	namedPersonStatus(t, "create a second visible project", dispatchRequest(t, tree.handler,
		http.MethodPost, "/api/v1/projects", map[string]string{"key": "VISIBLE", "name": "Visible"}, "alice"), http.StatusCreated)
	namedPersonStatus(t, "create an unseen project", dispatchRequest(t, tree.handler,
		http.MethodPost, "/api/v1/projects", map[string]string{"key": "UNSEEN", "name": "Unseen"}, "alice"), http.StatusCreated)
	accessWrite(t, tree.database, "list a limited member", func(tx pgx.Tx) error {
		for _, project := range []string{"ACME", "VISIBLE"} {
			if _, _, err := access.AddPrincipal(t.Context(), tx, tree.deps.Events, project, access.PrincipalPerson,
				accessRestricted, model.Actor{Kind: "user", ID: "alice"}); err != nil {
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
		{"unknown name", accessRestricted, "Dispatch names Yves Rivendell.", []int{2, 3}},
		{"known outside name", accessRestricted, "Dispatch names Ada Lovelace.", []int{2, 3}},
		{"known project author", accessRestricted, "Dispatch names Alice Harper.", []int{2}},
		{"bare key in another visible project", accessRestricted, "Dispatch reads VISIBLE-1.", []int{2}},
		{"bare key in an unseen project", accessRestricted, "Dispatch reads UNSEEN-1.", []int{2, 3}},
		{"open viewer control", "alice", "Dispatch names Ada Lovelace.", []int{2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			document := createFormIssue(t, tree.handler, tree.outside, row.name, carrySpec("Dispatch keeps each message."))
			comment := dispatchRequest(t, tree.handler, http.MethodPost, "/api/v1/issues/"+document.Key+"/comments",
				map[string]string{"body": "These are the project notes."}, namedPersonAuthor)
			namedPersonStatus(t, "seed a visible author", comment, http.StatusCreated)
			asks := insertDecisionBlocks(t, tree.handler, document.Key, document.PrimaryArtifactID, carryBlock(row.statement), 2,
				map[string]string{"which": "Which statement does this spec keep?"})
			copy := uploadFormDocument(t, tree.handler, document.Key, "verification.md",
				"# Verification\n\n:::check{#person}\n"+row.statement+"\n:::\n\n"+documentMarkdown(t, tree.handler, document.PrimaryArtifactID))
			awaitTextShows(t, tree.handler, copy.ID, "its open source", contains(`state="open" copied_from="`+asks["which"]+`"`), nil)
			awaitSettled(t, tree.database, copy.ID)
			versions := documentVersions(t, tree.handler, copy.ID)
			copyBefore := versions[len(versions)-1].Number
			approveVersion(t, tree.handler, copy.ID, "alice", copyBefore)
			approveVersion(t, tree.handler, document.PrimaryArtifactID, "alice", 2)
			reparentFormIssue(t, tree.handler, document.Key, tree.root)
			answerDecisionBlock(t, tree.handler, asks["which"], row.answerer, []string{"Keep it"}, "", nil)
			waitForArtifactVersion(t, tree.handler, document.PrimaryArtifactID, 3)
			got := approvedVersions(t, tree, document.PrimaryArtifactID)
			slices.Sort(got)
			if !slices.Equal(got, row.want) {
				t.Errorf("approved versions after asynchronous settlement: got %v, want %v", got, row.want)
			}
			copyAfter := requireStateVersionsPast(t, tree.handler, tree.database, copy.ID, copyBefore, 1)
			got = approvedVersions(t, tree, copy.ID)
			want := []int{copyBefore}
			if len(row.want) == 2 {
				want = append(want, copyAfter)
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("approved versions of the copy after asynchronous settlement: got %v, want %v", got, want)
			}
		})
	}
}
