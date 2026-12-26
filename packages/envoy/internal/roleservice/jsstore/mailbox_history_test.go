package jsstore

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const historySubject = "notifications.envoy.mailbox.role.INFRA.reviewer"
const historyOtherSubject = "notifications.envoy.mailbox.role.INFRA.planner"
const historyStreamID = "0123456789abcdef0123456789abcdef"

func testHistoryMailbox(t *testing.T) (*Mailbox, jetstream.JetStream, jetstream.Stream) {
	t.Helper()
	conn := testConnection(t)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.CreateStream(t.Context(), jetstream.StreamConfig{
		Name: native.MailboxStream, Subjects: []string{"notifications.envoy.mailbox.role.>"},
		Storage: jetstream.MemoryStorage, AllowMsgTTL: true,
		Metadata: map[string]string{bus.StreamIDMetadataKey: historyStreamID},
	})
	if err != nil {
		t.Fatal(err)
	}
	mailbox, err := NewMailbox(t.Context(), conn, native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	return mailbox, js, stream
}

func storeHistoryCopy(t *testing.T, js jetstream.JetStream, subject, body string) uint64 {
	t.Helper()
	ack, err := js.PublishMsg(t.Context(), &nats.Msg{
		Subject: subject, Data: []byte(body),
		Header: nats.Header{native.HeaderNatsTTL: {"never"}, "X-Trace": {"first", "second"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return ack.Sequence
}

func historyRequest(t *testing.T, msg *nats.Msg) getRequest {
	t.Helper()
	var req getRequest
	if err := json.Unmarshal(msg.Data, &req); err != nil {
		t.Fatal(err)
	}
	return req
}

func historyFilter(t *testing.T, msg *nats.Msg) bool {
	t.Helper()
	if msg.Subject != "$JS.API.STREAM.INFO."+native.MailboxStream {
		return false
	}
	var req struct {
		Filter string `json:"subjects_filter"`
		Offset int    `json:"offset"`
	}
	if err := json.Unmarshal(msg.Data, &req); err != nil {
		t.Fatal(err)
	}
	if req.Filter == "" {
		return false
	}
	if req.Filter != historySubject || req.Offset != 0 {
		t.Fatalf("whole-subject evidence request = %s", msg.Data)
	}
	return true
}

func requireNoMailboxHistory(t *testing.T, got MailboxHistory, err error) {
	t.Helper()
	if err == nil || !reflect.DeepEqual(got, MailboxHistory{}) {
		t.Fatalf("failed history returned usable evidence: %+v, %v", got, err)
	}
}

func TestMailboxHistoryCertifiesOrderedLeaderCopies(t *testing.T) {
	t.Parallel()
	mailbox, js, stream := testHistoryMailbox(t)
	storeHistoryCopy(t, js, historySubject, "first")
	storeHistoryCopy(t, js, historyOtherSubject, "other")
	storeHistoryCopy(t, js, historySubject, "last")
	storeHistoryCopy(t, js, historyOtherSubject, "stream tail")
	request := mailbox.connection.requests
	filtered := 0
	mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		if historyFilter(t, msg) {
			filtered++
		}
		return request(ctx, msg)
	}
	got, err := mailbox.History(t.Context(), historySubject)
	if err != nil || got.StreamID != historyStreamID || got.Subject != historySubject || got.Created.IsZero() ||
		got.LastSequence != 4 || got.TailSequence != 3 || got.SubjectCount != 2 || len(got.Copies) != 2 || filtered != 2 {
		t.Fatalf("certified history = %+v, %v; %d filtered reads", got, err, filtered)
	}
	for i, sequence := range []uint64{1, 3} {
		raw, err := stream.GetMsg(t.Context(), sequence)
		if err != nil {
			t.Fatal(err)
		}
		copy := got.Copies[i]
		if copy.StreamID != historyStreamID || copy.Subject != historySubject || copy.Sequence != sequence ||
			!copy.StoredAt.Equal(raw.Time) || !slices.Equal(copy.Body, raw.Data) ||
			!reflect.DeepEqual(copy.Headers.Map(), map[string][]string(raw.Header)) {
			t.Fatalf("copy %d = %+v, server = %+v", i, copy, raw)
		}
	}
}

func TestMailboxHistoryCertifiesEmptySubjectAtStreamTail(t *testing.T) {
	t.Parallel()
	mailbox, js, _ := testHistoryMailbox(t)
	storeHistoryCopy(t, js, historyOtherSubject, "not this role")
	got, err := mailbox.History(t.Context(), historySubject)
	if err != nil || got.StreamID != historyStreamID || got.Created.IsZero() || got.Subject != historySubject ||
		got.LastSequence != 1 || got.SubjectCount != 0 || got.TailSequence != 0 || len(got.Copies) != 0 {
		t.Fatalf("empty subject history = %+v, %v", got, err)
	}
}

func TestMailboxHistoryRetriesSkippedExistingCopyOnce(t *testing.T) {
	t.Parallel()
	mailbox, js, stream := testHistoryMailbox(t)
	for _, body := range []string{"first", "middle", "last"} {
		storeHistoryCopy(t, js, historySubject, body)
	}
	request := mailbox.connection.requests
	filtered, skipped := 0, false
	mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		if historyFilter(t, msg) {
			filtered++
		}
		if msg.Subject == "$JS.API.STREAM.MSG.GET."+native.MailboxStream {
			req := historyRequest(t, msg)
			if req.Next == historySubject && req.Sequence == 1 && !skipped {
				skipped = true
				req.Sequence = 2
				changed := *msg
				changed.Data, _ = json.Marshal(req)
				return request(ctx, &changed)
			}
		}
		return request(ctx, msg)
	}
	got, err := mailbox.History(t.Context(), historySubject)
	if err != nil || !skipped || filtered != 4 || got.SubjectCount != 3 || len(got.Copies) != 3 || got.Copies[0].Sequence != 1 {
		t.Fatalf("retried skipped copy = %+v, %v; skipped %v, filtered %d", got, err, skipped, filtered)
	}
	if raw, err := stream.GetMsg(t.Context(), 1); err != nil || string(raw.Data) != "first" {
		t.Fatalf("skipped copy was not stored: %+v, %v", raw, err)
	}
}

func TestMailboxHistoryRejectsStableCountWithOmittedCopy(t *testing.T) {
	t.Parallel()
	mailbox, js, _ := testHistoryMailbox(t)
	for _, body := range []string{"first", "middle", "last"} {
		storeHistoryCopy(t, js, historySubject, body)
	}
	request := mailbox.connection.requests
	filtered := 0
	mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		if historyFilter(t, msg) {
			filtered++
		}
		if msg.Subject == "$JS.API.STREAM.MSG.GET."+native.MailboxStream {
			req := historyRequest(t, msg)
			if req.Next == historySubject && req.Sequence == 1 {
				req.Sequence = 2
				changed := *msg
				changed.Data, _ = json.Marshal(req)
				return request(ctx, &changed)
			}
		}
		return request(ctx, msg)
	}
	got, err := mailbox.History(t.Context(), historySubject)
	requireNoMailboxHistory(t, got, err)
	if filtered != 4 {
		t.Fatalf("persistent omission used %d filtered reads, want two complete attempts", filtered)
	}
}

func TestMailboxHistoryRejectsUndercountedSubject(t *testing.T) {
	t.Parallel()
	mailbox, js, _ := testHistoryMailbox(t)
	storeHistoryCopy(t, js, historySubject, "first")
	storeHistoryCopy(t, js, historySubject, "last")
	request := mailbox.connection.requests
	mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		answer, err := request(ctx, msg)
		if err != nil || !historyFilter(t, msg) {
			return answer, err
		}
		var page streamPage
		if err := json.Unmarshal(answer.Data, &page); err != nil {
			return nil, err
		}
		page.State.Subjects[historySubject] = 1
		answer.Data, err = json.Marshal(page)
		return answer, err
	}
	got, err := mailbox.History(t.Context(), historySubject)
	requireNoMailboxHistory(t, got, err)
}

func TestMailboxHistoryRetriesConcurrentSubjectChange(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"addition", "deletion"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			mailbox, js, stream := testHistoryMailbox(t)
			for _, body := range []string{"first", "middle", "last"} {
				storeHistoryCopy(t, js, historySubject, body)
			}
			request := mailbox.connection.requests
			filtered, changed := 0, false
			mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
				if historyFilter(t, msg) {
					filtered++
				}
				answer, err := request(ctx, msg)
				if err == nil && msg.Subject == "$JS.API.STREAM.MSG.GET."+native.MailboxStream && !changed {
					changed = true
					if change == "addition" {
						storeHistoryCopy(t, js, historySubject, "new")
					} else if err := stream.DeleteMsg(t.Context(), 3); err != nil {
						t.Fatal(err)
					}
				}
				return answer, err
			}
			got, err := mailbox.History(t.Context(), historySubject)
			wantCount, wantTail, wantLast := uint64(4), uint64(4), uint64(4)
			if change == "deletion" {
				wantCount, wantTail, wantLast = 2, 2, 3
			}
			if err != nil || !changed || filtered != 4 || got.SubjectCount != wantCount || uint64(len(got.Copies)) != wantCount ||
				got.TailSequence != wantTail || got.LastSequence != wantLast {
				t.Fatalf("%s history = %+v, %v; filtered %d", change, got, err, filtered)
			}
		})
	}
}

