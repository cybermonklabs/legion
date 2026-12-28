package envoyload

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

func TestEachFunctionTheDriverAndTheJudgeShareGivesTheResultWorkedOutByHand(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	ms := func(at time.Time) int { return int(at.Sub(start) / time.Millisecond) }
	stored := func(session string, seq uint64) MovedMessage {
		return MovedMessage{SessionID: session, Stored: StoredMessage{StreamSeq: seq, StoredAt: start}}
	}
	received := func(session string, seq uint64, when int) FrameTranscript {
		return FrameTranscript{SessionID: session, StreamSeq: seq, ReceivedAt: at(when)}
	}
	registered := func(session, listener string, from, to int) RegistrationTranscript {
		return RegistrationTranscript{SessionID: session, ListenerInstance: listener, SentAt: at(from), At: at(to)}
	}
	moved := []SessionSpec{{ID: "s0", Listener: "r1"}, {ID: "s1", Listener: "r1"}}
	const agent, team = "notifications.agent.s0", "notifications.team.x"
	discard := func(seq uint64, failure string) StoredDiscard {
		return StoredDiscard{InstanceID: "r0", MachineID: "m0", ProcessID: "41", SessionID: "load-session-00000000", StreamID: "stream", StreamSeq: seq, Subject: "notifications.agent.load-session-00000000", StoredAt: at(int(seq)), At: at(int(seq) + 1), Delivered: 1, AckSent: failure == "", Error: failure}
	}
	dropped := func(discards ...StoredDiscard) []any {
		cut := faultCut{StreamID: "stream", MeasuredFrom: start, WorkloadStoppedAt: at(1000), SettledAt: at(2000), ComparisonCutAt: at(3000)}
		for seq := range uint64(2) {
			lost := LostDelivery{SessionID: "load-session-00000000", StreamSeq: seq + 1, Subject: "notifications.agent.load-session-00000000", StoredAt: at(int(seq) + 1)}
			cut.Stored = append(cut.Stored, StoredMessage{StreamSeq: lost.StreamSeq, Subject: lost.Subject, StoredAt: lost.StoredAt})
			cut.Eligible, cut.Lost = append(cut.Eligible, lost), append(cut.Lost, lost)
		}
		cut.Counts = StorageToReceiptSummary{Stored: 2, Eligible: 2, Lost: 2}
		comparison, err := reconcileStoredDiscards(cut, discards)
		return []any{comparison.MatchedLost, len(comparison.UnexplainedLost), len(comparison.AckFailures), err == nil}
	}
	for _, row := range []struct {
		name string
		got  func(t *testing.T) any
		want string
		why  string
	}{
		{"ownMessages: the first receipt of each message that its own session received", func(t *testing.T) any {
			own, err := ownMessages([]EventEvidence{{Kind: "messages_stored", Detail: string(workloadRaw([]MovedMessage{stored("s0", 1), stored("s0", 2), stored("s1", 3)}))}},
				[]FrameTranscript{received("s0", 1, 100), received("s0", 1, 900), received("s1", 3, 300), received("s1", 2, 5)})
			if err != nil {
				t.Fatal(err)
			}
			return own
		}, `{"stored":3,"received":2,"storage_to_receipt":{"count":2,"p50_ms":100,"p99_ms":300,"max_ms":300}}`,
			"3 stored; message 2 reached only s1, whose own it is not, so 3-1 = 2 received; message 1 took 100 (its first receipt, not 900), message 3 took 300; of 2 times, half is the 1st and 99% is the 2nd"},
		{"ownMessages: an event that keeps two lists of its messages", func(t *testing.T) any {
			own, err := ownMessages([]EventEvidence{
				{Kind: "messages_waiting", Detail: string(workloadRaw([]MovedMessage{stored("s0", 1), stored("s1", 2)}))},
				{Kind: "post_move_stored", Detail: string(workloadRaw([]MovedMessage{stored("s0", 3)}))},
			}, []FrameTranscript{received("s0", 1, 100), received("s1", 2, 200), received("s0", 3, 300)})
			if err != nil {
				t.Fatal(err)
			}
			return own
		}, `{"stored":3,"received":3,"storage_to_receipt":{"count":3,"p50_ms":200,"p99_ms":300,"max_ms":300}}`,
			"2 in the first list and 1 in the second are 3 stored, and each arrived; they took 100, 200 and 300; of 3 times, half is the 2nd and 99% is the 3rd"},
		{"latencySummary: the nearest rank at or above each percentile", func(*testing.T) any { return latencySummary([]float64{30, 10, 20}) },
			`{"count":3,"p50_ms":20,"p99_ms":30,"max_ms":30}`,
			"in order 10, 20, 30; 50% of 3 is 1.5, so the 2nd; 99% of 3 is 2.97, so the 3rd"},
		{"latencySummary: the 99th of a hundred, not the 95th", func(*testing.T) any {
			var samples []float64
			for i := range 100 {
				samples = append(samples, float64(100-i))
			}
			return latencySummary(samples)
		}, `{"count":100,"p50_ms":50,"p99_ms":99,"max_ms":100}`,
			"the samples are 1 to 100, so the nth is n; 50% of 100 is the 50th, 99% is the 99th, and the last is 100"},
		{"slowReceipts: when each message had its first receipt, and those with none", func(*testing.T) any {
			first, again, answered := received("s0", 1, 10), received("s0", 1, 10), received("s1", 3, 30)
			first.ReceiptAt, first.AnsweredAt = new(at(20)), at(50)
			again.ReceiptAt = new(at(90))
			answered.AnswerWord, answered.AnsweredAt = bus.RelayReplyDone, at(70)
			receipts, missing := slowReceipts([]MovedMessage{stored("s0", 1), stored("s0", 2), stored("s1", 3)}, []FrameTranscript{first, again, answered})
			var read []string
			for _, r := range receipts {
				read = append(read, fmt.Sprintf("%s %d %d-%d", r.SessionID, r.StreamSeq, ms(r.ReceivedAt), ms(r.ReceiptAt)))
			}
			return []any{read, missing}
		}, `[["s0 1 10-20","s1 3 30-70"],1]`,
			"s0 received message 1 at 10 and receipted it at 20, then again at 90; s1 has no receipt time, so its answer at 70 counts; nothing arrived for message 2, so 1 is missing"},
		{"slowWaits: a receipt too soon after the last one, and one with no message waiting", func(*testing.T) any {
			var receipts []SlowReceipt
			for _, r := range []struct {
				session           string
				received, receipt int
			}{{"slow", 0, 10000}, {"slow", 0, 19950}, {"soon", 0, 10000}, {"soon", 0, 19800}, {"idle", 0, 10000}, {"idle", 20000, 30000}} {
				receipts = append(receipts, SlowReceipt{SessionID: r.session, ReceivedAt: at(r.received), ReceiptAt: at(r.receipt)})
			}
			waits, quick := slowWaits(receipts, 10*time.Second)
			return []any{waits, quick}
		}, `[[19950,19800,10000],["soon","idle"]]`,
			"each second message: 19950-0, 19800-0 and 30000-20000; receipts are due 10000 apart, of which 1% may be missing, so 9900; slow is 19950-10000 = 9950 apart, soon is 19800-10000 = 9800; idle was due by 10000+9900 = 19900 and nothing had arrived before then"},
		{"receivedOf: the sessions that received their own message", func(*testing.T) any {
			return receivedOf([]MovedMessage{stored("s0", 1), stored("s1", 2)}, []FrameTranscript{received("s0", 1, 1), received("s1", 9, 1)})
		}, `["s0"]`,
			"s0 was sent 1 and received 1; s1 was sent 2 and received 9"},
		{"mostInFlight: one that ends as another starts is not beside it", func(*testing.T) any {
			return mostInFlight([]RegistrationTranscript{registered("s0", "r1", 1000, 2000), registered("s1", "r1", 2000, 3000)}, moved, at(1000))
		}, `1`,
			"s0 is open 1000-2000 and s1 2000-3000, so never both"},
		{"mostInFlight: none from before the reconnect, and none to another listener", func(*testing.T) any {
			return mostInFlight([]RegistrationTranscript{registered("s0", "r1", 1000, 2000), registered("s1", "r1", 999, 2500), registered("s1", "r0", 1500, 2500)}, moved, at(1000))
		}, `1`,
			"s0 counts; s1 went out at 999, before 1000, and its other one went to r0, not to its listener r1"},
		{"mostInFlight: two at once", func(*testing.T) any {
			return mostInFlight([]RegistrationTranscript{registered("s0", "r1", 1000, 2000), registered("s1", "r1", 1999, 3000)}, moved, at(1000))
		}, `2`,
			"s0 is open 1000-2000 and s1 1999-3000, so both from 1999 to 2000"},
		{"firstMissed: the first message after the last one received", func(*testing.T) any {
			var sent []PathMessage
			for seq := range uint64(4) {
				sent = append(sent, PathMessage{SessionID: "s0", Path: pathRole, Stored: StoredMessage{StreamSeq: seq, StoredAt: at(100 * int(seq))}})
			}
			missed := firstMissed(sent, []FrameTranscript{received("s0", 1, 150)})["s0"]
			return []*time.Time{missed.Direct, missed.Role, missed.Topic}
		}, `[null,"2026-01-01T00:00:00.2Z",null]`,
			"all on the role path, stored 0, 100, 200 and 300 ms after midnight; that of 100 arrived, so the path still worked then, and the next one is that of 200"},
		{"programStreamBytes: the sessions, the listeners and the services, not the stand-in", func(*testing.T) any {
			return programStreamBytes(map[string]StreamReads{StreamReadSession: {Bytes: 100}, StreamReadListener: {Bytes: 20}, StreamReadService: {Bytes: 3}, StreamReadStandIn: {Bytes: 4000}})
		}, `123`,
			"100 + 20 + 3, without the 4000 of the stand-in"},
		{"listedStreams: the server that leads a stream is one of its replicas, and each stream names its own page's read", func(*testing.T) any {
			page := func(stream string) JszPage {
				return madeJSON[JszPage](json.RawMessage(`{"account_details":[{"stream_detail":[` + stream + `]}]}`))
			}
			var replicas []string
			for _, stream := range listedStreams([]StepServerReads{{
				Server:   "nats-0",
				Pages:    []JszPage{page(`{"name":"ENVOY","cluster":{"replicas":[{"name":"nats-1"},{"name":"nats-2"}]}}`), page(`{"name":"ALONE"}`)},
				JSZPages: []TimedRead{{StartedAt: at(1000)}, {StartedAt: at(2000)}},
			}}) {
				replicas = append(replicas, fmt.Sprintf("%s %s %d, read at %d", stream.Server, stream.Name, stream.Replicas, ms(stream.Read.StartedAt)))
			}
			return replicas
		}, `["nats-0 ENVOY 3, read at 1000","nats-0 ALONE 1, read at 2000"]`,
			"ENVOY has nats-0, which leads it, and 2 others, and is on the first page, read at 1000; ALONE has nats-0 only and is on the second, read at 2000"},
		{"faultReceipts: each frame counts, and a message to no one session is owed to the target", func(*testing.T) any {
			frame := func(session string, seq uint64, event string) FrameTranscript {
				return FrameTranscript{SessionID: session, StreamSeq: seq, EventID: event}
			}
			var read []string
			for _, r := range faultReceipts([]FrameTranscript{frame("s0", 1, "e1"), frame("s0", 1, "e1"), frame("s5", 2, "e2"), frame("s0", 9, "e9")},
				[]FaultMessage{{StreamSeq: 1, Subject: agent, EventID: "e1"}, {StreamSeq: 2, Subject: team, EventID: "e2"}}, "target") {
				read = append(read, fmt.Sprintf("%s had %s %d times, owed to %s", r.Session, r.EventID, r.Frames, r.OwedTo))
			}
			return read
		}, `["s0 had e1 2 times, owed to s0","s5 had e2 1 times, owed to target"]`,
			"e1 came twice to s0, whose subject it has; e2 has a team subject, so it is owed to the target, though s5 read it; 9 is none of the stored messages"},
		{"faultReceipts: another event under the same sequence is a receipt of its own", func(*testing.T) any {
			var read []string
			for _, r := range faultReceipts([]FrameTranscript{{SessionID: "s0", StreamSeq: 1, EventID: "e1"}, {SessionID: "s0", StreamSeq: 1, EventID: "e9"}},
				[]FaultMessage{{StreamSeq: 1, Subject: agent, EventID: "e1"}}, "target") {
				read = append(read, fmt.Sprintf("%s had %s %d times, stored as %s", r.Session, r.EventID, r.Frames, r.StoredEventID))
			}
			return read
		}, `["s0 had e1 1 times, stored as e1","s0 had e9 1 times, stored as e1"]`,
			"message 1 was stored as e1 and came to s0 twice, once as e1 and once as e9, so there are two receipts of one frame each"},
		{"observeStoreFault: a message read by another session, and one with another event, are misreceived", func(*testing.T) any {
			o, _ := observeStoreFault("drive", StoreFaultAct{}, StoreFaultCommitted{}, []FaultReceipt{
				{Session: "s0", OwedTo: "s0", EventID: "right", StoredEventID: "right"}, {Session: "s1", OwedTo: "s0", EventID: "reader", StoredEventID: "reader"}, {Session: "s0", OwedTo: "s0", EventID: "event", StoredEventID: "other"}}, nil, nil)
			return receiptEffects(o.Misreceived)
		}, `["reader","event"]`,
			"the first is right in both; reader went to s1 and is owed to s0; event was stored as other"},
		{"compareStoreFault: an effect committed twice is no agreement", func(*testing.T) any {
			agree, _ := compareStoreFault("drive", StoreFaultObservations{RecipientEffects: []string{"e1", "e1"}, CommittedEffects: []string{"e1", "e1"}})
			return agree
		}, `false`,
			"e1 took effect 2 times and may do so once"},
		{"compareStoreFault: a send that disagrees is no agreement", func(*testing.T) any {
			agree, _ := compareStoreFault("drive", StoreFaultObservations{RecipientEffects: []string{"e1"}, CommittedEffects: []string{"e1"}, Sends: []FaultSendEffect{{N: 1}}})
			return agree
		}, `false`,
			"the effects are equal, and send 1 does not agree"},
		{"compareStoreFault: one effect that each side has once is agreement", func(*testing.T) any {
			agree, missing := compareStoreFault("drive", StoreFaultObservations{RecipientEffects: []string{"e1"}, CommittedEffects: []string{"e1"}, Sends: []FaultSendEffect{{N: 1, Agrees: true}}})
			return []any{agree, missing}
		}, `[true,""]`,
			"e1 once on each side, and send 1 agrees"},
		{"compareStoreFault: a gap told after 150 seconds is told too late", func(*testing.T) any {
			_, inTime := compareStoreFault("expired_or_restored_stream", StoreFaultObservations{RemovalObserved: true, Gap: &GapTold{AfterMS: 150000}})
			_, late := compareStoreFault("expired_or_restored_stream", StoreFaultObservations{RemovalObserved: true, Gap: &GapTold{AfterMS: 150001}})
			return []string{inTime, late}
		}, `["","the target was told the gap 2m30.001s after the removal, later than 2m30s"]`,
			"the limit is 150 s = 2m30s; 150000 ms is at it, 150001 ms is 1 ms over"},
		{"observeCountWindow: only what was answered between the two reads", func(t *testing.T) any {
			body := func(n int) []byte {
				return fmt.Appendf(nil, "# TYPE %s counter\n%s %d\n", deliveredMetric, deliveredSeries, n)
			}
			var frames []FrameTranscript
			for seq, answered := range []int{999, 1000, 3000, 3001} {
				frames = append(frames, FrameTranscript{SessionID: "s0", ListenerInstance: "r0", StreamSeq: uint64(seq + 1), ReceiptAt: new(at(answered)), AnsweredAt: at(answered)})
			}
			listeners, err := observeCountWindow([]ListenerMetricsRead{{InstanceID: "r0", AskedAt: at(1000), At: at(1100), Body: body(10)}}, []ListenerMetricsRead{{InstanceID: "r0", AskedAt: at(2900), At: at(3000), Body: body(15)}}, frames)
			if err != nil {
				t.Fatal(err)
			}
			sum := sumCountWindow(listeners)
			return []any{sum.DeliveredDelta, sum.DistinctReceipts, sum.Excess, sum.PositiveExcess}
		}, `[5,2,3,true]`,
			"the counter rose 15-10 = 5; of 999, 1000, 3000 and 3001, two lie in 1000-3000; 5-2 = 3"},
		{"sumCountWindow: as many receipts as deliveries is no excess", func(*testing.T) any {
			sum := sumCountWindow([]countAtSendListener{{Observation: CountAtSendObservation{DeliveredDelta: 5, DistinctReceipts: 4}}, {Observation: CountAtSendObservation{DeliveredDelta: 1, DistinctReceipts: 2}}})
			return []any{sum.Excess, sum.PositiveExcess}
		}, `[0,false]`,
			"(5+1) - (4+2) = 0"},
		{"reconcileStoredDiscards: a loss that no discard explains", func(*testing.T) any {
			return dropped(discard(1, ""))
		}, `[1,1,0,true]`,
			"losses 1 and 2; the discard explains 1, so 2-1 = 1 is left; its acknowledgement was sent, so the logs agree"},
		{"reconcileStoredDiscards: a discard whose acknowledgement failed explains no loss", func(*testing.T) any {
			return dropped(discard(1, ""), discard(2, "no responders"))
		}, `[1,1,1,false]`,
			"losses 1 and 2; discard 1 explains 1; that of 2 failed to acknowledge, so 2-1 = 1 is left, and the logs do not agree"},
		{"auditRatio: the difference on either side, and none without a call", func(*testing.T) any {
			return []*float64{auditRatio(1100, 1000), auditRatio(900, 1000), auditRatio(0, 0), auditRatio(5, 0)}
		}, `[0.1,0.1,0,null]`,
			"100/1000 above and 100/1000 below; 0 against 0 is no difference; 5 against 0 has no ratio"},
		{"checkTotals: 5 parts of 100 are within the tolerance, 8 are not", func(*testing.T) any {
			within, over := AuditStepRecord{Advisories: 2100, APITotalDelta: 2000}, AuditStepRecord{Advisories: 2160, APITotalDelta: 2000}
			within.checkTotals()
			over.checkTotals()
			return []bool{within.WithinTolerance, over.WithinTolerance}
		}, `[true,false]`,
			"(2100-2000)/2000 = 5% and (2160-2000)/2000 = 8%; the limit is 5%"},
		{"tally: a client that its program does not name is unknown", func(*testing.T) any {
			counts := newAuditCounts()
			counts.byClient[auditClient{"listener-user", "envoy-listener"}], counts.byClient[auditClient{"listener-user", "stranger"}] = 2, 3
			return counts.tally(nil, nil, map[string]AuditProgram{"listener-user": {InstanceID: "r0", ClientNames: []string{"envoy-listener"}}}).UnknownClients
		}, `["stranger"]`,
			"the program names envoy-listener only"},
		{"shortAxes: a family that the stream stored too little of", func(*testing.T) any {
			return StepLoad{StoredByFamily: map[string]FamilyStores{"github": {Profile: 100, Stored: 50}, "slack": {Profile: 100, Stored: 100}}}.shortAxes()
		}, `["stored_per_s_by_family/github"]`,
			"github has 50 of 100, less than the 80% it needs; slack has 100 of 100"},
		{"ruleStatus: each series that is not served", func(*testing.T) any {
			status, missing := ruleStatus([]string{"a", "b", "c"}, map[string]bool{"b": true})
			return []any{status, missing}
		}, `["not_served",["a","c"]]`,
			"b is served, a and c are not, and a rule needs all three"},
		{"addServedSeries: a program's own series alone", func(t *testing.T) any {
			served := map[string]bool{}
			if err := addServedSeries(served, "listener", []byte("# TYPE envoy_messages_total counter\nenvoy_messages_total 1\n# TYPE envoy_probe_up gauge\nenvoy_probe_up 1\n")); err != nil {
				t.Fatal(err)
			}
			return served
		}, `{"envoy_messages_total":true}`,
			"envoy_probe_ is the prefix of the probe, and the listener was read"},
		{"sinceScheduled: from the time a request was due, in the steady window alone", func(*testing.T) any {
			window := &answerWindow{answerScope: answerScope{"p", 0}, started: start, rampEnd: at(1000), ended: at(2000)}
			var read []string
			for _, due := range []int{999, 1000, 1999, 2000} {
				since, counted := window.sinceScheduled(workloadAnswer{Phase: new("p"), Step: new(0), ScheduledAt: new(at(due)), At: at(due + 40)})
				read = append(read, fmt.Sprintf("%d %t %g", due, counted, since))
			}
			return read
		}, `["999 false 0","1000 true 40","1999 true 40","2000 false 0"]`,
			"each answer came 40 after it was due; the steady window holds 1000 and ends before 2000"},
		{"ClassifyAPISubject: a pull is left out of the count, and a consumer read is not", func(t *testing.T) any {
			_, pull, err := ClassifyAPISubject("$JS.API.CONSUMER.MSG.NEXT.ENVOY.durable")
			if err != nil {
				t.Fatal(err)
			}
			_, info, err := ClassifyAPISubject("$JS.API.CONSUMER.INFO.ENVOY.durable")
			if err != nil {
				t.Fatal(err)
			}
			return []bool{pull, info}
		}, `[true,false]`,
			"MSG.NEXT is a pull, INFO is a read"},
		{"eventSessions: one session where the event names no number, and none refused", func(*testing.T) any {
			read := func(params map[string]any) []any {
				count, err := eventSessions(ScheduledEvent{Name: "reconnect", Params: params})
				return []any{count, err == nil}
			}
			return [][]any{read(nil), read(map[string]any{"sessions": 3}), read(map[string]any{"sessions": 0})}
		}, `[[1,true],[3,true],[0,false]]`,
			"no number stands for 1; 3 is 3; an event of 0 sessions would do nothing, so it is refused"},
		{"addBound: a call at the first read is before the step, one at the next read is in it", func(t *testing.T) any {
			server := &auditServerState{name: "nats-0"}
			for _, when := range []int{1000, 1001, 2000, 2001} {
				server.place(auditEntry{at: at(when), subject: "$JS.API.INFO", op: "INFO"})
			}
			for i, when := range []int{1000, 2000} {
				if _, err := server.addBound(AuditVarzPoint{Now: at(when)}, i == 1); err != nil {
					t.Fatal(err)
				}
			}
			return []int64{server.before, server.tallies[0].advisories, server.after}
		}, `[1,2,1]`,
			"1000 is at the first read, 1001 and 2000 are after it and up to the next read, 2001 is after both"},
		{"auditVarzPoint: the total, and the calls in flight where the server names them", func(*testing.T) any {
			var varz VarzSnapshot
			varz.JetStream.Stats.API.Total, varz.JetStream.Stats.API.Inflight = 70, 3
			unnamed := auditVarzPoint(varz, nil)
			varz.JetStream.Stats.API.InflightPresent = true
			named := auditVarzPoint(varz, nil)
			return []any{unnamed.APITotal, unnamed.APIInflight, named.APITotal, named.APIInflight}
		}, `[70,null,70,3]`,
			"the first answer has no inflight, so its 3 is no reading; the second has it"},
		{"rulePrograms: each program once", func(*testing.T) any {
			return rulePrograms([]string{"envoy_probe_up", "envoy_messages_total", "envoy_probe_down"})
		}, `["listener","probe"]`,
			"two series of the probe and one of the listener"},
		{"accepted: a 200 that asks for no retry", func(*testing.T) any {
			return []bool{DriveAnswer{Status: 200}.accepted(), DriveAnswer{Status: 200, RetryAfter: "5"}.accepted(), DriveAnswer{Status: 503}.accepted()}
		}, `[true,false,false]`,
			"200; 200 with a Retry-After; 503"},
		{"harnessAuditClients: the observer's user is the harness's own where one observes", func(*testing.T) any {
			observer := func(observed bool) string {
				return harnessAuditClients([]string{"nats-0"}, observed)[HarnessObserverUser]
			}
			return []string{observer(false), observer(true)}
		}, `["","observer"]`,
			"only the second run has an observer"},
		{"agentSubjectSession: the session, not the project before it", func(*testing.T) any {
			var read []string
			for _, subject := range []string{"notifications.agent.session", "notifications.agent.project.session", "notifications.team.session"} {
				session, direct := agentSubjectSession(subject)
				read = append(read, fmt.Sprintf("%s %t", session, direct))
			}
			return read
		}, `["session true","session true"," false"]`,
			"one name after agent; two, of which the second is the session; a team has none"},
		{"roleLaneRead: a lane revoked while it was held, and one refused at its start", func(*testing.T) any {
			line := func(message string) DriveLogLine {
				return DriveLogLine{Msg: "envoy nats async error", Attrs: map[string]string{"error": message}}
			}
			return []string{roleLaneRead(line(`Permissions Violation for Subscription to "notifications.role.>" (sid "7")`)), roleLaneRead(line(`Permissions Violation for Subscription to "notifications.role.>"`))}
		}, `["lane_revoked","lane_refused"]`,
			"the server names a sid only for a subscription that it had accepted"},
		{"VerifySysSum: parts that are less than the whole, and more", func(*testing.T) any {
			var read []bool
			for _, parts := range []uint64{9, 10, 11} {
				read = append(read, (MemStats{Sys: 10, HeapSys: parts}).VerifySysSum() == nil)
			}
			return read
		}, `[false,true,false]`,
			"9, 10 and 11 against 10"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := string(workloadRaw(row.got(t))); got != row.want {
				t.Errorf("the result is %s, want %s: %s", got, row.want, row.why)
			}
		})
	}
}
