package envoyload

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/roleholder"
)

func TestEveryLoadCheckRequiresItsBuilds(t *testing.T) {
	for _, check := range []string{"h-v-job", "h-v-profiles", "h-v-event-faults", "h-v-memory", "h-v-api-audit", "h-v-replay", "h-v-drive-events"} {
		t.Run(check, func(t *testing.T) {
			m := judgeRunOf(check)
			if report := judgeOK(t, sideAJudges(), check, m, JudgeOptions{}); !report.Passed {
				t.Fatalf("unchanged record: %s\n%s", report.Error, verdictText(report))
			}
			m["builds"] = []any{}
			if report := judgeOK(t, sideAJudges(), check, m, JudgeOptions{}); report.Passed || !strings.Contains(report.Error+verdictText(report), "build") {
				t.Fatalf("missing builds: %s\n%s", report.Error, verdictText(report))
			}
		})
	}
}

func TestEveryLoadCheckHoldsTheStoreVolumesToItsRunFile(t *testing.T) {
	for _, check := range []string{"h-v-job", "h-v-profiles", "h-v-event-faults", "h-v-memory", "h-v-api-audit", "h-v-replay", "h-v-drive-events"} {
		t.Run(check, func(t *testing.T) {
			m := judgeRunOf(check)
			m["cluster"].(jobj)["store_volume"] = madeJSON[jobj](natsStoreRates(madeStoreClass, 1))
			if report := judgeOK(t, sideAJudges(), check, m, JudgeOptions{}); report.Passed || !strings.Contains(report.Error+verdictText(report), "each server's store is on the volume") {
				t.Fatalf("volumes of another size: %s\n%s", report.Error, verdictText(report))
			}
		})
	}
}

func TestTheJudgeRequiresTheResolvedBuildItRequested(t *testing.T) {
	m := judgeRunOf("h-v-job")
	for _, build := range m["builds"].([]any) {
		build.(jobj)["commit"] = strings.Repeat("f", 40)
	}
	report := judgeOK(t, sideAJudges(), "h-v-job", m, JudgeOptions{})
	if statusOf(report, "job.target-identity") != ClauseFail || !strings.Contains(verdictText(report), "resolved") {
		t.Fatalf("different resolved commits: %s\n%s", report.Error, verdictText(report))
	}
}

func TestMemoryWindowUsesEveryCollectedReadAndFailure(t *testing.T) {
	for _, field := range []string{"io_stat", "io_pressure", "diskstats", "advisory_subscribers", "failures"} {
		t.Run(field, func(t *testing.T) {
			m := judgeRunOf("h-v-memory")
			step := first(m["steps"])
			if field == "failures" {
				step[field] = []any{jobj{"kind": "step_read", "detail": "collection exceeded its window"}}
			} else {
				var read jobj
				if field == "advisory_subscribers" {
					read = first(first(step["servers"])[field])["read"].(jobj)
				} else {
					read = first(step["servers"])[field].(jobj)
				}
				at := madeJSON[time.Time](read["started_at"])
				read["completed_at"] = at.Add(6 * time.Second)
			}
			report := judgeOK(t, sideAJudges(), "h-v-memory", m, JudgeOptions{})
			if statusOf(report, "memory.window") != ClauseFail {
				t.Fatalf("%s: %s\n%s", field, report.Error, verdictText(report))
			}
		})
	}
}

func TestTheJudgeRequiresEveryAlertRuleOnce(t *testing.T) {
	for _, how := range []string{"drop", "repeat"} {
		t.Run(how, func(t *testing.T) {
			m := judgeRunOf("h-v-job")
			e := m["evaluator"].(jobj)
			rules := e["rules"].([]any)
			if how == "drop" {
				e["rules"] = slices.Delete(slices.Clone(rules), 1, 2)
			} else {
				e["rules"] = append(rules, rules[1])
			}
			report := judgeOK(t, sideAJudges(), "h-v-job", m, JudgeOptions{})
			if report.Passed || !strings.Contains(verdictText(report), "envoy_session_without_consumer") {
				t.Fatalf("%s rule: %s\n%s", how, report.Error, verdictText(report))
			}
		})
	}
}

func TestAnExpectedClauseFailureDoesNotExcuseAFailedJob(t *testing.T) {
	m := madeDrives("runs/h-v-drive-5cecedcd.yaml").jobj()
	job := made(ParseManagerJobRecord(workloadRaw(judgeTestJob(m, 1, 0, "Failed"))))
	if report := judgeOK(t, sideAJudges(), "h-v-drive-events", m, JudgeOptions{JobRecord: &job}); !strings.Contains(report.Error, "did not complete") {
		t.Fatalf("failed Job beside expected clause: %s\n%s", report.Error, verdictText(report))
	}
}

func TestTheAuditDrainFollowsEveryProgramAndEqualRead(t *testing.T) {
	for _, how := range []string{"running", "late", "early-system-answer"} {
		t.Run(how, func(t *testing.T) {
			m := judgeRunOf("h-v-api-audit")
			drain := first(m["audit"].(jobj)["drain"])
			last := madeJSON[time.Time](drain["equal_reads"].([]any)[1].(jobj)["now"])
			switch how {
			case "running":
				first(m["programs"])["ended_at"] = nil
			case "late":
				first(m["programs"])["ended_at"] = last.Add(time.Minute)
			case "early-system-answer":
				drain["system_varz"].(jobj)["answered_at"] = last.Add(-time.Minute)
			}
			report := judgeOK(t, sideAJudges(), "h-v-api-audit", m, JudgeOptions{})
			if statusOf(report, "audit.drain") != ClauseFail {
				t.Fatalf("%s: %s\n%s", how, report.Error, verdictText(report))
			}
		})
	}
}

func TestTheJudgeRecomputesStreamBytesPerDelivered(t *testing.T) {
	m := judgeRunOf("h-v-event-faults")
	phaseOf(m, 0)["stream_bytes_per_delivered"] = 1
	report := judgeOK(t, sideAJudges(), "h-v-event-faults", m, JudgeOptions{})
	if statusOf(report, "events.stream-bytes") != ClauseFail {
		t.Fatalf("wrong ratio: %s\n%s", report.Error, verdictText(report))
	}
}

func TestAStreamCreatedAfterTheFirstSampleStillOwesItsCadence(t *testing.T) {
	m := judgeRunOf("h-v-event-faults")
	c := m["consumer_reads"].(jobj)
	stream := c["streams"].(jobj)["KV_envoy_sessions"].(jobj)
	firstAt := madeJSON[time.Time](c["first_at"])
	stream["first_at"], stream["reads"] = firstAt.Add(time.Second), 1
	report := judgeOK(t, sideAJudges(), "h-v-event-faults", m, JudgeOptions{})
	if statusOf(report, "events.consumer-reads") != ClauseFail {
		t.Fatalf("stream read once: %s\n%s", report.Error, verdictText(report))
	}
}

func TestTheInProcessReplayRequiresItsAnswerStatuses(t *testing.T) {
	for _, request := range []string{"webhook_delivery", "webhook_replay"} {
		t.Run(request, func(t *testing.T) {
			m := judgeRunOf("h-v-drive-events")
			answers := driveReadOf(m, "webhook_replay_in_process", "answers")["value"].([]any)
			for _, answer := range answers {
				if a := answer.(jobj); a["request"] == request {
					a["status"] = http.StatusInternalServerError
				}
			}
			report := judgeOK(t, sideAJudges(), "h-v-drive-events", m, JudgeOptions{})
			if statusOf(report, "drives.replay-inflight") != ClauseFail {
				t.Fatalf("wrong %s status: %s\n%s", request, report.Error, verdictText(report))
			}
		})
	}
}

func TestAResendCannotInventItsStoredEvent(t *testing.T) {
	m := judgeRunOf("h-v-drive-events")
	for _, answer := range driveReadOf(m, "resend_in_process", "answers")["value"].([]any) {
		if a := answer.(jobj); a["request"] == "team_publish_resend" {
			a["duplicate"], a["event_id"] = false, "another-event"
		}
	}
	report := judgeOK(t, sideAJudges(), "h-v-drive-events", m, JudgeOptions{})
	if statusOf(report, "drives.resends") != ClauseFail {
		t.Fatalf("resend invented an event: %s\n%s", report.Error, verdictText(report))
	}
}

func TestTheRecordChangeEnumeratorFindsNestedAndRepeatedValues(t *testing.T) {
	text := made(parseJSONText([]byte(`{"a":"repeated-value","b":[{"name":"first","at":"repeated-value"}],"empty":[]}`)))
	changes := recordChanges(text, nil)
	for _, want := range []struct{ path, how string }{{"/a", howRemoved}, {"/empty", howFilled}, {"/b", howEmptied}, {"/b/*", howDropped}, {"/b/*", howRepeated}, {"/a = /b/*/at", howTogether}} {
		if !slices.ContainsFunc(changes, func(c valueChange) bool { return c.path == want.path && c.how == want.how }) {
			t.Errorf("no %s %s", want.how, want.path)
		}
	}
	for _, c := range changes {
		for _, try := range c.tries {
			edits := try()
			if !json.Valid(spliced(text.data, 0, len(text.data), edits)) {
				t.Errorf("%s makes invalid JSON", c)
			}
		}
	}
}

// TestEachRuleOfTheEventsClausesNamesItsOwnFault holds five rules whose clause another rule also
// fails on most wrong records, so a test that reads the clause's status alone does not miss them.
func TestEachRuleOfTheEventsClausesNamesItsOwnFault(t *testing.T) {
	t.Parallel()
	event := func(m jobj, name string) jobj { return first(m["events"].(jobj)[name]) }
	for _, row := range []struct {
		clause, issue string
		change        func(m jobj)
	}{
		{"events.consumer-reads", "the consumer reads do not span phase ", func(m jobj) {
			m["consumer_reads"].(jobj)["first_at"] = phaseOf(m, 0)["ramp_end_at"]
		}},
		{"events.timings", "stored messages for 1 of its 2 sessions", func(m jobj) { event(m, "absent_recipients")["sessions"] = 2 }},
		{"events.timings", "has no receipt of 1 of its messages", func(m jobj) {
			editEvidence(event(m, "slow_recipients"), "messages_stored", func(stored *[]MovedMessage) { (*stored)[0].Stored.StreamSeq = 1 << 40 })
		}},
		{"events.timings", "stored no second message for 1 of its sessions", func(m jobj) {
			editEvidence(event(m, "slow_recipients"), "messages_stored", func(stored *[]MovedMessage) { *stored = (*stored)[:1] })
		}},
		{"events.timings", "does not show its old process ended before the message", func(m jobj) {
			for _, evidence := range event(m, "rolling_restart")["evidence"].([]any) {
				if evidence := evidence.(jobj); evidence["kind"] == "process_wait" {
					evidence["at"] = phaseOf(m, 0)["ended_at"]
				}
			}
		}},
	} {
		t.Run(row.issue, func(t *testing.T) {
			t.Parallel()
			m := judgeRunOf("h-v-event-faults")
			row.change(m)
			report := judgeOK(t, sideAJudges(), "h-v-event-faults", m, JudgeOptions{})
			i := slices.IndexFunc(report.Clauses, func(v ClauseVerdict) bool { return v.ID == row.clause })
			if i < 0 || !slices.ContainsFunc(report.Clauses[i].issues, func(issue string) bool { return strings.Contains(issue, row.issue) }) {
				t.Errorf("%s does not say %q\n%s", row.clause, row.issue, verdictText(report))
			}
		})
	}
}

func TestADriveRecordHoldsEachReadTwiceAlike(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(d jobj){
		"changed": func(d jobj) { d["answers"] = []any{} },
		"removed": func(d jobj) { delete(d, "answers") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			record, opts, err := judgeInputs(judgeRunOf("h-v-drive-events"), JudgeOptions{})
			if err != nil {
				t.Fatal(err)
			}
			drives := madeJSON[jobj](record.Drives)
			change(first(drives["resend_in_process"]))
			record.Drives = workloadRaw(drives)
			report, err := sideAJudges().judge(t.Context(), "h-v-drive-events", record, opts)
			if err != nil || statusOf(report, "drives.resends") != ClauseFail {
				t.Errorf("a drive whose field differs from its read reads %v\n%s", err, verdictText(report))
			}
		})
	}
}

func TestARunThatLosesOrRepeatsOneOfManyPhasesIsNotTheCommittedOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, says string
		change     func(phases []any, middle int) []any
	}{
		{"one phase lost", "run.effective.phases has 10 entries, not 11", func(phases []any, middle int) []any { return slices.Delete(phases, middle, middle+1) }},
		{"one phase repeated", "run.effective.phases has 12 entries, not 11", func(phases []any, middle int) []any { return slices.Insert(phases, middle, phases[middle]) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m := judgeRunOf("h-v-profiles")
			effective := m["run"].(jobj)["effective"].(jobj)
			phases := effective["phases"].([]any)
			changed := row.change(slices.Clone(phases), len(phases)/2)
			if clipMessage(workloadRaw(phases)) != clipMessage(workloadRaw(changed)) {
				t.Fatal("the two lists differ where a message shortens them, so this run shows nothing of what it leaves out")
			}
			effective["phases"] = changed
			judgeEvidence(t, "h-v-profiles", m, JudgeOptions{}, evidenceRow{clause: "run", says: row.says})
		})
	}
}

func TestALossJudgedWithALongerSettleDoesNotPass(t *testing.T) {
	const recounted = "its messages, follows, claims and transcripts show"
	c := madeFrom("runs/h-v-job-head.yaml")
	p := &c.phases[0]
	lost := p.Frames[len(p.Frames)-1]
	p.Frames = p.Frames[:len(p.Frames)-1]
	changes := c.changes()
	changes.Absences = append(changes.Absences, SessionAbsence{SessionID: lost.SessionID, From: lost.StoredAt.Add(c.run.Settle + 10*time.Second)})
	p.LostDeliveries = append(p.LostDeliveries, LostDelivery{SessionID: lost.SessionID, StreamSeq: lost.StreamSeq, Subject: lost.Subject, StoredAt: lost.StoredAt})
	p.Counts = new(p.recount(changes, c.run.Settle).summary)
	if p.Counts.Lost != 1 {
		t.Fatalf("the made record counts %+v, want one lost", *p.Counts)
	}
	m := c.jobj()
	m["recipient_changes"] = madeJSON[jobj](changes)
	if report := judgeOK(t, sideAJudges(), "h-v-job", m, JudgeOptions{}); strings.Contains(verdictText(report)+report.Error, recounted) {
		t.Fatalf("the loss does not count as its own run file has it:\n%s\n%s", report.Error, verdictText(report))
	}
	editRunFile(m, func(file jobj) { file["settle"].(jobj)["bound"] = (2 * c.run.Settle).String() })
	if report := judgeOK(t, sideAJudges(), "h-v-job", m, JudgeOptions{}); report.Passed || !strings.Contains(verdictText(report)+report.Error, recounted) {
		t.Fatalf("with a longer settle the loss reads %s:\n%s\n%s", report.Status, report.Error, verdictText(report))
	}
}