func TestMailboxHistoryRefusesRepeatedTailChanges(t *testing.T) {
	t.Parallel()
	mailbox, js, _ := testHistoryMailbox(t)
	storeHistoryCopy(t, js, historySubject, "first")
	request := mailbox.connection.requests
	filtered := 0
	mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		if historyFilter(t, msg) {
			filtered++
			if filtered%2 == 0 {
				storeHistoryCopy(t, js, historyOtherSubject, "tail changed without a subject count change")
			}
		}
		return request(ctx, msg)
	}
	got, err := mailbox.History(t.Context(), historySubject)
	requireNoMailboxHistory(t, got, err)
	if filtered != 4 {
		t.Fatalf("tail churn used %d filtered reads, want exactly two attempts", filtered)
	}
}

func TestMailboxHistoryRejectsChangedStreamIdentity(t *testing.T) {
	t.Parallel()
	mailbox, js, stream := testHistoryMailbox(t)
	storeHistoryCopy(t, js, historySubject, "first")
	request := mailbox.connection.requests
	changed := false
	mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		answer, err := request(ctx, msg)
		if err == nil && msg.Subject == "$JS.API.STREAM.MSG.GET."+native.MailboxStream && !changed {
			changed = true
			config := stream.CachedInfo().Config
			config.Metadata = map[string]string{bus.StreamIDMetadataKey: "fedcba9876543210fedcba9876543210"}
			if _, err := js.UpdateStream(t.Context(), config); err != nil {
				t.Fatal(err)
			}
		}
		return answer, err
	}
	got, err := mailbox.History(t.Context(), historySubject)
	requireNoMailboxHistory(t, got, err)
	if !changed {
		t.Fatal("identity did not change during the scan")
	}
}

