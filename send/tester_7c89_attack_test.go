package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// testerLoseChunk stores target's known-session record as a chunked head whose one chunk is gone:
// a manifest, first, naming a generation no chunk carries, then the record's own fields, edited by edit.
func testerLoseChunk(t *testing.T, rig *privateRig, target string, edit func(map[string]any)) {
	t.Helper()
	kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	whole, err := kv.Get(target)
	if err != nil {
		t.Fatalf("read the record of %s: %v", target, err)
	}
	fields := map[string]any{}
	if err := json.Unmarshal(whole.Value(), &fields); err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		edit(fields)
	}
	rest, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	head := fmt.Sprintf(`{"chunked":{"generation":"TESTERLOSTTESTERLOSTTESTER","chunks":1,"bytes":%d,"sha256":%q},%s`, len(rest), strings.Repeat("0", 64), rest[1:])
	if _, err := kv.Put(target, []byte(head)); err != nil {
		t.Fatal(err)
	}
}

func testerNoPRIVReads(target string) []testerRead {
	return append(testerReads(target),
		testerRead{http.MethodGet, "/v1/sessions?include=unresponsive", ""},
		testerRead{http.MethodGet, "/v1/interests/" + target, ""},
	)
}

func testerShownTo(t *testing.T, rig *privateRig, token, target string, secrets []string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, read := range testerNoPRIVReads(target) {
		got := rig.call(t, read.method, token, read.path, read.body)
		var shown []string
		for _, secret := range secrets {
			if strings.Contains(got.Body.String(), secret) {
				shown = append(shown, secret)
			}
		}
		t.Logf("%s %s -> %d shows %v: %.600s", read.method, read.path, got.Code, shown, got.Body.String())
		if len(shown) > 0 {
			out[read.method+" "+read.path] = shown
		}
	}
	return out
}

// The reviewer's finding 1 at #12513's c9e37145, through the listener: a session registers under
// PRIV (its record recorded under its principal, its key stored); this listener's entry is then a
// PUB registration's (as a listener whose copy lags, or a registration through a listener whose
// known-session store was not open, leaves it); a chunk of the record is lost; the session
// unsubscribes one topic, so the interest change rewrites the record from the PUB entry; the entry is
// then gone. A token without PRIV must read none of the PRIV registration's topic, title or
// capability. Rows: the head recording the person's principal, and one recording an empty principal
// (a registration with no credential). Controls: the PRIV record whole (the rewrite keeps its
// scope), and a PUB registration's whole record, which the token reads, so the reads can show a
// record.
func TestTesterAttackAStalePUBEntryOverADamagedPRIVHeadShowsATokenWithoutPRIVNothingOfIt(t *testing.T) {
	t.Parallel()
	const privOnly, shared = "notifications.team.tester-stale-priv-only", "notifications.team.tester-stale-shared"
	const privTitle, privCap, pubTitle = "tester PRIV registration", "tester-priv-cap", "tester PUB registration"
	for _, row := range []struct {
		name           string
		priv, damaged  bool
		emptyPrincipal bool
	}{
		{"priv_head_damaged", true, true, false},
		{"priv_head_damaged_recording_an_empty_principal", true, true, true},
		{"control_priv_record_whole", true, false, false},
		{"control_pub_record_whole_is_shown", false, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			target := "ses_tester_stale_" + strings.ReplaceAll(row.name, "_", "")
			rig, intruder := newSnapshotRig(t, false)
			startSessionStandIn(t, rig.url, target, answerDone)
			rig.harness.sessionClock.Advance(7*time.Second + 13*time.Millisecond)
			pubToken := testerPersonToken(rig, target, "pub", "PUB")
			if row.priv {
				privToken := testerPersonToken(rig, target, "priv", "PRIV")
				requireStatus(t, rig.call(t, http.MethodPost, privToken, "/v1/interests/subscribe", testerRegistration(target, privTitle, privCap, privOnly, shared)), http.StatusOK, "the registration under PRIV")
				entry, _ := rig.deps.sessions.Lookup(target)
				entry.Projects, entry.Title, entry.Capabilities = []string{"PUB"}, pubTitle, []string{"tester-pub-cap"}
				entry.UpdatedAt++
				entry.CredentialAt = entry.UpdatedAt
				testerPutEntry(t, rig, target, entry)
			} else {
				requireStatus(t, rig.call(t, http.MethodPost, pubToken, "/v1/interests/subscribe", testerRegistration(target, pubTitle, "tester-pub-cap", privOnly, shared)), http.StatusOK, "the registration under PUB")
			}
			before, _ := testerStoredRecord(t, rig, target)
			t.Logf("%s: before the damage the record reads principal %q recorded %t scope projects %v", row.name, before.Principal, before.PrincipalRecorded, before.ScopeProjects())
			switch {
			case row.damaged && row.emptyPrincipal:
				testerLoseChunk(t, rig, target, func(fields map[string]any) {
					fields["principal"] = ""
					if scope, ok := fields["scope"].(map[string]any); ok {
						scope["principal"] = ""
					}
				})
			case row.damaged:
				testerLoseChunk(t, rig, target, nil)
			}
			requireStatus(t, rig.call(t, http.MethodPost, pubToken, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, shared)), http.StatusOK, "the unsubscribe through the PUB entry")
			record, found, err := rig.deps.known.Read(testwait.Context(t), target)
			t.Logf("OBSERVE %s: after the unsubscribe the leader's record found %t (%v): title %q principal %q recorded %t scope %v recorded %t key %q topics %v",
				row.name, found, err, record.Title, record.Principal, record.PrincipalRecorded, record.ScopeProjects(), record.ScopeRecorded(), record.KeyThumbprint, record.Topics)
			if row.damaged && record.Title != pubTitle {
				t.Fatalf("setup: the interest change did not read the head as damaged (the record keeps title %q, not the entry's %q)", record.Title, pubTitle)
			}
			testerDeleteEntry(t, rig, target)
			shown := testerShownTo(t, rig, intruder, target, []string{privOnly, privTitle, privCap, pubTitle})
			t.Logf("OBSERVE %s: a token without PRIV is shown %v", row.name, shown)
			if row.priv {
				for read, secrets := range shown {
					for _, secret := range secrets {
						if secret != pubTitle {
							t.Errorf("%s shows a token without PRIV %q of the PRIV registration", read, secret)
						}
					}
				}
				return
			}
			pubShown := false
			for _, secrets := range shown {
				pubShown = pubShown || slices.Contains(secrets, pubTitle)
			}
			if !pubShown {
				t.Errorf("control: no read shows a token without PRIV the PUB registration's title %q; the reads cannot show a record", pubTitle)
			}
		})
	}
}