func TestTheStreamReadsAreWhatTheConsumersOfTheRunTook(t *testing.T) {
	t.Parallel()
	const read, unread, unseen = 700, 40, 30
	of := func(kind string, change func(*StreamReads)) func(*PhaseRecord) {
		return func(p *PhaseRecord) {
			reads := p.StreamReads[kind]
			change(&reads)
			p.StreamReads[kind] = reads
		}
	}
	listenerTook := func(deliveries int) func(*PhaseRecord) {
		return of(StreamReadListener, func(r *StreamReads) { r.Deliveries = deliveries })
	}
	times := func(consumers, deliveries float64) func(*PhaseRecord) {
		return of(StreamReadSession, func(r *StreamReads) {
			r.Consumers = int(float64(r.Consumers) * consumers)
			r.Deliveries, r.Bytes = int(float64(r.Deliveries)*deliveries), uint64(float64(r.Bytes)*deliveries)
		})
	}
	stopped := func(afterRamp time.Duration, consumers int) func(*PhaseRecord) {
		return func(p *PhaseRecord) {
			at, stop := p.RampEndAt.Add(afterRamp), &p.Stops[0]
			stop.StartedAt, stop.Delete.AnsweredAt = at, at.Add(time.Millisecond)
			for i := range stop.RoleHandBacks {
				stop.RoleHandBacks[i].AnsweredAt = at
			}
			of(StreamReadSession, func(r *StreamReads) { r.Consumers = consumers })(p)
		}
	}
	job, events := func() *madeCase { return madeFrom("runs/h-v-job-head.yaml") }, madeEvents
	for _, row := range []struct {
		name, check string
		make        func() *madeCase
		change      func(*PhaseRecord)
		says        string
	}{
		{"what a listener took after the comparison's last read", "h-v-job", job, listenerTook(read + unread), ""},
		{"none of what was unread at the comparison's last read", "h-v-job", job, listenerTook(read), ""},
		{"what it took in a minute in which nobody read its filter", "h-v-job", job, listenerTook(read + unread + unseen), ""},
		{"one delivery fewer than the comparison shows", "h-v-job", job, listenerTook(read - 1), "listener took 699 deliveries"},
		{"one delivery more than the stream held for it", "h-v-job", job, listenerTook(read + unread + unseen + 1), "listener took 771 deliveries"},
		{"a consumer that ended before the ramp did", "h-v-job", job, stopped(-time.Second, madeSessions+1), "5 consumers of the kind session"},
		{"one that ended before the first read, in the count", "h-v-job", job, stopped(time.Second, madeSessions+1), ""},
		{"one that ended before the first read, not in it", "h-v-job", job, stopped(time.Second, madeSessions), ""},
		{"one consumer more than those", "h-v-job", job, stopped(time.Second, madeSessions+2), "6 consumers of the kind session"},
		{"one that ended after the first read, not in the count", "h-v-job", job, stopped(10*time.Second, madeSessions), "4 consumers of the kind session"},
		{"twice the consumers and deliveries with no event", "h-v-job", job, times(2, 2), "8 consumers of the kind session"},
		{"twice the consumers and deliveries beside an event", "h-v-event-faults", events, times(2, 2), ""},
		{"half of the consumers beside an event", "h-v-event-faults", events, times(0.5, 1), "consumers of the kind session"},
		{"half of the deliveries beside an event", "h-v-event-faults", events, times(1, 0.5), "consumers of the kind session"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := row.make()
			p := &c.phases[0]
			p.ServiceConsumers.Consumers = append(p.ServiceConsumers.Consumers, serviceConsumerComparison{
				Name: "listener-machine-0", Durable: "listener-machine-0", Created: p.StartedAt.Add(-time.Minute), Samples: 2,
				FirstReadAt: p.RampEndAt.Add(5 * time.Second), LastReadAt: p.EndedAt.Add(-5 * time.Second), FilterSubjects: []string{"notifications.>"}, MaxDeliveredStreamSeq: read,
				Eligible: read, Excluded: map[string]int{exclusionUnreadConsumer: unread, exclusionNoMinuteFilter: unseen, "filter_mismatch": p.Counts.Stored - read - unread - unseen}})
			p.StreamReads[StreamReadListener] = StreamReads{Consumers: 1, Deliveries: read, Bytes: read * madeMessageBytes}
			row.change(p)
			p.StreamBytesRead = new(programStreamBytes(p.StreamReads))
			p.StreamBytesPerDelivered = StreamBytesPerDeliveredMessage(*p.StreamBytesRead, p.Counts.Delivered)
			report := judgeOK(t, sideAJudges(), row.check, c.jobj(), JudgeOptions{})
			if said := report.Error + verdictText(report); report.Passed != (row.says == "") || !strings.Contains(said, row.says) {
				t.Fatalf("the record reads %s, want it to say %q:\n%s", report.Status, row.says, said)
			}
		})
	}
}

// The replay sends its phase's webhooks itself, so the load says nothing of them.
func TestASendThatAsksForAConnectedSessionIsAnActionOfItsOwn(t *testing.T) {
	t.Parallel()
	due := judgeT0.Add(time.Minute)
	send := func(role int, status string) sentRequest {
		return sentRequest{kind: "send_role", target: contracts.RoleTopicPrefix + scheduleRoleID(role), status: status, window: "steady", scheduled: &due, started: due.Add(time.Millisecond), answered: due.Add(2 * time.Millisecond)}
	}
	lags := func(n int) LatencySummary { return latencySummary(slices.Repeat([]float64{1}, n)) }
	for _, row := range []struct {
		name   string
		change func(load *StepLoad, connected *sentRequest)
		says   string
	}{
		{name: "one message, one that finds no holder and one connected send"},
		{"a connected send too many", func(load *StepLoad, _ *sentRequest) { load.Lag[actionRoleSend] = lags(2) }, "how late 2 actions of the kind role_send"},
		{"a connected send too few", func(load *StepLoad, _ *sentRequest) { delete(load.Lag, actionRoleSend) }, "how late 0 actions of the kind role_send"},
		{"a later start than its request's", func(load *StepLoad, _ *sentRequest) { load.Lag[actionRoleSend] = latencySummary([]float64{2}) }, "how late 1 actions of the kind role_send"},
		{"a connected send answered 404", func(_ *StepLoad, connected *sentRequest) { connected.status = "404" }, "refused map[409:1] actions of the kind role_send, and its stored answers show map[404:1]"},
		{"a connected send that was accepted", func(_ *StepLoad, connected *sentRequest) { connected.status = "200" }, "refused map[409:1] actions of the kind role_send, and its stored answers show map[]"},
		{"a connected send that got no answer", func(load *StepLoad, connected *sentRequest) {
			connected.status = "transport_error"
			load.RefusedActions[actionRoleSend] = AxisRefusals{Unexplained: map[string]float64{loadTimeout: 1}}
			load.Refused[roleSendsAxis] = AxisRefusals{Expected: map[string]float64{"404": 1}, Unexplained: map[string]float64{loadTimeout: 1}}
		}, ""},
		{"a connected send that got no answer, counted twice", func(load *StepLoad, connected *sentRequest) {
			connected.status = "transport_error"
			load.RefusedActions[actionRoleSend] = AxisRefusals{Unexplained: map[string]float64{loadTimeout: 1, loadReset: 1}}
			load.Refused[roleSendsAxis] = AxisRefusals{Expected: map[string]float64{"404": 1}, Unexplained: map[string]float64{loadTimeout: 1}}
		}, "actions of the kind role_send, and its stored answers show map[transport_error:1]"},
		{"a connected send counted as a message", func(load *StepLoad, _ *sentRequest) {
			delete(load.Lag, actionRoleSend)
			load.Lag[actionMessage] = lags(3)
			load.RefusedActions = map[string]AxisRefusals{actionMessage: {Expected: map[string]float64{"404": 1, "409": 1}}}
		}, "how late 3 actions of the kind message"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var p jvPhase
			p.Name, p.StartedAt, p.RampEndAt, p.EndedAt = "made", judgeT0, judgeT0, judgeT0.Add(time.Hour)
			p.Load = &StepLoad{
				Lag:     map[string]LatencySummary{actionMessage: lags(2), actionRoleSend: lags(1), actionProfileSettle: lags(1)},
				Refused: map[string]AxisRefusals{roleSendsAxis: {Expected: map[string]float64{"404": 1, "409": 1}}},
				RefusedActions: map[string]AxisRefusals{actionMessage: {Expected: map[string]float64{"404": 1}},
					actionRoleSend: {Expected: map[string]float64{"409": 1}}},
			}
			sent := []sentRequest{send(7, "200"), send(1_000_000, "404"), send(firstConnectedRole, "409")}
			if row.change != nil {
				row.change(p.Load, &sent[2])
			}
			said := strings.Join(slices.Concat(p.lagIssues(sent), p.refusalIssues(sent)), "; ")
			if (said == "") != (row.says == "") || !strings.Contains(said, row.says) {
				t.Errorf("the phase reads %q, want it to say %q", said, row.says)
			}
		})
	}
}

func TestTheRegistrationsThatAPhaseOffersAreThoseItSent(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		offered, topics float64
		sent, held      float64
		events          []string
		says            string
	}{
		"as sent":                         {1, 3, 60, 180, nil, ""},
		"with the starts of its sessions": {1.1, 3, 60, 180, nil, ""},
		"twice as many offered":           {2, 3, 60, 180, nil, "offered 120 registrations, and its schedule sent 60"},
		"twice as many sent":              {1, 3, 120, 360, nil, "offered 60 registrations, and its schedule sent 120"},
		"twice the topics":                {1, 6, 60, 180, nil, "offered 6 topics in a registration, and its schedule sent 3"},
		"beside an event that registers":  {2, 3, 60, 180, []string{sideAEvents[0].name}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var p jvPhase
			p.Name, p.RampEndAt, p.EndedAt, p.Events = "made", judgeT0, judgeT0.Add(time.Minute), row.events
			p.Offered = workloadRaw(OfferedMeasures{RegistrationsPerS: row.offered, TopicsPerSession: row.topics})
			p.Load = &StepLoad{Steady: map[string]LoadCounts{"registrations_per_s": {Sent: row.sent}, "topics_per_session": {Sent: row.held}}}
			said := strings.Join(p.offeredRegistrationIssues(), "; ")
			if (said == "") != (row.says == "") || !strings.Contains(said, row.says) {
				t.Errorf("the phase reads %q, want it to say %q", said, row.says)
			}
		})
	}
}

// Each copy that an event keeps is held to the phase's own list, and each other piece of its evidence
// to the place of the run that shows it again.
func TestAnEventsEvidenceIsWhatItsRunShows(t *testing.T) {
	t.Parallel()
	base := once(madeEvents)
	rows := func(event, kind string, change func(rows []json.RawMessage) []json.RawMessage) func(jobj) {
		return func(m jobj) {
			editEvidence(first(m["events"].(jobj)[event]), kind, func(held *[]json.RawMessage) { *held = change(*held) })
		}
	}
	drop := func(from, n int) func([]json.RawMessage) []json.RawMessage {
		return func(rows []json.RawMessage) []json.RawMessage {
			at := from
			if from < 0 {
				at = len(rows) + from
			}
			return slices.Delete(slices.Clone(rows), at, at+n)
		}
	}
	swap := func(rows []json.RawMessage) []json.RawMessage {
		rows = slices.Clone(rows)
		rows[len(rows)-1], rows[len(rows)-2] = rows[len(rows)-2], rows[len(rows)-1]
		return rows
	}
	repeat := func(rows []json.RawMessage) []json.RawMessage { return append(slices.Clone(rows), rows[len(rows)-1]) }
	field := func(event, kind, name string, value any) func(jobj) {
		return func(m jobj) {
			editEvidence(first(m["events"].(jobj)[event]), kind, func(held *jobj) { (*held)[name] = value })
		}
	}
	last := func(m jobj, event string) jobj {
		evidence := first(m["events"].(jobj)[event])["evidence"].([]any)
		return evidence[len(evidence)-1].(jobj)
	}
	const restart, kill, reconnect = "rolling_restart", "kill_delivering_replica", "reconnect_all"
	for _, row := range []evidenceRow{
		{"as made", "", "", func(jobj) {}},
		{"the last registration dropped", "whole", "registration_transcripts ends after", rows(restart, "registration_transcripts", drop(-1, 1))},
		{"the last registration of a move dropped", "whole", "moved_registration_transcripts ends after", rows(kill, "moved_registration_transcripts", drop(-1, 1))},
		{"the last receipt dropped", "whole", "recipient_transcripts ends after", rows(kill, "recipient_transcripts", drop(-1, 1))},
		{"the last receipt after a move dropped", "whole", "post_move_recipient_transcripts ends after", rows(restart, "post_move_recipient_transcripts", drop(-1, 1))},
		{"the last ten receipts dropped", "whole", "recipient_transcripts ends after", rows(reconnect, "recipient_transcripts", drop(-10, 10))},
		{"a receipt in the middle dropped", "whole", "recipient_transcripts holds", rows(reconnect, "recipient_transcripts", drop(3, 1))},
		{"a registration in the middle dropped", "whole", "registration_transcripts holds", rows(reconnect, "registration_transcripts", drop(3, 1))},
		{"two receipts exchanged", "whole", "recipient_transcripts holds", rows(reconnect, "recipient_transcripts", swap)},
		{"a receipt twice", "whole", "recipient_transcripts holds", rows("slow_recipients", "recipient_transcripts", repeat)},
		{"no receipt at all", "whole", "recipient_transcripts ends after 0 rows", rows("revoke_credential", "recipient_transcripts", func([]json.RawMessage) []json.RawMessage { return []json.RawMessage{} })},
		{"a session's rows all dropped", "whole", "moved 4 sessions, and its registrations are of 3", rows(restart, "registration_transcripts", func(held []json.RawMessage) []json.RawMessage {
			return slices.DeleteFunc(slices.Clone(held), func(r json.RawMessage) bool { return madeJSON[RegistrationTranscript](r).SessionID == madeSession(1) })
		})},
		{"a stored message dropped", "whole", "leaves out 1 messages that the stream stored for it", rows(restart, "post_move_stored", drop(0, 1))},
		{"two waiting messages exchanged", "whole", "out of its order", rows(reconnect, "messages_waiting", swap)},
		{"a message of another size", "whole", "messages_stored holds the message", func(m jobj) {
			editEvidence(first(m["events"].(jobj)["absent_recipients"]), "messages_stored", func(held *[]MovedMessage) { (*held)[0].Stored.Bytes++ })
		}},
		{"a message by another path", "whole", "by the path \"topic\"", func(m jobj) {
			editEvidence(first(m["events"].(jobj)["revoke_credential"]), "sent_on_paths", func(held *[]PathMessage) { (*held)[0].Path = pathTopic })
		}},
		{"another receipt of a slow session", "whole", "slow_receipts is", func(m jobj) {
			editEvidence(first(m["events"].(jobj)["slow_recipients"]), "slow_receipts", func(held *[]SlowReceipt) { (*held)[1].ReceivedAt = (*held)[1].ReceivedAt.Add(time.Second) })
		}},
		{"a send refused that no answer shows", "whole", "refused_on_paths is", field("revoke_credential", "refused_on_paths", madeSession(madeEventSessions-1), 1)},
		{"a server that admitted no credential before", "whole", "admitted_before of session", field("revoke_credential", "admitted_before", "servers", jobServers[:2])},
		{"another process killed", "whole", "and the run started it as", field("kill_nats_server", "nats_down", "server_id", "NOTHER")},
		{"another server started", "whole", "and its evidence is of", func(m jobj) {
			first(m["events"].(jobj)["kill_nats_server"])["evidence"].([]any)[2].(jobj)["detail"] = `"nats-0"`
		}},
		{"a publish accepted before it was sent", "whole", "with a publish sent at", field("kill_nats_server", "stream_publish_accepted", "SentAt", madeAt(time.Hour))},
		{"another exit of the stopped listener", "whole", "process_wait is", field(restart, "process_wait", "exit_code", 3)},
		{"another address of the new listener", "whole", "v1_ready is", field(restart, "v1_ready", "address", "127.0.0.1:1")},
		{"an error beside made", "whole", "is made, and holds the error", func(m jobj) { first(m["events"].(jobj)[restart])["error"] = "late" }},
		{"an object that it does not store", "whole", "names the object", func(m jobj) { last(m, restart)["object"] = "event/1" }},
		{"evidence of another time", "whole", "out of its order", func(m jobj) { last(m, reconnect)["at"] = madeAt(0) }},
		{"evidence of another kind", "whole", "and its maker writes", func(m jobj) { last(m, reconnect)["kind"] = "receipts" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m := base()
			row.change(m)
			judgeEvidence(t, "h-v-event-faults", m, JudgeOptions{}, row)
		})
	}
}