func TestMailboxHistoryRejectsChangedCreationTime(t *testing.T) {
	t.Parallel()
	mailbox, js, _ := testHistoryMailbox(t)
	storeHistoryCopy(t, js, historySubject, "first")
	request := mailbox.connection.requests
	filtered := 0
	mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		answer, err := request(ctx, msg)
		if err != nil || !historyFilter(t, msg) {
			return answer, err
		}
		filtered++
		if filtered%2 == 0 {
			var page streamPage
			if err := json.Unmarshal(answer.Data, &page); err != nil {
				return nil, err
			}
			page.Created = page.Created.Add(time.Second)
			answer.Data, err = json.Marshal(page)
		}
		return answer, err
	}
	got, err := mailbox.History(t.Context(), historySubject)
	requireNoMailboxHistory(t, got, err)
	if filtered != 4 {
		t.Fatalf("creation changes used %d filtered reads", filtered)
	}
}

func TestMailboxHistoryRejectsInvalidLeaderCopies(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"wrong subject", "duplicate sequence", "sequence beyond JSON"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			mailbox, js, _ := testHistoryMailbox(t)
			storeHistoryCopy(t, js, historySubject, "first")
			storeHistoryCopy(t, js, historyOtherSubject, "other")
			storeHistoryCopy(t, js, historySubject, "last")
			request := mailbox.connection.requests
			mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
				if msg.Subject != "$JS.API.STREAM.MSG.GET."+native.MailboxStream {
					return request(ctx, msg)
				}
				req := historyRequest(t, msg)
				if req.Next == "" {
					return request(ctx, msg)
				}
				if fault == "wrong subject" || (fault == "duplicate sequence" && req.Sequence > 1) {
					req.Next = ""
					req.Sequence = 2
					if fault == "duplicate sequence" {
						req.Sequence = 1
					}
				}
				changed := *msg
				changed.Data, _ = json.Marshal(req)
				answer, err := request(ctx, &changed)
				if err == nil && fault == "sequence beyond JSON" {
					var body struct {
						Message storedMessage `json:"message"`
					}
					if err := json.Unmarshal(answer.Data, &body); err != nil {
						return nil, err
					}
					body.Message.Sequence = native.JSONSequenceMax + 1
					answer.Data, err = json.Marshal(body)
				}
				return answer, err
			}
			got, err := mailbox.History(t.Context(), historySubject)
			requireNoMailboxHistory(t, got, err)
		})
	}
}

