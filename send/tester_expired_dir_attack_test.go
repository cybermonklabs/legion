package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The architect's item at #12513's 096ba577: a dir guess on the unresponsive list's stopped records,
// named by ids or listed from the gone set, gets 503 while the listener cannot read the list of
// private projects, whether or not anything matches, as the title guess does. Controls, with the
// list readable: the token naming PRIV finds the stopped session with no filter (the route reaches
// it), and the token without PRIV gets one answer for both dir guesses.
func TestTesterAttackADirGuessOnTheStoppedListsAnswers503WhileThePrivateListIsUnreadable(t *testing.T) {
	t.Parallel()
	const right, wrong = "tester-secret-dir", "no-such-dir-zzz"
	for _, kind := range []string{"stopped_record_named_by_ids", "stopped_registration_from_the_gone_set"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			var offset atomic.Int64
			rig := newPrivateRigWith(t, privateRigOptions{now: func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }})
			token := rig.namedToken(privIntruder, "INFRA")
			requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the guesser's registration")
			readerToken := rig.personToken("ses_tester_priv_reader", "INFRA", "PRIV")
			rig.makePrivate(t, "PRIV")
			target := "ses_tester_dir_stopped_" + strings.ReplaceAll(kind, "_", "")
			startSessionStandIn(t, rig.url, target, answerDone)
			rig.harness.sessionClock.Advance(7*time.Second + 11*time.Millisecond)
			path := func(filter, guess string) string {
				q := url.Values{"include": {"unresponsive"}}
				if filter != "" {
					q.Set(filter, guess)
				}
				if kind == "stopped_record_named_by_ids" {
					q.Set("ids", target)
				}
				return "/v1/sessions?" + q.Encode()
			}
			if kind == "stopped_record_named_by_ids" {
				record := testerPrivateRecord(target, "named:PRIV:owner@example.com", []string{"PRIV"}, rig.harness.sessionClock.Now().Add(-10*time.Minute).UnixMilli())
				putSnapshotRecord(t, rig, record)
			} else {
				registered := rig.namedToken(target, "PRIV")
				subscribe := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"dir":%q,"title":"tester dir stopped","topics":["notifications.team.tester-guess"],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, target, "/home/"+right)
				requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/subscribe", subscribe), http.StatusOK, "the registration of "+target)
				rig.harness.sessionClock.Advance(3*time.Second + 7*time.Millisecond)
				stop := rig.call(t, http.MethodDelete, registered, "/v1/sessions/"+target, "")
				t.Logf("the clean stop answered %d %s", stop.Code, stop.Body.String())
				testwait.Eventually(t, "the entry of "+target+" to go", func() bool {
					entry, _ := rig.deps.sessions.Lookup(target)
					return entry.UpdatedAt == 0
				})
			}
			found := rig.call(t, http.MethodGet, readerToken, path("", ""), "")
			t.Logf("control, token naming PRIV, list readable, no filter: %d %s", found.Code, found.Body.String())
			if found.Code != http.StatusOK || !strings.Contains(found.Body.String(), target) {
				t.Fatalf("control: the token naming PRIV did not find %s on the unresponsive list", target)
			}
			if filtered := rig.call(t, http.MethodGet, readerToken, path("dir", right), ""); strings.Contains(filtered.Body.String(), target) {
				t.Errorf("with the list readable and a dir filter the unresponsive list still shows the record-built row of %s: %d %s", target, filtered.Code, filtered.Body.String())
			}
			readableRight := rig.call(t, http.MethodGet, token, path("dir", right), "")
			readableWrong := rig.call(t, http.MethodGet, token, path("dir", wrong), "")
			if readableRight.Code != readableWrong.Code || readableRight.Body.String() != readableWrong.Body.String() {
				t.Errorf("control: with the list readable the token without PRIV got right %d %s against wrong %d %s", readableRight.Code, readableRight.Body.String(), readableWrong.Code, readableWrong.Body.String())
			}
			offset.Store(int64(privateProjectsStale + time.Minute))
			blindRight := rig.call(t, http.MethodGet, token, path("dir", right), "")
			blindWrong := rig.call(t, http.MethodGet, token, path("dir", wrong), "")
			t.Logf("list unreadable, token without PRIV: right %d %s; wrong %d %s", blindRight.Code, blindRight.Body.String(), blindWrong.Code, blindWrong.Body.String())
			if blindRight.Code != blindWrong.Code {
				t.Errorf("while the list is unreadable a dir guess answers %d when it matches and %d when it does not", blindRight.Code, blindWrong.Code)
			}
			if blindRight.Code != http.StatusServiceUnavailable || blindWrong.Code != http.StatusServiceUnavailable {
				t.Errorf("while the list is unreadable a dir guess on the stopped list answers %d and %d, want 503 for both", blindRight.Code, blindWrong.Code)
			}
		})
	}
}

