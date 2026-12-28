package envoyload

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"
)

func memoryLackRows() []evidenceRow {
	server := func(m jobj) jobj { return first(first(m["steps"])["servers"]) }
	return []evidenceRow{
		{"a server with no /jsz page", "memory.complete", "server nats-0: no /jsz page", func(m jobj) { server(m)["jsz_pages"] = []any{} }},
		{"a server whose default heap profile was not stored", "memory.heap-default", "server nats-0: no heap profile in its default form", func(m jobj) {
			server(m)["heap_profile"].(jobj)["object"] = nil
		}},
		{"a read of an account's advisory subscribers that timed out", "memory.no-audit", "server nats-0: no complete /subsz read of account AUDIT", func(m jobj) {
			read := first(server(m)["advisory_subscribers"])["read"].(jobj)
			read["completed_at"], read["object"], read["error"] = nil, nil, "timed out"
		}},
	}
}

func auditLackRows() []evidenceRow {
	audit := func(m jobj, list string) jobj { return first(m["audit"].(jobj)[list]) }
	return []evidenceRow{
		{"an audit connection that left its server before its marker came", "audit.pinned", "the audit connection to nats-0 disconnected before its marker", func(m jobj) {
			marker := audit(m, "drain")["marker"].(jobj)
			audit(m, "connections")["disconnected_at"] = madeJSON[time.Time](marker["received_at"]).Add(-time.Millisecond)
		}},
		{"a server's calls counted twice", "audit.step-total", "server nats-0: api.total moved 1000 between its reads, the record says 2000: twice as many", func(m jobj) {
			first(audit(m, "steps")["servers"])["api_total_delta"] = 2000
		}},
	}
}

func foreignRequestLackRows() []evidenceRow {
	return []evidenceRow{
		{"requests without JetStream that no step tallies apart", "audit.step-total", "tally 0 advisories of the account NOJS apart, which sent 300", func(m jobj) {
			first(m["audit"].(jobj)["steps"])["tally"].(jobj)["no_jetstream_accounts"] = jobj{}
		}},
	}
}

func eventLackRows() []evidenceRow {
	event := func(m jobj, name string) jobj { return first(m["events"].(jobj)[name]) }
	return []evidenceRow{
		{"consumer reads with no time of the first", "events.consumer-reads", "the record holds no consumer read", func(m jobj) { m["consumer_reads"].(jobj)["first_at"] = nil }},
		{"a reconnect that timed no session until it was current", "events.timings", "reconnect_all[0] holds no time until each session is current again", func(m jobj) {
			event(m, "reconnect_all")["current_again"] = LatencySummary{}
		}},
		{"a reconnect whose time stands in it again as null, under a name in other letters", "events.timings", "reconnect_all[0] does not show when its sessions connected again", func(m jobj) {
			reconnect := workloadRaw(event(m, "reconnect_all"))
			m["events"].(jobj)["reconnect_all"] = []any{json.RawMessage(slices.Concat(reconnect[:len(reconnect)-1], []byte(`,"Reconnect_At":null}`)))}
		}},
		{"a killed replica with no time to a next delivery", "events.timings", "kill_delivering_replica[0] holds no time from the kill to each next delivery", func(m jobj) {
			event(m, "kill_delivering_replica")["next_delivery"] = LatencySummary{}
		}},
		{"a revocation of no session", "events.timings", "revoke_credential[0] names no revoked session", func(m jobj) { event(m, "revoke_credential")["sessions"] = []any{} }},
		{"a revoked session with no last message on its direct path", "events.timings", "revoke_credential[0] session " + madeSession(madeEventSessions-madeEventRevoked) + " has no last message on each path", func(m jobj) {
			first(event(m, "revoke_credential")["sessions"])["last_message_by_path"].(jobj)["direct"] = nil
		}},
	}
}

func driveLackRows() []evidenceRow {
	return []evidenceRow{
		{"a heartbeat that got no answer", "drives.registration", "interest_registration[0] holds no answer to its heartbeat", func(m jobj) {
			answers := driveReadOf(m, "interest_registration", "answers")
			answers["value"] = slices.Delete(answers["value"].([]any), 1, 2)
		}},
		{"a heartbeat that left no chunk of its interest record", "drives.registration", "interest_registration[0]'s heartbeat left no interest record with its chunks", func(m jobj) {
			driveReadOf(m, "interest_registration", "interest_keys_after_heartbeat")["value"] = jlist(driveInterestSession)
		}},
		{"a frame that came to a session which does not hold its role", "drives.bad-envelope", "undecodable_role_envelope[0]'s sessions that do not hold the role received 1 copies of the frame: " + madeSession(0), func(m jobj) {
			received := maps.Clone(first(driveReadOf(m, "undecodable_role_envelope", "kept_lane_copy")["value"]))
			received["receiver"] = madeSession(0)
			driveReadOf(m, "undecodable_role_envelope", "session_copies")["value"] = []any{received}
		}},
		{"a replay in process whose delivery exception was not stored", "drives.replay-inflight", "webhook_replay_in_process[0]'s delivery exception was not stored", func(m jobj) {
			for _, answer := range driveReadOf(m, "webhook_replay_in_process", "answers")["value"].([]any) {
				delete(answer.(jobj), "stored")
			}
		}},
	}
}

// Each check refuses the made record that lacks one thing the check asks for, in the words of the
// rule that asks for it.
func TestEachCheckNamesTheOneThingThatItsRecordLacks(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name, check string
		whole       func() jobj
		rows        []evidenceRow
	}{
		{"h-v-memory", "h-v-memory", judgeTestRuns["h-v-memory"], memoryLackRows()},
		{"h-v-api-audit", "h-v-api-audit", judgeTestRuns["h-v-api-audit"], auditLackRows()},
		{"the control with requests without JetStream", "h-v-api-audit", once(madeNoJS), foreignRequestLackRows()},
		{"h-v-event-faults", "h-v-event-faults", judgeTestRuns["h-v-event-faults"], eventLackRows()},
		{"h-v-drive-events", "h-v-drive-events", judgeTestRuns["h-v-drive-events"], driveLackRows()},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			for _, row := range run.rows {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					m := run.whole()
					row.change(m)
					judgeEvidence(t, run.check, m, JudgeOptions{}, row)
				})
			}
		})
	}
}

// The run of a build that does not exist passes beside a Job that failed, and fails beside one that completed.
func TestTheJobOfABuildThatDoesNotExistHasToFail(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		condition         string
		failed, succeeded int
		refusal           evidenceRow
	}{
		{jobFailed, 1, 0, evidenceRow{}},
		{jobComplete, 0, 1, evidenceRow{clause: "whole", says: "did not fail, and its run file names a build that does not exist"}},
	} {
		t.Run(row.condition, func(t *testing.T) {
			t.Parallel()
			m := madeMissingDigest().jobj()
			job := made(ParseManagerJobRecord(workloadRaw(judgeTestJob(m, row.failed, row.succeeded, row.condition))))
			judgeEvidence(t, "h-v-job", m, JudgeOptions{JobRecord: &job}, row.refusal)
		})
	}
}
