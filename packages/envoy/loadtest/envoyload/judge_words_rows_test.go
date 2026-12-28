package envoyload

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/contracts"
	"gopkg.in/yaml.v3"
)

func slowReplay(m jobj, share float64) {
	p, replay := phaseOf(m, 0), m["replay"].(jobj)
	from := madeJSON[time.Time](p["ramp_end_at"])
	window, left := madeJSON[time.Time](p["ended_at"]).Sub(from), 0.0
	kinds, github := map[string]map[string]float64{}, map[time.Duration]float64{}
	rewriteParts(m, func(line jobj) bool {
		if line["kind"] != "webhook_delivery" {
			return true
		}
		row := line["value"].(jobj)
		began := madeJSON[time.Time](row["started_at"]).Sub(from)
		slowed := time.Duration(float64(began) / share)
		if slowed >= window {
			left++
			return false
		}
		line["at"] = madeJSON[time.Time](line["at"]).Add(slowed - began)
		for _, at := range []string{"scheduled_at", "started_at", "answered_at"} {
			row[at] = madeJSON[time.Time](row[at]).Add(slowed - began)
		}
		sender := strings.TrimPrefix(row["route"].(string), "/webhook/")
		if kinds[sender] == nil {
			kinds[sender] = map[string]float64{}
		}
		kinds[sender][row["event"].(string)] += 1 / window.Seconds()
		if sender == "github" {
			github[slowed/time.Minute]++
		}
		return true
	})
	fewer := func(counts any, name string) { counts.(jobj)[name] = counts.(jobj)[name].(float64) - left }
	for _, answers := range []jobj{p["answers"].(jobj)["webhook"].(jobj), replay["answers"].(jobj)} {
		fewer(answers, "count")
		fewer(answers["by_status"], "200")
		fewer(answers["from_schedule"], "count")
	}
	fewer(p["request_answers"], "count")
	fewer(replay, "sent")
	offered, aMinute := p["offered"].(jobj), 60*replay["rate_per_s"].(float64)
	offered["webhook_deliveries_per_s"], offered["github_busiest_minute"] = kinds, slices.Max(slices.Collect(maps.Values(github)))
	offered["burst"], replay["offered_per_s"] = offered["burst"].(float64)-aMinute+share*aMinute, share*replay["rate_per_s"].(float64)
}

func madeFourLoadPoints() *madeCase {
	var file jobj
	if err := yaml.Unmarshal(made(committedRunFiles.ReadFile(memoryRunFile)), &file); err != nil {
		panic(err)
	}
	first(file["phases"])["steps"] = []any{1, 2, 4, 10}
	files := fstest.MapFS{memoryRunFile: {Data: workloadRaw(file)}}
	c := madeFromFiles(files, memoryRunFile)
	c.files = files
	return c
}

func replayWordRows() []evidenceRow {
	return []evidenceRow{
		{"a replay at 80% of its rate that says so", "replay.rate", "show 14400 deliveries at 24.000/s, not within 5% of the 18000 that the stated 30/s makes", func(m jobj) { slowReplay(m, 0.8) }},
		{"a run file that names another corpus than the one sent", "replay.corpus", ", the replay sent fixtures-", func(m jobj) {
			sent := m["replay"].(jobj)["corpus"].(jobj)["name"]
			editRunFile(m, func(file jobj) {
				for name, corpus := range committedCorpora {
					if name != sent {
						file["corpus"] = jobj{"name": name, "manifest_sha256": corpus.manifestSHA256}
					}
				}
			})
		}},
	}
}

func madeDrivesWith(change func(p *PhaseRecord)) *madeCase {
	c := madeDrives("runs/h-v-drive-events.yaml")
	p := &c.phases[0]
	change(p)
	p.countReads()
	c.recountAs(p)
	return c
}

func storedFor(p *PhaseRecord, role string) *StoredMessage {
	return &p.StoredMessages[slices.IndexFunc(p.StoredMessages, func(m StoredMessage) bool { return m.Role == role && m.RoleForwards != nil })]
}

