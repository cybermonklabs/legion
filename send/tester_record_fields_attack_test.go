package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

var testerPrivateFields = []string{"tester private record", "tester-priv-cap", "notifications.team.tester-priv-topic"}

func testerPrivateRecord(target, principal string, projects []string, lastSeen int64) session.KnownSession {
	return session.KnownSession{
		SessionID: target, Title: testerPrivateFields[0], Capabilities: []string{testerPrivateFields[1]},
		Topics: []string{testerPrivateFields[2]}, LastSeen: lastSeen,
		Principal: principal, PrincipalRecorded: true, Scope: session.NewKnownScope(principal, projects),
	}
}

func testerPutEntry(t *testing.T, rig *privateRig, target string, entry session.SessionEntry) {
	t.Helper()
	encoded, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	kv, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put(target, encoded); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the session copy to hold the entry of "+target, func() bool {
		held, _ := rig.deps.sessions.Lookup(target)
		return held.UpdatedAt == entry.UpdatedAt && held.Title == entry.Title
	})
}

// testerLeaks reads every route as token and answers which of the private record's fields each shows.
func testerLeaks(t *testing.T, rig *privateRig, token, reader, target string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, read := range testerReads(target) {
		got := rig.call(t, read.method, token, read.path, read.body)
		body := got.Body.String()
		var shown []string
		for _, field := range testerPrivateFields {
			if strings.Contains(body, field) {
				shown = append(shown, field)
			}
		}
		t.Logf("%s %s %s -> %d, shows %v: %s", reader, read.method, read.path, got.Code, shown, body)
		if len(shown) > 0 {
			out[read.method+" "+read.path] = shown
		}
	}
	return out
}

// The reviewer's finding 2 at 03d37dcb: a session's known-session record holds a registration's
// title, capabilities and topics under scope PRIV, and a newer entry under PUB stands, past the gone
// horizon, with the session's plugin answering its probe. The newer entry decides that the session is
// visible to a token without PRIV, but the answers are built from the record: that token must read
// none of the record's fields. Control: the same record under scope PUB is shown on some route (the
// fields are findable there).
func TestTesterAttackANewerPublicEntryShowsAReaderWithoutPRIVNothingOfAnOlderPrivateRecord(t *testing.T) {
	t.Parallel()
	for _, scope := range []string{"PRIV", "PUB"} {
		name := "record_" + scope
		if scope == "PUB" {
			name += "_control"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			target := "ses_tester_newer_entry_" + strings.ToLower(scope)
			rig, token := newSnapshotRig(t, false)
			startSessionStandIn(t, rig.url, target, answerDone)
			rig.harness.sessionClock.Advance(9*time.Second + 17*time.Millisecond)
			now := rig.harness.sessionClock.Now().UnixMilli()
			putSnapshotRecord(t, rig, testerPrivateRecord(target, "named:"+scope+":owner@example.com", []string{scope}, now-(10*time.Minute).Milliseconds()))
			testerPutEntry(t, rig, target, session.SessionEntry{SelfSubscribed: true, Title: "tester public entry", UpdatedAt: now, Projects: []string{"PUB"}, BrokerToken: true, CredentialAt: now})
			rig.harness.sessionClock.Advance(session.GoneHorizon + time.Minute)
			if _, state := rig.deps.sessions.Lookup(target); state != session.Gone {
				t.Fatalf("the entry of %s reads %s, want gone and held", target, state)
			}
			leaks := testerLeaks(t, rig, token, "token_without_PRIV", target)
			switch {
			case scope == "PRIV" && len(leaks) > 0:
				t.Errorf("a token without PRIV reads the PRIV record's fields through a newer PUB entry: %v", leaks)
			case scope == "PUB" && len(leaks) == 0:
				t.Errorf("control: no route showed the PUB record's fields to the token without PRIV")
			}
		})
	}
}

