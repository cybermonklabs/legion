package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The reviewer's first case at #12513's bad5ab90: a private registration's entry (PRIV, no machine
// id) whose heartbeat is five minutes newer than the session's public known-session record passes
// the gone horizon, and the session reaper deletes it: the reaper writes that heartbeat into the
// record, which keeps its public scope. With the session's plugin answering the probe, a token that
// does not name PRIV must not read the private heartbeat on the unresponsive list or the registry's
// unresponsive view. The control token names PRIV.
func TestTesterAttackTheReaperGivesAPublicRecordNoPrivateHeartbeatToShow(t *testing.T) {
	t.Parallel()
	const target = "ses_tester_reaped_private"
	for _, namesPRIV := range []bool{false, true} {
		reader := "token_without_PRIV"
		if namesPRIV {
			reader = "control_token_names_PRIV"
		}
		t.Run(reader, func(t *testing.T) {
			t.Parallel()
			rig, token := newSnapshotRig(t, namesPRIV)
			startSessionStandIn(t, rig.url, target, answerDone)
			rig.harness.sessionClock.Advance(41*time.Second + 77*time.Millisecond)
			heartbeat := rig.harness.sessionClock.Now().UnixMilli()
			putSnapshotRecord(t, rig, publicSnapshot(target, heartbeat-(5*time.Minute).Milliseconds()))
			entry := session.SessionEntry{SelfSubscribed: true, Title: "private registration", UpdatedAt: heartbeat, Projects: []string{"PRIV"}, BrokerToken: true, CredentialAt: heartbeat}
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
			testwait.Eventually(t, "the session copy to hold the private entry", func() bool {
				got, _ := rig.deps.sessions.Lookup(target)
				return got.UpdatedAt == heartbeat
			})
			rig.harness.sessionClock.Advance(session.GoneHorizon + time.Minute)
			reaped := rig.harness.sessions.ReapSessions(testwait.Context(t), session.SessionReaper{
				Known:          rig.deps.known,
				KnownWrites:    rig.deps.checkCounters.KnownSessionReapWrites,
				DeleteConsumer: func(context.Context, string) {},
			})
			record, _ := rig.deps.known.Get(target)
			t.Logf("the reaper deleted %d entries; the known record of %s now reads last_seen %d (the private heartbeat %d), scope %v", reaped, target, record.LastSeen, heartbeat, record.ScopeProjects())
			number := strconv.FormatInt(heartbeat, 10)
			shownToControl := false
			for _, path := range []string{"/v1/sessions?include=unresponsive&ids=" + target, "/v1/registry/" + target + "?include=unresponsive", "/v1/registry/" + target} {
				got := rig.call(t, http.MethodGet, token, path, "")
				shows := strings.Contains(got.Body.String(), number)
				t.Logf("%s GET %s answered %d, shows the private heartbeat %s: %v: %s", reader, path, got.Code, number, shows, got.Body.String())
				if !namesPRIV && shows {
					t.Errorf("a token without PRIV reads the reaped private registration's heartbeat %s on GET %s: %d %s", number, path, got.Code, got.Body.String())
				}
				shownToControl = shownToControl || shows
			}
			if namesPRIV && !shownToControl {
				t.Logf("control: no view showed the heartbeat %s to the token naming PRIV", number)
			}
		})
	}
}

// The reviewer's second case: a legacy value with no session_id and no updated_at, but a machine id
// and projects [PRIV], under a session whose known-session record reads public. It reports whether
// the session is shown at all to each token: the registry rows, the unresponsive list, the send.
func TestTesterObserveAMachineEntryWithNoHeartbeat(t *testing.T) {
	t.Parallel()
	const target = "ses_tester_machine_no_heartbeat"
	for _, namesPRIV := range []bool{false, true} {
		reader := "token_without_PRIV"
		if namesPRIV {
			reader = "control_token_names_PRIV"
		}
		t.Run(reader, func(t *testing.T) {
			t.Parallel()
			rig, token := newSnapshotRig(t, namesPRIV)
			startSessionStandIn(t, rig.url, target, answerDone)
			putSnapshotRecord(t, rig, publicSnapshot(target, rig.harness.sessionClock.Now().Add(-10*time.Minute).UnixMilli()))
			kv, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			raw := `{"port":0,"machine_id":"other-machine","dir":"","title":"machine entry with no heartbeat","capabilities":null,"self_subscribed":true,"projects":["PRIV"],"broker_token":true}`
			if _, err := kv.Put(target, []byte(raw)); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the session copy to hold the machine entry", func() bool {
				got, _ := rig.deps.sessions.Lookup(target)
				return got.MachineID == "other-machine"
			})
			for _, call := range []struct{ method, path, body string }{
				{http.MethodGet, "/v1/registry/" + target, ""},
				{http.MethodGet, "/v1/registry/" + target + "?view=registration", ""},
				{http.MethodGet, "/v1/registry/" + target + "?include=unresponsive", ""},
				{http.MethodGet, "/v1/sessions?include=unresponsive&ids=" + target, ""},
				{http.MethodPost, sendRoute, fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"are you there"}`, target, privIntruder)},
			} {
				got := rig.call(t, call.method, token, call.path, call.body)
				body := got.Body.String()
				t.Logf("OBSERVE %s %s %s -> %d listed=%v public_record=%v entry=%v: %s", reader, call.method, call.path, got.Code,
					strings.Contains(body, target), strings.Contains(body, "public snapshot"), strings.Contains(body, "machine entry with no heartbeat"), body)
			}
		})
	}
}
