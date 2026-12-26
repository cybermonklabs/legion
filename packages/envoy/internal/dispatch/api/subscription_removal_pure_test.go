package api

import (
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A removal record's change id is fixed by the record alone: one vector, the record of event 42
// created at 2026-12-21T12:00:00.123456Z, gives the same 32 lowercase hexadecimal characters on
// every call, the form catch-up's codec checks, and another id or another creation time gives
// another change id.
func TestARemovalRecordsChangeIdIsFixed(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, time.December, 21, 12, 0, 0, 123456000, time.UTC)
	const want = "b65cf94f17df15ad87d0364f89686d08"
	if got := removalChangeID(42, created); got != want {
		t.Fatalf("removalChangeID(42, %s) = %q, want %q", created.Format(time.RFC3339Nano), got, want)
	}
	if got := removalChangeID(42, created.In(time.FixedZone("east", 3600))); got != want {
		t.Fatalf("the change id of the same instant in another zone = %q, want %q", got, want)
	}
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(want) {
		t.Fatalf("change id %q is not 32 lowercase hexadecimal characters", want)
	}
	for name, other := range map[string]string{
		"another event id":      removalChangeID(43, created),
		"another creation time": removalChangeID(42, created.Add(time.Microsecond)),
	} {
		if other == want {
			t.Errorf("%s gives the same change id %q", name, other)
		}
	}
}

// The asker catch-up is told comes from the record's stored actor, never a live credential: a
// person a credential proved (a person at a browser, or a credential holding the person scope,
// with or without the session they acted beside) asks as that person, and the path's session asks
// as itself only where its own broker-issued credential proved it. A session named in a body that
// no credential proved, another session, a person no credential proved and an actor of no kind
// prove no asker.
func TestTheRemovalMapsItsStoredActorToCatchUpsAsker(t *testing.T) {
	t.Parallel()
	const session = "planner"
	for _, row := range []struct {
		name   string
		stored model.Actor
		want   Asker
		asks   bool
	}{
		{"a person at a browser", model.Actor{Kind: "user", ID: "alice", Proven: true}, Asker{Kind: AskerPerson, ID: "alice"}, true},
		{"a person-scoped token beside the session", model.Actor{Kind: "user", ID: "alice", Proven: true,
			Act: &model.ActorAct{Session: session}}, Asker{Kind: AskerPerson, ID: "alice"}, true},
		{"the session's own broker-issued token", model.Actor{Kind: "session", ID: session, Proven: true}, Asker{Kind: AskerSession, ID: session}, true},
		{"a session named in a body", model.Actor{Kind: "session", ID: session}, Asker{}, false},
		{"another session's own token", model.Actor{Kind: "session", ID: "watcher", Proven: true}, Asker{}, false},
		{"a person no credential proved", model.Actor{Kind: "user", ID: "alice"}, Asker{}, false},
		{"no actor", model.Actor{}, Asker{}, false},
	} {
		got, asks := askerOf(row.stored, session)
		if asks != row.asks || got != row.want {
			t.Errorf("%s: askerOf = %+v, %t; want %+v, %t", row.name, got, asks, row.want, row.asks)
		}
	}
	if AskerPerson.Wire() != "person" || AskerSession.Wire() != "session" {
		t.Errorf("the askers' wire spellings are %q and %q, want person and session", AskerPerson.Wire(), AskerSession.Wire())
	}
}

// Each transfer read routes a removal by one table: no key and aborted go on, a missing bucket goes
// on until Dispatch has sighted the bucket and answers transfer_bucket after, as a bucket made again
// does; a read that failed, a permission refusal among them, and a transfer in progress answer
// transfer; activated skips the legacy part.
func TestTheTransferRouteTableRoutesEachRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		read transferRead
		want transferRoute
	}{
		{"no key", transferRead{State: TransferAbsent}, routeNoTransfer},
		{"aborted", transferRead{State: TransferAborted}, routeNoTransfer},
		{"prepared", transferRead{State: TransferPrepared}, routeTransfer},
		{"committed", transferRead{State: TransferCommitted}, routeTransfer},
		{"open", transferRead{State: TransferOpen}, routeTransfer},
		{"activated", transferRead{State: TransferActivated}, routeActivated},
		{"unreadable", transferRead{Err: ErrTransferUnreadable}, routeTransfer},
		{"no bucket before a sighting", transferRead{State: TransferNoBucket}, routeNoTransfer},
		{"no bucket after a sighting", transferRead{State: TransferNoBucket, Sighted: true}, routeTransferBucket},
		{"a bucket made again after a sighting", transferRead{State: TransferAbsent, Sighted: true, BucketChanged: true}, routeTransferBucket},
		{"no key under the sighted bucket", transferRead{State: TransferAbsent, Sighted: true}, routeNoTransfer},
		{"a refused bucket read", transferRead{State: TransferAbsent, Sighted: true, Err: errors.New("permission denied")}, routeTransfer},
	} {
		if got := routeTransferRead(row.read); got != row.want {
			t.Errorf("%s: routeTransferRead(%+v) = %d, want %d", row.name, row.read, got, row.want)
		}
	}
}