// The reviewer's finding 1 at 03d37dcb: a live registration under PUB, whose known-session record
// still holds another registration's title, capabilities and topics under scope PRIV (the state a
// record write that could not land leaves), stops cleanly. The stop copies PUB's scope onto the
// record. A token without PRIV must then read none of the PRIV fields. Control: with the record its
// own registration wrote, the token without PRIV reads the PUB registration's title.
func TestTesterAttackACleanStopDoesNotWidenARecordHoldingAnotherRegistrationsPrivateFields(t *testing.T) {
	t.Parallel()
	for _, overwrite := range []bool{true, false} {
		name := "record_holds_PRIV_fields"
		if !overwrite {
			name = "control_record_of_the_PUB_registration"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			target := "ses_tester_stop_widen"
			if !overwrite {
				target += "_control"
			}
			rig, token := newSnapshotRig(t, false)
			startSessionStandIn(t, rig.url, target, answerDone)
			rig.harness.sessionClock.Advance(7*time.Second + 13*time.Millisecond)
			registered := rig.namedToken(target, "PUB")
			title := "tester public registration"
			subscribe := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"title":%q,"capabilities":["tester-pub-cap"],"topics":["notifications.team.tester-pub-topic"],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, target, title)
			requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/subscribe", subscribe), http.StatusOK, "the registration of "+target)
			var own session.KnownSession
			testwait.Eventually(t, "the registration's known-session record", func() bool {
				var found bool
				own, found = rig.deps.known.Get(target)
				return found && own.PrincipalRecorded
			})
			if overwrite {
				rig.harness.sessionClock.Advance(time.Second)
				putSnapshotRecord(t, rig, testerPrivateRecord(target, own.Principal, []string{"PRIV"}, rig.harness.sessionClock.Now().Add(-time.Minute).UnixMilli()))
			}
			rig.harness.sessionClock.Advance(5*time.Second + 31*time.Millisecond)
			stop := rig.call(t, http.MethodDelete, registered, "/v1/sessions/"+target, "")
			t.Logf("the clean stop answered %d %s", stop.Code, stop.Body.String())
			testwait.Eventually(t, "the entry of "+target+" to go", func() bool {
				entry, _ := rig.deps.sessions.Lookup(target)
				return entry.UpdatedAt == 0
			})
			after, found := rig.deps.known.Get(target)
			t.Logf("record before the stop: principal %q; after: found %t title %q scope %v recorded %t", own.Principal, found, after.Title, after.ScopeProjects(), after.ScopeRecorded())
			leaks := testerLeaks(t, rig, token, "token_without_PRIV", target)
			if overwrite && len(leaks) > 0 {
				t.Errorf("after the clean stop a token without PRIV reads the PRIV fields the record held: %v", leaks)
			}
			if !overwrite {
				shown := false
				for _, read := range testerReads(target) {
					shown = shown || strings.Contains(rig.call(t, read.method, token, read.path, read.body).Body.String(), title)
				}
				if !shown {
					t.Errorf("control: no route showed the stopped PUB registration's title %q to the token without PRIV", title)
				}
			}
		})
	}
}

// The reviewer's finding 4 at 03d37dcb, a regression against main: a registration under PRIV follows a
// team topic T, and the session's known-session record (older, scope PUB) names T too. The PRIV
// registration unsubscribes T. The session no longer follows T, so a publish on T must not count it
// as a recipient. Control: with the record its own registration wrote, the unsubscribe leaves no count.
// Before the unsubscribe both count the session once.
func TestTesterAttackAnUnsubscribeThatTheGuardKeepsOffTheRecordStillEndsTheCount(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.tester-counted"
	for _, overwrite := range []bool{true, false} {
		name := "record_PUB_names_T"
		if !overwrite {
			name = "control_record_of_the_PRIV_registration"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			target := "ses_tester_counted"
			if !overwrite {
				target += "_control"
			}
			rig, _ := newSnapshotRig(t, false)
			startSessionStandIn(t, rig.url, target, answerDone)
			rig.harness.sessionClock.Advance(7*time.Second + 13*time.Millisecond)
			registered := rig.namedToken(target, "PRIV")
			subscribe := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"title":"tester counted","capabilities":["steer"],"topics":[%q,"notifications.team.tester-other"],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, target, topic)
			requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/subscribe", subscribe), http.StatusOK, "the registration of "+target)
			var own session.KnownSession
			testwait.Eventually(t, "the registration's known-session record", func() bool {
				var found bool
				own, found = rig.deps.known.Get(target)
				return found && own.PrincipalRecorded
			})
			if overwrite {
				old := publicSnapshot(target, rig.harness.sessionClock.Now().Add(-20*time.Minute).UnixMilli())
				old.Principal, old.Topics, old.Scope = own.Principal, []string{topic}, session.NewKnownScope(own.Principal, []string{"PUB"})
				putSnapshotRecord(t, rig, old)
			}
			count := func() (int, int) {
				recipients, connected := recipientCounts(t.Context(), rig.deps, topic, privIntruder, rig.deps.client.PublishTakesJetStream(t.Context(), topic))
				if recipients == nil {
					t.Fatalf("a publish on %s counts no recipients at all: the topic is not on a stream here", topic)
				}
				c := 0
				if connected != nil {
					c = *connected
				}
				return *recipients, c
			}
			beforeR, beforeC := count()
			rig.harness.sessionClock.Advance(3*time.Second + 29*time.Millisecond)
			requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, topic)), http.StatusOK, "the unsubscribe of "+target)
			after, _ := rig.deps.known.Get(target)
			afterR, afterC := count()
			t.Logf("%s: before the unsubscribe %d recipients (%d connected); after %d (%d connected); the record names %v", name, beforeR, beforeC, afterR, afterC, after.Topics)
			if beforeR != 1 {
				t.Fatalf("before the unsubscribe a publish on %s counts %d recipients, want 1 (the session)", topic, beforeR)
			}
			if afterR != 0 || afterC != 0 {
				t.Errorf("after the session unsubscribed %s a publish on it still counts %d recipients, %d connected; want 0", topic, afterR, afterC)
			}
		})
	}
}