func TestMailboxHistoryRejectsInvalidSubjectEvidence(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"incomplete page", "wrong subject", "zero count", "missing creation", "tail beyond JSON"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			mailbox, js, _ := testHistoryMailbox(t)
			storeHistoryCopy(t, js, historySubject, "first")
			request := mailbox.connection.requests
			mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
				answer, err := request(ctx, msg)
				if err != nil || !historyFilter(t, msg) {
					return answer, err
				}
				var page streamPage
				if err := json.Unmarshal(answer.Data, &page); err != nil {
					return nil, err
				}
				switch fault {
				case "incomplete page":
					page.Total = 2
				case "wrong subject":
					page.State.Subjects = map[string]uint64{historyOtherSubject: 1}
				case "zero count":
					page.State.Subjects[historySubject] = 0
				case "missing creation":
					page.Created = time.Time{}
				case "tail beyond JSON":
					page.State.LastSeq = native.JSONSequenceMax + 1
				}
				answer.Data, err = json.Marshal(page)
				return answer, err
			}
			got, err := mailbox.History(t.Context(), historySubject)
			requireNoMailboxHistory(t, got, err)
		})
	}
}

func TestMailboxHistoryCancellationDiscardsClosingEvidence(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"caller", "attempt"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			mailbox, js, _ := testHistoryMailbox(t)
			storeHistoryCopy(t, js, historySubject, "first")
			bound, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx := bound
			if source == "attempt" {
				var err error
				mailbox, err = NewMailbox(bound, mailbox.connection.conn, native.MailboxStream)
				if err != nil {
					t.Fatal(err)
				}
				ctx = t.Context()
			}
			request := mailbox.connection.requests
			filtered := 0
			mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
				answer, err := request(ctx, msg)
				if historyFilter(t, msg) {
					filtered++
					if filtered == 2 {
						cancel()
					}
				}
				return answer, err
			}
			got, err := mailbox.History(ctx, historySubject)
			requireNoMailboxHistory(t, got, err)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("%s cancellation = %v", source, err)
			}
		})
	}
}

func TestMailboxHistoryDoesNotRetryTransportFailure(t *testing.T) {
	t.Parallel()
	mailbox, js, _ := testHistoryMailbox(t)
	storeHistoryCopy(t, js, historySubject, "first")
	failed := errors.New("leader request failed")
	request := mailbox.connection.requests
	filtered := 0
	mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		if historyFilter(t, msg) {
			filtered++
		}
		if msg.Subject == "$JS.API.STREAM.MSG.GET."+native.MailboxStream {
			return nil, failed
		}
		return request(ctx, msg)
	}
	got, err := mailbox.History(t.Context(), historySubject)
	requireNoMailboxHistory(t, got, err)
	if !errors.Is(err, failed) || filtered != 1 {
		t.Fatalf("transport failure = %v, %d filtered reads", err, filtered)
	}
}

func TestMailboxHistoryRejectsWildcardSubject(t *testing.T) {
	t.Parallel()
	mailbox, _, _ := testHistoryMailbox(t)
	mailbox.connection.requests = func(context.Context, *nats.Msg) (*nats.Msg, error) {
		t.Fatal("invalid subject made a storage request")
		return nil, nil
	}
	got, err := mailbox.History(t.Context(), "notifications.envoy.mailbox.role.>")
	requireNoMailboxHistory(t, got, err)
}

