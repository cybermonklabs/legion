package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A question map holds its document to the grants of the snapshot it reads the map in, through
// GET /api/v1/references/questions and the source filter of GET /api/v2/asks alike: the reader
// loses PRIV between the sight gate's read of what it sees and that snapshot, and a comment on
// PRIV's handbook, whose map names the handbook's question block, answers the reader exactly what
// it answers once the reader never read PRIV, the 404 of a source on no document, and nothing of
// the handbook, its question or its ask. The owner, who still reads PRIV, reads the map through
// the same request: the control that the map is one the answer would show. The owner's request
// reads what its caller sees twice, the gate's read and the snapshot's, and no third time.
func TestAQuestionMapHoldsItsDocumentToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name string
		path func(comment string) string
	}{
		{"GET /api/v1/references/questions", func(comment string) string {
			return "/api/v1/references/questions?kind=comment&id=" + comment
		}},
		{"GET /api/v2/asks?source=", func(comment string) string { return "/api/v2/asks?source=comment:" + comment }},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			hook := &afterTheViewerRead{}
			rig := &privateDocumentRig{privateProjectRig: newPrivateProjectRig(t, testServerOptions{tracer: hook})}
			seedSnapshotReader(t, rig.database)
			handbook := rig.place(t, privateTestProject)
			mapPath := "/api/v1/references/questions?kind=artifact&id=" + handbook.document
			ask := testwait.Until(t, "the settlement that opens the ask of "+privateTestProject+"'s handbook", func() (string, bool) {
				read := rig.asPerson(t, http.MethodGet, mapPath, nil)
				requireTaken(t, "read "+mapPath, read, http.StatusOK)
				for _, question := range decodeBody[displaymodel.ReferenceQuestions](t, read).Questions {
					if question.BlockID == handbookQuestion && question.Ask != "" {
						return question.Ask, true
					}
				}
				return "", false
			})
			awaitSettled(t, rig.database, handbook.document)
			written := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+handbook.document+"/comments",
				map[string]any{"body": "A note on the handbook."}, brokerTestPerson)
			requireTaken(t, "comment on "+privateTestProject+"'s handbook", written, http.StatusCreated)
			path := route.path(decodeBody[model.Comment](t, written).ID)
			awaitBackgroundWrites(t, rig.served)

			hook.act = func() { takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject) }
			hook.armed.Store(true)
			response := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), snapshotReader))
			if !hook.ran.Load() {
				t.Fatalf("%s as %s read nothing of what its caller sees, so nothing was taken from it: %d %s",
					path, snapshotReader, response.Code, response.Body.String())
			}
			for _, secret := range []string{handbook.document, handbookQuestion, ask, privateTestProject} {
				if strings.Contains(response.Body.String(), secret) {
					t.Errorf("%s as %s, who lost %s before the map's snapshot, names %q of its handbook: %d %s",
						path, snapshotReader, privateTestProject, secret, response.Code, response.Body.String())
				}
			}
			never := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), snapshotReader))
			if never.Code != http.StatusNotFound || !strings.Contains(never.Body.String(), "NOT_FOUND") {
				t.Fatalf("control: %s as %s, who reads no %s now: %d %s, want 404 NOT_FOUND, a source on no document",
					path, snapshotReader, privateTestProject, never.Code, never.Body.String())
			}
			if response.Code != never.Code || response.Body.String() != never.Body.String() {
				t.Errorf("%s as %s, who lost %s before the map's snapshot: %d %s, want %d %s, what a reader who never read it is answered",
					path, snapshotReader, privateTestProject, response.Code, response.Body.String(), never.Code, never.Body.String())
			}
			owner := rig.asPerson(t, http.MethodGet, path, nil)
			if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), ask) || !strings.Contains(owner.Body.String(), handbookQuestion) {
				t.Fatalf("control: %s as %s, who reads %s: %d %s, want the handbook's question %s and its ask %s",
					path, brokerTestPerson, privateTestProject, owner.Code, owner.Body.String(), handbookQuestion, ask)
			}
			requireTwoViewerReads(t, rig.served, hook, path+" as "+brokerTestPerson, func() int {
				return rig.asPerson(t, http.MethodGet, path, nil).Code
			})
		})
	}
}
