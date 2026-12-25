package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func testerNoCapabilities(t *testing.T, body, capability string) string {
	t.Helper()
	field := fmt.Sprintf(`"capabilities":[%q],`, capability)
	if !strings.Contains(body, field) {
		t.Fatalf("setup: the registration body %s holds no %s", body, field)
	}
	return strings.Replace(body, field, "", 1)
}

// The reviewer's omitted-capabilities skip at #12513's c9e37145, through the routes: a registration
// that sends no capabilities, then a second registration of the same title and scope, also with no
// capabilities, adding T, whose record write is held after its row and entry are written, then the
// session's unsubscribe of T. T must not land. Control: no unsubscribe, where T lands. A third row
// first runs one interest change (an unsubscribe of a topic the session never followed), which
// writes the entry's capabilities once, and then the same order: the head skips there, as the
// same-registration case main shares does, and the row reports what lands.
func TestTesterAttackAnOmittedCapabilitiesRegistrationDoesNotSkipTheUnsubscribeBeforeAHeldOne(t *testing.T) {
	t.Parallel()
	const keep, topic, never = "notifications.team.tester-nocaps-keep", "notifications.team.tester-nocaps-t", "notifications.team.tester-nocaps-never"
	const title, capability = "tester no-capabilities title", "tester-nocaps-unused"
	for _, tc := range []struct {
		name                string
		unsubscribe, primed bool
	}{
		{"omitted_capabilities_unsubscribe_T", true, false},
		{"control_omitted_capabilities_no_unsubscribe", false, false},
		{"observe_capabilities_written_once_then_unsubscribe_T", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target := "ses_tester_nocaps_" + strings.ReplaceAll(tc.name, "_", "")
			rig, _ := newSnapshotRig(t, false)
			startSessionStandIn(t, rig.url, target, answerDone)
			rig.harness.sessionClock.Advance(7*time.Second + 13*time.Millisecond)
			token := testerPersonToken(rig, target, "priv", "PRIV")
			requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", testerNoCapabilities(t, testerRegistration(target, title, capability, keep), capability)), http.StatusOK, "the first registration of "+target)
			first, _ := testerStoredRecord(t, rig, target)
			if tc.primed {
				primed := rig.call(t, http.MethodPost, token, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, never))
				primedRecord, _ := testerStoredRecord(t, rig, target)
				t.Logf("%s: the priming unsubscribe answered %d; the record's capabilities %#v", tc.name, primed.Code, primedRecord.Capabilities)
			}
			release, registered := testerHeldRegistration(t, rig, token, target, testerNoCapabilities(t, testerRegistration(target, title, capability, keep, topic), capability))
			var unsubscribeCode int
			var late chan int
			if tc.unsubscribe {
				unsubscribeCode, late = testerDuringHold(func() int {
					return rig.call(t, http.MethodPost, token, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, topic)).Code
				})
			}
			close(release)
			code := <-registered
			if late != nil {
				unsubscribeCode = <-late
			}
			record, found := testerStoredRecord(t, rig, target)
			t.Logf("OBSERVE %s: first record capabilities %#v topics %v; the unsubscribe answered %d; the held registration answered %d; the record reads found %t capabilities %#v topics %v",
				tc.name, first.Capabilities, first.Topics, unsubscribeCode, code, found, record.Capabilities, record.Topics)
			switch {
			case tc.primed:
			case tc.unsubscribe && found && slices.Contains(record.Topics, topic):
				t.Errorf("after the release the record ends with %s, which the session unsubscribed (answered %d) while the registration's write was held: %v", topic, unsubscribeCode, record.Topics)
			case !tc.unsubscribe && (code != http.StatusOK || !found || !slices.Contains(record.Topics, topic)):
				t.Errorf("control: with no unsubscribe the held registration answered %d and the record reads found %t topics %v; want 200 and T", code, found, record.Topics)
			}
		})
	}
}

