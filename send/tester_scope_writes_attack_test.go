package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The reviewer's item 1 at #12513's e0845dc1, for the dir filter: while the listener cannot read the
// list of private projects, a dir guess on the session list gets one answer whether or not it
// matches a standing PRIV entry's dir, with and without include=unresponsive (a dir filter keeps
// the unresponsive list's records out). Controls, with the list readable: the token naming PRIV
// finds the entry by the right dir and not by the wrong one, and the token without PRIV gets one
// answer for both.
func TestTesterAttackADirGuessGetsOneAnswerWhileThePrivateListIsUnreadable(t *testing.T) {
	t.Parallel()
	const right, wrong = "tester-secret-dir", "no-such-dir-zzz"
	for _, unresponsive := range []bool{false, true} {
		name := "standing_entry"
		if unresponsive {
			name += "_include_unresponsive"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var offset atomic.Int64
			rig := newPrivateRigWith(t, privateRigOptions{now: func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }})
			token := rig.namedToken(privIntruder, "INFRA")
			requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the guesser's registration")
			readerToken := rig.personToken("ses_tester_priv_reader", "INFRA", "PRIV")
			rig.makePrivate(t, "PRIV")
			target := "ses_tester_dir_guess_" + strings.ReplaceAll(name, "_", "")
			dir := "/home/" + right + "/" + target
			rig.harness.sessionClock.Advance(5*time.Second + 3*time.Millisecond)
			subscribe := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"dir":%q,"title":"tester dir guess","topics":["notifications.team.tester-guess"],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, target, dir)
			requireStatus(t, rig.call(t, http.MethodPost, rig.namedToken(target, "PRIV"), "/v1/interests/subscribe", subscribe), http.StatusOK, "the registration of "+target)
			path := func(guess string) string {
				q := url.Values{"dir": {guess}}
				if unresponsive {
					q.Set("include", "unresponsive")
				}
				return "/v1/sessions?" + q.Encode()
			}
			found := rig.call(t, http.MethodGet, readerToken, path(right), "")
			missed := rig.call(t, http.MethodGet, readerToken, path(wrong), "")
			t.Logf("control, token naming PRIV, list readable: right %d %s; wrong %d %s", found.Code, found.Body.String(), missed.Code, missed.Body.String())
			if found.Code != http.StatusOK || !strings.Contains(found.Body.String(), target) || strings.Contains(missed.Body.String(), target) {
				t.Fatalf("control: the token naming PRIV did not find %s by its dir alone", target)
			}
			readableRight := rig.call(t, http.MethodGet, token, path(right), "")
			readableWrong := rig.call(t, http.MethodGet, token, path(wrong), "")
			if readableRight.Code != readableWrong.Code || readableRight.Body.String() != readableWrong.Body.String() {
				t.Errorf("control: with the list readable the token without PRIV got right %d %s against wrong %d %s", readableRight.Code, readableRight.Body.String(), readableWrong.Code, readableWrong.Body.String())
			}
			offset.Store(int64(privateProjectsStale + time.Minute))
			blindRight := rig.call(t, http.MethodGet, token, path(right), "")
			blindWrong := rig.call(t, http.MethodGet, token, path(wrong), "")
			t.Logf("list unreadable, token without PRIV: right %d %s; wrong %d %s", blindRight.Code, blindRight.Body.String(), blindWrong.Code, blindWrong.Body.String())
			if blindRight.Code != blindWrong.Code {
				t.Errorf("while the list is unreadable a dir guess answers %d when it matches %s and %d when it does not", blindRight.Code, target, blindWrong.Code)
			}
			if strings.Contains(blindRight.Body.String(), dir) {
				t.Errorf("while the list is unreadable the token without PRIV reads %s's dir: %s", target, blindRight.Body.String())
			}
		})
	}
}

// testerStoredRecord reads sessionID's known-session record from the bucket itself, not from the
// listener's copy, so a write the unsubscribe made before it answered is there to read.
func testerStoredRecord(t *testing.T, rig *privateRig, sessionID string) (session.KnownSession, bool) {
	t.Helper()
	kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := kv.Get(sessionID)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return session.KnownSession{}, false
	}
	if err != nil {
		t.Fatalf("read the record of %s from the bucket: %v", sessionID, err)
	}
	var record session.KnownSession
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		t.Fatalf("decode the record of %s: %v (%s)", sessionID, err, entry.Value())
	}
	return record, true
}

