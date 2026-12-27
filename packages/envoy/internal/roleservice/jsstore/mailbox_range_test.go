package jsstore

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const rangeKeptSubject = "notifications.envoy.kept.role.EXAMPLE.reviewer"
const rangeOtherSubject = "notifications.example.unrelated"

func testRangeMailbox(t *testing.T) (*Mailbox, jetstream.JetStream, jetstream.Stream) {
	t.Helper()
	conn := testConnection(t)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.CreateStream(t.Context(), jetstream.StreamConfig{
		Name: bus.Stream, Subjects: []string{"notifications.>"},
		Storage: jetstream.MemoryStorage, AllowMsgTTL: true,
		Metadata: map[string]string{bus.StreamIDMetadataKey: historyStreamID},
	})
	if err != nil {
		t.Fatal(err)
	}
	mailbox, err := NewMailbox(t.Context(), conn, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	return mailbox, js, stream
}

func rangeInfoRequest(t *testing.T, msg *nats.Msg) bool {
	t.Helper()
	if msg.Subject != "$JS.API.STREAM.INFO."+bus.Stream {
		return false
	}
	var req struct {
		Deleted bool   `json:"deleted_details"`
		Filter  string `json:"subjects_filter"`
		Offset  int    `json:"offset"`
	}
	if err := json.Unmarshal(msg.Data, &req); err != nil {
		t.Fatal(err)
	}
	if !req.Deleted || req.Filter != "" || req.Offset != 0 {
		t.Fatalf("range evidence request = %s, want unfiltered deleted details", msg.Data)
	}
	return true
}

func changeRangeAnswer(t *testing.T, answer *nats.Msg, change func(map[string]any)) {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(answer.Data, &body); err != nil {
		t.Fatal(err)
	}
	change(body)
	var err error
	answer.Data, err = json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
}

func requireNoMailboxRange(t *testing.T, got MailboxRange, err error) {
	t.Helper()
	if err == nil || !reflect.DeepEqual(got, MailboxRange{}) {
		t.Fatalf("failed range returned usable evidence: %+v, %v", got, err)
	}
}

func TestMailboxRangeCertifiesFixedBoundaryAcrossSubjects(t *testing.T) {
	t.Parallel()
	mailbox, js, stream := testRangeMailbox(t)
	subjects := []string{
		rangeOtherSubject,
		rangeKeptSubject,
		"notifications.example.another",
		"notifications.envoy.kept.for.5.role.EXAMPLE.reviewer",
		"notifications.envoy.kept.role.legacy-reviewer",
		"notifications.envoy.kept.cursor.EXAMPLE.reviewer",
		"notifications.envoy.kept.for.5.cursor.EXAMPLE.reviewer",
		"notifications.envoy.kept.expired.EXAMPLE.reviewer",
		"notifications.envoy.kept.daemon.OTHER.reviewer",
		"notifications.envoy.kept.session.OTHER.ses_former",
		"notifications.envoy.kept.fence.OTHER.reviewer",
		"notifications.envoy.kept.binding.0123456789abcdef",
		"notifications.agent.ses_former",
		"notifications.agent.OTHER.ses_former",
		"notifications.agent.ses_current",
		"notifications.agent.EXAMPLE.ses_current",
		"notifications.envoy.kept.extension.raw",
		"notifications.example.tail",
		"notifications.agent.OTHER.ses_former",
	}
	for _, subject := range subjects {
		storeHistoryCopy(t, js, subject, "opaque original body: "+subject)
	}
	request := mailbox.connection.requests
	var reads []uint64
	infos := 0
	mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		switch msg.Subject {
		case "$JS.API.STREAM.INFO." + bus.Stream:
			if rangeInfoRequest(t, msg) {
				infos++
			}
		case "$JS.API.STREAM.MSG.GET." + bus.Stream:
			req := historyRequest(t, msg)
			if req.Next != "" || req.Last != "" {
				t.Fatalf("range did not read an exact sequence: %+v", req)
			}
			reads = append(reads, req.Sequence)
		default:
			t.Fatalf("range used an unexpected endpoint: %s", msg.Subject)
		}
		return request(ctx, msg)
	}
	started := time.Now()
	got, err := mailbox.Range(t.Context(), 18,
		"notifications.envoy.kept.>", "notifications.agent.*", "notifications.agent.*.*",
		"notifications.envoy.kept.fence.>")
	t.Logf("fixed boundary fixture: %d exact GETs, %d detailed INFOs, elapsed %s", len(reads), infos, time.Since(started))
	if err != nil || got.StreamID != historyStreamID || got.Created.IsZero() || got.FirstSequence != 1 || got.ThroughSequence != 18 {
		t.Fatalf("fixed range = %+v, %v", got, err)
	}
	if infos != 2 || !slices.Equal(reads, []uint64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18}) {
		t.Fatalf("range reads = %v, %d detailed INFOs", reads, infos)
	}
	want := []uint64{2, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17}
	if len(got.Copies) != len(want) {
		t.Fatalf("range returned %d copies, want sequences %v", len(got.Copies), want)
	}
	for i, sequence := range want {
		raw, err := stream.GetMsg(t.Context(), sequence)
		if err != nil {
			t.Fatal(err)
		}
		copy := got.Copies[i]
		if copy.StreamID != historyStreamID || copy.Sequence != sequence || copy.Subject != subjects[sequence-1] ||
			!copy.StoredAt.Equal(raw.Time) || !slices.Equal(copy.Body, raw.Data) ||
			!reflect.DeepEqual(copy.Headers.Map(), map[string][]string(raw.Header)) {
			t.Fatalf("range copy %d = %+v, server = %+v", i, copy, raw)
		}
	}
}