// The reviewer's item 4 at #12513's c9e37145 (the PR's second "not proven" item): a registration with
// no topics, so the record's topic list is empty, then a second registration of the same title,
// capabilities and scope adding T, held after its row and entry are written, then the session's
// DELETE /v1/interests/<session>, which deletes the row, so the interest change carries no topics.
// The rows report whether T lands. A variant makes the row undecodable during the hold before the
// delete. The rows that assert: a record that holds a topic, where the delete must keep T out, and
// no delete, where T lands.
func TestTesterObserveADeleteDuringAHeldSameRegistrationOverAnEmptyRecord(t *testing.T) {
	t.Parallel()
	const keep, topic = "notifications.team.tester-empty-keep", "notifications.team.tester-empty-t"
	const title, capability = "tester empty-record title", "tester-empty-cap"
	for _, tc := range []struct {
		name                     string
		firstTopics              []string
		deleted, undecodable     bool
		assertOut, assertLanding bool
		quiet                    bool
	}{
		{"empty_record_delete_during_hold", nil, true, false, false, false, false},
		{"empty_record_undecodable_row_delete_during_hold", nil, true, true, false, false, false},
		{"control_record_with_a_topic_delete_during_hold", []string{keep}, true, false, true, false, false},
		{"control_empty_record_no_delete", nil, false, false, false, true, false},
		{"not_self_subscribed_empty_record_delete_during_hold", nil, true, false, false, false, true},
		{"not_self_subscribed_empty_record_undecodable_row_delete_during_hold", nil, true, true, false, false, true},
		{"control_not_self_subscribed_empty_record_no_delete", nil, false, false, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target := "ses_tester_empty_" + strings.ReplaceAll(strings.ReplaceAll(tc.name, "_", ""), "notselfsubscribed", "quiet")
			rig, _ := newSnapshotRig(t, false)
			startSessionStandIn(t, rig.url, target, answerDone)
			rig.harness.sessionClock.Advance(7*time.Second + 13*time.Millisecond)
			token := testerPersonToken(rig, target, "priv", "PRIV")
			body := func(topics ...string) string {
				registration := testerRegistration(target, title, capability, topics...)
				if tc.quiet {
					registration = strings.Replace(registration, `"self_subscribed":true`, `"self_subscribed":false`, 1)
				}
				return registration
			}
			requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", body(tc.firstTopics...)), http.StatusOK, "the first registration of "+target)
			first, _ := testerStoredRecord(t, rig, target)
			kvRecord, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := kvRecord.Get(target)
			if err != nil {
				t.Fatal(err)
			}
			release, registered := testerHeldRegistration(t, rig, token, target, body(append(slices.Clone(tc.firstTopics), topic)...))
			if tc.undecodable {
				rows, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := rows.Put(target, []byte(`{"session_id":`)); err != nil {
					t.Fatalf("make the row undecodable: %v", err)
				}
			}
			var deleteCode int
			var late chan int
			if tc.deleted {
				deleteCode, late = testerDuringHold(func() int {
					return rig.call(t, http.MethodDelete, token, "/v1/interests/"+target, "").Code
				})
			}
			close(release)
			code := <-registered
			if late != nil {
				deleteCode = <-late
			}
			row := rig.call(t, http.MethodGet, token, "/v1/interests/"+target, "")
			record, found := testerStoredRecord(t, rig, target)
			t.Logf("OBSERVE %s: the first record stored %s; the delete answered %d; the held registration answered %d; the row reads %d %s; the record reads found %t topics %#v",
				tc.name, raw.Value(), deleteCode, code, row.Code, strings.TrimSpace(row.Body.String()), found, record.Topics)
			t.Logf("OBSERVE %s: T landed %t", tc.name, found && slices.Contains(record.Topics, topic))
			_ = first
			switch {
			case tc.assertOut && found && slices.Contains(record.Topics, topic):
				t.Errorf("after the release the record holds %s, which the session's delete (answered %d) removed: %v", topic, deleteCode, record.Topics)
			case tc.assertLanding && (code != http.StatusOK || !found || !slices.Contains(record.Topics, topic)):
				t.Errorf("control: with no delete the held registration answered %d and the record reads found %t topics %v; want 200 and T", code, found, record.Topics)
			}
		})
	}
}

