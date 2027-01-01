//go:build testhooks

package graph_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAReferenceTargetIsHeldToItsRecordsProjectNotItsKey(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	testserver.AwaitSettled(t, rig.Database, rig.Private.Document, rig.Public.Document)
	const privateWords, publicWords = "PRIVATECOMMENTWORDS", "PUBLICCOMMENTWORDS"
	privateComment, publicComment := uuid.NewString(), uuid.NewString()
	insert := `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`
	apitest.SeedExec(t, rig.Database, "a comment of the private project's issue", insert, privateComment, rig.Private.Issue, apitest.IdPrefixAuthor, privateWords)
	apitest.SeedExec(t, rig.Database, "a comment of the public project's issue", insert, publicComment, rig.Public.Issue, apitest.IdPrefixAuthor, publicWords)
	crossPrivate := "dispatch://" + rig.Public.Issue + "/comment/" + privateComment
	crossPublic := "dispatch://" + rig.Private.Issue + "/comment/" + publicComment
	query := url.Values{"ref": {crossPrivate, crossPublic}}.Encode()
	callers := append(rig.DeniedCallers(t), rig.CredentialCallers(t)...)
	for _, path := range []string{"/api/v1/reference-targets", "/api/v2/reference-targets"} {
		owner := rig.Answer(apitest.ShortIDOwner, http.MethodGet, path+"?"+query, "", "")
		apitest.RequireTaken(t, "GET "+path+", "+apitest.ShortIDOwner.Name, owner, http.StatusOK)
		read := apitest.ReferenceTargetMembers(t, owner)
		if len(read) != 2 || read[0].Gone || !strings.Contains(read[0].Name, privateWords) || read[1].Gone || !strings.Contains(read[1].Name, publicWords) {
			t.Errorf("GET %s, %s: %s, want both comments answered with their words under the keys that are not theirs", path, apitest.ShortIDOwner.Name, owner.Body.String())
		}
		for _, caller := range callers {
			answer := rig.Answer(caller, http.MethodGet, path+"?"+query, "", "")
			if caller.Anonymous {
				apitest.RequireRefused(t, answer, http.StatusUnauthorized, apicode.NoIdentity.Name())
				continue
			}
			apitest.RequireTaken(t, "GET "+path+", "+caller.Name, answer, http.StatusOK)
			got := apitest.ReferenceTargetMembers(t, answer)
			if len(got) != 2 {
				t.Errorf("GET %s, %s: %d members for 2 references: %s", path, caller.Name, len(got), answer.Body.String())
				continue
			}
			if hidden := got[0]; hidden.Ref != crossPrivate || hidden.Kind != "comment" || apitest.CarriedBeyondGone(t, hidden) != "" {
				t.Errorf("GET %s, %s: the private comment under the public issue's key is answered %+v, want only its reference, kind comment and gone",
					path, caller.Name, hidden)
			}
			if shown := got[1]; shown.Gone || !strings.Contains(shown.Name, publicWords) {
				t.Errorf("GET %s, %s: the public comment under the private issue's key is answered %+v, want its words", path, caller.Name, shown)
			}
		}
	}
}
