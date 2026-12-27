//go:build storeaudit

package storesites

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/storeaudit"
	register "github.com/sjawhar/envoy/internal/storesites"
)

func TestRecordedFoldedObjectLinkKeepsIndependentObligations(t *testing.T) {
	const root = "github.com/sjawhar/envoy/internal/lint/storesites/testdata/objectfolded"
	fixture := loadGeneratedFixture(t, "runner")
	for _, row := range []struct {
		name, function, run, open, get string
	}{
		{"legacy", "ReadLegacy", "FoldedLegacy", "(github.com/nats-io/nats.go.ObjectStoreManager).ObjectStore", "(github.com/nats-io/nats.go.ObjectStore).GetBytes"},
		{"modern", "ReadModern", "FoldedModern", "(github.com/nats-io/nats.go/jetstream.ObjectStoreManager).ObjectStore", "(github.com/nats-io/nats.go/jetstream.ObjectStore).GetBytes"},
	} {
		t.Run(row.name, func(t *testing.T) {
			records := fixture.Run(t, "objectfolded/"+row.run).Records
			objectSubjects(t, records, "$JS.API.STREAM.INFO.OBJ_A", "$JS.API.STREAM.MSG.GET.OBJ_A", "$JS.API.STREAM.MSG.GET.OBJ_A")
			open := register.SiteKey{Package: root, Function: row.function, Call: row.open, Store: "OBJ_A"}
			receiver := register.SiteKey{Package: root, Function: row.function, Call: row.get, Store: "OBJ_A"}
			link := receiver
			link.Ordinal = 1
			objectKeys(t, fixture, records, open, receiver, link)
			objectKeys(t, fixture, []storeaudit.Record{records[0], records[2]}, open, link)
			objectKeys(t, fixture, records[:2], open, receiver)
			incomplete := objectWithoutFrames(t, records[2], func(frame storeaudit.Frame) bool {
				return !strings.HasPrefix(frame.Function, root+".")
			})
			objectRefused(t, fixture, incomplete)
		})
	}
}