func driveWordRows() []evidenceRow {
	kept := func(m jobj) jobj { return driveReadOf(m, "role_holder_kill", "kept_role_message")["value"].(jobj) }
	elsewhere := contracts.LegacyAgentSubject(madeSession(0))
	return []evidenceRow{
		{"a drive that the run names and did not make", "drives.event-exists", "names drive interest_registration, which the record does not show", func(m jobj) {
			driveRecord(m, "interest_registration")["outcome"] = "not_run"
		}},
		{"a message to a role with no holder that is stored for a session", "drives.role-kill", "role " + madeUnheldRole + " was stored on " + elsewhere + " before any session took the role, not on the kept lane", func(m jobj) {
			maps.Copy(m, madeDrivesWith(func(p *PhaseRecord) {
				message := storedFor(p, madeUnheldRole)
				message.Subject, message.Family = elsewhere, eventline.SubjectFamily(elsewhere)
			}).jobj())
			first(kept(m)["stored"])["subject"] = elsewhere
		}},
		{"a kept message that another session received too", "drives.role-kill", "kept message k1 went to " + madeSession(0) + ", which is not the next holder", func(m jobj) {
			var received DriveMessage
			maps.Copy(m, madeDrivesWith(func(p *PhaseRecord) {
				last, frame := p.StoredMessages[len(p.StoredMessages)-1], p.Frames[0]
				again := StoredMessage{StreamSeq: last.StreamSeq + 1, Subject: elsewhere, Family: eventline.SubjectFamily(elsewhere), EventID: storedFor(p, madeUnheldRole).EventID, StoredAt: last.StoredAt.Add(time.Millisecond), Bytes: madeMessageBytes, Control: true}
				at := again.StoredAt.Add(time.Millisecond)
				frame.Subject, frame.StreamSeq, frame.EventID, frame.StoredAt, frame.ReceivedAt, frame.AnsweredAt, frame.ReceiptAt = elsewhere, again.StreamSeq, again.EventID, again.StoredAt, at, at, &at
				p.StoredMessages, p.Frames = append(p.StoredMessages, again), append(p.Frames, frame)
				received = DriveMessage{EventID: again.EventID, Receiver: madeSession(0), StreamSeq: again.StreamSeq, At: at}
			}).jobj())
			kept(m)["received"] = append(kept(m)["received"].([]any), received)
		}},
		{"a frame that came to its holder from no kept copy", "drives.bad-envelope", ", which came from no copy on the kept lane", func(m jobj) {
			const drive = "undecodable_role_envelope"
			var subject string
			maps.Copy(m, madeDrivesWith(func(p *PhaseRecord) {
				frame := storedFor(p, madeDriveRole)
				forward, original := *frame.RoleForwards, frame.StreamSeq
				subject = contracts.LegacyAgentSubject(forward.SessionID)
				frame.Subject, frame.RoleForwards = subject, nil
				receipt := &p.Frames[slices.IndexFunc(p.Frames, func(f FrameTranscript) bool { return f.StreamSeq == forward.StreamSeq })]
				receipt.StreamSeq, receipt.StoredAt = original, frame.StoredAt
				p.StoredMessages = slices.DeleteFunc(p.StoredMessages, func(m StoredMessage) bool { return m.StreamSeq == forward.StreamSeq })
			}).jobj())
			editEvidence(driveRecord(m, drive), "publish", func(shown *map[string]json.RawMessage) { (*shown)["subject"] = workloadRaw(subject) })
			stored, received := driveReadOf(m, drive, "stored_frames")["value"].(jobj), first(driveReadOf(m, drive, "kept_lane_copy")["value"])
			stored["forwarded"], received["path"], received["stream_seq"] = []any{}, copyOriginal, stored["original"]
		}},
		{"a publish that was answered before its resend", "drives.resends", ", once the first was answered", func(m jobj) {
			publish, answered := first(driveReadOf(m, "resend_in_process", "answers")["value"]), driveTime(m, "resend_in_process", 200*time.Millisecond)
			rewriteParts(m, func(line jobj) bool {
				if row, one := line["value"].(jobj); one && line["kind"] == "request_answer" && row["topic"] == publish["subject"] && row["started_at"] == publish["sent_at"] {
					line["at"], row["answered_at"], row["answer_ms"] = answered, answered, 200
				}
				return true
			})
			publish["at"] = answered
		}},
	}
}