func TestMailboxRangeKeepsBoundaryDuringUnrelatedGrowth(t *testing.T) {
	t.Parallel()
	mailbox, js, stream := testRangeMailbox(t)
	storeHistoryCopy(t, js, rangeKeptSubject, "first source")
	storeHistoryCopy(t, js, rangeOtherSubject, "unrelated")
	storeHistoryCopy(t, js, rangeKeptSubject, "last source")
	request := mailbox.connection.requests
	infos, gets := 0, 0
	mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		if rangeInfoRequest(t, msg) {
			infos++
			sequence := storeHistoryCopy(t, js, rangeOtherSubject, "unrelated growth at an evidence read")
			if infos == 2 {
				if err := stream.DeleteMsg(t.Context(), sequence); err != nil {
					t.Fatal(err)
				}
			}
		}
		if msg.Subject == "$JS.API.STREAM.MSG.GET."+bus.Stream {
			gets++
			storeHistoryCopy(t, js, rangeOtherSubject, "unrelated growth at an exact GET")
			if gets == 1 {
				storeHistoryCopy(t, js, rangeKeptSubject, "matching copy beyond fixed boundary")
			}
		}
		return request(ctx, msg)
	}
	got, err := mailbox.Range(t.Context(), 3, "notifications.envoy.kept.>")
	if err != nil || infos != 2 || gets != 3 || got.ThroughSequence != 3 || len(got.Copies) != 2 ||
		got.Copies[0].Sequence != 1 || got.Copies[1].Sequence != 3 {
		t.Fatalf("range under unrelated growth = %+v, %v; INFOs %d, GETs %d", got, err, infos, gets)
	}
	info, err := stream.Info(t.Context())
	if err != nil || info.State.LastSeq != 9 || info.State.Msgs != 8 {
		t.Fatalf("concurrent growth control = %+v, %v", info, err)
	}
}

func TestMailboxRangeWithoutFiltersReturnsEveryRetainedCopy(t *testing.T) {
	t.Parallel()
	mailbox, js, _ := testRangeMailbox(t)
	storeHistoryCopy(t, js, rangeOtherSubject, "unrelated but requested")
	storeHistoryCopy(t, js, rangeKeptSubject, "source")
	got, err := mailbox.Range(t.Context(), 2)
	if err != nil || len(got.Copies) != 2 || got.Copies[0].Subject != rangeOtherSubject || got.Copies[1].Subject != rangeKeptSubject {
		t.Fatalf("unfiltered range = %+v, %v", got, err)
	}
}