// The PR's departure (a) at #12513's 7c891f37, through the listener: a PUB registration's record loses
// a chunk; an unsubscribe rewrites it, recording no scope, so once the entry is gone a token without
// PRIV is shown none of it; the next full registration, under OPEN, records its own request's scope
// (not the earlier entry's PUB) and the token is shown it again.
func TestTesterObserveAPublicDamagedRecordHiddenUntilTheNextRegistration(t *testing.T) {
	t.Parallel()
	const kept, removed = "notifications.team.tester-public-kept", "notifications.team.tester-public-removed"
	const pubTitle, nextTitle = "tester public registration", "tester next registration"
	target := "ses_tester_public_damaged"
	rig, intruder := newSnapshotRig(t, false)
	startSessionStandIn(t, rig.url, target, answerDone)
	rig.harness.sessionClock.Advance(7*time.Second + 13*time.Millisecond)
	pubToken := testerPersonToken(rig, target, "pub", "PUB")
	requireStatus(t, rig.call(t, http.MethodPost, pubToken, "/v1/interests/subscribe", testerRegistration(target, pubTitle, "tester-pub-cap", kept, removed)), http.StatusOK, "the registration under PUB")
	testerLoseChunk(t, rig, target, func(fields map[string]any) { fields["title"] = "tester forged head title" })
	requireStatus(t, rig.call(t, http.MethodPost, pubToken, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, removed)), http.StatusOK, "the unsubscribe")
	record, _, _ := rig.deps.known.Read(testwait.Context(t), target)
	t.Logf("OBSERVE rewritten: title %q principal %q recorded %t scope %v recorded %t", record.Title, record.Principal, record.PrincipalRecorded, record.ScopeProjects(), record.ScopeRecorded())
	if record.Title != pubTitle {
		t.Fatalf("setup: the interest change did not read the head as damaged (the record keeps title %q, not the entry's %q)", record.Title, pubTitle)
	}
	testerDeleteEntry(t, rig, target)
	hidden := testerShownTo(t, rig, intruder, target, []string{pubTitle, kept})
	t.Logf("OBSERVE rewritten, entry gone: a token without PRIV is shown %v", hidden)
	if len(hidden) > 0 {
		t.Errorf("the rewritten public record with no scope shows a token without PRIV %v; the departure holds it hidden until the next registration", hidden)
	}
	openToken := testerPersonToken(rig, target, "open", "OPEN")
	requireStatus(t, rig.call(t, http.MethodPost, openToken, "/v1/interests/subscribe", testerRegistration(target, nextTitle, "tester-open-cap", kept)), http.StatusOK, "the next registration under OPEN")
	next, _, _ := rig.deps.known.Read(testwait.Context(t), target)
	t.Logf("OBSERVE next: title %q principal %q recorded %t scope %v recorded %t", next.Title, next.Principal, next.PrincipalRecorded, next.ScopeProjects(), next.ScopeRecorded())
	if !next.ScopeRecorded() || !slices.Equal(next.ScopeProjects(), []string{"OPEN"}) {
		t.Errorf("the next registration's record reads scope %v recorded %t; want its own request's [OPEN] recorded", next.ScopeProjects(), next.ScopeRecorded())
	}
	testerDeleteEntry(t, rig, target)
	shownAgain := testerShownTo(t, rig, intruder, target, []string{nextTitle})
	if len(shownAgain) == 0 {
		t.Errorf("after the next registration and its entry gone, no read shows a token without PRIV the registration's title %q", nextTitle)
	}
}