// A listener that restarts a relay keeps the session's consumer, so NATS counts what comes again as a
// second delivery. One that makes the consumer again has NATS count it as a first one.
func TestAReceiptThatCameAgainIsAFirstOrASecondDeliveryAtNATS(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		took       StreamReads
		handedOver int
		says       string
	}{
		"by the consumer that was kept":        {StreamReads{Consumers: 1, Deliveries: 11, Redelivered: 1, Bytes: 1100}, 0, ""},
		"by a consumer made again":             {StreamReads{Consumers: 1, Deliveries: 11, Bytes: 1100}, 0, ""},
		"to a holder whose role went on":       {StreamReads{Consumers: 1, Deliveries: 12, Redelivered: 2, Bytes: 1200}, 1, ""},
		"more often than its role went on":     {StreamReads{Consumers: 1, Deliveries: 13, Redelivered: 3, Bytes: 1300}, 1, "holds 3 second deliveries to sessions, and its transcripts 0"},
		"one second delivery that no one read": {StreamReads{Consumers: 1, Deliveries: 12, Redelivered: 2, Bytes: 1200}, 0, "holds 2 second deliveries to sessions, and its transcripts 0"},
		"one first delivery too few":           {StreamReads{Consumers: 1, Deliveries: 10, Redelivered: 1, Bytes: 1000}, 0, "took 10 deliveries"},
		"one first delivery too many":          {StreamReads{Consumers: 1, Deliveries: 12, Bytes: 1200}, 0, "took 12 deliveries"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := jvPhase{PhaseMeasures: PhaseMeasures{Name: "made", StreamReads: map[string]StreamReads{StreamReadSession: row.took}, RoleForwards: make([]ForwardedRoleMessage, row.handedOver)}}
			read := readTranscripts{delivered: StreamReads{Deliveries: 11, Bytes: 1100}, again: 1}
			said := strings.Join(p.streamReadIssues(read, readRange{1, 1}), "; ")
			if (said == "") != (row.says == "") || !strings.Contains(said, row.says) {
				t.Errorf("the phase reads %q, want it to say %q", said, row.says)
			}
		})
	}
	t.Run("with its first receipt left out", func(t *testing.T) {
		t.Parallel()
		p := jvPhase{PhaseMeasures: PhaseMeasures{Name: "made", StreamReads: map[string]StreamReads{StreamReadSession: {Consumers: 1, Deliveries: 11, Redelivered: 1, Bytes: 1100}}}}
		said := strings.Join(p.streamReadIssues(readTranscripts{delivered: StreamReads{Deliveries: 10, Bytes: 1000}}, readRange{1, 1}), "; ")
		if !strings.Contains(said, "holds 1 second deliveries to sessions, and its transcripts 0") {
			t.Errorf("the phase reads %q", said)
		}
	})
}

func TestADurableMakesItsDeliveriesInOrder(t *testing.T) {
	t.Parallel()
	ids := []string{"first", "second", "third"}
	to := func(consumer, id string, count uint64) DriveMessage {
		return DriveMessage{Consumer: consumer, Receiver: consumer, EventID: id, Count: count}
	}
	nak := DriveMessage{EventID: "third", Count: 1}
	whole := []DriveMessage{to("holder", "first", 1), to("standby", "second", 1), to("standby", "third", 1), to("standby", "third", 2)}
	for name, row := range map[string]struct {
		deliveries, naks []DriveMessage
		says             string
	}{
		"one handed back and made again": {whole, []DriveMessage{nak}, ""},
		"made again, not handed back":    {whole, nil, "holds delivery 2 of third, and no hand-back of the one before"},
		"handed back twice":              {whole, []DriveMessage{nak, nak}, "hands delivery 1 of third back twice"},
		"the first delivery left out":    {slices.Delete(slices.Clone(whole), 2, 3), []DriveMessage{nak}, "holds delivery 1 of third to the standby as number 2"},
		"one after it resumed left out":  {[]DriveMessage{to("standby", "first", 1), to("standby", "third", 1)}, nil, "resumed at first, and holds no delivery of second"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var s driveSources
			s.redelivered(ids, "standby", row.deliveries, row.naks)
			said := strings.Join(s.issueList, "; ")
			if (said == "") != (row.says == "") || !strings.Contains(said, row.says) {
				t.Errorf("the deliveries read %q, want it to say %q", said, row.says)
			}
		})
	}
}

func TestEachKindOfActionIsHeldToWhatWasSent(t *testing.T) {
	t.Parallel()
	const churnAxis = "session_starts_and_ends_per_min"
	for name, row := range map[string]struct {
		counts map[string]int
		says   string
	}{
		"each kind as it was sent":        {map[string]int{actionQuestionMap: 2, actionChurn: 2, actionProfileSettle: 1}, ""},
		"no question map":                 {map[string]int{actionChurn: 2, actionProfileSettle: 1}, "holds the lag of none"},
		"fewer question maps than sent":   {map[string]int{actionQuestionMap: 1, actionProfileSettle: 1}, "the lag of 1 actions of the kind question_map"},
		"far more question maps":          {map[string]int{actionQuestionMap: 9, actionProfileSettle: 1}, "the lag of 9 actions of the kind question_map"},
		"fewer starts and ends than sent": {map[string]int{actionQuestionMap: 2, actionChurn: 1, actionProfileSettle: 1}, "the lag of 1 actions of the kind churn"},
		"no wait for the settle":          {map[string]int{actionQuestionMap: 2}, "waited 0 times"},
		"two waits for the settle":        {map[string]int{actionQuestionMap: 2, actionProfileSettle: 2}, "waited 2 times"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			two := LoadCounts{Planned: 2, Sent: 2, Accepted: 2}
			var p jvPhase
			p.Name, p.StartedAt, p.RampEndAt, p.EndedAt = "made", judgeT0, judgeT0, judgeT0.Add(time.Hour)
			p.Load = &StepLoad{Lag: map[string]LatencySummary{}, Steady: map[string]LoadCounts{questionMapAxis: two, churnAxis: two}}
			for kind, n := range row.counts {
				p.Load.Lag[kind] = latencySummary(slices.Repeat([]float64{1}, n))
			}
			said := strings.Join(p.lagIssues(nil), "; ")
			if (said == "") != (row.says == "") || !strings.Contains(said, row.says) {
				t.Errorf("the phase reads %q, want it to say %q", said, row.says)
			}
		})
	}
}

func TestTheLoadOfAReplayCountsNoWebhook(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*StepLoad)
		says   string
	}{
		{"none", func(*StepLoad) {}, ""},
		{"how late one began", func(l *StepLoad) { l.Lag[actionWebhook] = latencySummary([]float64{1}) }, "how late 1 actions of the kind webhook began"},
		{"one refused", func(l *StepLoad) {
			l.RefusedActions[actionWebhook] = AxisRefusals{Explained: map[string]float64{}, Unexplained: map[string]float64{}, Expected: map[string]float64{"401": 1}}
		}, "refused map[401:1] actions of the kind webhook"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := madeReplay()
			row.change(c.phases[0].Load)
			report := judgeOK(t, sideAJudges(), "h-v-replay", c.jobj(), JudgeOptions{})
			if said := report.Error + verdictText(report); report.Passed != (row.says == "") || !strings.Contains(said, row.says) {
				t.Fatalf("the record reads %s, want it to say %q:\n%s", report.Status, row.says, said)
			}
		})
	}
}

// Beside an event a message can lie unread, so only its request and its role's holder say whom it was for.
func TestAStoredMessageGoesWhereItsRequestAndItsRoleSay(t *testing.T) {
	t.Parallel()
	const (
		session, other = "load-session-a", "load-session-b"
		role           = "load-role-1"
		unsent         = "1 messages that no stored request of the phase sent"
		unheld         = "1 messages to a role on the subject of a session that did not hold it"
	)
	stored := madeAt(time.Minute)
	at := func(ms int) time.Time { return stored.Add(time.Duration(ms) * time.Millisecond) }
	send := func(kind, target, status string, started, answered int) []sentRequest {
		return []sentRequest{{kind: kind, target: target, source: "load-session-c", status: status, started: at(started), answered: at(answered)}}
	}
	claim := func(session, change string, asked, answered int) RoleClaim {
		return RoleClaim{Role: role, SessionID: session, Change: change, AskedAt: at(asked), AnsweredAt: new(at(answered))}
	}
	held := []RoleClaim{claim(session, ChangeClaim, -9000, -8999)}
	toRole := send("send_role", contracts.RoleTopicPrefix+role, "200", -1, 1)
	slow := send("send_role", contracts.RoleTopicPrefix+role, "200", -1000, 1)
	for _, row := range []struct {
		name    string
		subject string
		role    string
		event   string
		sent    []sentRequest
		claims  []RoleClaim
		says    string
	}{
		{"a role message to the session that held the role at its request", session, role, "", slow, append(held[:1:1], claim(other, ChangeClaim, -500, -499)), ""},
		{"a role message to a session that held the role for a part of its request", other, role, "", slow, append(held[:1:1], claim(other, ChangeClaim, -800, -799), claim(session, ChangeClaim, -500, -499)), ""},
		{"a role message to a session that gave the role up before its request", session, role, "", slow, append(held[:1:1], claim(other, ChangeClaim, -5000, -4999)), unheld},
		{"a role message to a session that takes the role after it", other, role, "", slow, append(held[:1:1], claim(other, ChangeClaim, 500, 501)), unheld},
		{"a direct message of its request", session, "", "absent_recipients", send("send_direct", session, "200", -1, 1), nil, ""},
		{"a direct message told as one to another session", other, "", "absent_recipients", send("send_direct", session, "200", -1, 1), nil, unsent},
		{"a direct message stored after an answer that left it open", session, "", "kill_nats_server", send("send_direct", session, "503", -2000, -1), nil, ""},
		{"a direct message stored after a request that got no answer", session, "", "kill_nats_server", send("send_direct", session, "timeout", -2000, -1), nil, ""},
		{"a direct message stored long after an answer that left it open", session, "", "kill_nats_server", send("send_direct", session, "503", -70_000, -61_000), nil, unsent},
		{"a direct message stored after an answer that refused it", session, "", "kill_nats_server", send("send_direct", session, "404", -2000, -1), nil, unsent},
		{"a direct message stored after its answer", session, "", "kill_nats_server", send("send_direct", session, "200", -2000, -1), nil, unsent},
		{"a direct message stored after an open answer with no event", session, "", "", send("send_direct", session, "503", -2000, -1), nil, unsent},
		{"a role message to its holder", session, role, "absent_recipients", toRole, held, ""},
		{"a role message told as one to another session", other, role, "absent_recipients", toRole, held, unheld},
		{"a role message told as one to another session with no event", other, role, "", toRole, held, unheld},
		{"a role message to the former holder", session, role, "absent_recipients", toRole, append(held[:1:1], claim(other, ChangeClaim, -5000, -4999)), unheld},
		{"a role message to either holder while the role changes hands", session, role, "absent_recipients", toRole, append(held[:1:1], claim(other, ChangeClaim, -5, 5)), ""},
		{"a role message that no request sent", session, role, "absent_recipients", nil, held, unsent},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m := StoredMessage{StreamSeq: 7, Subject: contracts.LegacyAgentSubject(row.subject), StoredAt: stored, SenderSession: "load-session-c", Role: row.role}
			if row.role != "" {
				m.EventID, m.KeepUntil = "made", stored.Add(roleholder.KeptRoleWindow)
			}
			p := jvPhase{PhaseMeasures: PhaseMeasures{Name: "made", RampEndAt: madeAt(0), EndedAt: madeAt(time.Hour)}, StoredMessages: []StoredMessage{m}}
			if row.event != "" {
				p.Events = []string{row.event}
			}
			said := strings.Join(p.addressedIssues(row.sent, nil, RecipientChanges{Claims: row.claims}.ledger()), "; ")
			if row.says == "" && said != "" || !strings.Contains(said, row.says) {
				t.Errorf("the phase says %q, want %q", said, row.says)
			}
		})
	}
}