func TestMailboxRangeSkipsOnlyLeaderCertifiedDeletedSequence(t *testing.T) {
	t.Parallel()
	mailbox, js, stream := testRangeMailbox(t)
	storeHistoryCopy(t, js, rangeKeptSubject, "first")
	storeHistoryCopy(t, js, rangeKeptSubject, "deleted")
	storeHistoryCopy(t, js, rangeKeptSubject, "last")
	if err := stream.DeleteMsg(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	request := mailbox.connection.requests
	var reads []uint64
	mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		rangeInfoRequest(t, msg)
		if msg.Subject == "$JS.API.STREAM.MSG.GET."+bus.Stream {
			reads = append(reads, historyRequest(t, msg).Sequence)
		}
		return request(ctx, msg)
	}
	got, err := mailbox.Range(t.Context(), 3)
	if err != nil || !slices.Equal(reads, []uint64{1, 3}) || len(got.Copies) != 2 ||
		got.Copies[0].Sequence != 1 || got.Copies[1].Sequence != 3 {
		t.Fatalf("range across certified deletion = %+v, %v; GETs %v", got, err, reads)
	}
	if _, err := stream.GetMsg(t.Context(), 2); !errors.Is(err, jetstream.ErrMsgNotFound) {
		t.Fatalf("deleted sequence control = %v", err)
	}
}

func TestMailboxRangeStartsAtOpeningRetainedFirst(t *testing.T) {
	t.Parallel()
	mailbox, js, stream := testRangeMailbox(t)
	storeHistoryCopy(t, js, rangeKeptSubject, "deleted prefix")
	storeHistoryCopy(t, js, rangeOtherSubject, "retained first")
	storeHistoryCopy(t, js, rangeKeptSubject, "retained source")
	if err := stream.DeleteMsg(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	got, err := mailbox.Range(t.Context(), 3)
	if err != nil || got.FirstSequence != 2 || len(got.Copies) != 2 || got.Copies[0].Sequence != 2 || got.Copies[1].Sequence != 3 {
		t.Fatalf("range after deleted prefix = %+v, %v", got, err)
	}
}

func TestMailboxRangeRejectsUnavailableOrMalformedStoredCopy(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"false 404", "wrong sequence", "missing message", "missing timestamp", "invalid subject", "malformed headers", "invalid digest", "invalid body encoding"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			mailbox, js, stream := testRangeMailbox(t)
			storeHistoryCopy(t, js, rangeKeptSubject, "first")
			storeHistoryCopy(t, js, rangeKeptSubject, "retained source must not disappear")
			storeHistoryCopy(t, js, rangeOtherSubject, "another sequence")
			request := mailbox.connection.requests
			changed := false
			mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
				if msg.Subject != "$JS.API.STREAM.MSG.GET."+bus.Stream || historyRequest(t, msg).Sequence != 2 {
					return request(ctx, msg)
				}
				changed = true
				if fault == "false 404" || fault == "wrong sequence" {
					req := getRequest{Sequence: 3}
					if fault == "false 404" {
						req.Sequence = 100
					}
					altered := *msg
					altered.Data, _ = json.Marshal(req)
					return request(ctx, &altered)
				}
				answer, err := request(ctx, msg)
				if err != nil {
					return answer, err
				}
				changeRangeAnswer(t, answer, func(body map[string]any) {
					if fault == "missing message" {
						delete(body, "message")
						return
					}
					stored := body["message"].(map[string]any)
					switch fault {
					case "missing timestamp":
						delete(stored, "time")
					case "invalid subject":
						stored["subject"] = "notifications.envoy.kept.>"
					case "malformed headers":
						stored["hdrs"] = []byte("not a NATS header block")
					case "invalid digest":
						stored["hdrs"] = []byte("NATS/1.0\r\n" + native.HeaderPublicationDigest + ": invalid\r\n\r\n")
					case "invalid body encoding":
						stored["data"] = "not base64!"
					}
				})
				return answer, nil
			}
			got, err := mailbox.Range(t.Context(), 3, "notifications.envoy.kept.>")
			requireNoMailboxRange(t, got, err)
			if fault == "false 404" && errors.Is(err, rolelease.ErrNotFound) {
				t.Fatalf("unavailable retained copy was reported as absence: %v", err)
			}
			if !changed {
				t.Fatal("retained source read was not exercised")
			}
			raw, readErr := stream.GetMsg(t.Context(), 2)
			if readErr != nil || string(raw.Data) != "retained source must not disappear" {
				t.Fatalf("retained source control = %+v, %v", raw, readErr)
			}
		})
	}
}