// The reviewer's two-removal order at #12513's c9e37145, through the routes: a registration with
// only the agent subject; a registration adding T held after its row and entry writes; the session's
// unsubscribe of its agent subject during the hold, so the row holds only T; the release (the held
// registration must be refused); the registration again, held; DELETE /v1/interests during that hold,
// so there is no row; the release. The retry must not answer 200, and T must not land. Control: no
// DELETE, where the retry answers 200 and T lands.
func TestTesterAttackTwoRemovalsThroughTheRoutesLandNoDeletedTopic(t *testing.T) {
	t.Parallel()
	const topicT = "notifications.team.tester-routes-two-removals-t"
	const title, capability = "tester two removals title", "tester-two-removals-cap"
	for _, deleted := range []bool{true, false} {
		name := "unsubscribe_agent_then_delete"
		if !deleted {
			name = "control_unsubscribe_agent_and_no_delete"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			target := "ses_tester_routes_two_" + strings.ReplaceAll(name, "_", "")
			agent := "notifications.agent." + target
			rig, _ := newSnapshotRig(t, false)
			startSessionStandIn(t, rig.url, target, answerDone)
			rig.harness.sessionClock.Advance(7*time.Second + 13*time.Millisecond)
			token := testerPersonToken(rig, target, "pub", "PUB")
			requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", testerRegistration(target, title, capability)), http.StatusOK, "the first registration")
			first, _ := testerStoredRecord(t, rig, target)
			release, registered := testerHeldRegistration(t, rig, token, target, testerRegistration(target, title, capability, topicT))
			unsubscribeCode, late := testerDuringHold(func() int {
				return rig.call(t, http.MethodPost, token, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, agent)).Code
			})
			close(release)
			heldCode := <-registered
			if late != nil {
				unsubscribeCode = <-late
			}
			afterFirst, _ := testerStoredRecord(t, rig, target)
			t.Logf("OBSERVE %s: first record topics %#v; the unsubscribe of the agent subject answered %d; the held registration answered %d; the record's topics %#v", name, first.Topics, unsubscribeCode, heldCode, afterFirst.Topics)
			release, registered = testerHeldRegistration(t, rig, token, target, testerRegistration(target, title, capability, topicT))
			deleteCode := 0
			late = nil
			if deleted {
				deleteCode, late = testerDuringHold(func() int {
					return rig.call(t, http.MethodDelete, token, "/v1/interests/"+target, "").Code
				})
			}
			close(release)
			retryCode := <-registered
			if late != nil {
				deleteCode = <-late
			}
			record, found := testerStoredRecord(t, rig, target)
			row := rig.call(t, http.MethodGet, token, "/v1/interests/"+target, "")
			t.Logf("OBSERVE %s: the delete answered %d; the retry answered %d; the row reads %d %.300s; the record found %t topics %#v", name, deleteCode, retryCode, row.Code, row.Body.String(), found, record.Topics)
			switch {
			case deleted && (retryCode == http.StatusOK || (found && slices.Contains(record.Topics, topicT))):
				t.Errorf("after the unsubscribe and the delete the retry answered %d and the record follows %v; want the retry refused and no %s", retryCode, record.Topics, topicT)
			case !deleted && (retryCode != http.StatusOK || !found || !slices.Contains(record.Topics, topicT)):
				t.Errorf("control: with no delete the retry answered %d and the record follows %v; want 200 and %s", retryCode, record.Topics, topicT)
			}
		})
	}
}