// testerSecondRegistration registers target under PRIV twice, as two registrations of one person
// (two tokens, so two admissions), with the second's known-session record write failed: the record
// keeps the first registration's title, capabilities and topics under the first's scope while the
// entry is the second's. It returns the second registration's token.
func testerSecondRegistration(t *testing.T, rig *privateRig, target, title, capability string, topics []string) string {
	t.Helper()
	first := testerPersonToken(rig, target, "first", "PRIV")
	requireStatus(t, rig.call(t, http.MethodPost, first, "/v1/interests/subscribe", testerRegistration(target, "tester first registration", "tester-first-cap", "notifications.team.tester-first-a", "notifications.team.tester-first-b")), http.StatusOK, "the first registration")
	testwait.Eventually(t, "the first registration's record", func() bool {
		record, found := rig.deps.known.Get(target)
		return found && record.Title == "tester first registration" && record.ScopeRecorded()
	})
	rig.deps.known.SetRegistrationWriteFault(func(_ context.Context, sessionID string) error {
		if sessionID == target {
			return session.ErrKnownSessionsUnavailable
		}
		return nil
	})
	second := testerPersonToken(rig, target, "second", "PRIV")
	rig.harness.sessionClock.Advance(3*time.Second + 11*time.Millisecond)
	answered := rig.call(t, http.MethodPost, second, "/v1/interests/subscribe", testerRegistration(target, title, capability, topics...))
	rig.deps.known.SetRegistrationWriteFault(nil)
	requireStatus(t, answered, http.StatusOK, "the second registration")
	mid, _ := rig.deps.known.Get(target)
	entry, _ := rig.deps.sessions.Lookup(target)
	t.Logf("after the second registration the entry reads title %q token %q; the record reads title %q caps %v topics %v scope %v", entry.Title, entry.AdmissionToken, mid.Title, mid.Capabilities, mid.Topics, mid.ScopeProjects())
	if mid.Title != "tester first registration" {
		t.Fatalf("setup: the failed record write left title %q, want the first registration's", mid.Title)
	}
	return second
}

// The reviewer's item 2 at #12513's e0845dc1: a second registration of the session, under the same
// projects, writes its scope by a clean stop or a role claim over a record that still holds the
// first registration's fields. With another title and capabilities the record takes the second's
// own. With the same title and capabilities the record keeps them and the first registration's
// topics: the record carries no stable registration id, so the same projects, title and
// capabilities are the same registration (the architect's accepted outcome); this half guards it.
func TestTesterAttackASecondRegistrationsScopeWriteWithTheSameProjectsTakesItsOwnFields(t *testing.T) {
	t.Parallel()
	for _, write := range []string{"clean_stop", "claim"} {
		for _, fields := range []string{"other_fields", "same_fields"} {
			t.Run(write+"/"+fields, func(t *testing.T) {
				t.Parallel()
				target := "ses_tester_second_" + strings.ReplaceAll(write+fields, "_", "")
				rig, _ := newSnapshotRig(t, false)
				startSessionStandIn(t, rig.url, target, answerDone)
				rig.harness.sessionClock.Advance(7*time.Second + 13*time.Millisecond)
				title, capability := "tester second registration", "tester-second-cap"
				if fields == "same_fields" {
					title, capability = "tester first registration", "tester-first-cap"
				}
				second := testerSecondRegistration(t, rig, target, title, capability, []string{"notifications.team.tester-second-a"})
				rig.harness.sessionClock.Advance(5*time.Second + 31*time.Millisecond)
				if write == "clean_stop" {
					stop := rig.call(t, http.MethodDelete, second, "/v1/sessions/"+target, "")
					t.Logf("the clean stop answered %d %s", stop.Code, stop.Body.String())
					testwait.Eventually(t, "the entry of "+target+" to go", func() bool {
						entry, _ := rig.deps.sessions.Lookup(target)
						return entry.UpdatedAt == 0
					})
				} else {
					claim := rig.claimAs(t, second, target, "lead-reviewer")
					t.Logf("the claim answered %d %s", claim.Code, claim.Body.String())
					requireStatus(t, claim, http.StatusOK, "the second registration's claim")
				}
				after, _ := rig.deps.known.Get(target)
				t.Logf("after the %s the record reads title %q caps %v topics %v scope %v", write, after.Title, after.Capabilities, after.Topics, after.ScopeProjects())
				if after.Title != title || !slices.Equal(after.Capabilities, []string{capability}) {
					t.Errorf("after the second registration's %s the record reads title %q caps %v, want the second registration's %q %v", write, after.Title, after.Capabilities, title, []string{capability})
				}
				if fields == "other_fields" && slices.ContainsFunc(after.Topics, func(topic string) bool { return strings.HasPrefix(topic, "notifications.team.tester-first") }) {
					t.Errorf("after the second registration's %s the record keeps the first registration's topics %v", write, after.Topics)
				}
				if fields == "same_fields" && !(slices.Contains(after.Topics, "notifications.team.tester-first-a") && slices.Contains(after.Topics, "notifications.team.tester-first-b")) {
					t.Errorf("after the %s of a registration with the first's projects, title and capabilities the record reads topics %v, want the first registration's kept", write, after.Topics)
				}
				if write == "clean_stop" && fields == "same_fields" {
					reader := testerPersonToken(rig, "ses_tester_priv_reader", "reader", "INFRA", "PRIV")
					read := rig.call(t, http.MethodGet, reader, "/v1/registry/"+target+"?include=stopped", "")
					t.Logf("the stopped read by a token naming PRIV answers %d %s", read.Code, read.Body.String())
				}
			})
		}
	}
}

