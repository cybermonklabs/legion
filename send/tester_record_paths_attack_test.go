package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)


// testerPersonToken is a person token of session under its own name, so a second token of the same
// person and session names other projects without overwriting what the broker answers for the first.
func testerPersonToken(rig *privateRig, sessionID, name string, projects ...string) string {
	token := "tester-token-" + name + "-of-" + sessionID
	answer := sessionAnswer(sessionID, "outside@example.com", rig.caller.JKT())
	answer.Projects = projects
	rig.broker.Says(token, answer)
	return token
}

func testerRegistration(target, title, capability string, topics ...string) string {
	quoted := make([]string, len(topics))
	for i, topic := range topics {
		quoted[i] = fmt.Sprintf("%q", topic)
	}
	return fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"title":%q,"capabilities":[%q],"topics":[%s],"delivery":{"consumer":true,"epoch":"epoch-1"}}`,
		target, title, capability, strings.Join(quoted, ","))
}

func testerShows(t *testing.T, rig *privateRig, token, reader, target string, secrets []string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, read := range testerReads(target) {
		got := rig.call(t, read.method, token, read.path, read.body)
		body := got.Body.String()
		var shown []string
		for _, secret := range secrets {
			if strings.Contains(body, secret) {
				shown = append(shown, secret)
			}
		}
		t.Logf("%s %s %s -> %d, shows %v: %s", reader, read.method, read.path, got.Code, shown, body)
		if len(shown) > 0 {
			out[read.method+" "+read.path] = shown
		}
	}
	return out
}

// The reviewer's finding 3 at 03d37dcb: a session registered under PUB re-registers under PRIV (the
// same person, so the same principal). The full registration writes the interest row before the
// entry; while it waits there (the listener's own hook before the entry write), an unsubscribe of
// one PRIV topic reads the old PUB entry, passes covers under the PUB record, and writes the PRIV
// registration's remaining topic onto it. Once the entry is gone, a token without PRIV must read no
// topic of the PRIV registration. Control: the same unsubscribe after the registration completes.
// The token naming PRIV reading the PRIV topic on the live entry shows the topic is findable.
// Not parallel: it swaps the package's hook for its own session alone.
func TestTesterAttackAnOverlappingUnsubscribeWritesNoTopicOfANewerPrivateRegistrationOntoAPublicRecord(t *testing.T) {
	const keep, drop = "notifications.team.tester-priv-keep", "notifications.team.tester-priv-drop"
	for _, overlap := range []bool{true, false} {
		name := "unsubscribe_during_the_registration"
		if !overlap {
			name = "control_unsubscribe_after_the_registration"
		}
		t.Run(name, func(t *testing.T) {
			target := "ses_tester_overlap"
			if !overlap {
				target += "_control"
			}
			rig, token := newSnapshotRig(t, false)
			privToken := rig.personToken(privIntruder, "INFRA", "PRIV")
			startSessionStandIn(t, rig.url, target, answerDone)
			rig.harness.sessionClock.Advance(7*time.Second + 13*time.Millisecond)
			registered := testerPersonToken(rig, target, "pub", "PUB")
			requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/subscribe", testerRegistration(target, "tester pub registration", "tester-pub-cap", "notifications.team.tester-pub-topic")), http.StatusOK, "the PUB registration")
			testwait.Eventually(t, "the PUB registration's record", func() bool {
				record, found := rig.deps.known.Get(target)
				return found && record.ScopeRecorded() && strings.Join(record.ScopeProjects(), ",") == "PUB"
			})
			pub, _ := rig.deps.known.Get(target)
			registered = testerPersonToken(rig, target, "priv", "PRIV")
			rig.harness.sessionClock.Advance(3*time.Second + 29*time.Millisecond)
			arrived, release := make(chan struct{}), make(chan struct{})
			var once, released sync.Once
			previous := observeRegistrationBeforeEntryWrite
			observeRegistrationBeforeEntryWrite = func(ctx context.Context, sessionID string) {
				if sessionID != target || !overlap {
					return
				}
				once.Do(func() {
					close(arrived)
					select {
					case <-release:
					case <-ctx.Done():
					}
				})
			}
			t.Cleanup(func() {
				released.Do(func() { close(release) })
				observeRegistrationBeforeEntryWrite = previous
			})
			registeredCode := make(chan string, 1)
			go func() {
				got := rig.call(t, http.MethodPost, registered, "/v1/interests/subscribe", testerRegistration(target, "tester priv registration", "tester-priv-cap", keep, drop))
				registeredCode <- fmt.Sprintf("%d %s", got.Code, got.Body.String())
			}()
			unsubscribe := fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, drop)
			unsubscribed := make(chan string, 1)
			if overlap {
				select {
				case <-arrived:
				case <-time.After(30 * time.Second):
					t.Fatal("the PRIV registration never reached the hook before its entry write")
				}
				go func() {
					got := rig.call(t, http.MethodPost, registered, "/v1/interests/unsubscribe", unsubscribe)
					unsubscribed <- fmt.Sprintf("%d %s", got.Code, got.Body.String())
				}()
				deadline := time.Now().Add(10 * time.Second)
				for time.Now().Before(deadline) {
					if record, _ := rig.deps.known.Get(target); slices_contains(record.Topics, keep) {
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				during, _ := rig.deps.known.Get(target)
				t.Logf("during the registration the record reads title %q topics %v scope %v", during.Title, during.Topics, during.ScopeProjects())
				released.Do(func() { close(release) })
				t.Logf("the PRIV registration answered %s", <-registeredCode)
				t.Logf("the unsubscribe answered %s", <-unsubscribed)
			} else {
				t.Logf("the PRIV registration answered %s", <-registeredCode)
				got := rig.call(t, http.MethodPost, registered, "/v1/interests/unsubscribe", unsubscribe)
				t.Logf("the unsubscribe answered %d %s", got.Code, got.Body.String())
			}
			findable := rig.call(t, http.MethodGet, privToken, "/v1/registry/"+target, "")
			t.Logf("control: the token naming PRIV reads the live entry: %d %s", findable.Code, findable.Body.String())
			entry, _ := rig.deps.sessions.Lookup(target)
			t.Logf("the entry before it goes names projects %v, title %q", entry.Projects, entry.Title)
			after, _ := rig.deps.known.Get(target)
			t.Logf("record before the entry goes: principal %q (PUB record's %q) title %q topics %v scope %v recorded %t", after.Principal, pub.Principal, after.Title, after.Topics, after.ScopeProjects(), after.ScopeRecorded())
			testerDeleteEntry(t, rig, target)
			leaks := testerShows(t, rig, token, "token_without_PRIV", target, []string{keep, drop, "tester priv registration", "tester-priv-cap"})
			if len(leaks) > 0 {
				t.Errorf("a token without PRIV reads the PRIV registration's details on the public record: %v", leaks)
			}
		})
	}
}

func slices_contains(list []string, want string) bool {
	for _, each := range list {
		if each == want {
			return true
		}
	}
	return false
}

// The reviewer's finding 1 on its own path: a session's PRIV registration writes its record; the
// same person re-registers under PUB while the known-session bucket answers not open, so that
// registration's record write is skipped (200 with the warning); an interest change of the PUB
// registration then reaches the record; and the PUB registration stops cleanly. A token without
// PRIV must read neither the PRIV registration's title nor its capability. (Its topic stays in the
// session's interest row, since a registration adds to the row, so the PUB registration follows it
// too.) Control: the PUB registration's record write lands.
func TestTesterAttackAPublicRegistrationWhoseRecordWriteWasSkippedLeavesNoPrivateFieldsForItsStop(t *testing.T) {
	t.Parallel()
	const privTopic, pubKeep, pubDrop = "notifications.team.tester-priv-topic", "notifications.team.tester-pub-keep", "notifications.team.tester-pub-drop"
	for _, skipped := range []bool{true, false} {
		name := "pub_record_write_skipped"
		if !skipped {
			name = "control_pub_record_write_lands"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			target := "ses_tester_skip_widen"
			if !skipped {
				target += "_control"
			}
			rig, token := newSnapshotRig(t, false)
			startSessionStandIn(t, rig.url, target, answerDone)
			rig.harness.sessionClock.Advance(7*time.Second + 13*time.Millisecond)
			registered := testerPersonToken(rig, target, "priv", "PRIV")
			requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/subscribe", testerRegistration(target, "tester private record", "tester-priv-cap", privTopic)), http.StatusOK, "the PRIV registration")
			testwait.Eventually(t, "the PRIV registration's record", func() bool {
				record, found := rig.deps.known.Get(target)
				return found && record.ScopeRecorded() && strings.Join(record.ScopeProjects(), ",") == "PRIV"
			})
			if skipped {
				rig.deps.known.SetRegistrationWriteFault(func(_ context.Context, sessionID string) error {
					if sessionID == target {
						return session.ErrKnownSessionsUnavailable
					}
					return nil
				})
			}
			registered = testerPersonToken(rig, target, "pub", "PUB")
			rig.harness.sessionClock.Advance(3*time.Second + 29*time.Millisecond)
			answered := rig.call(t, http.MethodPost, registered, "/v1/interests/subscribe", testerRegistration(target, "tester public registration", "tester-pub-cap", pubKeep, pubDrop))
			t.Logf("the PUB registration answered %d %s", answered.Code, answered.Body.String())
			requireStatus(t, answered, http.StatusOK, "the PUB registration")
			rig.deps.known.SetRegistrationWriteFault(nil)
			mid, _ := rig.deps.known.Get(target)
			midEntry, _ := rig.deps.sessions.Lookup(target)
			t.Logf("after the PUB registration the entry names %v; the record reads title %q scope %v", midEntry.Projects, mid.Title, mid.ScopeProjects())
			rig.harness.sessionClock.Advance(2*time.Second + 3*time.Millisecond)
			requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, pubDrop)), http.StatusOK, "the PUB registration's interest change")
			changed, _ := rig.deps.known.Get(target)
			t.Logf("after the interest change the record reads title %q topics %v scope %v", changed.Title, changed.Topics, changed.ScopeProjects())
			rig.harness.sessionClock.Advance(5*time.Second + 31*time.Millisecond)
			stop := rig.call(t, http.MethodDelete, registered, "/v1/sessions/"+target, "")
			t.Logf("the clean stop answered %d %s", stop.Code, stop.Body.String())
			testwait.Eventually(t, "the entry of "+target+" to go", func() bool {
				entry, _ := rig.deps.sessions.Lookup(target)
				return entry.UpdatedAt == 0
			})
			after, _ := rig.deps.known.Get(target)
			t.Logf("after the stop the record reads title %q caps %v topics %v scope %v recorded %t", after.Title, after.Capabilities, after.Topics, after.ScopeProjects(), after.ScopeRecorded())
			leaks := testerShows(t, rig, token, "token_without_PRIV", target, []string{"tester private record", "tester-priv-cap"})
			if len(leaks) > 0 {
				t.Errorf("after the clean stop a token without PRIV reads the PRIV registration's fields: %v", leaks)
			}
			if !skipped {
				shown := testerShows(t, rig, token, "token_without_PRIV", target, []string{"tester public registration"})
				if len(shown) == 0 {
					t.Errorf("control: no route showed the stopped PUB registration's title to the token without PRIV")
				}
			}
		})
	}
}

// The reviewer's finding 4 through the publish route: the same state as
// TestTesterAttackAnUnsubscribeThatTheGuardKeepsOffTheRecordStillEndsTheCount, read from the
// publish answer's recipients rather than by calling the count.
func TestTesterAttackAPublishAfterAnUnsubscribeTheGuardKeptOffTheRecordCountsNoRecipient(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.tester-published"
	for _, overwrite := range []bool{true, false} {
		name := "record_PUB_names_T"
		if !overwrite {
			name = "control_record_of_the_PRIV_registration"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			target := "ses_tester_published"
			if !overwrite {
				target += "_control"
			}
			rig, token := newSnapshotRig(t, false)
			startSessionStandIn(t, rig.url, target, answerDone)
			rig.harness.sessionClock.Advance(7*time.Second + 13*time.Millisecond)
			registered := rig.namedToken(target, "PRIV")
			requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/subscribe", testerRegistration(target, "tester counted", "steer", topic, "notifications.team.tester-other")), http.StatusOK, "the registration of "+target)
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
			publish := func(what string) (int, int) {
				got := rig.call(t, http.MethodPost, token, publishRoute, fmt.Sprintf(`{"topic":%q,"source_session":%q,"message":%q}`, topic, privIntruder, what))
				var answer struct {
					Recipients          *int `json:"recipients"`
					RecipientsConnected *int `json:"recipients_connected"`
				}
				_ = json.Unmarshal(got.Body.Bytes(), &answer)
				t.Logf("%s: the publish answered %d %s", what, got.Code, got.Body.String())
				if answer.Recipients == nil {
					t.Fatalf("%s: the publish answer carries no recipients: %d %s", what, got.Code, got.Body.String())
				}
				connected := 0
				if answer.RecipientsConnected != nil {
					connected = *answer.RecipientsConnected
				}
				return *answer.Recipients, connected
			}
			beforeR, _ := publish("before the unsubscribe")
			rig.harness.sessionClock.Advance(3*time.Second + 29*time.Millisecond)
			requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, topic)), http.StatusOK, "the unsubscribe of "+target)
			afterR, afterC := publish("after the unsubscribe")
			if beforeR != 1 {
				t.Fatalf("before the unsubscribe the publish counted %d recipients, want 1", beforeR)
			}
			if afterR != 0 || afterC != 0 {
				t.Errorf("after the session unsubscribed %s the publish route still answers %d recipients, %d connected; want 0", topic, afterR, afterC)
			}
		})
	}
}

// 0592484a's row: a PRIV registration follows T while the session's older record (scope PUB) names
// T too; the registration unsubscribes T, which that record's scope does not cover; then the
// session's interest row is deleted, so a count falls back to the record. A publish on T must not
// count the session. Control: no unsubscribe, the row deleted, and the record still names T, so the
// publish counts the session from the record.
func TestTesterAttackAnUncoveredUnsubscribeThenARowDeletionLeavesNoCount(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.tester-row-gone"
	for _, unsubscribe := range []bool{true, false} {
		name := "unsubscribed_then_row_deleted"
		if !unsubscribe {
			name = "control_row_deleted_without_unsubscribe"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			target := "ses_tester_row_gone"
			if !unsubscribe {
				target += "_control"
			}
			rig, token := newSnapshotRig(t, false)
			startSessionStandIn(t, rig.url, target, answerDone)
			rig.harness.sessionClock.Advance(7*time.Second + 13*time.Millisecond)
			registered := rig.namedToken(target, "PRIV")
			requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/subscribe", testerRegistration(target, "tester row gone", "steer", topic, "notifications.team.tester-other")), http.StatusOK, "the registration of "+target)
			var own session.KnownSession
			testwait.Eventually(t, "the registration's known-session record", func() bool {
				var found bool
				own, found = rig.deps.known.Get(target)
				return found && own.PrincipalRecorded
			})
			old := publicSnapshot(target, rig.harness.sessionClock.Now().Add(-20*time.Minute).UnixMilli())
			old.Principal, old.Topics, old.Scope = own.Principal, []string{topic}, session.NewKnownScope(own.Principal, []string{"PUB"})
			putSnapshotRecord(t, rig, old)
			if unsubscribe {
				rig.harness.sessionClock.Advance(3*time.Second + 29*time.Millisecond)
				requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, topic)), http.StatusOK, "the unsubscribe of "+target)
			}
			kv, err := rig.harness.client.JS().KeyValue("envoy_interests")
			if err != nil {
				t.Fatal(err)
			}
			if err := kv.Delete(target); err != nil {
				t.Fatalf("delete the interest row of %s: %v", target, err)
			}
			testwait.Eventually(t, "the interest copy to drop the row of "+target, func() bool {
				_, found := rig.deps.registry.Cached(target)
				return !found
			})
			record, _ := rig.deps.known.Get(target)
			got := rig.call(t, http.MethodPost, token, publishRoute, fmt.Sprintf(`{"topic":%q,"source_session":%q,"message":"after the row is gone"}`, topic, privIntruder))
			var answer struct {
				Recipients *int `json:"recipients"`
			}
			_ = json.Unmarshal(got.Body.Bytes(), &answer)
			t.Logf("%s: the record names %v; the publish answered %d %s", name, record.Topics, got.Code, got.Body.String())
			if answer.Recipients == nil {
				t.Fatalf("the publish answer carries no recipients: %d %s", got.Code, got.Body.String())
			}
			want := 0
			if !unsubscribe {
				want = 1
			}
			if *answer.Recipients != want {
				t.Errorf("%s: the publish on %s counts %d recipients; want %d", name, topic, *answer.Recipients, want)
			}
		})
	}
}