// The drive of an undecodable envelope stores a role's frame for a session without the role on purpose.
func TestOnlyADriveStoresARolesMessageForASessionWithoutIt(t *testing.T) {
	t.Parallel()
	stored := madeAt(time.Minute)
	for event, says := range map[string]string{"undecodable_role_envelope": "", "absent_recipients": "1 messages to a role on the subject of a session that did not hold it"} {
		p := jvPhase{PhaseMeasures: PhaseMeasures{Name: "made", Events: []string{event}},
			StoredMessages: []StoredMessage{{StreamSeq: 7, Subject: contracts.LegacyAgentSubject("load-session-a"), Role: "load-role-1", EventID: "made", StoredAt: stored, KeepUntil: stored.Add(roleholder.KeptRoleWindow), Control: true}}}
		if said := strings.Join(p.addressedIssues(nil, nil, RecipientChanges{}.ledger()), "; "); says == "" && said != "" || !strings.Contains(said, says) {
			t.Errorf("beside %s the phase says %q, want %q", event, said, says)
		}
	}
}

func TestAWakeIsOnTheLaneOfWakes(t *testing.T) {
	t.Parallel()
	const wrong = "1 wakes of the harness's own messages on another subject, from a session or with no event id"
	for _, row := range []struct{ subject, sender, event, says string }{
		{bus.LegionWakeTopic, "", "made", ""},
		{bus.LegionWakeTopic + "-changed", "", "made", wrong},
		{bus.LegionWakeTopic, "load-session-a", "made", wrong},
		{bus.LegionWakeTopic, "", "", wrong},
	} {
		p := jvPhase{PhaseMeasures: PhaseMeasures{Name: "made", Events: []string{"absent_recipients"}},
			StoredMessages: []StoredMessage{{StreamSeq: 7, Subject: row.subject, SenderSession: row.sender, EventID: row.event, Family: wakeFamily, StoredAt: madeAt(time.Minute), Control: true}}}
		if said := strings.Join(p.addressedIssues(nil, nil, RecipientChanges{}.ledger()), "; "); row.says == "" && said != "" || !strings.Contains(said, row.says) {
			t.Errorf("a wake on %s from %q with the id %q reads %q, want %q", row.subject, row.sender, row.event, said, row.says)
		}
	}
}

// A lost message fails its run. Told as one to a session that was absent, it only counts as that.
func TestALostMessageIsNoMessageToAnAbsentSession(t *testing.T) {
	t.Parallel()
	const present, absent, sender = 2, 1, 3
	for _, row := range []struct {
		name         string
		told         int
		role         string
		clause, says string
	}{
		{"a direct message that was lost", present, "", "events.no-loss", "lost"},
		{"a direct message told as one to an absent session", absent, "", "whole", "messages that no stored request of the phase sent"},
		{"a role message that was lost", present, "load-role-lost", "events.no-loss", "lost"},
		{"a role message told as one to an absent session", absent, "load-role-lost", "whole", "messages to a role on the subject of a session that did not hold it"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			judgeEvidence(t, "h-v-event-faults", madeLost(present, row.told, sender, row.role).jobj(), JudgeOptions{}, evidenceRow{clause: row.clause, says: row.says})
		})
	}
}

// A phase only counts the messages that no session follows, so a lost one counted there would be gone.
func TestAPhaseLeavesOutNoMessageThatASessionFollowed(t *testing.T) {
	t.Parallel()
	const subject = "notifications.github.made.added"
	const nobody, inProject = contracts.AgentTopicPrefix + "load-session-nobody", contracts.AgentTopicPrefix + "load.load-session-nobody"
	const counts = "counts 1 messages as ones that no session follows, on a session's own lane or a subject that a session followed, the first "
	lost := func(role, subject string) *madeCase {
		c := madeLost(2, 2, 3, role)
		p := &c.phases[0]
		p.StoredMessages, p.UnfollowedStored[subject] = p.StoredMessages[:len(p.StoredMessages)-1], 1
		c.recountAs(p)
		return c
	}
	left := func(c *madeCase, subject string) *madeCase {
		p := &c.phases[0]
		p.UnfollowedStored[madeFamilySubject(eventline.SubjectFamily(subject))]--
		p.UnfollowedStored[subject]++
		c.recountAs(p)
		return c
	}
	follows := func(c *madeCase, from, until time.Duration) *madeCase {
		p := &c.phases[0]
		last := p.StoredMessages[len(p.StoredMessages)-1].StoredAt // each event of the phase has ended then
		for _, at := range []time.Duration{from, until} {
			r := c.registration(madeSession(0), c.listeners()[0], last.Add(at), last.Add(at+time.Millisecond))
			if at == from {
				r.Topics = append(r.Topics, subject)
			}
			p.Registrations = append(p.Registrations, r)
		}
		return c
	}
	for name, row := range map[string]struct {
		make func() *madeCase
		says string
	}{
		"a subject that no session follows": {func() *madeCase { return left(madeEvents(), subject) }, ""},
		"a subject that a session followed for ten seconds": {func() *madeCase { return left(follows(madeEvents(), 30*time.Second, 40*time.Second), subject) },
			counts + subject},
		"a lost message": {func() *madeCase { return lost("", contracts.LegacyAgentSubject(madeSession(2))) }, counts + contracts.LegacyAgentSubject(madeSession(2))},
		"a lost message on the lane of a session of no run":      {func() *madeCase { return lost("", nobody) }, counts + nobody},
		"a lost role message on the lane of a session of no run": {func() *madeCase { return lost("load-role-lost", nobody) }, counts + nobody},
		"a lost message on the project lane of such a session":   {func() *madeCase { return lost("", inProject) }, counts + inProject},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			refusal := evidenceRow{}
			if row.says != "" {
				refusal = evidenceRow{clause: "events.counts", says: row.says}
			}
			judgeEvidence(t, "h-v-event-faults", row.make().jobj(), JudgeOptions{}, refusal)
		})
	}
}

func TestAStoredMessageNamesTheSenderOfItsRequest(t *testing.T) {
	t.Parallel()
	const (
		direct = "notifications.agent.load-session-b"
		topic  = "notifications.team.made"
	)
	stored := madeAt(time.Minute)
	send := func(source string) sentRequest {
		return sentRequest{kind: "send_direct", target: "load-session-b", source: source, status: "200", started: stored.Add(-time.Millisecond), answered: stored.Add(time.Millisecond)}
	}
	publish := func(source string) sentRequest {
		return sentRequest{kind: "publish", target: topic, source: source, status: answerPubAck, seq: 7, started: stored.Add(-time.Millisecond), answered: stored.Add(time.Millisecond)}
	}
	for _, row := range []struct {
		name, subject, sender string
		sent                  []sentRequest
		says                  string
	}{
		{"a direct message of its request", direct, "load-session-a", []sentRequest{send("load-session-a")}, ""},
		{"a direct message of one of two requests at that moment", direct, "load-session-a", []sentRequest{send("load-session-c"), send("load-session-a")}, ""},
		{"a direct message of another sender", direct, "load-session-c", []sentRequest{send("load-session-a")}, "1 messages from another sender"},
		{"a direct message of no sender", direct, "", []sentRequest{send("load-session-a")}, "1 messages from another sender"},
		{"a direct message of a request that names no sender", direct, "load-session-a", []sentRequest{send("")}, "1 messages from another sender"},
		{"a publish of its sender", topic, "load-session-a", []sentRequest{publish("load-session-a")}, ""},
		{"a publish of no sender", topic, "", []sentRequest{publish("")}, ""},
		{"a publish of another sender", topic, "load-session-c", []sentRequest{publish("load-session-a")}, "does not hold 1 messages"},
		{"a webhook's message from a session", "notifications.github.made.push", "load-session-a", []sentRequest{publish("load-session-a")}, "1 messages from a sender that no stored request names"},
	} {
		for beside, events := range map[string][]string{"": nil, " beside an event": {"absent_recipients"}} {
			t.Run(row.name+beside, func(t *testing.T) {
				t.Parallel()
				p := jvPhase{PhaseMeasures: PhaseMeasures{Name: "made", RampEndAt: madeAt(0), EndedAt: madeAt(time.Hour), Events: events},
					StoredMessages: []StoredMessage{{StreamSeq: 7, Subject: row.subject, StoredAt: stored, SenderSession: row.sender}}}
				said := strings.Join(slices.Concat(p.publishedIssues(row.sent), p.addressedIssues(row.sent, nil, RecipientChanges{}.ledger())), "; ")
				if row.says == "" && said != "" || !strings.Contains(said, row.says) {
					t.Errorf("the phase says %q, want %q", said, row.says)
				}
			})
		}
	}
}

// An acknowledgement belongs to the window that it came in, as the driver samples it, whenever its
// message was due.
func TestAnAcknowledgementCountsInTheWindowItCameIn(t *testing.T) {
	t.Parallel()
	m := madeFrom(memoryRunFile).jobj()
	phase := phaseOf(m, 0)
	rampEnd := made(time.Parse(time.RFC3339Nano, phase["ramp_end_at"].(string)))
	moved := 0
	rewriteParts(m, func(line jobj) bool {
		row, _ := line["value"].(jobj)
		if line["kind"] == "request_answer" && row["phase"] == phase["name"] && row["step"] == phase["step"] && row["status"] == answerPubAck {
			moved++
			row["scheduled_at"] = rampEnd.Add(-time.Millisecond)
		}
		return true
	})
	if moved != 1 {
		t.Fatalf("the made step holds %d acknowledged messages, want 1", moved)
	}
	phase["answers"].(jobj)["publish"].(jobj)["from_schedule"] = madeJSON[jobj](LatencySummary{})
	if report := judgeOK(t, sideAJudges(), "h-v-memory", m, JudgeOptions{}); !report.Passed {
		t.Errorf("a step with an acknowledgement of a message that was due in its ramp reads %s: %s\n%s", report.Status, report.Error, verdictText(report))
	}
}

// What a phase sent of an axis differs from its plan only by the actions that started past an end of
// the window. Each row that names one is held to the schedule, to the latest start of its kind and to
// the stored requests, so none can stand for an action that never started.
func TestARoleLeavesTheRegistrationsOfASessionOnlyWhileItIsHandedBack(t *testing.T) {
	t.Parallel()
	const session, role = "load-session-00000001", "load-role-1"
	at := func(seconds int) time.Time { return judgeT0.Add(time.Duration(seconds) * time.Second) }
	change := func(what string, seconds int) RoleClaim {
		return RoleClaim{Role: role, Change: what, SessionID: session, AskedAt: at(seconds), AnsweredAt: new(at(seconds))}
	}
	own, topic := contracts.AgentTopicPrefix+session, contracts.RoleTopicPrefix+role
	for name, row := range map[string]struct {
		claims []RoleClaim
		wrong  bool
	}{
		"held":                          {[]RoleClaim{change(ChangeClaim, 1)}, true},
		"handed back":                   {[]RoleClaim{change(ChangeClaim, 1), change(ChangeHandBack, 2)}, false},
		"handed back and held again":    {[]RoleClaim{change(ChangeClaim, 1), change(ChangeHandBack, 2), change(ChangeClaim, 3)}, true},
		"handed back after it was read": {[]RoleClaim{change(ChangeClaim, 1), change(ChangeHandBack, 9)}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := &judgeView{rec: &EndRecord{Attempt: AttemptRecord{StartedAt: at(0), EndedAt: at(60)}}, changes: &RecipientChanges{
				Follows: []FollowChange{{SessionID: session, Change: ChangeFollow, Topics: []string{own, topic}, AskedAt: at(0), AnsweredAt: new(at(0))}}, Claims: row.claims}}
			later, wrong := RegistrationTranscript{SessionID: session, Topics: []string{own}, SentAt: at(5), At: at(5), Status: http.StatusOK}, sessionFaults{}
			v.noteTopics(map[askedFollow]RegistrationTranscript{{session, at(5).UnixNano()}: later}, nil, wrong)
			if (len(wrong) > 0) != row.wrong {
				t.Errorf("a registration without the role reads %v, want it wrong: %v", wrong, row.wrong)
			}
		})
	}
}

