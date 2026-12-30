//go:build testhooks

package docs

import (
	"context"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// These readiness tests open a socket through newAdmissionServer or admission, which build under
// testhooks (newAdmissionServer stages a block in pmdoc's schema manifest through a test hook), so
// they build under testhooks with them.

// Comparing before retirement keeps the socket itself as the oracle for otherwise, without
// changing its refusal of a retired document.
func TestBlockReadinessAgreesWithSocketAdmission(t *testing.T) {
	// Not parallel: newAdmissionServer stages a block in pmdoc's schema manifest for the process.
	v, r := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	for _, test := range []struct {
		name     string
		query    url.Values
		future   bool
		closed   bool
		oldFleet bool
		writable bool
	}{
		{name: "admitted", query: page(v+1, r), writable: true},
		{name: "a page from before the manifest", query: page(v+1, -1), writable: true},
		{name: "an empty creatable", query: url.Values{"schema_version": {"999"}, "schema_creatable": {""}}},
		{name: "a page presenting no number", query: url.Values{"schema_version": {"two"}}},
		{name: "a process that predates the fleet columns", query: page(v+1, r), oldFleet: true},
		{name: "a document holding what the page cannot represent", query: page(v, r), future: true},
		{name: "a closed issue", query: page(v+1, r), closed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID, server := newAdmissionServer(t, test.future)
			_, blocks, err := service.TextWithBlocks(context.Background(), artifactID)
			if err != nil || len(blocks) == 0 {
				t.Fatalf("read the document's blocks: %v %v", blocks, err)
			}
			if test.closed {
				writeIssueClosed(t, service.store, "DOC-1", true)
			}
			if test.oldFleet {
				fleetProcess(t, service, 0, 0, 0)
			}
			answer := readBlockReadiness(t, service, artifactID, blocks[0].ID, test.query)
			connection := mustDialPage(t, server.URL, artifactID, test.query)
			authenticated := tokenWritable(t, connection, artifactID, test.query.Get("schema_version"))
			socket := probeWritable(t, connection, artifactID)
			_ = connection.Close()
			if socket != test.writable || authenticated != test.writable {
				t.Fatalf("socket=%t token=%t, want %t", socket, authenticated, test.writable)
			}
			want := "read_only"
			if test.writable {
				want = "writable"
			}
			requireAdmission(t, answer, want, "", "")
			retireCommitted(t, service.store, artifactID)
			retired := readBlockReadiness(t, service, artifactID, blocks[0].ID, test.query)
			requireAdmission(t, retired, "refused", "DOCUMENT_RETIRED", want)
		})
	}
}

func TestBlockReadinessDoesNotOfferWritesToReadOnlyPerson(t *testing.T) {
	service, artifactID, _ := newAdmissionServer(t, false)
	_, blocks, err := service.TextWithBlocks(context.Background(), artifactID)
	if err != nil || len(blocks) == 0 {
		t.Fatalf("read the document's blocks: %v %v", blocks, err)
	}
	query := page(pmdoc.SchemaVersion()+1, pmdoc.SchemaCreatable())
	caller := PersonCaller("alice")
	for _, want := range []string{"writable", "read_only"} {
		caller.ReadOnly = want == "read_only"
		got, err := service.BlockReadiness(context.Background(), caller, artifactID, blocks[0].ID, query.Get("schema_version"), new(query.Get("schema_creatable")))
		if err != nil {
			t.Fatal(err)
		}
		if string(got.Admission.State) != want {
			t.Fatalf("read-only caller %t: readiness = %q, want %q", caller.ReadOnly, got.Admission.State, want)
		}
	}
}

// The projection reads a cold document as the text read does and leaves nothing behind: no room,
// no preload for a socket's load, no socket admission. A writable answer grants nothing, so a
// socket opened after the fleet changes is decided afresh.
func TestBlockReadinessCreatesNoRoomPreloadOrGrant(t *testing.T) {
	t.Parallel()
	writer, artifactID := seedIndexedShipAsk(t, "ship")
	service := newTestServiceOn(t, writer.store)
	requireAdmission(t, currentReadiness(t, service, artifactID, "ship"), "writable", "", "")
	if rooms := service.srv.Rooms(); len(rooms) != 0 {
		t.Fatalf("readiness opened rooms %v", rooms)
	}
	service.preloads.Range(func(room, _ any) bool {
		t.Errorf("readiness offered a preload for %v", room)
		return true
	})
	service.schemaAdmissions.mu.Lock()
	admissions := len(service.schemaAdmissions.sockets)
	service.schemaAdmissions.mu.Unlock()
	if admissions != 0 {
		t.Fatalf("readiness recorded %d socket admissions", admissions)
	}
	fleetProcess(t, service, 0, 0, 0)
	server := newTestServer(t, service)
	query := page(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable())
	if socket, authenticated := admission(t, server.URL, artifactID, query, query.Get("schema_version")); socket || authenticated {
		t.Fatalf("a later socket took the earlier readiness as a grant: socket=%t token=%t", socket, authenticated)
	}
}