func TestMailboxRangeRejectsCorruptDeletedEvidence(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"opening", "closing"} {
		for _, fault := range []string{"omitted list", "omitted count", "omitted list and count", "duplicate", "below first", "above tail", "incomplete list", "negative count", "wrong messages", "missing messages", "forged retained hole"} {
			t.Run(phase+"/"+fault, func(t *testing.T) {
				t.Parallel()
				mailbox, js, stream := testRangeMailbox(t)
				for _, body := range []string{"first", "deleted", "last"} {
					storeHistoryCopy(t, js, rangeKeptSubject, body)
				}
				if fault != "forged retained hole" {
					if err := stream.DeleteMsg(t.Context(), 2); err != nil {
						t.Fatal(err)
					}
				}
				request := mailbox.connection.requests
				infos := 0
				changed := false
				mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
					answer, err := request(ctx, msg)
					if err != nil || !rangeInfoRequest(t, msg) {
						return answer, err
					}
					infos++
					if (phase == "opening" && infos != 1) || (phase == "closing" && infos != 2) {
						return answer, nil
					}
					changed = true
					changeRangeAnswer(t, answer, func(body map[string]any) {
						state := body["state"].(map[string]any)
						switch fault {
						case "omitted list":
							delete(state, "deleted")
						case "omitted count":
							delete(state, "num_deleted")
						case "omitted list and count":
							delete(state, "deleted")
							delete(state, "num_deleted")
						case "duplicate":
							state["deleted"], state["num_deleted"] = []uint64{2, 2}, 2
						case "below first":
							state["deleted"] = []uint64{0}
						case "above tail":
							state["deleted"] = []uint64{4}
						case "incomplete list":
							state["num_deleted"] = 2
						case "negative count":
							state["num_deleted"] = -1
						case "wrong messages":
							state["messages"] = 3
						case "missing messages":
							delete(state, "messages")
						case "forged retained hole":
							state["deleted"], state["num_deleted"], state["messages"] = []uint64{2}, 1, 2
						}
					})
					return answer, nil
				}
				got, err := mailbox.Range(t.Context(), 3)
				requireNoMailboxRange(t, got, err)
				if !changed {
					t.Fatal("corrupted deleted evidence was not exercised")
				}
			})
		}
	}
}

func TestMailboxRangeRejectsInvalidOpeningEvidence(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"missing identity", "missing creation", "missing first", "missing tail", "zero first", "first past tail", "tail below boundary", "tail beyond JSON", "unexpected page", "missing leader", "lost data"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			mailbox, js, _ := testRangeMailbox(t)
			storeHistoryCopy(t, js, rangeKeptSubject, "source")
			request := mailbox.connection.requests
			mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
				answer, err := request(ctx, msg)
				if err != nil || !rangeInfoRequest(t, msg) {
					return answer, err
				}
				changeRangeAnswer(t, answer, func(body map[string]any) {
					state := body["state"].(map[string]any)
					switch fault {
					case "missing identity":
						delete(body["config"].(map[string]any), "metadata")
					case "missing creation":
						delete(body, "created")
					case "missing first":
						delete(state, "first_seq")
					case "missing tail":
						delete(state, "last_seq")
					case "zero first":
						state["first_seq"] = 0
					case "first past tail":
						state["first_seq"] = 3
					case "tail below boundary":
						state["last_seq"] = 0
					case "tail beyond JSON":
						state["last_seq"] = native.JSONSequenceMax + 1
					case "unexpected page":
						body["offset"], body["total"] = 1, 2
					case "missing leader":
						body["cluster"] = map[string]any{}
					case "lost data":
						state["lost"] = map[string]any{"msgs": []uint64{1}, "bytes": 1}
					}
				})
				return answer, nil
			}
			got, err := mailbox.Range(t.Context(), 1)
			requireNoMailboxRange(t, got, err)
		})
	}
}