func TestMailboxDeleteRemovesOnlyExactStoredCopy(t *testing.T) {
	t.Parallel()
	mailbox, js, stream := testHistoryMailbox(t)
	storeHistoryCopy(t, js, historySubject, "delete only this")
	storeHistoryCopy(t, js, historySubject, "keep same subject")
	storeHistoryCopy(t, js, historyOtherSubject, "keep other subject")
	history, err := mailbox.History(t.Context(), historySubject)
	if err != nil {
		t.Fatal(err)
	}
	request := mailbox.connection.requests
	deletes := 0
	mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		if msg.Subject == "$JS.API.STREAM.MSG.DELETE."+native.MailboxStream {
			deletes++
			var req map[string]uint64
			if err := json.Unmarshal(msg.Data, &req); err != nil || len(req) != 1 || req["seq"] != 1 {
				t.Fatalf("exact delete = %s, %v", msg.Data, err)
			}
		}
		return request(ctx, msg)
	}
	if err := mailbox.Delete(t.Context(), history.Copies[0]); err != nil {
		t.Fatal(err)
	}
	if deletes != 1 {
		t.Fatalf("made %d exact delete requests", deletes)
	}
	if _, err := mailbox.Get(t.Context(), 1); !errors.Is(err, rolelease.ErrNotFound) {
		t.Fatalf("deleted copy still reads: %v", err)
	}
	for sequence, body := range map[uint64]string{2: "keep same subject", 3: "keep other subject"} {
		if raw, err := stream.GetMsg(t.Context(), sequence); err != nil || string(raw.Data) != body {
			t.Fatalf("untargeted copy %d = %+v, %v", sequence, raw, err)
		}
	}
}

func TestMailboxDeleteRejectsInvalidOrDifferentCopy(t *testing.T) {
	t.Parallel()
	mailbox, js, stream := testHistoryMailbox(t)
	storeHistoryCopy(t, js, historySubject, "keep")
	expected, err := mailbox.Get(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	request := mailbox.connection.requests
	mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		if msg.Subject == "$JS.API.STREAM.MSG.DELETE."+native.MailboxStream {
			t.Fatal("unverified copy reached the destructive request")
		}
		return request(ctx, msg)
	}
	for _, fault := range []string{"zero sequence", "sequence beyond JSON", "wildcard subject", "wrong subject", "old identity", "changed body", "changed time", "changed headers", "changed publication"} {
		t.Run(fault, func(t *testing.T) {
			copy := expected
			switch fault {
			case "zero sequence":
				copy.Sequence = 0
			case "sequence beyond JSON":
				copy.Sequence = native.JSONSequenceMax + 1
			case "wildcard subject":
				copy.Subject = "notifications.envoy.mailbox.role.>"
			case "wrong subject":
				copy.Subject = historyOtherSubject
			case "old identity":
				copy.StreamID = "fedcba9876543210fedcba9876543210"
			case "changed body":
				copy.Body = []byte("different")
			case "changed time":
				copy.StoredAt = copy.StoredAt.Add(time.Second)
			case "changed headers":
				copy.Headers = append(slices.Clone(copy.Headers), native.HeaderField{Name: "X-Other", Value: "different"})
			case "changed publication":
				copy.PublicationID = "different"
			}
			if err := mailbox.Delete(t.Context(), copy); err == nil {
				t.Fatalf("accepted %s", fault)
			}
		})
	}
	if raw, err := stream.GetMsg(t.Context(), 1); err != nil || string(raw.Data) != "keep" {
		t.Fatalf("invalid deletions changed stored copy: %+v, %v", raw, err)
	}
}

