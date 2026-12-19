package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestTheWritingRulesOfAPrivateProjectsDocumentAnswerAsAMissingOne: the rules computation runs the
// target's hidden-document rule (withinSeenDocument), so for a caller who does not read the private
// project - the unlisted person at a browser and by their personal token - the computation of a
// write that names that project's document answers as a document that does not exist, at /api/v1
// and /api/v2 of the computation. For a document named by its id (at /api/v1, and at /api/v2, whose
// existence check reads the document as the target does), the answer is the computation's answer
// for an id no document has: the status, every header and the body, once the missing id reads as
// the private one. For a document named by its issue's or its project's key and a slug, and for a
// slug the private issue or project holds no document under, the answer is the status and the body
// the target write itself gives that caller, which names none of the project's documents.
func TestTheWritingRulesOfAPrivateProjectsDocumentAnswerAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	const edit = `{"ops":[{"op":"replace","find":"The handbook","with":"The guide"}]}`
	const unknownSlug = "zz-no-such-document"
	asPrivate := missingPlace.as(rig.private, rig.private, "")
	unknown := rig.private
	unknown.issueSlug, unknown.documentSlug = unknownSlug, unknownSlug
	compared := 0
	for _, caller := range rig.deniedCallers(t) {
		if caller.anonymous {
			continue
		}
		for _, version := range []string{"/api/v1", "/api/v2"} {
			rules := func(path string) *httptest.ResponseRecorder {
				body, err := json.Marshal(map[string]any{"route": "POST " + path, "body": json.RawMessage(edit)})
				if err != nil {
					t.Fatal(err)
				}
				return rig.answer(caller, http.MethodPost, version+"/writing-rules", string(body), "")
			}
			for _, pattern := range []string{"/api/v1/artifacts/{id}/edits", "/api/v2/artifacts/{id}/edits"} {
				what := version + " rules of " + pattern + ", " + caller.name
				hidden := rules(rig.private.path(pattern))
				compared++
				if differences := answerDifferences(hidden, rules(missingPlace.path(pattern)), asPrivate); len(differences) != 0 {
					t.Errorf("%s: the private project's document %s", what, strings.Join(differences, "; "))
				}
				if hidden.Code == http.StatusOK {
					t.Errorf("%s: answered 200 %s, want the refusal of a document that does not exist", what, hidden.Body.String())
				}
			}
			for _, pattern := range []string{"/api/v1/issues/{key}/artifacts/{slug}/edits", "/api/v1/projects/{key}/artifacts/{slug}/edits"} {
				for _, place := range []documentPlace{rig.private, unknown} {
					path := place.path(pattern)
					what := version + " rules of POST " + path + ", " + caller.name
					hidden, target := rules(path), rig.answer(caller, http.MethodPost, path, edit, "")
					compared++
					if hidden.Code != target.Code || hidden.Body.String() != target.Body.String() {
						t.Errorf("%s: answered %d %s, and the write itself %d %s, want one answer",
							what, hidden.Code, strings.TrimSpace(hidden.Body.String()), target.Code, strings.TrimSpace(target.Body.String()))
					}
					if hidden.Code == http.StatusOK {
						t.Errorf("%s: answered 200 %s, want the refusal of a document that does not exist", what, hidden.Body.String())
					}
					for _, named := range []string{rig.private.issueSlug + " (", rig.private.documentSlug + " (", rig.private.document} {
						if strings.Contains(hidden.Body.String(), named) {
							t.Errorf("%s: the answer %s names the private project's document %q", what, hidden.Body.String(), named)
						}
					}
				}
			}
		}
	}
	if compared == 0 {
		t.Fatal("compared no rules computation of a private project's document")
	}
}