func TestMailboxRangeRefusesChangedHistoryOrRetainedClassification(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"identity", "creation", "recreated stream", "first removed", "interior removed", "hole replaced", "regressing tail"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			mailbox, js, stream := testRangeMailbox(t)
			for _, body := range []string{"first", "middle", "last", "above boundary", "opening global tail"} {
				storeHistoryCopy(t, js, rangeKeptSubject, body)
			}
			if fault == "hole replaced" {
				if err := stream.DeleteMsg(t.Context(), 2); err != nil {
					t.Fatal(err)
				}
			}
			request := mailbox.connection.requests
			infos := 0
			changed := false
			mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
				answer, err := request(ctx, msg)
				if err != nil {
					return answer, err
				}
				if rangeInfoRequest(t, msg) {
					infos++
					if infos == 2 {
						switch fault {
						case "creation", "hole replaced", "regressing tail":
							changed = true
							changeRangeAnswer(t, answer, func(body map[string]any) {
								state := body["state"].(map[string]any)
								switch fault {
								case "creation":
									body["created"] = stream.CachedInfo().Created.Add(time.Second)
								case "hole replaced":
									state["deleted"] = []uint64{3}
								case "regressing tail":
									state["last_seq"], state["messages"] = 4, 4
								}
							})
						}
					}
				}
				if msg.Subject == "$JS.API.STREAM.MSG.GET."+bus.Stream && historyRequest(t, msg).Sequence == 3 {
					switch fault {
					case "identity":
						changed = true
						config := stream.CachedInfo().Config
						config.Metadata = map[string]string{bus.StreamIDMetadataKey: "fedcba9876543210fedcba9876543210"}
						if _, err := js.UpdateStream(t.Context(), config); err != nil {
							t.Fatal(err)
						}
					case "recreated stream":
						changed = true
						config := stream.CachedInfo().Config
						if err := js.DeleteStream(t.Context(), bus.Stream); err != nil {
							t.Fatal(err)
						}
						if _, err := js.CreateStream(t.Context(), config); err != nil {
							t.Fatal(err)
						}
						for range 5 {
							storeHistoryCopy(t, js, rangeKeptSubject, "replacement history")
						}
					case "first removed", "interior removed":
						changed = true
						sequence := uint64(1)
						if fault == "interior removed" {
							sequence = 2
						}
						if err := stream.DeleteMsg(t.Context(), sequence); err != nil {
							t.Fatal(err)
						}
					}
				}
				return answer, nil
			}
			got, err := mailbox.Range(t.Context(), 3)
			requireNoMailboxRange(t, got, err)
			if !changed {
				t.Fatal("history change control was not exercised")
			}
		})
	}
}

func TestMailboxRangeDistinguishesEmptyBoundaryFromUnavailableStream(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"new empty", "zero before retained", "deleted empty", "boundary before retained", "missing empty stream"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			mailbox, js, stream := testRangeMailbox(t)
			through := uint64(0)
			switch state {
			case "zero before retained":
				storeHistoryCopy(t, js, rangeKeptSubject, "beyond zero")
			case "deleted empty":
				storeHistoryCopy(t, js, rangeKeptSubject, "deleted")
				if err := stream.DeleteMsg(t.Context(), 1); err != nil {
					t.Fatal(err)
				}
				through = 1
			case "boundary before retained":
				storeHistoryCopy(t, js, rangeKeptSubject, "deleted prefix")
				storeHistoryCopy(t, js, rangeKeptSubject, "above boundary")
				if err := stream.DeleteMsg(t.Context(), 1); err != nil {
					t.Fatal(err)
				}
				through = 1
			case "missing empty stream":
				if err := js.DeleteStream(t.Context(), bus.Stream); err != nil {
					t.Fatal(err)
				}
			}
			got, err := mailbox.Range(t.Context(), through)
			if state == "missing empty stream" {
				requireNoMailboxRange(t, got, err)
				return
			}
			if err != nil || got.StreamID != historyStreamID || got.Created.IsZero() || got.ThroughSequence != through || len(got.Copies) != 0 {
				t.Fatalf("%s range = %+v, %v", state, got, err)
			}
		})
	}
}