func TestMailboxDeleteFencesHistoryAfterLeaderRead(t *testing.T) {
	t.Parallel()
	mailbox, js, stream := testHistoryMailbox(t)
	storeHistoryCopy(t, js, historySubject, "keep")
	expected, err := mailbox.Get(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	request := mailbox.connection.requests
	changed := false
	mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		if msg.Subject == "$JS.API.STREAM.MSG.DELETE."+native.MailboxStream {
			t.Fatal("changed history reached the destructive request")
		}
		answer, err := request(ctx, msg)
		if err == nil && msg.Subject == "$JS.API.STREAM.MSG.GET."+native.MailboxStream && !changed {
			changed = true
			config := stream.CachedInfo().Config
			config.Metadata = map[string]string{bus.StreamIDMetadataKey: "fedcba9876543210fedcba9876543210"}
			if _, err := js.UpdateStream(t.Context(), config); err != nil {
				t.Fatal(err)
			}
		}
		return answer, err
	}
	if err := mailbox.Delete(t.Context(), expected); err == nil || !changed {
		t.Fatalf("history change accepted: changed %v, error %v", changed, err)
	}
	if raw, err := stream.GetMsg(t.Context(), 1); err != nil || string(raw.Data) != "keep" {
		t.Fatalf("history fence lost copy: %+v, %v", raw, err)
	}
}

func TestMailboxDeleteCancellationPreventsDestructiveRequest(t *testing.T) {
	t.Parallel()
	mailbox, js, stream := testHistoryMailbox(t)
	storeHistoryCopy(t, js, historySubject, "keep")
	expected, err := mailbox.Get(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	attempt, cancel := context.WithCancel(t.Context())
	defer cancel()
	mailbox, err = NewMailbox(attempt, mailbox.connection.conn, native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	request := mailbox.connection.requests
	mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		if msg.Subject == "$JS.API.STREAM.MSG.DELETE."+native.MailboxStream {
			t.Fatal("canceled attempt made a destructive request")
		}
		answer, err := request(ctx, msg)
		if msg.Subject == "$JS.API.STREAM.MSG.GET."+native.MailboxStream {
			cancel()
		}
		return answer, err
	}
	if err := mailbox.Delete(t.Context(), expected); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled delete = %v", err)
	}
	if raw, err := stream.GetMsg(t.Context(), 1); err != nil || string(raw.Data) != "keep" {
		t.Fatalf("canceled delete changed copy: %+v, %v", raw, err)
	}
}

func TestMailboxDeleteRefusesUnconfirmedAcknowledgement(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"lost answer", "malformed answer", "negative answer", "API refusal"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			mailbox, js, stream := testHistoryMailbox(t)
			storeHistoryCopy(t, js, historySubject, "copy")
			expected, err := mailbox.Get(t.Context(), 1)
			if err != nil {
				t.Fatal(err)
			}
			lost := errors.New("delete reply was lost")
			request := mailbox.connection.requests
			deletes := 0
			mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
				if msg.Subject != "$JS.API.STREAM.MSG.DELETE."+native.MailboxStream {
					return request(ctx, msg)
				}
				deletes++
				switch fault {
				case "negative answer":
					return &nats.Msg{Data: []byte(`{"success":false}`)}, nil
				case "API refusal":
					return &nats.Msg{Data: []byte(`{"success":true,"error":{"code":400,"err_code":10050,"description":"delete refused"}}`)}, nil
				}
				answer, err := request(ctx, msg)
				if err != nil {
					return answer, err
				}
				if fault == "lost answer" {
					return nil, lost
				}
				answer.Data = []byte(`{"success":`)
				return answer, nil
			}
			err = mailbox.Delete(t.Context(), expected)
			if err == nil || deletes != 1 {
				t.Fatalf("%s = %v, %d delete attempts", fault, err, deletes)
			}
			if fault == "lost answer" || fault == "malformed answer" {
				if !errors.Is(err, rolelease.ErrAnswerLost) {
					t.Fatalf("unknown delete result lost its classification: %v", err)
				}
				if _, err := stream.GetMsg(t.Context(), 1); !errors.Is(err, jetstream.ErrMsgNotFound) {
					t.Fatalf("real delete did not precede the damaged reply: %v", err)
				}
			} else if raw, err := stream.GetMsg(t.Context(), 1); err != nil || string(raw.Data) != "copy" {
				t.Fatalf("refused delete changed copy: %+v, %v", raw, err)
			}
		})
	}
}