// A refused registration is left out of what its session follows only while an event explains it, the
// session came back with the same topics, and nothing for it was lost.
func TestARefusedRegistrationIsLeftOutOnlyWhereItsSessionLostNothing(t *testing.T) {
	t.Parallel()
	const session, event = "load-session-00000001", "kill_nats_server"
	at := func(seconds int) time.Time { return judgeT0.Add(time.Duration(seconds) * time.Second) }
	own, other, more := []string{contracts.AgentTopicPrefix + session}, []string{"notifications.team.other"}, []string{contracts.AgentTopicPrefix + session, "notifications.team.more"}
	change := func(what string, seconds int, topics []string) FollowChange {
		return FollowChange{SessionID: session, Change: what, Topics: topics, AskedAt: at(seconds), AnsweredAt: new(at(seconds))}
	}
	type refusal struct {
		follows []FollowChange
		asked   RegistrationTranscript
		row     LoadError
		phase   PhaseMeasures
		steps   []float64
	}
	refused := func(follows []FollowChange, topics []string) *refusal {
		return &refusal{follows: follows, asked: RegistrationTranscript{SessionID: session, Topics: topics, SentAt: at(13), At: at(14), Status: http.StatusServiceUnavailable},
			row: LoadError{Event: new(event), Action: actionChurn, SessionID: new(session), Status: "503", StartedAt: at(13), EndedAt: at(14)}}
	}
	// In the stepped schedule no event explains a refusal, which the step counts so.
	stepped := func(change func(r *refusal)) func(r *refusal) {
		return func(r *refusal) {
			r.steps, r.row.Event = []float64{1, 10}, nil
			r.phase.Load = &StepLoad{RefusedActions: map[string]AxisRefusals{actionChurn: {Unexplained: map[string]float64{"503": 1}}}}
			change(r)
		}
	}
	restarted := []FollowChange{change(ChangeFollow, 1, own), change(ChangeStop, 12, nil), change(ChangeFollow, 15, own)}
	delivery := []LostDelivery{{SessionID: session, StreamSeq: 1}}
	const foreign = "registrations of other topics than their session follows"
	for name, row := range map[string]struct {
		made   *refusal
		change func(r *refusal)
		says   string
	}{
		"then accepted with the same topics":  {refused(restarted, own), nil, ""},
		"at its session's first start":        {refused(restarted[2:], own), nil, ""},
		"with more topics, then accepted":     {refused(append(restarted[:1:1], change(ChangeFollow, 15, more)), more), nil, ""},
		"with what its session follows still": {refused(restarted[:1], own), func(r *refusal) { r.row.Event = nil }, ""},
		"with topics that it never follows":   {refused(restarted, other), nil, foreign},
		"that no event explains":              {refused(restarted, own), func(r *refusal) { r.row.Event = nil }, foreign},
		"that another session's row explains": {refused(restarted, own), func(r *refusal) { r.row.SessionID = new("load-session-00000002") }, foreign},
		"that a row of another time explains": {refused(restarted, own), func(r *refusal) { r.row.StartedAt, r.row.EndedAt = at(20), at(21) }, foreign},
		"before its event began": {refused([]FollowChange{change(ChangeFollow, 1, own), change(ChangeStop, 2, nil), change(ChangeFollow, 5, own)}, own), func(r *refusal) {
			r.asked.SentAt, r.asked.At, r.row.StartedAt, r.row.EndedAt = at(3), at(4), at(3), at(4)
		}, foreign},
		"by a session that never came back":  {refused(restarted[:2], own), nil, foreign},
		"before a follow that got no answer": {refused(restarted, own), func(r *refusal) { r.follows = slices.Clone(r.follows); r.follows[2].AnsweredAt = nil }, foreign},
		"with one undecided delivery":        {refused(restarted, own), func(r *refusal) { r.phase.UndecidedDeliveries = delivery }, foreign},
		"with one lost delivery":             {refused(restarted, own), func(r *refusal) { r.phase.LostDeliveries = delivery }, foreign},
		"with a lost message of its own role": {refused(restarted, own), func(r *refusal) {
			r.phase.LostDeliveries = []LostDelivery{{SessionID: "load-session-00000002", OwedTo: session}}
		}, foreign},
		"of the stepped schedule":                            {refused(restarted, own), stepped(func(*refusal) {}), ""},
		"of the stepped schedule, with no line of its own":   {refused(restarted, own), stepped(func(r *refusal) { r.row.SessionID = new("load-session-00000002") }), foreign},
		"of the stepped schedule, which its step leaves out": {refused(restarted, own), stepped(func(r *refusal) { r.phase.Load.RefusedActions = nil }), foreign},
		"of the stepped schedule, counted as explained": {refused(restarted, own), stepped(func(r *refusal) {
			r.phase.Load.RefusedActions[actionChurn] = AxisRefusals{Explained: map[string]float64{"503": 1}}
		}), foreign},
		"of the stepped schedule, by a session that never came back": {refused(restarted[:2], own), stepped(func(*refusal) {}), foreign},
		"of the stepped schedule, with one undecided delivery":       {refused(restarted, own), stepped(func(r *refusal) { r.phase.UndecidedDeliveries = delivery }), foreign},
		"of the stepped schedule, with one lost delivery":            {refused(restarted, own), stepped(func(r *refusal) { r.phase.LostDeliveries = delivery }), foreign},
		"of the stepped schedule, beside an event":                   {refused(restarted, own), stepped(func(r *refusal) { r.phase.Events = []string{event} }), foreign},
		"of the stepped schedule, beside a planted fault":            {refused(restarted, own), stepped(func(r *refusal) { r.phase.Fault = new("drop_after_storage") }), foreign},
		"counted as unexplained in a phase that is not stepped":      {refused(restarted, own), stepped(func(r *refusal) { r.steps = nil }), foreign},
		"with a lost delivery to another one":                        {refused(restarted, own), func(r *refusal) { r.phase.LostDeliveries = []LostDelivery{{SessionID: "load-session-00000002"}} }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := row.made
			r.phase.PreparedAt = at(0)
			if row.change != nil {
				row.change(r)
			}
			r.phase.Name = "made"
			v := &judgeView{rec: &EndRecord{Attempt: AttemptRecord{StartedAt: at(0), EndedAt: at(60)}}, changes: &RecipientChanges{Follows: r.follows},
				run:    &EffectiveRun{Run: RunFile{Phases: []RunPhase{{Name: "made", Steps: r.steps}}}},
				events: map[string][]jvEvent{event: {{StartedAt: at(10), EndedAt: new(at(30))}}}, phases: []jvPhase{{PhaseMeasures: r.phase}}}
			wrong := sessionFaults{}
			v.noteTopics(map[askedFollow]RegistrationTranscript{{session, r.asked.SentAt.UnixNano()}: r.asked}, []LoadError{r.row}, wrong)
			if _, said := wrong[row.says]; said != (row.says != "") || len(wrong) > 1 || row.says == "" && len(wrong) > 0 {
				t.Errorf("the registration reads %v, want it to say %q", wrong, row.says)
			}
		})
	}
}

// The start of a session that was refused and made again is one action with two registrations.
func TestARefusedStartThatWasMadeAgainAddsNoAction(t *testing.T) {
	t.Parallel()
	const session = "load-session-00000001"
	at := func(seconds int) time.Time { return judgeT0.Add(time.Duration(seconds) * time.Second) }
	own := []string{contracts.AgentTopicPrefix + session}
	for name, row := range map[string]struct {
		change func(p *jvPhase, failed []LoadError, changes *RecipientChanges)
		says   string
	}{
		"as it was made again": {func(*jvPhase, []LoadError, *RecipientChanges) {}, ""},
		"with one action more": {func(p *jvPhase, _ []LoadError, _ *RecipientChanges) {
			p.Load.Lag[actionChurn] = LatencySummary{Count: 2}
		}, "holds 1 registrations that its schedule sent, and began 2 actions"},
		"with no line of its own": {func(_ *jvPhase, failed []LoadError, _ *RecipientChanges) { failed[0].SessionID = new("another") }, "holds 2 registrations that its schedule sent, and began 1 actions"},
		"by a session that lost one": {func(p *jvPhase, _ []LoadError, _ *RecipientChanges) {
			p.LostDeliveries = []LostDelivery{{SessionID: session}}
		}, "holds 2 registrations that its schedule sent, and began 1 actions"},
		"beside a claim that ended before it registered": {func(p *jvPhase, failed []LoadError, _ *RecipientChanges) {
			p.Load.Lag[actionKeepClaim] = LatencySummary{Count: 1}
			failed[1] = LoadError{Action: actionKeepClaim, SessionID: new("another"), Status: loadTimeout, StartedAt: at(20), EndedAt: at(30)}
		}, ""},
		"beside a claim that registered and then failed": {func(p *jvPhase, failed []LoadError, _ *RecipientChanges) {
			p.Load.Lag[actionKeepClaim] = LatencySummary{Count: 1}
			failed[1] = LoadError{Action: actionKeepClaim, SessionID: new(session), Status: loadTimeout, StartedAt: at(15), EndedAt: at(30)}
		}, "holds 1 registrations that its schedule sent, and began 2 actions"},
		"of a running session, whose keep-alive tried again": {func(p *jvPhase, failed []LoadError, _ *RecipientChanges) {
			failed[0].Action = actionRegistration
			p.Load.Lag = map[string]LatencySummary{actionRegistration: {Count: 1}}
			p.Registrations = workloadRaw([]RegistrationTranscript{{SessionID: session, Topics: own, SentAt: at(13), At: at(14), Status: http.StatusServiceUnavailable},
				{SessionID: session, Topics: own, SentAt: at(15), At: at(15), Status: http.StatusOK, KeepAlive: true}})
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := jvPhase{PhaseMeasures: PhaseMeasures{Name: "stepped", PreparedAt: at(0), StartedAt: at(1), EndedAt: at(60), Load: &StepLoad{Lag: map[string]LatencySummary{actionChurn: {Count: 1}},
				RefusedActions: map[string]AxisRefusals{actionChurn: {Unexplained: map[string]float64{"503": 1}}}}}, Frames: json.RawMessage("[]"), Stops: json.RawMessage("[]"),
				Registrations: workloadRaw([]RegistrationTranscript{{SessionID: session, Topics: own, SentAt: at(13), At: at(14), Status: http.StatusServiceUnavailable}, {SessionID: session, Topics: own, SentAt: at(15), At: at(15), Status: http.StatusOK}})}
			failed := []LoadError{{Action: actionChurn, SessionID: new(session), Status: "503", StartedAt: at(13), EndedAt: at(14)}, {Action: actionMessage}}
			changes := &RecipientChanges{Follows: []FollowChange{{SessionID: session, Change: ChangeStop, AskedAt: at(12), AnsweredAt: new(at(12))}, {SessionID: session, Change: ChangeFollow, Topics: own, AskedAt: at(15), AnsweredAt: new(at(15))}}}
			row.change(&p, failed, changes)
			v := &judgeView{changes: changes, phases: []jvPhase{p}, run: &EffectiveRun{Run: RunFile{Phases: []RunPhase{{Name: "stepped", Steps: []float64{1, 10}}}}}}
			said := strings.Join(v.registrationIssues(p, failed), "; ")
			if (said == "") != (row.says == "") || !strings.Contains(said, row.says) {
				t.Errorf("the phase reads %q, want it to say %q", said, row.says)
			}
		})
	}
}

// A listener that deleted the consumer of a session which had come back makes it again, and says so.
func TestAConsumerMadeAgainMovesTheStartOfItsSession(t *testing.T) {
	t.Parallel()
	const session, topic = "load-session-00000001", "notifications.team.one"
	at := func(seconds int) time.Time { return judgeT0.Add(time.Duration(seconds) * time.Second) }
	own := []string{contracts.AgentTopicPrefix + session, topic}
	const unsaid, jumped = "which no listener says that it made again", "consumers made again past a message of their session"
	const other = "load-session-00000002"
	direct := func(to, status string, started, answered int) *workloadAnswer {
		return &workloadAnswer{Kind: "send_direct", SessionID: &to, Status: status, StartedAt: at(started), At: at(answered)}
	}
	publish := func(seq uint64, started, answered int) *workloadAnswer {
		return &workloadAnswer{Kind: "publish", Subject: new(topic), StreamSeq: &seq, Transport: answerJetStream, Status: answerPubAck, StartedAt: at(started), At: at(answered)}
	}
	webhook := func(route string) *workloadAnswer {
		return &workloadAnswer{Kind: actionWebhook, Route: &route, Status: "200", StartedAt: at(6), At: at(7)}
	}
	sends := func(all ...*workloadAnswer) []*workloadAnswer { return all }
	received := func(subject string, seqs ...uint64) (frames []FrameTranscript) {
		for _, seq := range seqs {
			frames = append(frames, FrameTranscript{Subject: subject, StreamSeq: seq, StoredAt: at(12)})
		}
		return frames
	}
	none := func(*DriveLogLine, *StoredMessage, []RegistrationTranscript) {}
	for name, row := range map[string]struct {
		change   func(line *DriveLogLine, stored *StoredMessage, registrations []RegistrationTranscript)
		says     string
		sends    []*workloadAnswer
		receipts []FrameTranscript
		follows  string
	}{
		"as its listener says":           {func(*DriveLogLine, *StoredMessage, []RegistrationTranscript) {}, "", nil, nil, ""},
		"with no line of a listener":     {func(l *DriveLogLine, _ *StoredMessage, _ []RegistrationTranscript) { l.Msg = "another line" }, unsaid, nil, nil, ""},
		"with a line of another session": {func(l *DriveLogLine, _ *StoredMessage, _ []RegistrationTranscript) { l.Attrs["session_id"] = "another" }, unsaid, nil, nil, ""},
		"with a line of another start":   {func(l *DriveLogLine, _ *StoredMessage, _ []RegistrationTranscript) { l.Attrs["consumer_start"] = "400" }, unsaid, nil, nil, ""},
		"with a line from before it came back": {func(l *DriveLogLine, _ *StoredMessage, _ []RegistrationTranscript) {
			l.Attrs["time"] = at(4).Format(time.RFC3339Nano)
		}, unsaid, nil, nil, ""},
		"with a line from after it was told": {func(l *DriveLogLine, _ *StoredMessage, _ []RegistrationTranscript) {
			l.Attrs["time"] = at(40).Format(time.RFC3339Nano)
		}, unsaid, nil, nil, ""},
		"past a message of its own":      {func(_ *DriveLogLine, m *StoredMessage, _ []RegistrationTranscript) { m.Subject = own[0] }, jumped, nil, nil, ""},
		"past a message that it follows": {func(_ *DriveLogLine, m *StoredMessage, _ []RegistrationTranscript) { m.Subject = topic }, jumped, nil, nil, ""},
		"at a message of its own": {func(_ *DriveLogLine, m *StoredMessage, _ []RegistrationTranscript) {
			m.Subject, m.StreamSeq = own[0], 300
		}, "", nil, nil, ""},
		"and resumes where it was before":                   {func(_ *DriveLogLine, _ *StoredMessage, r []RegistrationTranscript) { r[2].ResumeSeq = 99 }, "resume elsewhere", nil, nil, ""},
		"past a send of the ramp":                           {none, jumped, sends(direct(session, "200", 6, 7)), nil, ""},
		"past a send of the ramp that got no answer":        {none, jumped, sends(direct(session, "transport_error", 6, 7)), nil, ""},
		"past a send that the stream may hold":              {none, jumped, sends(direct(session, "503", 6, 7)), nil, ""},
		"past a send that the listener refused":             {none, "", sends(direct(session, "404", 6, 7)), nil, ""},
		"past a send of the ramp to another session":        {none, "", sends(direct(other, "200", 6, 7)), nil, ""},
		"past a send that was on its way":                   {none, jumped, sends(direct(session, "200", 7, 13)), nil, ""},
		"past no send that was made after the consumer":     {none, "", sends(direct(session, "200", 13, 70)), nil, ""},
		"past a publish that it follows":                    {none, jumped, sends(publish(150, 6, 7)), nil, ""},
		"beside a send that it received":                    {none, "", sends(direct(session, "200", 7, 13)), received(own[0], 300), ""},
		"beside two sends that it received":                 {none, "", sends(direct(session, "200", 7, 13), direct(session, "200", 7, 13)), received(own[0], 300, 301), ""},
		"past one of two sends":                             {none, jumped, sends(direct(session, "200", 7, 13), direct(session, "200", 7, 13)), received(own[0], 300), ""},
		"past one of two sends, and the other came twice":   {none, jumped, sends(direct(session, "200", 7, 13), direct(session, "200", 7, 13)), received(own[0], 300, 300), ""},
		"past a send, beside another topic's message":       {none, jumped, sends(direct(session, "200", 7, 13)), received(topic, 300), ""},
		"past a publish, beside another of its topic":       {none, jumped, sends(publish(150, 7, 13)), received(topic, 300), ""},
		"past a publish, beside a message of its own":       {none, jumped, sends(publish(150, 7, 13)), received(own[0], 300), ""},
		"past a webhook that it does not follow":            {none, "", sends(webhook("/webhook/github")), nil, ""},
		"past a webhook of GitHub, following GitHub topics": {none, jumped, sends(webhook("/webhook/github")), nil, contracts.GithubTopicPrefix + "example-org.>"},
		"past a webhook of Slack, following GitHub topics":  {none, "", sends(webhook("/webhook/slack")), nil, contracts.GithubTopicPrefix + "example-org.>"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			own := own
			if row.follows != "" {
				own = append(slices.Clone(own), row.follows)
			}
			registration := func(seconds int, resume, start uint64) RegistrationTranscript {
				return RegistrationTranscript{SessionID: session, ClientInstanceID: "made", ListenerInstance: "a", Topics: own, SentAt: at(seconds), At: at(seconds), Status: http.StatusOK, ResumeSeq: resume, ResumePresent: resume > 0, ConsumerStart: start}
			}
			registrations := []RegistrationTranscript{registration(5, 0, 100), registration(30, 99, 300), registration(50, 299, 300)}
			line := DriveLogLine{Line: 1, Msg: consumerMadeAgain, Attrs: map[string]string{"session_id": session, "consumer_start": "300", "time": at(12).Format(time.RFC3339Nano)}}
			stored := StoredMessage{StreamSeq: 200, Subject: contracts.AgentTopicPrefix + "load-session-00000002", StoredAt: at(9)}
			row.change(&line, &stored, registrations)
			cache := newJudgeCache()
			frames, answers := []FrameTranscript{}, []byte{}
			for _, frame := range row.receipts {
				frame.SessionID, frame.ListenerInstance, frame.ReceivedAt = session, "a", at(55)
				frames = append(frames, frame)
			}
			for i, send := range row.sends {
				send.RequestID, send.Phase, send.Step = uint64(i+1), new("stepped"), new(0)
				send.MS = float64(send.At.Sub(send.StartedAt)) / float64(time.Millisecond)
				answers = append(append(answers, workloadRaw(workloadEventLine{send.At, "request_answer", send})...), '\n')
			}
			p := jvPhase{PhaseMeasures: PhaseMeasures{Name: "stepped", Step: new(0), PreparedAt: at(0), StartedAt: at(1), RampEndAt: at(8), EndedAt: at(60), RequestAnswers: &ObservationParts{Parts: []string{"answers"}}},
				Frames: workloadRaw(frames), Stops: json.RawMessage("[]"), Registrations: workloadRaw(registrations),
				StoredMessages: []StoredMessage{{StreamSeq: 99, StoredAt: at(4)}, stored, {StreamSeq: 500, StoredAt: at(55)}}, cache: cache}
			in := &JudgeInput{Record: &EndRecord{EventParts: []ObjectRef{sumOf("answers", "", answers)}, ProcessOutput: []ProcessOutput{{Program: programListener, Streams: []OutputStream{{Parts: []OutputPart{{Object: "out"}}}}}}},
				Attempt: keptParts{keptLines: encodedLine(map[string][]DriveLogLine{"out": {line}}), "answers": answers}, cache: cache}
			read := in.newReadPositions(t.Context(), &judgeView{rec: in.Record, phases: []jvPhase{p}})
			said := strings.Join(read.issues, "; ")
			if (said == "") != (row.says == "") || !strings.Contains(said, row.says) {
				t.Errorf("the session reads %q, want it to say %q", said, row.says)
			}
			if told := row.says != unsaid; (read.again[0] == 1) != told {
				t.Errorf("the judge counts %v consumers made again, want one: %v", read.again, told)
			}
		})
	}
}