func TestMailboxRangeDiscardsPermissionAndTransportFailures(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"opening", "get", "closing"} {
		for _, fault := range []error{nats.ErrPermissionViolation, nats.ErrNoResponders} {
			t.Run(phase+"/"+fault.Error(), func(t *testing.T) {
				t.Parallel()
				mailbox, js, _ := testRangeMailbox(t)
				storeHistoryCopy(t, js, rangeKeptSubject, "source")
				request := mailbox.connection.requests
				infos, failures := 0, 0
				mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
					if rangeInfoRequest(t, msg) {
						infos++
						if (phase == "opening" && infos == 1) || (phase == "closing" && infos == 2) {
							failures++
							return nil, fault
						}
					}
					if phase == "get" && msg.Subject == "$JS.API.STREAM.MSG.GET."+bus.Stream {
						failures++
						return nil, fault
					}
					return request(ctx, msg)
				}
				got, err := mailbox.Range(t.Context(), 1)
				requireNoMailboxRange(t, got, err)
				if !errors.Is(err, fault) || failures != 1 {
					t.Fatalf("range failure = %v, request failures %d", err, failures)
				}
			})
		}
	}
}

func TestMailboxRangeCancellationDiscardsAllEvidence(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"caller", "attempt"} {
		for _, phase := range []string{"before", "get", "closing"} {
			t.Run(source+"/"+phase, func(t *testing.T) {
				t.Parallel()
				mailbox, js, _ := testRangeMailbox(t)
				storeHistoryCopy(t, js, rangeKeptSubject, "source")
				bound, cancel := context.WithCancel(t.Context())
				defer cancel()
				ctx := bound
				if source == "attempt" {
					var err error
					mailbox, err = NewMailbox(bound, mailbox.connection.conn, bus.Stream)
					if err != nil {
						t.Fatal(err)
					}
					ctx = t.Context()
				}
				request := mailbox.connection.requests
				infos := 0
				mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
					answer, err := request(ctx, msg)
					if rangeInfoRequest(t, msg) {
						infos++
						if phase == "closing" && infos == 2 {
							cancel()
						}
					}
					if phase == "get" && msg.Subject == "$JS.API.STREAM.MSG.GET."+bus.Stream {
						cancel()
					}
					return answer, err
				}
				if phase == "before" {
					cancel()
				}
				got, err := mailbox.Range(ctx, 1)
				requireNoMailboxRange(t, got, err)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("range cancellation = %v", err)
				}
			})
		}
	}
}

func TestMailboxRangeRejectsInvalidFiltersBeforeStorage(t *testing.T) {
	t.Parallel()
	for _, filter := range []string{"", "notifications..invalid", "notifications.example.>.child", "notifications.bad subject", "notifications.trailing."} {
		t.Run(filter, func(t *testing.T) {
			t.Parallel()
			mailbox, _, _ := testRangeMailbox(t)
			mailbox.connection.requests = func(context.Context, *nats.Msg) (*nats.Msg, error) {
				t.Fatal("invalid filter made a storage request")
				return nil, nil
			}
			got, err := mailbox.Range(t.Context(), 0, filter)
			requireNoMailboxRange(t, got, err)
		})
	}
}

func TestMailboxRangeRejectsBoundaryNotCoveredByLeader(t *testing.T) {
	t.Parallel()
	for _, through := range []uint64{2, native.JSONSequenceMax + 1} {
		t.Run(strconv.FormatUint(through, 10), func(t *testing.T) {
			t.Parallel()
			mailbox, js, _ := testRangeMailbox(t)
			storeHistoryCopy(t, js, rangeKeptSubject, "only source")
			request := mailbox.connection.requests
			mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
				if msg.Subject == "$JS.API.STREAM.MSG.GET."+bus.Stream {
					t.Fatal("uncovered boundary started reading copies")
				}
				return request(ctx, msg)
			}
			got, err := mailbox.Range(t.Context(), through)
			requireNoMailboxRange(t, got, err)
		})
	}
}
