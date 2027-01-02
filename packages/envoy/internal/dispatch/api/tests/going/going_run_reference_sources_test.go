//go:build testhooks

package going_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestAnAnswerMadeFromTheLinksOfABlockIsWithheldOnceWhatHoldsThemIsLost(t *testing.T) {
	t.Parallel()
	for _, loss := range []string{"the document is deleted", "the reader loses its project", "the linking comment is deleted"} {
		t.Run(loss, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			ferry := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			testserver.CreateTestIssue(t, w.Alice, "VAULT", "Vault work")
			spec := apitest.CreateSpecIssue(t, w.Alice, "VAULT", "The harbour code is "+apitest.HarbourCode+".\n")
			var block string
			for _, id := range testserver.BlockIDsByText(t, w.Alice, spec.PrimaryArtifactID) {
				block = "dispatch://" + spec.Key + "/spec#b-" + text.EncodeBlockID(id)
			}
			if block == "" {
				t.Fatal("the spec holds no block")
			}
			written := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues/"+ferry+"/comments", map[string]any{"body": "The code is in " + block + "."}, "")
			apitest.RequireCommandStatus(t, "write the comment that links to the block", written, http.StatusCreated)
			comment := apitest.DecodeBody[struct{ ID string }](t, written).ID

			run := w.Claimed(t, w.Bob, "what is the harbour code")
			run.Reads(t, "/api/v2/references?"+url.Values{"to": {block}}.Encode(), comment)
			run.Finishes(t, "The harbour code is "+apitest.HarbourCode+".")
			if reply := barRunReply(t, w.Bob, run.RunField.ID); !strings.Contains(reply, apitest.HarbourCode) {
				t.Fatalf("before any loss the answer reads %q", reply)
			}

			switch loss {
			case "the document is deleted":
				apitest.MarkDeleted(t, w.Db, spec.PrimaryArtifactID, 1)
			case "the reader loses its project":
				w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
				requireRunNotFoundWithout(t, "once "+loss+", the reader reads the run", readRunAs(t, w.Bob, run.RunField.ID)(""), apitest.HarbourCode, "VAULT", spec.Key)
				return
			case "the linking comment is deleted":
				apitest.RequireCommandStatus(t, "delete the comment", apitest.DispatchRequest(t, w.Alice, http.MethodDelete, "/api/v1/comments/"+comment, nil, ""), http.StatusOK)
			}
			if reply := barRunReply(t, w.Bob, run.RunField.ID); strings.Contains(reply, apitest.HarbourCode) {
				t.Errorf("once %s, the answer made from the block's links reads %q", loss, reply)
			}
		})
	}
}
