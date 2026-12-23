package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A question map holds its document to the grants of the snapshot it reads the map in. The
// reader loses PRIV just before the snapshot starts: after the sight gate's read for the v1
// route, or at BEGIN for the v2 ask list, which resolves the viewer only inside its snapshot.
// Neither route names the handbook, its question or its ask. The owner still reads both the
// question and the ask on the same path, with the exact number of viewer reads for that route.
func TestAQuestionMapHoldsItsDocumentToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name         string
		path         func(comment string) string
		snapshotOnly bool
	}{
		{"GET /api/v1/references/questions", func(comment string) string {
			return "/api/v1/references/questions?kind=comment&id=" + comment
		}, false},
		{"GET /api/v2/asks?source=", func(comment string) string { return "/api/v2/asks?source=comment:" + comment }, true},
		{"GET /api/v2/asks?source=<prefix>", func(comment string) string { return "/api/v2/asks?source=comment:" + comment[:13] }, true},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			hook := &afterTheViewerRead{beforeSnapshot: route.snapshotOnly}
			rig := &privateDocumentRig{privateProjectRig: newPrivateProjectRig(t, testServerOptions{tracer: hook})}
			seedSnapshotReader(t, rig.database)
			handbook := rig.place(t, privateTestProject)
			mapPath := "/api/v1/references/questions?kind=artifact&id=" + handbook.document
			ask := testwait.Until(t, "the settlement that opens the ask of "+privateTestProject+"'s handbook", func() (string, bool) {
				read := rig.asPerson(t, http.MethodGet, mapPath, nil)
				requireTaken(t, "read "+mapPath, read, http.StatusOK)
				for _, question := range decodeBody[referenceQuestions](t, read).Questions {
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
				t.Fatalf("%s as %s did not reach the revocation hook before the map's snapshot: %d %s",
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
			awaitBackgroundWrites(t, rig.served)
			before := hook.reads.Load()
			owner := rig.asPerson(t, http.MethodGet, path, nil)
			if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), ask) || !strings.Contains(owner.Body.String(), handbookQuestion) {
				t.Fatalf("control: %s as %s, who reads %s: %d %s, want the handbook's question %s and its ask %s",
					path, brokerTestPerson, privateTestProject, owner.Code, owner.Body.String(), handbookQuestion, ask)
			}
			if route.snapshotOnly {
				awaitBackgroundWrites(t, rig.served)
				if reads := hook.reads.Load() - before; reads != 1 {
					t.Errorf("%s as owner resolved its viewer %d times, want one snapshot read", path, reads)
				}
				return
			}
			requireTwoViewerReads(t, rig.served, hook, path+" as "+brokerTestPerson, func() int {
				return rig.asPerson(t, http.MethodGet, path, nil).Code
			})
		})
	}
}