// The architect's and the reviewer's item at #12513's 096ba577 and 691a4c3c: while a new
// registration's record write is held (the package's registration write fault blocks until
// released), an unsubscribe over the session's record past the retention brings no record back (its
// last_seen stays), and once released the held write gets its refusal: the record never names the
// topic the session unsubscribed. Control: the same over a record inside the retention, where the
// unsubscribe moves last_seen. If the unsubscribe cannot answer while the write is held, the run says
// so and checks only the record after the release.
func TestTesterAttackAnUnsubscribeOverARecordPastTheRetentionBringsItNotBack(t *testing.T) {
	t.Parallel()
	const keep, drop = "notifications.team.tester-keep", "notifications.team.tester-drop"
	for _, expired := range []bool{true, false} {
		name := "record_past_the_retention"
		if !expired {
			name = "control_record_inside_the_retention"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			target := "ses_tester_expired_" + strings.ReplaceAll(name, "_", "")
			rig, _ := newSnapshotRig(t, false)
			startSessionStandIn(t, rig.url, target, answerDone)
			rig.harness.sessionClock.Advance(7*time.Second + 13*time.Millisecond)
			registered := testerPersonToken(rig, target, "priv", "PRIV")
			age := time.Hour
			if expired {
				age = session.KnownSessionRetention + time.Hour
			}
			before := session.KnownSession{SessionID: target, Title: "tester aged record", Capabilities: []string{"tester-aged-cap"},
				Topics: []string{keep, drop}, LastSeen: time.Now().Add(-age).UnixMilli(),
				Principal: "person:outside@example.com", PrincipalRecorded: true, Scope: session.NewKnownScope("person:outside@example.com", []string{"PRIV"})}
			kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(before)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := kv.Put(target, encoded); err != nil {
				t.Fatal(err)
			}
			held, release := make(chan struct{}), make(chan struct{})
			var once atomic.Bool
			rig.deps.known.SetRegistrationWriteFault(func(_ context.Context, sessionID string) error {
				if sessionID == target && once.CompareAndSwap(false, true) {
					close(held)
					<-release
				}
				return nil
			})
			t.Cleanup(func() { rig.deps.known.SetRegistrationWriteFault(nil) })
			registered2 := make(chan int, 1)
			go func() {
				registered2 <- rig.call(t, http.MethodPost, registered, "/v1/interests/subscribe", testerRegistration(target, "tester new registration", "tester-new-cap", keep, drop)).Code
			}()
			select {
			case <-held:
			case <-time.After(20 * time.Second):
				close(release)
				t.Fatalf("setup: the registration's record write never reached its hold")
			}
			unsubscribed := make(chan int, 1)
			go func() {
				unsubscribed <- rig.call(t, http.MethodPost, registered, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, drop)).Code
			}()
			answeredWhileHeld := false
			select {
			case code := <-unsubscribed:
				answeredWhileHeld = true
				during, found := testerStoredRecord(t, rig, target)
				t.Logf("%s: the unsubscribe answered %d while the registration's write was held; the record reads found %t last_seen %d (before %d) topics %v", name, code, found, during.LastSeen, before.LastSeen, during.Topics)
				switch {
				case expired && found && during.LastSeen != before.LastSeen:
					t.Errorf("the unsubscribe moved a record past the retention from last_seen %d to %d while the new registration's write was held, bringing it back", before.LastSeen, during.LastSeen)
				case !expired && (!found || during.LastSeen == before.LastSeen):
					t.Errorf("control: the unsubscribe left the record inside the retention at last_seen %d (found %t)", during.LastSeen, found)
				}
			case <-time.After(3 * time.Second):
				t.Logf("%s: the unsubscribe had not answered 3 s into the held write", name)
			}
			close(release)
			heldCode := <-registered2
			t.Logf("%s: the registration whose write was held answered %d", name, heldCode)
			if answeredWhileHeld && heldCode == http.StatusOK {
				t.Errorf("the registration whose write was held behind an answered unsubscribe answered 200; want its refusal")
			}
			if !answeredWhileHeld {
				t.Logf("%s: the unsubscribe answered %d after the release", name, <-unsubscribed)
			}
			after, found := testerStoredRecord(t, rig, target)
			t.Logf("%s: after the release the record reads found %t title %q last_seen %d topics %v", name, found, after.Title, after.LastSeen, after.Topics)
			if found && slices.Contains(after.Topics, drop) {
				t.Errorf("after the release the record names %s, which the session unsubscribed (answered 200) while the registration's write was held: %v", drop, after.Topics)
			}
			if expired && found && after.Title == before.Title && after.LastSeen != before.LastSeen {
				t.Errorf("after the release the record past the retention moved its last_seen from %d to %d", before.LastSeen, after.LastSeen)
			}
		})
	}
}