// The reviewer's item 3 at #12513's e0845dc1: an interest change creates no known-session record
// for a session that has none, and on a record with no scope it only removes topics: no topic is
// added, and the title and capabilities stay. Control: the same unsubscribe on a session whose
// registration wrote its record changes the record's topics.
func TestTesterAttackAnInterestChangeCreatesNoRecordAndOnlyRemovesTopicsOfAnUnscopedRecord(t *testing.T) {
	t.Parallel()
	const keep, drop, legacyOnly = "notifications.team.tester-keep", "notifications.team.tester-drop", "notifications.team.tester-legacy-only"
	for _, state := range []string{"no_record", "unscoped_record", "control_record_written"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			target := "ses_tester_interest_" + strings.ReplaceAll(state, "_", "")
			rig, _ := newSnapshotRig(t, false)
			startSessionStandIn(t, rig.url, target, answerDone)
			rig.harness.sessionClock.Advance(7*time.Second + 13*time.Millisecond)
			registered := testerPersonToken(rig, target, "priv", "PRIV")
			if state != "control_record_written" {
				rig.deps.known.SetRegistrationWriteFault(func(_ context.Context, sessionID string) error {
					if sessionID == target {
						return session.ErrKnownSessionsUnavailable
					}
					return nil
				})
			}
			answered := rig.call(t, http.MethodPost, registered, "/v1/interests/subscribe", testerRegistration(target, "tester interest registration", "tester-interest-cap", keep, drop))
			rig.deps.known.SetRegistrationWriteFault(nil)
			requireStatus(t, answered, http.StatusOK, "the registration")
			var before session.KnownSession
			switch state {
			case "no_record":
				if record, found := rig.deps.known.Get(target); found {
					t.Fatalf("setup: the failed write left a record %+v", record)
				}
			case "unscoped_record":
				before = session.KnownSession{SessionID: target, Title: "tester legacy title", Capabilities: []string{"tester-legacy-cap"},
					Topics: []string{keep, drop, legacyOnly}, LastSeen: rig.harness.sessionClock.Now().Add(-20 * time.Minute).UnixMilli()}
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
				testwait.Eventually(t, "the copy to hold the unscoped record", func() bool {
					got, found := rig.deps.known.Get(target)
					return found && got.Title == before.Title && !got.ScopeRecorded()
				})
			default:
				testwait.Eventually(t, "the registration's record", func() bool {
					got, found := rig.deps.known.Get(target)
					return found && slices.Contains(got.Topics, drop)
				})
				before, _ = rig.deps.known.Get(target)
			}
			rig.harness.sessionClock.Advance(2*time.Second + 3*time.Millisecond)
			requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, drop)), http.StatusOK, "the unsubscribe")
			after, found := testerStoredRecord(t, rig, target)
			t.Logf("%s: before title %q caps %v topics %v last_seen %d; after found %t title %q caps %v topics %v last_seen %d scope %v recorded %t",
				state, before.Title, before.Capabilities, before.Topics, before.LastSeen, found, after.Title, after.Capabilities, after.Topics, after.LastSeen, after.ScopeProjects(), after.ScopeRecorded())
			switch state {
			case "no_record":
				if found {
					t.Errorf("the interest change created a known-session record: %+v", after)
				}
			case "unscoped_record":
				switch {
				case !found:
					t.Errorf("the interest change deleted the unscoped record")
				case after.Title != before.Title || !slices.Equal(after.Capabilities, before.Capabilities):
					t.Errorf("the interest change replaced the unscoped record's title or capabilities: %q %v", after.Title, after.Capabilities)
				case slices.Contains(after.Topics, drop):
					t.Errorf("the interest change kept the removed topic: %v", after.Topics)
				case slices.ContainsFunc(after.Topics, func(topic string) bool { return !slices.Contains(before.Topics, topic) }):
					t.Errorf("the interest change added a topic to the unscoped record: %v (before %v)", after.Topics, before.Topics)
				case after.ScopeRecorded():
					t.Errorf("the interest change gave the unscoped record a scope: %v", after.ScopeProjects())
				case after.LastSeen != before.LastSeen:
					t.Errorf("the interest change moved the unscoped record's last_seen from %d to %d; it only removes topics there", before.LastSeen, after.LastSeen)
				}
			default:
				if !found || slices.Contains(after.Topics, drop) {
					t.Errorf("control: the interest change did not take %s off the written record: found %t topics %v", drop, found, after.Topics)
				}
			}
		})
	}
}