// The deep review's order (A) at #12513's 7c891f37, through the routes: a registration of [A] (the
// row and record also hold the agent subject G); a registration adding T held after its row and
// entry writes; the session's unsubscribe of A during the hold; the release (refused); the
// registration again, held; the session's unsubscribe of T during that hold, so the row holds [G];
// the release. The retry must not answer 200, and T must not land in the record. Control: no
// unsubscribe of T, where the retry answers 200 and T lands.
func TestTesterAttackTwoPartialUnsubscribesThroughTheRoutesLandNoUnsubscribedTopic(t *testing.T) {
	t.Parallel()
	const topicA, topicT = "notifications.team.tester-routes-partial-a", "notifications.team.tester-routes-partial-t"
	const title, capability = "tester two partial title", "tester-two-partial-cap"
	for _, second := range []bool{true, false} {
		name := "unsubscribe_A_then_T"
		if !second {
			name = "control_unsubscribe_A_only"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			target := "ses_tester_routes_partial_" + strings.ReplaceAll(strings.ToLower(name), "_", "")
			rig, _ := newSnapshotRig(t, false)
			startSessionStandIn(t, rig.url, target, answerDone)
			rig.harness.sessionClock.Advance(7*time.Second + 13*time.Millisecond)
			token := testerPersonToken(rig, target, "pub", "PUB")
			unsubscribe := func(topic string) func() int {
				return func() int {
					return rig.call(t, http.MethodPost, token, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, topic)).Code
				}
			}
			requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", testerRegistration(target, title, capability, topicA)), http.StatusOK, "the first registration")
			first, _ := testerStoredRecord(t, rig, target)
			release, registered := testerHeldRegistration(t, rig, token, target, testerRegistration(target, title, capability, topicA, topicT))
			codeA, late := testerDuringHold(unsubscribe(topicA))
			close(release)
			heldCode := <-registered
			if late != nil {
				codeA = <-late
			}
			afterA, _ := testerStoredRecord(t, rig, target)
			t.Logf("OBSERVE %s: first record topics %#v; the unsubscribe of A answered %d; the held registration answered %d; the record's topics %#v", name, first.Topics, codeA, heldCode, afterA.Topics)
			release, registered = testerHeldRegistration(t, rig, token, target, testerRegistration(target, title, capability, topicT))
			codeT := 0
			late = nil
			if second {
				codeT, late = testerDuringHold(unsubscribe(topicT))
			}
			close(release)
			retryCode := <-registered
			if late != nil {
				codeT = <-late
			}
			record, found := testerStoredRecord(t, rig, target)
			row := rig.call(t, http.MethodGet, token, "/v1/interests/"+target, "")
			t.Logf("OBSERVE %s: the unsubscribe of T answered %d; the retry answered %d; the row reads %d %.300s; the record found %t topics %#v", name, codeT, retryCode, row.Code, row.Body.String(), found, record.Topics)
			switch {
			case second && (retryCode == http.StatusOK || (found && slices.Contains(record.Topics, topicT))):
				t.Errorf("after the unsubscribes of A and T the retry answered %d and the record follows %v; want the retry refused and no %s", retryCode, record.Topics, topicT)
			case !second && (retryCode != http.StatusOK || !found || !slices.Contains(record.Topics, topicT)):
				t.Errorf("control: with no unsubscribe of T the retry answered %d and the record follows %v; want 200 and %s", retryCode, record.Topics, topicT)
			}
		})
	}
}