func TestAForwardGoesToASessionThatHeldItsRole(t *testing.T) {
	t.Parallel()
	const former, holder, role = "load-session-a", "load-session-b", "load-role-1"
	const unheld = "1 messages to a role on the subject of a session that did not hold it"
	stored := madeAt(time.Minute)
	claim := func(session string, before time.Duration) RoleClaim {
		return RoleClaim{Role: role, SessionID: session, Change: ChangeClaim, AskedAt: stored.Add(-before), AnsweredAt: new(stored.Add(-before))}
	}
	claims := []RoleClaim{claim(former, 10*time.Second), claim(holder, time.Second)}
	for name, row := range map[string]struct {
		kept time.Duration
		to   string
		says string
	}{
		"to the holder": {5 * time.Second, holder, ""},
		"to the one that held the role when it was resolved": {5 * time.Second, former, ""},
		"to one that gave the role up before it was kept":    {500 * time.Millisecond, former, unheld},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			kept := StoredMessage{StreamSeq: 6, Role: role, EventID: "made", StoredAt: stored.Add(-row.kept), KeepUntil: stored.Add(roleholder.KeptRoleWindow - row.kept)}
			forward := kept
			forward.StreamSeq, forward.Subject, forward.StoredAt = 7, contracts.LegacyAgentSubject(row.to), stored
			p := jvPhase{PhaseMeasures: PhaseMeasures{Name: "made", RampEndAt: madeAt(0), EndedAt: madeAt(time.Hour)}, StoredMessages: []StoredMessage{forward}}
			said := strings.Join(p.addressedIssues(nil, map[uint64]StoredMessage{7: kept}, RecipientChanges{Claims: claims}.ledger()), "; ")
			if row.says == "" && said != "" || !strings.Contains(said, row.says) {
				t.Errorf("the phase says %q, want %q", said, row.says)
			}
		})
	}
}

// An event disconnects sessions and has their consumers made again, but it moves no client: each still
// resumes after the last message that it answered.
func TestAClientResumesWhereItWasBesideAnEvent(t *testing.T) {
	t.Parallel()
	const session, client, next = "load-session-00000001", "first", "next"
	const resumes, begins, starts = "registrations that resume elsewhere", "consumers that start elsewhere", "before its last start, or past the end of the stream"
	at := func(ms int) time.Time { return judgeT0.Add(time.Duration(ms) * time.Millisecond) }
	registration := func(client string, ms int, resume, start uint64) RegistrationTranscript {
		return RegistrationTranscript{SessionID: session, ClientInstanceID: client, ListenerInstance: "a", SentAt: at(ms), At: at(ms + 1), Status: http.StatusOK, ResumeSeq: resume, ResumePresent: resume > 0, ConsumerStart: start}
	}
	frame := func(seq uint64, received, answered int) FrameTranscript {
		return FrameTranscript{SessionID: session, ListenerInstance: "a", StreamSeq: seq, ReceivedAt: at(received), AnswerWord: bus.RelayReplyDone, AnsweredAt: at(answered)}
	}
	refused := func(client string, ms int, resume, start uint64) RegistrationTranscript {
		r := registration(client, ms, resume, start)
		r.Status = http.StatusServiceUnavailable
		return r
	}
	first := registration(client, 1000, 0, 100)
	for name, row := range map[string]struct {
		frames        []FrameTranscript
		registrations []RegistrationTranscript
		says          string
	}{
		"after the last message that it answered":          {[]FrameTranscript{frame(150, 2000, 2001)}, []RegistrationTranscript{first, registration(client, 5000, 150, 100)}, ""},
		"before its consumer's start, having read nothing": {nil, []RegistrationTranscript{first, registration(client, 5000, 99, 100)}, ""},
		"before the start of a consumer that was made again": {[]FrameTranscript{frame(150, 2000, 2001)}, []RegistrationTranscript{first, registration(client, 5000, 150, 300),
			registration(client, 6000, 299, 300)}, ""},
		"before a message that it had not answered yet": {[]FrameTranscript{frame(150, 2000, 2001), frame(160, 4000, 9000)}, []RegistrationTranscript{first, registration(client, 5000, 150, 100)}, ""},
		"after a message that it had not answered yet":  {[]FrameTranscript{frame(150, 2000, 2001), frame(160, 4000, 9000)}, []RegistrationTranscript{first, registration(client, 5000, 160, 100)}, resumes},
		"before a message that it answered at that moment": {[]FrameTranscript{frame(150, 2000, 2001), frame(160, 4999, 5000)}, []RegistrationTranscript{first, registration(client, 5000, 150, 100),
			registration(client, 7000, 160, 100)}, ""},
		"before a message whose answer has yet to move its place": {[]FrameTranscript{frame(150, 2000, 2001), frame(160, 4949, 4950)}, []RegistrationTranscript{first, registration(client, 5000, 150, 100),
			registration(client, 7000, 160, 100)}, ""},
		"before a message that it answered a while ago":      {[]FrameTranscript{frame(150, 2000, 2001), frame(160, 4799, 4800)}, []RegistrationTranscript{first, registration(client, 5000, 150, 100)}, resumes},
		"before a message that it had answered":              {[]FrameTranscript{frame(150, 2000, 2001)}, []RegistrationTranscript{first, registration(client, 5000, 149, 100)}, resumes},
		"after a message that it never had":                  {[]FrameTranscript{frame(150, 2000, 2001)}, []RegistrationTranscript{first, registration(client, 5000, 170, 100)}, resumes},
		"nowhere, though it had answered a message":          {[]FrameTranscript{frame(150, 2000, 2001)}, []RegistrationTranscript{first, registration(client, 5000, 0, 100)}, resumes},
		"nowhere, as the next client of its session":         {[]FrameTranscript{frame(150, 2000, 2001)}, []RegistrationTranscript{first, registration(next, 5000, 0, 100)}, ""},
		"as the next client, where the last one was":         {[]FrameTranscript{frame(150, 2000, 2001)}, []RegistrationTranscript{first, registration(next, 5000, 150, 100)}, resumes},
		"refused, after the last message that it answered":   {[]FrameTranscript{frame(150, 2000, 2001)}, []RegistrationTranscript{first, refused(client, 5000, 150, 0)}, ""},
		"refused, before a message that it had answered":     {[]FrameTranscript{frame(150, 2000, 2001)}, []RegistrationTranscript{first, refused(client, 5000, 149, 0)}, resumes},
		"refused at its first start":                         {nil, []RegistrationTranscript{refused(client, 1000, 0, 0), registration(client, 1200, 0, 100)}, ""},
		"refused at its first start, after a message":        {nil, []RegistrationTranscript{refused(client, 1000, 99, 0)}, resumes},
		"refused, with a consumer":                           {nil, []RegistrationTranscript{first, refused(client, 5000, 99, 100)}, "refused registrations that start a consumer"},
		"with a consumer that starts before its last one":    {nil, []RegistrationTranscript{first, registration(client, 5000, 99, 90)}, starts},
		"with a consumer past the end of the stream":         {nil, []RegistrationTranscript{first, registration(client, 5000, 99, 700)}, starts},
		"with a first consumer before the stream's end":      {nil, []RegistrationTranscript{registration(client, 1000, 0, 90)}, begins},
		"with a first consumer past the stream's end":        {nil, []RegistrationTranscript{registration(client, 1000, 0, 700)}, begins},
		"as the next client, with an earlier consumer":       {nil, []RegistrationTranscript{first, registration(next, 5000, 0, 90)}, begins},
		"as the next client, with one past the stream's end": {nil, []RegistrationTranscript{first, registration(next, 5000, 0, 700)}, begins},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := jvPhase{PhaseMeasures: PhaseMeasures{Name: "one-times", Step: new(0), PreparedAt: at(0), StartedAt: at(1), RampEndAt: at(2), EndedAt: at(60_000), Events: []string{"reconnect_all"}, RequestAnswers: &ObservationParts{}},
				Frames: workloadRaw(row.frames), Stops: json.RawMessage("[]"), Registrations: workloadRaw(row.registrations),
				StoredMessages: []StoredMessage{{StreamSeq: 99, StoredAt: at(500)}, {StreamSeq: 200, StoredAt: at(1500)}, {StreamSeq: 600, StoredAt: at(5500)}, {StreamSeq: 650, StoredAt: at(9000)}}}
			in := &JudgeInput{Record: &EndRecord{}, Attempt: keptParts{}}
			said := strings.Join(in.newReadPositions(t.Context(), &judgeView{rec: in.Record, phases: []jvPhase{p}}).issues, "; ")
			if (said == "") != (row.says == "") || !strings.Contains(said, row.says) {
				t.Errorf("the client reads %q, want it to say %q", said, row.says)
			}
		})
	}
}

// No clause of a stepped schedule fails on what the system refused past the load that it serves, so the
// not-served clause is where a reader sees it.
func TestTheNotServedClauseNamesWhatEachStepWasRefused(t *testing.T) {
	t.Parallel()
	refused := func(unexplained map[string]float64) AxisRefusals {
		return AxisRefusals{Explained: map[string]float64{"500": 9}, Unexplained: unexplained, Expected: map[string]float64{"404": 9}}
	}
	for name, row := range map[string]struct {
		change func(c *madeCase)
		says   string
	}{
		"nothing": {func(*madeCase) {}, "; in the 6 step(s) of its schedule the system refused nothing that no event explains"},
		"two kinds and three statuses in one step, and none in the others": {func(c *madeCase) {
			c.phases[1].Load.RefusedActions = map[string]AxisRefusals{actionRegistration: refused(map[string]float64{})}
			c.phases[3].Load.RefusedActions = map[string]AxisRefusals{actionRegistration: refused(map[string]float64{"503": 4}), actionMessage: refused(map[string]float64{"timeout": 1, "503": 2})}
		}, "; refusals that no event explains: step stepped/3: 2 message (503), 1 message (timeout), 4 registration (503)"},
		"one in each of two steps": {func(c *madeCase) {
			c.phases[2].Load.RefusedActions = map[string]AxisRefusals{actionMessage: refused(map[string]float64{"503": 1})}
			c.phases[4].Load.RefusedActions = map[string]AxisRefusals{actionWebhook: refused(map[string]float64{"502": 3})}
		}, "; refusals that no event explains: step stepped/2: 1 message (503); step stepped/4: 3 webhook (502)"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := madeFrom(memoryRunFile)
			row.change(c)
			record, opts, err := judgeInputs(c.jobj(), JudgeOptions{})
			if err != nil {
				t.Fatal(err)
			}
			in := &JudgeInput{Record: record, Run: c.run, Attempt: opts.Attempt, cache: newJudgeCache()}
			if said := sharedVerdict(t.Context(), in, readJudgeView(in), "memory."+notServedClause).Detail; !strings.HasSuffix(said, row.says) {
				t.Errorf("the clause says %q, want it to end with %q", said, row.says)
			}
		})
	}
}