// testerSmallPayloadGateRig is newGateRig over newCopiesRig's listener on a server whose max
// payload is recordTestMaxPayload, so a session with recordTestTopicCount long topics has a chunked
// known-session record.
func testerSmallPayloadGateRig(t *testing.T) *gateRig {
	t.Helper()
	_, url := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", recordTestMaxPayload), []string{"-js"}, true)
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	sessionClock := &stateClock{}
	consumers := newSessionConsumerRigAt(t, client, url, sessionClock.Now, session.WithSessionTTL(2*session.GoneHorizon))
	listenerClock := &copiesClock{}
	consumers.deps.delivery.now = listenerClock.Now
	consumers.harness.config.now = listenerClock.Now
	consumers.deps.confirmed = newConfirmedRecord(t)
	holdRouteBounds(consumers.deps)
	consumers.deps.known = openKnownSessionsOn(t, client.Conn, time.Now)
	consumers.deps.delivery.known = consumers.deps.known
	consumers.harness.config.known = consumers.deps.known
	holdRigDeliveryBounds(t, consumers)
	relays, err := startSessionRelays(consumers.deps.consumers, *consumers.deps.delivery, nil)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { relays.stop(testwait.Context(t)) })
	relays.pauseFirst, relays.pauseMax, relays.receiptWait = relayPauseFirst, relayPauseMax, relayReceiptWait
	relays.clock = newRelayBounds()
	relays.setOwned(true)
	rig := &copiesRig{
		relayRig:      &relayRig{sessionConsumerRig: consumers, relays: relays, url: url},
		ctx:           testwait.Context(t),
		sessionClock:  sessionClock,
		listenerClock: listenerClock,
	}
	rig.deps.dispatchPrincipal = testDispatchPrincipal
	broker := ciphertokentest.NewStubBroker(t)
	accountFile := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(accountFile, []byte("listener-account-token\n"), 0o600); err != nil {
		t.Fatalf("write the listener's own account token: %v", err)
	}
	tokens := newBrokerTokens(listenerBrokerConfig{BrokerURL: broker.Server.URL, AccountTokenFile: accountFile, Origin: listenerBrokerOrigin})
	if err := tokens.open(testwait.Context(t), rig.harness.client.Conn, 1); err != nil {
		t.Fatalf("open the spent-proof bucket: %v", err)
	}
	return &gateRig{
		copiesRig: rig,
		front:     apiAuth(listenerAPIAuth{brokers: tokens, logger: rig.harness.config.logger}, rig.mux),
		broker:    broker,
		caller:    ciphertokentest.NewCaller(t),
	}
}

// The reviewer's item 1 at #12513's c9e37145, through the listener: a replaced session registers as a
// person with long topics past the server's max payload, so its record (principal recorded) is
// chunked; a chunk is deleted; the session unsubscribes one topic, which rewrites the record; then
// the session holds a role, gets an unread direct message and an unread role message, and stops; a
// claimant of the same person claims a role naming it. The handover must stand: the claimant
// receives the unread message, the role's kept lane holds the role message, and the claim warns of
// nothing. Control: no chunk deleted.
func TestTesterAttackAHandoverOfASessionWhoseDamagedRecordAnUnsubscribeRewroteStands(t *testing.T) {
	t.Parallel()
	for _, damaged := range []bool{true, false} {
		name := "a_chunk_of_the_replaced_record_deleted"
		if !damaged {
			name = "control_the_replaced_record_whole"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testerSmallPayloadGateRig(t)
			token := rig.personToken(gateReplaced, gatePerson)
			standIn := startCopiesStandIn(t, rig.url, gateReplaced, copiesHolderAnswer)
			wide := wideTopics(recordTestTopicCount, recordTestLongToken, "unused")
			wide = wide[:len(wide)-1]
			body, err := json.Marshal(map[string]any{
				"session_id": gateReplaced, "self_subscribed": true, "title": "a repaired session", "topics": wide,
				"delivery": map[string]any{"consumer": true, "epoch": "epoch-" + gateReplaced},
			})
			if err != nil {
				t.Fatal(err)
			}
			requireStatus(t, rig.postOn(t, token, "/v1/interests/subscribe", string(body)), http.StatusOK, "the wide registration of "+gateReplaced)
			kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the replaced session's record", func() bool {
				_, err := kv.Get(gateReplaced)
				return err == nil
			})
			layout := kvchunktest.HeadLayout(t, kv, gateReplaced)
			if layout.Chunks < 2 {
				t.Fatalf("UNKNOWN: the replaced session's record is in %d chunks; the attack needs a chunked record", layout.Chunks)
			}
			if damaged {
				if err := kv.Delete(layout.Keys()[layout.Chunks/2]); err != nil {
					t.Fatalf("delete a chunk: %v", err)
				}
			}
			requireStatus(t, rig.postOn(t, token, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, gateReplaced, wide[1])), http.StatusOK, "the unsubscribe of one topic")
			fresh := openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
			if record, found := fresh.Get(gateReplaced); found {
				t.Logf("OBSERVE %s: after the unsubscribe a fresh store reads principal %q recorded %t title %q, %d topics", name, record.Principal, record.PrincipalRecorded, record.Title, len(record.Topics))
			} else {
				t.Logf("OBSERVE %s: after the unsubscribe a fresh store reads no record", name)
			}
			grantRoleClaim(t, rig.mux, gateReplaced, gateHeldRole, "", false)
			read := rig.sendDirect(t, gateReplaced, "dispatch", copiesReadMark+"a message to "+gateReplaced+" it read")
			unread := rig.sendDirect(t, gateReplaced, "dispatch", "an unread message to "+gateReplaced)
			role := rig.publish(t, gateHeldRole, "", "an unread role message of "+gateHeldRole, gateReplaced)
			seqs := copiesSeqs(t, receiveFrames(t, standIn, 3), read, unread, role)
			awaitAckState(t, rig.consumers, gateReplaced, 2, seqs[read])
			rig.crash(t, gateReplaced, standIn)
			rig.sessionClock.advance(session.LiveWindow + 30*time.Second)
			warnings, received := rig.claimantReceives(t, rig.personToken(gateClaimant, gatePerson), nil)
			warning, warned := gateWarning(warnings)
			t.Logf("OBSERVE %s: the claim's warnings %q; the claimant received %v", name, warnings, received)
			if warned {
				t.Errorf("the claim naming %s warned %q; want the handover to stand, both registered as %s", gateReplaced, warning, gatePerson)
			}
			copiesRequireEach(t, received, gateClaimant, unread)
			copiesRequireNone(t, received, gateClaimant, read)
			if n := rig.keptCopiesOf(t, gateHeldRole, role); n != 1 {
				t.Errorf("role %s's kept lane holds %d copies of %s; want exactly one", gateHeldRole, n, role)
			}
		})
	}
}