func TestMailboxDeleteRefusesMissingOrMisreportedSequence(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"missing copy", "wrong sequence"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			mailbox, js, stream := testHistoryMailbox(t)
			storeHistoryCopy(t, js, historySubject, "first")
			storeHistoryCopy(t, js, historySubject, "keep")
			expected, err := mailbox.Get(t.Context(), 1)
			if err != nil {
				t.Fatal(err)
			}
			if fault == "missing copy" {
				if err := stream.DeleteMsg(t.Context(), 1); err != nil {
					t.Fatal(err)
				}
			}
			request := mailbox.connection.requests
			mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
				if msg.Subject == "$JS.API.STREAM.MSG.DELETE."+native.MailboxStream {
					t.Fatal("missing or misreported copy reached the destructive request")
				}
				if fault == "wrong sequence" && msg.Subject == "$JS.API.STREAM.MSG.GET."+native.MailboxStream {
					changed := *msg
					changed.Data = []byte(`{"seq":2}`)
					return request(ctx, &changed)
				}
				return request(ctx, msg)
			}
			err = mailbox.Delete(t.Context(), expected)
			if err == nil || (fault == "missing copy" && !errors.Is(err, rolelease.ErrNotFound)) {
				t.Fatalf("%s delete = %v", fault, err)
			}
			if raw, err := stream.GetMsg(t.Context(), 2); err != nil || string(raw.Data) != "keep" {
				t.Fatalf("unverified deletion changed another copy: %+v, %v", raw, err)
			}
		})
	}
}

func TestMailboxDeleteFencesAcknowledgedHistoryAndAttempt(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"history changed", "attempt ended"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			mailbox, js, stream := testHistoryMailbox(t)
			storeHistoryCopy(t, js, historySubject, "delete")
			storeHistoryCopy(t, js, historySubject, "keep")
			expected, err := mailbox.Get(t.Context(), 1)
			if err != nil {
				t.Fatal(err)
			}
			attempt, cancel := context.WithCancel(t.Context())
			defer cancel()
			mailbox, err = NewMailbox(attempt, mailbox.connection.conn, native.MailboxStream)
			if err != nil {
				t.Fatal(err)
			}
			request := mailbox.connection.requests
			deletes := 0
			mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
				answer, err := request(ctx, msg)
				if err == nil && msg.Subject == "$JS.API.STREAM.MSG.DELETE."+native.MailboxStream {
					deletes++
					if fault == "attempt ended" {
						cancel()
					} else {
						config := stream.CachedInfo().Config
						config.Metadata = map[string]string{bus.StreamIDMetadataKey: "fedcba9876543210fedcba9876543210"}
						if _, err := js.UpdateStream(t.Context(), config); err != nil {
							t.Fatal(err)
						}
					}
				}
				return answer, err
			}
			err = mailbox.Delete(t.Context(), expected)
			if !errors.Is(err, rolelease.ErrAnswerLost) || deletes != 1 {
				t.Fatalf("%s after acknowledged deletion = %v, %d delete attempts", fault, err, deletes)
			}
			if fault == "attempt ended" && !errors.Is(err, context.Canceled) {
				t.Fatalf("ended attempt lost cancellation: %v", err)
			}
			if _, err := stream.GetMsg(t.Context(), 1); !errors.Is(err, jetstream.ErrMsgNotFound) {
				t.Fatalf("real deletion did not happen: %v", err)
			}
			if raw, err := stream.GetMsg(t.Context(), 2); err != nil || string(raw.Data) != "keep" {
				t.Fatalf("fenced deletion changed another copy: %+v, %v", raw, err)
			}
		})
	}
}

func TestMailboxDeleteRefusesNoticeStream(t *testing.T) {
	t.Parallel()
	mailbox, _, _ := testHistoryMailbox(t)
	mailbox.stream = bus.Stream
	mailbox.connection.requests = func(context.Context, *nats.Msg) (*nats.Msg, error) {
		t.Fatal("a mailbox delete requested an API outside its deployed delete grant")
		return nil, nil
	}
	err := mailbox.Delete(t.Context(), rolelease.MailboxCopy{
		StreamID: historyStreamID, Subject: historySubject, Sequence: 1, StoredAt: time.Now(),
	})
	if err == nil {
		t.Fatal("notice stream accepted a mailbox delete")
	}
}
