package envoyload

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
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
		for _, edits := range c.tries {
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