func TestGeneratedRepeatedObjectCallsKeepRequestIdentity(t *testing.T) {
	const root = "github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/objectrepeated"
	const legacy = "(github.com/nats-io/nats.go.ObjectStore).GetBytes"
	fixture := loadGeneratedFixture(t, "runner")
	for _, row := range []struct {
		name, function, call, receiver, link string
	}{
		{"RepeatedLegacy", "legacy", legacy, "OBJ_A", "OBJ_B"},
		{"RepeatedModern", "modern", "(github.com/nats-io/nats.go/jetstream.ObjectStore).GetBytes", "OBJ_A", "OBJ_B"},
		{"RepeatedSameLine", "ambiguous", "(github.com/nats-io/nats.go.ObjectStore).GetFile", "OBJ_A", "OBJ_B"},
	} {
		t.Run(row.name, func(t *testing.T) {
			records := fixture.Run(t, "objectrepeated/"+row.name).Records
			objectSubjects(t, records, "$JS.API.STREAM.MSG.GET.OBJ_A", "$JS.API.STREAM.INFO.OBJ_B", "$JS.API.STREAM.MSG.GET.OBJ_B",
				"$JS.API.STREAM.MSG.GET.OBJ_A", "$JS.API.STREAM.INFO.OBJ_B", "$JS.API.STREAM.MSG.GET.OBJ_B")
			key := func(store string, ordinal int) register.SiteKey {
				return register.SiteKey{Package: root, Function: row.function, Call: row.call, Store: store, Ordinal: ordinal}
			}
			firstReceiver, firstLink := key(row.receiver, 0), key(row.link, 1)
			secondReceiver, secondLink := key(row.receiver, 2), key(row.link, 3)
			objectKeys(t, fixture, records, firstReceiver, firstLink, secondReceiver, secondLink)
			objectKeys(t, fixture, records[:3], firstReceiver, firstLink)
			objectKeys(t, fixture, records[:4], firstReceiver, firstLink, secondReceiver)
			objectKeys(t, fixture, []storeaudit.Record{records[0], records[3], records[4], records[5]}, firstReceiver, secondReceiver, secondLink)
			objectKeys(t, fixture, records[3:], secondReceiver, secondLink)
			if row.name == "RepeatedSameLine" {
				substituted := objectCopy(t, records[0])
				substituted.Evidence = records[3].Evidence
				objectRefused(t, fixture, substituted)
				withheld := objectCopy(t, records[0])
				withheld.Evidence.Applications = nil
				objectRefused(t, fixture, withheld)
			}
		})
	}
	t.Run("known independent calls", func(t *testing.T) {
		records := fixture.Run(t, "objectrepeated/RepeatedKnown").Records
		objectSubjects(t, records, "$JS.API.STREAM.INFO.OBJ_source", "$JS.API.STREAM.MSG.GET.OBJ_source", "$JS.API.STREAM.INFO.OBJ_target", "$JS.API.STREAM.MSG.GET.OBJ_target",
			"$JS.API.STREAM.MSG.GET.OBJ_source", "$JS.API.STREAM.INFO.OBJ_target", "$JS.API.STREAM.MSG.GET.OBJ_target")
		key := func(store string, ordinal int) register.SiteKey {
			return register.SiteKey{Package: root, Function: "known", Call: legacy, Store: store, Ordinal: ordinal}
		}
		open := register.SiteKey{Package: root, Function: "known", Call: "(github.com/nats-io/nats.go.ObjectStoreManager).ObjectStore", Store: "OBJ_source"}
		firstReceiver, firstLink := key("OBJ_source", 0), key("OBJ_target", 0)
		secondReceiver, secondLink := key("OBJ_source", 1), key("OBJ_target", 1)
		objectKeys(t, fixture, records, open, firstReceiver, firstLink, secondReceiver, secondLink)
		objectKeys(t, fixture, records[:4], open, firstReceiver, firstLink)
		objectKeys(t, fixture, records[:5], open, firstReceiver, firstLink, secondReceiver)
		objectKeys(t, fixture, []storeaudit.Record{records[0], records[1], records[4], records[5], records[6]}, open, firstReceiver, secondReceiver, secondLink)
	})
	t.Run("one saved call run twice", func(t *testing.T) {
		records := fixture.Run(t, "objectrepeated/Aliases").Records
		objectSubjects(t, records, "$JS.API.STREAM.INFO.S", "$JS.API.STREAM.INFO.S")
		key := register.SiteKey{Package: root, Function: "aliases", Call: streamInfo, Store: "S"}
		objectKeys(t, fixture, records, key)
		objectKeys(t, fixture, records[:1], key)
		objectKeys(t, fixture, records[1:], key)
		incomplete := records[0]
		incomplete.Evidence = nil
		objectRefused(t, fixture, incomplete)
	})
}

// TestASavedCallDeferredIntoAPanicKeepsItsOrigin runs a saved interface method while its function
// panics: its wrapper recovers the panic and raises it again around the method.
func TestASavedCallDeferredIntoAPanicKeepsItsOrigin(t *testing.T) {
	const root = "github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/language"
	fixture := loadGeneratedFixture(t, "runner")
	records := fixture.Run(t, "language/panicking-saved").Records
	objectSubjects(t, records, "$JS.API.STREAM.INFO.S")
	objectKeys(t, fixture, records, register.SiteKey{Package: root, Function: "panickingSaved", Call: streamInfo, Store: "S"})
	for _, kind := range []register.ApplicationKind{register.ApplicationValue, register.ApplicationDefer} {
		t.Run(string(kind)+" origin withheld", func(t *testing.T) {
			changed := objectCopy(t, records[0])
			var withheld uint64
			for _, a := range changed.Evidence.Applications {
				if slices.ContainsFunc(fixture.Map.Origins, func(o register.GeneratedOrigin) bool { return o.ID == a.Origin && o.Kind == kind }) {
					withheld = a.ID
				}
			}
			if withheld == 0 {
				t.Fatalf("the request ran no %s origin: %+v", kind, changed.Evidence.Applications)
			}
			objectRefused(t, fixture, objectWithout(changed, withheld))
		})
	}
}