func TestASessionSettlesEachMessageThatItReceived(t *testing.T) {
	t.Parallel()
	c := madeFrom("runs/h-v-job-head.yaml")
	frame := &c.phases[0].Frames[2]
	frame.AnswerWord, frame.AnsweredAt, frame.ReceiptAt = "", time.Time{}, nil
	want := "phase " + c.phases[0].Name + " holds 1 receipts that a session did not settle, with nothing that kept it from it, the first of " + frame.SessionID + " at " + frame.ReceivedAt.Format(time.RFC3339Nano)
	report := judgeOK(t, sideAJudges(), "h-v-job", c.jobj(), JudgeOptions{})
	if report.Passed || report.Error != want {
		t.Errorf("the record reads %s: %q, want only %q\n%s", report.Status, report.Error, want, verdictText(report))
	}
}

// A step counts each keep-alive that was not accepted since the last step's record, and stores a line
// for it. The harness's own end of a session's call is no refusal.
func TestAKeepAliveThatWasNotAcceptedCountsInItsStep(t *testing.T) {
	t.Parallel()
	type keepAlives struct {
		transcripts []RegistrationTranscript
		lines       []LoadError
		stops       []StopTranscript
		counted     map[int]float64
	}
	const none = "and no transcript shows it"
	last := len(madeFrom("runs/h-v-memory.yaml").phases) - 1
	for name, row := range map[string]struct {
		change func(k *keepAlives, before, own PhaseRecord)
		says   string
	}{
		"as the driver stores it":             {func(*keepAlives, PhaseRecord, PhaseRecord) {}, ""},
		"with its line taken away":            {func(k *keepAlives, _, _ PhaseRecord) { k.lines = nil }, "with no stored refusal and no stop that ended it"},
		"with one more in the count":          {func(k *keepAlives, _, _ PhaseRecord) { k.counted[last] = 2 }, "refused of the kind keep_alive, and its stored calls show map[] explained, map[503:1] not"},
		"with none in the count":              {func(k *keepAlives, _, _ PhaseRecord) { k.counted = nil }, "refused of the kind keep_alive, and its stored calls show map[] explained, map[503:1] not"},
		"counted in the step before":          {func(k *keepAlives, _, _ PhaseRecord) { k.counted = map[int]float64{last - 1: 1} }, "refused of the kind keep_alive, and its stored calls show map[] explained, map[] not"},
		"with no transcript":                  {func(k *keepAlives, _, _ PhaseRecord) { k.transcripts = nil }, none},
		"with a transcript of another status": {func(k *keepAlives, _, _ PhaseRecord) { k.transcripts[0].Status = http.StatusGatewayTimeout }, none},
		"with a transcript of another time": {func(k *keepAlives, _, _ PhaseRecord) {
			k.transcripts[0].SentAt = k.transcripts[0].SentAt.Add(-time.Millisecond)
		}, none},
		"with an accepted registration in its place": {func(k *keepAlives, _, _ PhaseRecord) {
			k.transcripts[0].KeepAlive, k.transcripts[0].KeepAliveLagMS = false, 0
		}, none},
		"between two steps, which no transcript shows": {func(k *keepAlives, before, own PhaseRecord) {
			between := own.PreparedAt.Add(before.ComparisonCutAt.Sub(own.PreparedAt) / 2)
			k.transcripts, k.lines[0].StartedAt, k.lines[0].EndedAt = nil, between, between.Add(10*time.Millisecond)
		}, ""},
		"that got no answer": {func(k *keepAlives, _, _ PhaseRecord) { k.transcripts[0].Status, k.lines[0].Status = 0, loadTimeout }, "counts"},
		"that its session's stop ended": {func(k *keepAlives, _, _ PhaseRecord) {
			k.lines, k.counted, k.transcripts[0].Status, k.transcripts[0].Err = nil, nil, 0, context.Canceled.Error()
			k.stops = []StopTranscript{{StartedAt: k.transcripts[0].At.Add(time.Millisecond)}}
		}, ""},
		"that ended long before its session's stop": {func(k *keepAlives, _, _ PhaseRecord) {
			k.lines, k.counted, k.transcripts[0].Status, k.transcripts[0].Err = nil, nil, 0, context.Canceled.Error()
			k.stops = []StopTranscript{{StartedAt: k.transcripts[0].At.Add(time.Minute)}}
		}, "with no stored refusal and no stop that ended it"},
		"that ended with no stop": {func(k *keepAlives, _, _ PhaseRecord) {
			k.lines, k.counted, k.transcripts[0].Status, k.transcripts[0].Err = nil, nil, 0, context.Canceled.Error()
		}, "with no stored refusal and no stop that ended it"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := madeFrom("runs/h-v-memory.yaml")
			p := &c.phases[last]
			sent := p.RampEndAt.Add(time.Minute)
			r := c.registration(madeSession(0), c.listeners()[0], sent, sent.Add(10*time.Millisecond))
			r.KeepAlive, r.KeepAliveLagMS, r.Status, r.Err, r.ConsumerStart = true, 1, http.StatusServiceUnavailable, "the listener is full", 0
			k := &keepAlives{transcripts: []RegistrationTranscript{r}, counted: map[int]float64{last: 1},
				lines: []LoadError{{Action: actionKeepAlive, SessionID: &r.SessionID, Program: programListener, Listener: &r.ListenerInstance, Status: "503", Error: r.Err, ScheduledAt: sent, StartedAt: r.SentAt, EndedAt: r.At}}}
			row.change(k, c.phases[last-1], *p)
			for _, transcript := range k.transcripts {
				p.Registrations = append(p.Registrations, transcript)
				if transcript.KeepAlive {
					p.Offered.KeepAlivesPerS += 1 / p.EndedAt.Sub(p.RampEndAt).Seconds()
				}
			}
			for _, stop := range k.stops {
				stop.SessionID, stop.ListenerInstance, stop.ClientInstanceID, stop.Deleted = r.SessionID, r.ListenerInstance, r.ClientInstanceID, new(true)
				stop.RoleHandBacks = []RoleHandBack{}
				stop.Delete = StopAnswer{Status: http.StatusOK, AnsweredAt: stop.StartedAt.Add(time.Millisecond), TookMS: 1}
				p.Stops = append(p.Stops, stop)
			}
			for _, line := range k.lines {
				c.part(workloadEventLine{line.EndedAt, loadErrorRow, line})
			}
			for step, n := range k.counted {
				c.phases[step].Load.RefusedActions[actionKeepAlive] = AxisRefusals{Explained: map[string]float64{}, Unexplained: map[string]float64{"503": n}, Expected: map[string]float64{}}
			}
			said := c.refusedCalls(t)
			if (said == "") != (row.says == "") || !strings.Contains(said, row.says) {
				t.Errorf("the record reads %q, want it to say %q", said, row.says)
			}
		})
	}
}

// refusedCalls is what the judge says of the record's refused calls.
func (c *madeCase) refusedCalls(t *testing.T) string {
	t.Helper()
	record, opts, err := judgeInputs(c.jobj(), JudgeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	in := &JudgeInput{Record: record, Run: c.run, Attempt: opts.Attempt, cache: newJudgeCache()}
	return strings.Join(in.failedCallIssues(t.Context(), readJudgeView(in), in.eventRows(t.Context())), "; ")
}

func TestOnlyAnActionThatCrossedTheWindowsEndMovesWhatWasSent(t *testing.T) {
	t.Parallel()
	run := made(newMadeRecord(committedRunFiles, "runs/h-v-job-head.yaml", testHarnessCommit, judgeTestRun)).run
	step, seed := owedSteps(run)[0], run.Run.Seed
	actions := loadActions(&EventContext{}, made(buildRampedSchedule(step.profile, seed, step.ramp, step.duration)), ScheduleRunOptions{profileReads: func(int) bool { return true }})
	const push = "webhook_deliveries_per_s/github/push"
	counts := map[string]int{}
	for _, action := range actions {
		counts[action.kind]++
	}
	end, late := step.ramp+step.duration, time.Millisecond
	crossing := func(kind, axis string, edge time.Duration) CrossedAction {
		last := loadAction{at: -1}
		for _, action := range actions {
			if action.kind == kind && action.at < edge && action.at > last.at && slices.ContainsFunc(action.axes, func(a axisLoad) bool { return a.axis == axis }) {
				last = action
			}
		}
		if last.at < 0 {
			t.Fatalf("the schedule holds no %s before %s", kind, edge)
		}
		c := CrossedAction{Action: kind, DueAt: judgeT0.Add(last.at), StartedAt: judgeT0.Add(edge + late), Axes: map[string]float64{}}
		for _, a := range last.axes {
			c.Axes[a.axis] += a.n
		}
		return c
	}
	came, went := crossing(actionQuestionMap, questionMapAxis, step.ramp), crossing(actionQuestionMap, questionMapAxis, end)
	planned, minutes := step.planned(actions)
	busiest, quiet := time.Duration(-1), time.Duration(-1)
	for minute, n := range minutes {
		if n == planned["burst"] {
			busiest = minute
		}
	}
	for minute := range minutes {
		if minute > 0 && minute != busiest && minute-1 != busiest {
			quiet = minute
		}
	}
	toBusiest := crossing(actionWebhook, "burst", step.ramp+busiest*time.Minute)
	toQuiet := crossing(actionWebhook, "burst", step.ramp+quiet*time.Minute)
	raised := toBusiest.Axes["burst"]
	hook := crossing(actionWebhook, push, end)
	earlier := crossing(actionWebhook, push, step.ramp+step.duration/2)
	unsent := func(c CrossedAction) []LoadError {
		return []LoadError{{Action: c.Action, ScheduledAt: c.DueAt, Cause: &LoadCause{Action: c.Action}}}
	}
	request := func(c CrossedAction, started time.Time) sentRequest {
		return sentRequest{kind: c.Action, scheduled: &c.DueAt, started: started, answered: started.Add(late)}
	}
	shown := func(c CrossedAction) []sentRequest { return []sentRequest{request(c, c.StartedAt.Add(late))} }
	with := func(c CrossedAction, change func(*CrossedAction)) CrossedAction {
		change(&c)
		return c
	}
	for _, row := range []struct {
		name    string
		axis    string
		more    float64
		crossed []CrossedAction
		sent    []sentRequest
		change  func(*jvPhase)
		says    string
		failed  []LoadError
	}{
		{name: "all in their window", axis: questionMapAxis},
		{name: "a webhook that was not sent, since the one it depends on was refused", axis: push, more: -hook.Axes[push], failed: unsent(hook)},
		{name: "a webhook that was not sent beside one that crossed", axis: push, more: -hook.Axes[push] - earlier.Axes[push], crossed: []CrossedAction{hook}, sent: shown(hook), failed: unsent(earlier),
			change: func(p *jvPhase) {
				p.Load.Lag[actionWebhook] = latencySummary(slices.Repeat([]float64{60_000}, counts[actionWebhook]-1))
			}},
		{name: "a webhook that was not sent and counts as sent", axis: push, failed: unsent(hook), says: "of " + push + ", and planned"},
		{name: "two fewer beside one that was not sent", axis: push, more: -2 * hook.Axes[push], failed: unsent(hook), says: "of " + push + ", and planned"},
		{name: "one fewer beside a refusal that depends on nothing", axis: push, more: -hook.Axes[push], failed: []LoadError{{Action: actionWebhook, ScheduledAt: hook.DueAt}}, says: "of " + push + ", and planned"},
		{name: "one due before the window and started in it", axis: questionMapAxis, more: 1, crossed: []CrossedAction{came}},
		{name: "one due in the window and started after it", axis: questionMapAxis, more: -1, crossed: []CrossedAction{went}},
		{name: "one across each end", axis: questionMapAxis, crossed: []CrossedAction{came, went}},
		{name: "a webhook that its request shows", axis: push, more: -1, crossed: []CrossedAction{hook}, sent: shown(hook)},
		{name: "fewer in a phase that an event disturbed", axis: questionMapAxis, more: -1, change: func(p *jvPhase) { p.Events = []string{sideAEvents[0].name} }},

		{name: "one more in the busiest minute", axis: "burst", more: raised, crossed: []CrossedAction{toBusiest}, sent: shown(toBusiest)},
		{name: "one more in a quieter minute", axis: "burst", crossed: []CrossedAction{toQuiet}, sent: shown(toQuiet)},

		{name: "a higher burst that no row names", axis: "burst", more: raised, says: "of burst, and planned"},
		{name: "a higher burst beside an action between two quieter minutes", axis: "burst", more: raised, crossed: []CrossedAction{toQuiet}, sent: shown(toQuiet), says: "of burst, and planned"},
		{name: "a lower burst beside an action between two quieter minutes", axis: "burst", more: -raised, crossed: []CrossedAction{toQuiet}, sent: shown(toQuiet), says: "of burst, and planned"},
		{name: "the planned burst beside an action into its busiest minute", axis: "burst", crossed: []CrossedAction{toBusiest}, sent: shown(toBusiest), says: "of burst, and planned"},
		{name: "one more that no row names", axis: questionMapAxis, more: 1, says: "of question_map_per_s, and planned"},
		{name: "one fewer that no row names", axis: questionMapAxis, more: -1, says: "of question_map_per_s, and planned"},
		{name: "one more beside a row of one that went out", axis: questionMapAxis, more: 1, crossed: []CrossedAction{went}, says: "of question_map_per_s, and planned"},
		{name: "one more of an axis that its row does not hold", axis: push, more: 1, crossed: []CrossedAction{came}, says: "of " + push + ", and planned"},
		{name: "a row that no difference bears out", axis: questionMapAxis, crossed: []CrossedAction{came}, says: "of question_map_per_s, and planned"},
		{name: "a row twice", axis: questionMapAxis, more: 2, crossed: []CrossedAction{came, came}, says: "its schedule holds no such action"},
		{name: "a due time that the schedule does not hold", axis: questionMapAxis, more: 1, says: "its schedule holds no such action",
			crossed: []CrossedAction{with(came, func(c *CrossedAction) { c.DueAt = c.DueAt.Add(time.Nanosecond) })}},
		{name: "more of the axis than the action is", axis: questionMapAxis, more: 2, says: "its schedule holds no such action",
			crossed: []CrossedAction{with(came, func(c *CrossedAction) { c.Axes = map[string]float64{questionMapAxis: 2} })}},
		{name: "a start in the minute it was due in", axis: questionMapAxis, says: "which is no later minute of its window",
			crossed: []CrossedAction{with(went, func(c *CrossedAction) { c.StartedAt = c.DueAt.Add(time.Nanosecond) })}},
		{name: "a start before it was due", axis: questionMapAxis, more: -1, says: "which is no later minute of its window",
			crossed: []CrossedAction{with(went, func(c *CrossedAction) { c.StartedAt = judgeT0 })}},
		{name: "a start later than the latest of its kind", axis: questionMapAxis, more: -1, says: "later than the latest of its kind",
			crossed: []CrossedAction{with(went, func(c *CrossedAction) { c.StartedAt = c.StartedAt.Add(2 * time.Minute) })}},
		{name: "a row in place of a question map that never started", axis: questionMapAxis, more: -1, crossed: []CrossedAction{went}, says: "actions of the kind question_map, and its schedule holds",
			change: func(p *jvPhase) {
				p.Load.Lag[actionQuestionMap] = latencySummary(slices.Repeat([]float64{60_000}, counts[actionQuestionMap]-1))
			}},
		{name: "a row in place of a webhook that never started", axis: push, more: -1, crossed: []CrossedAction{hook}, says: "no stored request shows it"},
		{name: "a webhook whose request started in the window", axis: push, more: -1, crossed: []CrossedAction{hook}, sent: []sentRequest{request(hook, hook.DueAt.Add(time.Nanosecond))}, says: "no stored request shows it"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var p jvPhase
			p.Name, p.StartedAt = "made", judgeT0
			p.Load = &StepLoad{Steady: map[string]LoadCounts{}, Lag: map[string]LatencySummary{}, Crossed: row.crossed}
			for _, axis := range []string{questionMapAxis, push} {
				p.Load.Steady[axis] = LoadCounts{Planned: planned[axis], Sent: planned[axis]}
			}
			p.Load.Steady[row.axis] = LoadCounts{Planned: planned[row.axis], Sent: planned[row.axis] + row.more}
			for kind, n := range counts {
				p.Load.Lag[kind] = latencySummary(slices.Repeat([]float64{60_000}, n))
			}
			if row.change != nil {
				row.change(&p)
			}
			said := strings.Join((&JudgeInput{cache: newJudgeCache()}).crossedIssues(p, step, seed, row.sent, row.failed), "; ")
			if (said == "") != (row.says == "") || !strings.Contains(said, row.says) {
				t.Errorf("the phase reads %q, want it to say %q", said, row.says)
			}
		})
	}
	whole := madeFrom("runs/h-v-job-head.yaml")
	p := &whole.phases[0]
	came.DueAt, came.StartedAt = p.StartedAt.Add(came.DueAt.Sub(judgeT0)), p.StartedAt.Add(came.StartedAt.Sub(judgeT0))
	p.Load.Crossed, p.Load.Lag[actionQuestionMap] = []CrossedAction{came}, latencySummary(slices.Repeat([]float64{60_000}, counts[actionQuestionMap]))
	sent := p.Load.Steady[questionMapAxis]
	sent.Sent, sent.Accepted = sent.Sent+1, sent.Accepted+1
	p.Load.Steady[questionMapAxis] = sent
	p.Load.Steady["burst"] = LoadCounts{Planned: planned["burst"], Sent: planned["burst"], Accepted: planned["burst"]}
	if report := judgeOK(t, sideAJudges(), "h-v-job", whole.jobj(), JudgeOptions{}); !report.Passed {
		t.Errorf("a whole record with one action across the window's start reads %s: %s\n%s", report.Status, report.Error, verdictText(report))
	}
}

