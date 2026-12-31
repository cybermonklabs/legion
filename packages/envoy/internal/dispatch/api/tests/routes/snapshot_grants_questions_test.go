//go:build testhooks

package routes_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
			hook := &apitest.AfterTheViewerRead{}
			rig := &testserver.PrivateDocumentRig{PrivateProjectRig: testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})}
			apitest.SeedSnapshotReader(t, rig.Database)
			handbook := rig.Place(t, apitest.PrivateTestProject)
			mapPath := "/api/v1/references/questions?kind=artifact&id=" + handbook.Document
			ask := testwait.Until(t, "the settlement that opens the ask of "+apitest.PrivateTestProject+"'s handbook", func() (string, bool) {
				read := rig.AsPerson(t, http.MethodGet, mapPath, nil)
				apitest.RequireTaken(t, "read "+mapPath, read, http.StatusOK)
				for _, question := range apitest.DecodeBody[displaymodel.ReferenceQuestions](t, read).Questions {
					if question.BlockID == apitest.HandbookQuestion && question.Ask != "" {
						return question.Ask, true
					}
				}
				return "", false
			})
			testserver.AwaitSettled(t, rig.Database, handbook.Document)
			written := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/artifacts/"+handbook.Document+"/comments",
				map[string]any{"body": "A note on the handbook."}, apitest.BrokerTestPerson)
			apitest.RequireTaken(t, "comment on "+apitest.PrivateTestProject+"'s handbook", written, http.StatusCreated)
			path := route.path(apitest.DecodeBody[model.Comment](t, written).ID)
			testserver.AwaitBackgroundWrites(t, rig.Served)

			hook.Act = func() { apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject) }
			hook.Armed.Store(true)
			response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
			if !hook.Ran.Load() {
				t.Fatalf("%s as %s read nothing of what its caller sees, so nothing was taken from it: %d %s",
					path, apitest.SnapshotReader, response.Code, response.Body.String())
			}
			for _, secret := range []string{handbook.Document, apitest.HandbookQuestion, ask, apitest.PrivateTestProject} {
				if strings.Contains(response.Body.String(), secret) {
					t.Errorf("%s as %s, who lost %s before the map's snapshot, names %q of its handbook: %d %s",
						path, apitest.SnapshotReader, apitest.PrivateTestProject, secret, response.Code, response.Body.String())
				}
			}
			never := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
			if never.Code != http.StatusNotFound || !strings.Contains(never.Body.String(), "NOT_FOUND") {
				t.Fatalf("control: %s as %s, who reads no %s now: %d %s, want 404 NOT_FOUND, a source on no document",
					path, apitest.SnapshotReader, apitest.PrivateTestProject, never.Code, never.Body.String())
			}
			if response.Code != never.Code || response.Body.String() != never.Body.String() {
				t.Errorf("%s as %s, who lost %s before the map's snapshot: %d %s, want %d %s, what a reader who never read it is answered",
					path, apitest.SnapshotReader, apitest.PrivateTestProject, response.Code, response.Body.String(), never.Code, never.Body.String())
			}
			owner := rig.AsPerson(t, http.MethodGet, path, nil)
			if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), ask) || !strings.Contains(owner.Body.String(), apitest.HandbookQuestion) {
				t.Fatalf("control: %s as %s, who reads %s: %d %s, want the handbook's question %s and its ask %s",
					path, apitest.BrokerTestPerson, apitest.PrivateTestProject, owner.Code, owner.Body.String(), apitest.HandbookQuestion, ask)
			}
			requireTwoViewerReads(t, rig.Served, hook, path+" as "+apitest.BrokerTestPerson, func() int {
				return rig.AsPerson(t, http.MethodGet, path, nil).Code
			})
		})
	}
}
