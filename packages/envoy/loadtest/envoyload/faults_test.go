package envoyload

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
)

func TestEachPlantedFaultIsMadeAndCompared(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"drop_after_storage", "count_at_send", "lost_publish_answer", "paused_former_holder", "role_transfer_unread_mail", "expired_or_restored_stream"} {
		for _, observed := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/observed=%t", name, observed), func(t *testing.T) {
				t.Parallel()
				e, sessions, _ := newEventTestContext(t, 2)
				var injectCalls, cleanupCalls, metricReads int
				var drop func(StoredMessage, string) bool
				var commands []string
				faults := &FaultContext{
					InstallDrop: func(_ context.Context, predicate func(StoredMessage, string) bool) (func() error, error) {
						injectCalls++
						drop = predicate
						return func() error { cleanupCalls++; return nil }, nil
					},
					EnableCountAtSend: func(context.Context) (func() error, error) {
						injectCalls++
						return func() error { cleanupCalls++; return nil }, nil
					},
					DeliveredMetric: func(context.Context) (float64, error) {
						metricReads++
						if metricReads == 1 {
							return 10, nil
						}
						if observed {
							return 14, nil
						}
						return 12, nil
					},
					Stream: "LOAD_MESSAGES", BackupDir: "/work/load-backup",
					Command: func(_ context.Context, command string, args ...string) (string, error) {
						commands = append(commands, command+" "+strings.Join(args, " "))
						return "command completed", nil
					},
				}
				faults.RunDeliveries = func(context.Context) ([]FaultDelivery, error) {
					var deliveries []FaultDelivery
					for i := range 4 {
						id := fmt.Sprintf("s%d", i%2)
						message := StoredMessage{StreamSeq: uint64(i + 1), Subject: "notifications.agent." + id, StoredAt: e.now()}
						deliveries = append(deliveries, FaultDelivery{Stored: message, SessionID: id})
						dropped := false
						if drop != nil {
							selected := drop(message, id)
							if retry := drop(message, id); retry != selected {
								return nil, fmt.Errorf("drop decision changed on redelivery of sequence %d", message.StreamSeq)
							}
							dropped = selected && observed
						}
						if name == "count_at_send" {
							dropped = sessions.specs[id].Policy.Absent
						}
						if !dropped {
							sessions.frames = append(sessions.frames, FrameTranscript{SessionID: id, StreamSeq: message.StreamSeq, ReceivedAt: e.now(), AnswerWord: "received"})
						}
					}
					return deliveries, nil
				}
				observe := func(context.Context) (StoreFaultObservations, error) {
					injectCalls++
					o := StoreFaultObservations{SenderStatus: "accepted", RecipientEffects: []string{"effect-1"}, CommittedEffects: []string{"effect-1"}, At: e.now(), FormerHolder: "s0", CurrentHolder: "s1"}
					if observed {
						switch name {
						case "lost_publish_answer":
							o.SenderStatus = "unknown"
						case "paused_former_holder":
							o.FormerHolderPaused = true
						case "role_transfer_unread_mail":
							o.UnreadBefore = 1
						case "expired_or_restored_stream":
							o.StreamRestored = true
							o.GapObserved = true
						}
					}
					return o, nil
				}
				faults.LosePublishAnswer, faults.PauseFormerHolder, faults.TransferUnreadMail, faults.ExpireOrRestore = observe, observe, observe, observe
				faults.ObserveStoreFault = func(ctx context.Context, _ string) (StoreFaultObservations, error) { return observe(ctx) }
				e.Faults = faults
				maker, found := LookupEventMaker(name)
				if !found || RegisteredEventMakers()[name] != "fault" {
					t.Fatalf("fault %s has no registered maker", name)
				}
				record, err := maker(context.Background(), e, ScheduledEvent{Name: name, Params: map[string]any{"every": 2, "absent_share": 0.5}})
				if observed != (err == nil) {
					t.Fatalf("fault observed=%t, error=%v, record=%+v", observed, err, record)
				}
				if record.Fields["fault_seen"] != observed || len(record.Evidence) == 0 || record.EndedAt == nil {
					t.Fatalf("missing fault comparison evidence: %+v", record)
				}
				if observed && record.Outcome != "made" || !observed && record.Outcome != "failed" {
					t.Fatalf("fault outcome: %s", record.Outcome)
				}
				if injectCalls == 0 {
					t.Fatal("fault was compared without being made")
				}
				if name == "drop_after_storage" || name == "count_at_send" {
					if cleanupCalls != 1 {
						t.Fatalf("fault cleanup calls=%d", cleanupCalls)
					}
				}
				if name == "drop_after_storage" && observed && (record.Fields["dropped"] != 2 || record.Fields["lost"] != 2) {
					t.Fatalf("drop comparison: %+v", record.Fields)
				}
				if name == "count_at_send" && (metricReads != 2 || record.Fields["distinct_receipts"] != 2) {
					t.Fatalf("counter comparison: %+v reads=%d", record.Fields, metricReads)
				}
				if name != "drop_after_storage" && name != "count_at_send" {
					for _, field := range []string{"sender_status", "recipient_transcript", "committed_effect", "agree", "detected"} {
						if _, ok := record.Fields[field]; !ok {
							t.Fatalf("missing observation %s", field)
						}
					}
					if record.Fields["agree"] != true {
						t.Fatalf("matching outside effects disagree: %+v", record.Fields)
					}
				}
				if name == "expired_or_restored_stream" {
					want := []string{"nats stream backup LOAD_MESSAGES /work/load-backup", "nats stream restore /work/load-backup"}
					if !slices.Equal(commands, want) {
						t.Fatalf("backup/restore commands=%v", commands)
					}
				}
				if _, err := json.Marshal(record); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
	t.Run("three observations disagree", func(t *testing.T) {
		t.Parallel()
		e, _, _ := newEventTestContext(t, 1)
		e.Faults = &FaultContext{LosePublishAnswer: func(context.Context) (StoreFaultObservations, error) {
			return StoreFaultObservations{At: e.now(), SenderStatus: "unknown", CommittedEffects: []string{"stored-not-received"}}, nil
		}}
		record, err := RunEvent(context.Background(), e, ScheduledEvent{Name: "lost_publish_answer"})
		if err == nil || record.Fields["agree"] != false || record.Fields["fault_seen"] != true {
			t.Fatalf("disagreement was not failed: %+v %v", record, err)
		}
	})
}