func TestALaterDeliveryNeedsAReloadBetweenItsStoringAndItsReceipt(t *testing.T) {
	t.Parallel()
	at := func(ms int) time.Time { return judgeT0.Add(time.Duration(ms) * time.Millisecond) }
	reload := func(from, until int) []HarnessReload {
		return []HarnessReload{{StartedAt: at(from), EndedAt: at(until)}}
	}
	for _, row := range []struct {
		name      string
		delivered int
		reloads   []HarnessReload
		reloaded  int
		fails     bool
	}{
		{"no reload", 2, nil, 0, true},
		{"a reload that ran at the storing", 2, reload(900, 1100), 1, false},
		{"a reload that ran at the receipt", 2, reload(1900, 2100), 1, false},
		{"a reload that ran in between", 2, reload(1400, 1600), 1, false},
		{"a reload that ended before the storing", 2, reload(500, 999), 0, true},
		{"a reload that began after the receipt", 2, reload(2001, 2500), 0, true},
		{"a first delivery beside a reload", 1, reload(1400, 1600), 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := jvPhase{Registrations: []byte(`[]`), Stops: []byte(`[]`), Frames: workloadRaw([]FrameTranscript{
				{SessionID: "load-session-00000001", StreamSeq: 7, Delivered: row.delivered, StoredAt: at(1000), ReceivedAt: at(2000)},
			})}
			read := p.readTranscripts(nil, nil, nil, row.reloads)
			said := strings.Join(read.issues, "; ")
			if read.reloaded != row.reloaded || strings.Contains(said, "receipts of a later delivery") != row.fails {
				t.Errorf("the phase leaves %d receipts out and reads %q", read.reloaded, said)
			}
		})
	}
}

// Every reader of a phase's transcripts shares the rows that the cache holds, and the copies of an
// event are held to their order.
func TestReadingTheTranscriptsLeavesTheirRowsInTheRecordsOrder(t *testing.T) {
	t.Parallel()
	at := func(seconds int) time.Time { return judgeT0.Add(time.Duration(seconds) * time.Second) }
	p := jvPhase{cache: newJudgeCache(), Registrations: []byte(`[]`), Stops: []byte(`[]`), Frames: workloadRaw([]FrameTranscript{
		{SessionID: "load-session-00000001", StreamSeq: 7, Delivered: 1, StoredAt: at(1), ReceivedAt: at(3)},
		{SessionID: "load-session-00000002", StreamSeq: 7, Delivered: 1, StoredAt: at(1), ReceivedAt: at(2)},
	})}
	_ = p.readTranscripts(nil, nil, nil, nil)
	_, frames, err := p.transcripts()
	if err != nil || len(frames) != 2 || !frames[0].ReceivedAt.Equal(at(3)) {
		t.Fatalf("the phase's receipts read %+v (%v), not in the record's order", frames, err)
	}
}

func TestAFaultNamesItsEarliestCaseInAnyOrder(t *testing.T) {
	t.Parallel()
	at := func(seconds int) time.Time { return judgeT0.Add(time.Duration(seconds) * time.Second) }
	wrong := sessionFaults{}
	wrong.note(true, "late", "load-session-00000002", at(2))
	wrong.note(true, "late", "load-session-00000003", at(1))
	wrong.note(true, "late", "load-session-00000001", at(1))
	wrong.note(false, "late", "load-session-00000004", at(0))
	if got, want := wrong["late"], "load-session-00000001 at "+at(1).Format(time.RFC3339Nano); got.count != 3 || got.first != want {
		t.Errorf("the fault counts %d cases, the first of %s, want 3 and %s", got.count, got.first, want)
	}
}

func TestARefusalMeetsTheTimeOfWhatItNames(t *testing.T) {
	t.Parallel()
	at := func(seconds int) time.Time { return judgeT0.Add(time.Duration(seconds) * time.Second) }
	view := &judgeView{
		events: map[string][]jvEvent{"kill_nats_server": {{StartedAt: at(10), EndedAt: new(at(20))}, {StartedAt: at(100), EndedAt: new(at(110))}}},
		drives: map[string][]jvDrive{"role_holder_kill": {{StartedAt: at(30), EndedAt: new(at(40))}}},
		faults: map[string][]jvFault{"count_at_send": {{StartedAt: at(50), EndedAt: new(at(60))}, {StartedAt: at(70)}}},
	}
	call := func(name string, due, started, ended int) LoadError {
		return LoadError{Event: &name, Action: actionMessage, ScheduledAt: at(due), StartedAt: at(started), EndedAt: at(ended)}
	}
	unscheduled := call("kill_nats_server", 0, 21, 22)
	unscheduled.ScheduledAt = time.Time{}
	refused := call("kill_nats_server", 12, 12, 15)
	depends := func(name, action string, from, until int) LoadError {
		claim := call(name, 80, 80, 80)
		claim.Action, claim.Cause = actionKeepClaim, &LoadCause{Action: action, StartedAt: at(from), EndedAt: at(until)}
		return claim
	}
	for _, row := range []struct {
		name string
		call LoadError
		want bool
	}{
		{"during an event", refused, true},
		{"during its second time", call("kill_nats_server", 105, 105, 106), true},
		{"due during an event and sent after it", call("kill_nats_server", 19, 21, 22), true},
		{"begun before an event and ended during it", call("kill_nats_server", 5, 5, 11), true},
		{"during a drive", call("role_holder_kill", 35, 35, 36), true},
		{"during a planted fault", call("count_at_send", 55, 55, 56), true},
		{"due after an event", call("kill_nats_server", 21, 21, 22), false},
		{"with no due time, sent after an event", unscheduled, false},
		{"ended before an event", call("kill_nats_server", 5, 5, 9), false},
		{"beside a fault that did not end", call("count_at_send", 75, 75, 76), false},
		{"by an event that the run does not have", call("reconnect_all", 12, 12, 15), false},
		{"not made, since the event refused another", depends("kill_nats_server", actionMessage, 13, 14), true},
		{"not made, for a refusal at another time", depends("kill_nats_server", actionMessage, 17, 18), false},
		{"not made, for a refusal of another kind", depends("kill_nats_server", actionWebhook, 13, 14), false},
		{"not made, for a refusal by another event", depends("role_holder_kill", actionMessage, 13, 14), false},
	} {
		if got := view.explained(row.call, []LoadError{refused, row.call}); got != row.want {
			t.Errorf("a refusal %s is explained %v, want %v", row.name, got, row.want)
		}
	}
}

func TestTheJudgeKnowsEachCommittedCorpusInItsManifestsOrder(t *testing.T) {
	t.Parallel()
	_, fixtures := replayFixtureCorpus(t)
	generated, _, err := LoadAndVerifyCorpus(copyGeneratorTestCorpus(t))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{}
	for _, manifest := range []CorpusManifest{fixtures, generated} {
		for _, d := range manifest.Deliveries {
			want[manifest.Name] = append(want[manifest.Name], strings.TrimPrefix(d.Route, "/webhook/")+" "+d.Event)
		}
	}
	if !maps.EqualFunc(corpusDeliveries, want, slices.Equal) {
		t.Errorf("the judge knows the corpora as %v, and their manifests hold %v", corpusDeliveries, want)
	}
}

// lateReceipt lists two receipts of different sessions the other way round from their times, in the phase
// and in each copy of its list that an event keeps, as a session's own record of its receipts can do.
func lateReceipt(m jobj) {
	receipts, _ := phaseOf(m, 0)["recipient_transcripts"].([]any)
	i := 1
	for ; i < len(receipts); i++ {
		if before, after := receipts[i-1].(jobj), receipts[i].(jobj); before["SessionID"] != after["SessionID"] && before["ReceivedAt"] != after["ReceivedAt"] {
			break
		}
	}
	if i >= len(receipts) {
		return
	}
	before, after := receipts[i-1].(jobj), receipts[i].(jobj)
	receipts[i-1], receipts[i] = after, before
	events, _ := m["events"].(jobj)
	for _, records := range events {
		for _, record := range records.([]any) {
			evidence, _ := record.(jobj)["evidence"].([]any)
			for _, shown := range evidence {
				if shown := shown.(jobj); strings.HasSuffix(shown["kind"].(string), "recipient_transcripts") {
					var copies []json.RawMessage // the judge compares them as they are written
					if err := json.Unmarshal([]byte(shown["detail"].(string)), &copies); err != nil {
						panic(err)
					}
					for i := 1; i < len(copies); i++ {
						if reflect.DeepEqual(madeJSON[jobj](copies[i-1]), before) && reflect.DeepEqual(madeJSON[jobj](copies[i]), after) {
							copies[i-1], copies[i] = copies[i], copies[i-1]
							break
						}
					}
					shown["detail"] = string(workloadRaw(copies))
				}
			}
		}
	}
}

// The sweep of the short records judges each change with what it read of the unchanged record. A
// verdict that rests on what an earlier judgement left in the cache is no verdict on the change.
func TestAWarmCacheChangesNoVerdict(t *testing.T) {
	t.Parallel()
	for check, whole := range judgeTestRuns {
		t.Run(check, func(t *testing.T) {
			t.Parallel()
			make := func() jobj {
				m := whole()
				lateReceipt(m)
				return m
			}
			judge := func(m jobj, cache *judgeCache) string {
				opts := JudgeOptions{cache: cache}
				if check == "h-v-production" {
					opts.MergeCommit = testHarnessCommit
				}
				report := judgeOK(t, sideAJudges(), check, m, opts)
				return report.Status + " " + report.Error + "\n" + verdictText(report)
			}
			warm := newJudgeCache()
			if first := judge(make(), warm); !strings.HasPrefix(first, ReportPass) {
				t.Fatalf("the unchanged record reads %s", first)
			}
			for _, list := range []string{"stored_messages", "registration_transcripts", "recipient_transcripts", "session_stops"} {
				changed := func() jobj {
					m := make()
					rows, _ := phaseOf(m, 0)[list].([]any)
					if len(rows) > 0 {
						row := rows[len(rows)-1].(jobj)
						for _, key := range []string{"Bytes", "ConsumerStart", "StreamID", "client_instance_id"} {
							if _, held := row[key]; held {
								row[key] = otherValue(row[key])
							}
						}
					}
					return m
				}
				if got, want := judge(changed(), warm), judge(changed(), nil); got != want {
					t.Errorf("with a changed row of %s a warm cache reads\n%s\nand none\n%s", list, got, want)
				}
			}
		})
	}
}