// The PR's second "not proven" item through the routes, by the order a fresh reader proposed: a
// first registration; a held registration adding T with the session's DELETE /v1/interests during the
// hold, which leaves the record at "topics":[] and refuses the registration; then the same
// registration again, held, with a second DELETE during its hold, so the interest change meets a
// record with no topics and no row. The row reports whether T lands. Control: the second
// registration with no delete, where T lands.
func TestTesterObserveARegistrationAfterADeleteLeftTheRecordEmptyThenADeleteDuringItsHold(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.tester-again-t"
	const title, capability = "tester again title", "tester-again-cap"
	for _, deleted := range []bool{true, false} {
		name := "second_delete_during_the_hold"
		if !deleted {
			name = "control_no_second_delete"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			target := "ses_tester_again_" + strings.ReplaceAll(name, "_", "")
			rig, _ := newSnapshotRig(t, false)
			startSessionStandIn(t, rig.url, target, answerDone)
			rig.harness.sessionClock.Advance(7*time.Second + 13*time.Millisecond)
			token := testerPersonToken(rig, target, "priv", "PRIV")
			requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", testerRegistration(target, title, capability)), http.StatusOK, "the first registration of "+target)
			heldDelete := func(label string, del bool) (int, int) {
				release, registered := testerHeldRegistration(t, rig, token, target, testerRegistration(target, title, capability, topic))
				deleteCode := 0
				var late chan int
				if del {
					deleteCode, late = testerDuringHold(func() int {
						return rig.call(t, http.MethodDelete, token, "/v1/interests/"+target, "").Code
					})
				}
				close(release)
				code := <-registered
				if late != nil {
					deleteCode = <-late
				}
				record, found := testerStoredRecord(t, rig, target)
				t.Logf("OBSERVE %s %s: the delete answered %d; the held registration answered %d; the record reads found %t topics %#v", name, label, deleteCode, code, found, record.Topics)
				return deleteCode, code
			}
			heldDelete("first round", true)
			emptied, _ := testerStoredRecord(t, rig, target)
			deleteCode, code := heldDelete("second round", deleted)
			record, found := testerStoredRecord(t, rig, target)
			row := rig.call(t, http.MethodGet, token, "/v1/interests/"+target, "")
			t.Logf("OBSERVE %s: before the second round the record held topics %#v; after it the row reads %d %s and T landed %t", name, emptied.Topics, row.Code, strings.TrimSpace(row.Body.String()), found && slices.Contains(record.Topics, topic))
			if !deleted && (code != http.StatusOK || !found || !slices.Contains(record.Topics, topic)) {
				t.Errorf("control: with no second delete the held registration answered %d and the record reads found %t topics %v; want 200 and T", code, found, record.Topics)
			}
			_ = deleteCode
		})
	}
}