func brokenBuildWordRows() []evidenceRow {
	return []evidenceRow{
		{"a build of an unknown digest that has a binary", "whole", "and not as the failure of listener ghcr.io/cybermonklabs/legion/envoy@sha256:0000", func(m jobj) {
			first(m["builds"])["binary_sha256"] = jsha('b')
		}},
		{"a failure that is no build's own", "whole", "which are not its builds' errors", func(m jobj) {
			m["failures"] = []any{jobj{"kind": "build", "detail": "another"}}
		}},
		{"an event part beside a build that failed", "whole", "the record holds parts of a run that started", func(m jobj) { m["event_parts"] = []any{*madeObject("events-0.jsonl")} }},
	}
}

func shareOfCallsWordRows() []evidenceRow {
	return []evidenceRow{
		{"half of the requests that the run file's share asks for", "audit.step-total", "sent 150 requests from the account NOJS, and its run file asks for 0.1 of its 3000 calls", func(m jobj) {
			const requests, seen = 150, 1500
			event, audit := first(m["events"].(jobj)[noJSRequestsEvent]), m["audit"].(jobj)
			event["requests"], event["advisories"], event["rate_per_s"] = requests, requests, 1.5
			editEvidence(event, noJSRequestsEvent, func(detail *noJSDetail) { *detail = noJSDetailOf(requests, requests, seen) })
			first(audit["steps"])["tally"].(jobj)["no_jetstream_accounts"] = jobj{AccountNOJS: requests}
			rewriteObject(m, audit["subjects"].(jobj), map[string]int64{"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS": 3000, noJSRequestSubject: requests})
		}},
	}
}

// Each check refuses the made record that breaks one of its rules, in the words of that rule.
func TestEachCheckNamesTheRuleThatItsRecordBreaks(t *testing.T) {
	t.Parallel()
	another := jsha('7')[:40]
	for _, run := range []struct {
		name, check string
		whole       func() jobj
		opts        JudgeOptions
		rows        []evidenceRow
	}{
		{"h-v-replay", "h-v-replay", judgeTestRuns["h-v-replay"], JudgeOptions{}, replayWordRows()},
		{"h-v-production", "h-v-production", judgeTestRuns["h-v-production"], JudgeOptions{MergeCommit: another}, []evidenceRow{
			{"programs of another commit than the merge commit", "production.merge-build", `build listener is of the commit "` + testHarnessCommit + `", not of the merge commit ` + another, func(jobj) {}},
		}},
		{"h-v-memory", "h-v-memory", once(madeFourLoadPoints), JudgeOptions{}, []evidenceRow{
			{"four load points, 1 and 10 times among them", "memory.points", "the run has 4 load points, fewer than 5", func(jobj) {}},
		}},
		{"h-v-drive-events", "h-v-drive-events", judgeTestRuns["h-v-drive-events"], JudgeOptions{}, driveWordRows()},
		{"the control whose build does not exist", "h-v-job", once(madeMissingDigest), JudgeOptions{}, brokenBuildWordRows()},
		{"the control with requests without JetStream", "h-v-api-audit", once(madeNoJS), JudgeOptions{}, shareOfCallsWordRows()},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			for _, row := range run.rows {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					m := run.whole()
					row.change(m)
					judgeEvidence(t, run.check, m, run.opts, row)
				})
			}
		})
	}
}

// A planted fault whose record is gone reads incomplete, never as the pass of a run that planted none.
func TestAPlantedFaultWithNoRecordReadsIncomplete(t *testing.T) {
	t.Parallel()
	for _, planted := range []struct {
		fault, clause string
		make          func() *madeCase
	}{
		{"drop_after_storage", "events.drop", func() *madeCase { return madeDrop(1545, 16) }},
		{"lost_publish_answer", "events.drive-faults", madeStoreFaults},
	} {
		t.Run(planted.fault, func(t *testing.T) {
			t.Parallel()
			m := planted.make().jobj()
			delete(m["faults"].(jobj), planted.fault)
			verdict := eventVerdict(t, m, planted.clause)
			if says := "plant " + planted.fault + ", the record holds 0 fault record(s)"; verdict.Status != ClauseIncomplete || !strings.Contains(verdict.Detail, says) {
				t.Errorf("%s reads %s, want %s that says %q: %s", planted.clause, verdict.Status, ClauseIncomplete, says, verdict.Detail)
			}
		})
	}
}
