package envoyload

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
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
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := jvPhase{PhaseMeasures: PhaseMeasures{Name: "made", RampEndAt: madeAt(0), EndedAt: madeAt(time.Hour)},
				StoredMessages: []StoredMessage{{StreamSeq: 7, Subject: row.subject, StoredAt: stored, SenderSession: row.sender}}}
			said := strings.Join(slices.Concat(p.publishedIssues(row.sent), p.addressedIssues(row.sent, nil)), "; ")
			if row.says == "" && said != "" || !strings.Contains(said, row.says) {
				t.Errorf("the phase says %q, want %q", said, row.says)
			}
		})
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
	}
	refused := func(follows []FollowChange, topics []string) *refusal {
		return &refusal{follows: follows, asked: RegistrationTranscript{SessionID: session, Topics: topics, SentAt: at(13), At: at(14), Status: http.StatusServiceUnavailable},
			row: LoadError{Event: new(event), Action: actionChurn, SessionID: new(session), Status: "503", StartedAt: at(13), EndedAt: at(14)}}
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
		"with a lost delivery to another one": {refused(restarted, own), func(r *refusal) { r.phase.LostDeliveries = []LostDelivery{{SessionID: "load-session-00000002"}} }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := row.made
			r.phase.PreparedAt = at(0)
			if row.change != nil {
				row.change(r)
			}
			v := &judgeView{rec: &EndRecord{Attempt: AttemptRecord{StartedAt: at(0), EndedAt: at(60)}}, changes: &RecipientChanges{Follows: r.follows},
				events: map[string][]jvEvent{event: {{StartedAt: at(10), EndedAt: new(at(30))}}}, phases: []jvPhase{{PhaseMeasures: r.phase}}}
			wrong := sessionFaults{}
			v.noteTopics(map[askedFollow]RegistrationTranscript{{session, r.asked.SentAt.UnixNano()}: r.asked}, []LoadError{r.row}, wrong)
			if _, said := wrong[row.says]; said != (row.says != "") || len(wrong) > 1 || row.says == "" && len(wrong) > 0 {
				t.Errorf("the registration reads %v, want it to say %q", wrong, row.says)
			}
		})
	}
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
	}{
		{name: "all in their window", axis: questionMapAxis},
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
			said := strings.Join((&JudgeInput{cache: newJudgeCache()}).crossedIssues(p, step, seed, row.sent), "; ")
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