// The count_at_send maker compares the listener's delivered count with the successful receipts of
// its own deliveries alone, as the listener counts them (cmd/listener/delivery_identity.go,
// replyCountedLocked): each delivery with a received or a done that went out counts once, however
// many of its frames do. A frame of an earlier event's message counts none, and so do a progress,
// a nak, a silent session's frame and an answer that did not go out.
func TestTheCountAtSendFaultCountsEachOfItsDeliveriesSuccessfulReceiptOnce(t *testing.T) {
	t.Parallel()
	type frameAnswer struct{ word, err string }
	received, done, nak := frameAnswer{word: bus.RelayReplyReceived}, frameAnswer{word: bus.RelayReplyDone}, frameAnswer{word: bus.RelayReplyNak}
	// The answers of the frames of each of s1's messages, by stream sequence, in order. Four of
	// them hold a receipt: 2, 3, 4 and 5.
	s1 := [][]frameAnswer{
		2: {received},
		3: {received, done},
		4: {done},
		5: {nak, received},
		6: {{word: bus.RelayReplyProgress}},
		7: {nak},
		8: {{}},
		9: {{word: bus.RelayReplyReceived, err: "nats: connection closed"}},
	}
	for _, row := range []struct {
		name string
		// delta is the listener's delivered count's rise across the deliveries.
		delta, excess float64
		observed      bool
	}{
		// A listener built without the fault counts the four receipts.
		{"a listener that counts each receipt", 4, 0, false},
		// A listener built with it counts each of the 11 frames its relay sent: absent s0's one
		// and s1's ten.
		{"a listener that counts each frame it sends", 11, 7, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e, sessions, _ := newEventTestContext(t, 2)
			// Frames of an earlier event's messages, none of them a delivery of the fault.
			for i, word := range []string{bus.RelayReplyReceived, bus.RelayReplyDone, bus.RelayReplyReceived} {
				sessions.frames = append(sessions.frames, FrameTranscript{SessionID: fmt.Sprintf("s%d", i%2), StreamSeq: uint64(100 + i), ReceivedAt: e.now(), AnswerWord: word})
			}
			metricReads := 0
			e.Faults = &FaultContext{
				EnableCountAtSend: func(context.Context) (func() error, error) { return func() error { return nil }, nil },
				DeliveredMetric: func(context.Context) (float64, error) {
					metricReads++
					if metricReads == 1 {
						return 10, nil
					}
					return 10 + row.delta, nil
				},
				// The absent_recipients share 0.5 makes s0 absent: its delivery gets no frame.
				RunDeliveries: func(context.Context) ([]FaultDelivery, error) {
					deliveries := []FaultDelivery{{Stored: StoredMessage{StreamSeq: 1, Subject: "notifications.agent.s0", StoredAt: e.now()}, SessionID: "s0"}}
					for seq, answers := range s1 {
						if len(answers) == 0 {
							continue
						}
						deliveries = append(deliveries, FaultDelivery{Stored: StoredMessage{StreamSeq: uint64(seq), Subject: "notifications.agent.s1", StoredAt: e.now()}, SessionID: "s1"})
						for _, a := range answers {
							sessions.frames = append(sessions.frames, FrameTranscript{SessionID: "s1", StreamSeq: uint64(seq), ReceivedAt: e.now(), AnswerWord: a.word, AnswerErr: a.err})
						}
					}
					return deliveries, nil
				},
			}
			record, err := RunEvent(context.Background(), e, ScheduledEvent{Name: "count_at_send", Params: map[string]any{"absent_share": 0.5}})
			if row.observed != (err == nil) {
				t.Fatalf("observed=%t, error=%v, fields=%v", row.observed, err, record.Fields)
			}
			if !sessions.specs["s0"].Policy.Absent || sessions.specs["s1"].Policy.Absent {
				t.Fatalf("the fault made the sessions %+v absent; want s0 alone", sessions.specs)
			}
			if record.Fields["distinct_receipts"] != 4 || record.Fields["excess"] != row.excess || record.Fields["fault_seen"] != row.observed {
				t.Errorf("the comparison reads %v distinct receipts, an excess of %v and fault_seen %v; want 4, %v and %t",
					record.Fields["distinct_receipts"], record.Fields["excess"], record.Fields["fault_seen"], row.excess, row.observed)
			}
		})
	}
}
