package jsstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/rolelease"
)

func setMessageLimit(t *testing.T, js jetstream.JetStream, stream jetstream.Stream, limit int32) {
	t.Helper()
	config := stream.CachedInfo().Config
	config.MaxMsgSize = limit
	updated, err := js.UpdateStream(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	if stored := updated.CachedInfo().Config.MaxMsgSize; stored != limit {
		t.Fatalf("the server stored a message limit of %d, not %d", stored, limit)
	}
}

func TestMailboxMaxMessageBytesFollowsStreamLimit(t *testing.T) {
	t.Parallel()
	mailbox, js, stream := testHistoryMailbox(t)
	request := mailbox.connection.requests
	var asked []string
	mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		asked = append(asked, msg.Subject)
		return request(ctx, msg)
	}
	for _, limit := range []int32{4096, 1024, 8192} {
		setMessageLimit(t, js, stream, limit)
		asked = nil
		got, err := mailbox.MaxMessageBytes(t.Context())
		if err != nil || got != int64(limit) {
			t.Fatalf("stream limit %d read as %d, %v", limit, got, err)
		}
		if !slices.Equal(asked, []string{"$JS.API.STREAM.INFO." + native.MailboxStream}) {
			t.Fatalf("one limit read asked %q, want one stream info read", asked)
		}
	}
}

func TestMailboxMaxMessageBytesHoldsServerLimit(t *testing.T) {
	t.Parallel()
	mailbox, js, stream := testHistoryMailbox(t)
	server := mailbox.connection.conn.MaxPayload()
	if server <= 0 || server >= math.MaxInt32 {
		t.Fatalf("the server states a payload limit of %d, which no stream limit can exceed", server)
	}
	for _, limit := range []int32{int32(server) + 1, int32(server), -1} {
		setMessageLimit(t, js, stream, limit)
		if got, err := mailbox.MaxMessageBytes(t.Context()); err != nil || got != server {
			t.Fatalf("stream limit %d under server limit %d read as %d, %v", limit, server, got, err)
		}
	}
}

func testImportedMailbox(t *testing.T) (*Mailbox, jetstream.JetStream, jetstream.Stream) {
	t.Helper()
	layout, err := natslayout.Declared(natslayout.StepContainment, natslayout.Inputs{})
	if err != nil {
		t.Fatal(err)
	}
	role, ok := layout.Account(natslayout.RoleAccount)
	if !ok {
		t.Fatal("the declared layout has no role account")
	}
	exports := map[string][]string{}
	var imports []string
	for _, crossing := range role.ServiceImports {
		if crossing.Alias != "" {
			t.Fatalf("the declared import of %s has the alias %s", crossing.Subject, crossing.Alias)
		}
		exports[crossing.From] = append(exports[crossing.From], fmt.Sprintf("{service: %q, accounts: [%q]}", crossing.Subject, natslayout.RoleAccount))
		imports = append(imports, fmt.Sprintf("{service: {account: %q, subject: %q}}", crossing.From, crossing.Subject))
	}
	var exporters strings.Builder
	for _, account := range layout.Accounts {
		if len(exports[account.Name]) == 0 {
			continue
		}
		fmt.Fprintf(&exporters, "  %s {\n    exports: [%s]\n", account.Name, strings.Join(exports[account.Name], ", "))
		if account.JetStream != nil {
			exporters.WriteString("    jetstream: enabled\n")
		}
		if account.Name == natslayout.MailboxesAccount {
			exporters.WriteString("    users: [{user: \"store\", password: \"store\"}]\n")
		}
		exporters.WriteString("  }\n")
	}
	_, url := testnats.StartConfig(t, fmt.Sprintf(`jetstream {}
accounts {
%s  %s {
    users: [{user: "role-storage", password: "role-storage"}]
    imports: [%s]
  }
}
`, exporters.String(), natslayout.RoleAccount, strings.Join(imports, ", ")), nil, false)
	store := testnats.Connect(t, url, nats.UserInfo("store", "store"))
	t.Cleanup(store.Close)
	js, err := jetstream.New(store)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.CreateStream(t.Context(), jetstream.StreamConfig{
		Name: native.MailboxStream, Subjects: []string{native.RoleMailboxPrefix + ">"},
		Storage: jetstream.MemoryStorage, AllowMsgTTL: true,
		Metadata: map[string]string{bus.StreamIDMetadataKey: historyStreamID},
	})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := testnats.AwaitConnectSeed(t, url, "", nats.UserInfo("role-storage", "role-storage"), nats.ReconnectBufSize(-1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	mailbox, err := NewMailbox(t.Context(), conn, native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	return mailbox, js, stream
}

func TestMailboxMaxMessageBytesIsUnreplicatedPublicationBoundary(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		mailbox  func(*testing.T) (*Mailbox, jetstream.JetStream, jetstream.Stream)
		imported bool
		limit    int32
		refusal  error
	}{
		{"stream limit", testHistoryMailbox, false, 512, jetstream.ErrStreamMessageExceedsMaximum},
		{"server limit", testHistoryMailbox, false, -1, bus.ErrTooLarge},
		{"imported stream limit", testImportedMailbox, true, 512, jetstream.ErrStreamMessageExceedsMaximum},
		{"imported server limit", testImportedMailbox, true, -1, bus.ErrTooLarge},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			mailbox, js, stream := row.mailbox(t)
			arrivals, err := js.Conn().SubscribeSync(historySubject)
			if err != nil {
				t.Fatal(err)
			}
			if err := js.Conn().Flush(); err != nil {
				t.Fatal(err)
			}
			setMessageLimit(t, js, stream, row.limit)
			limit, err := mailbox.MaxMessageBytes(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			const block = "NATS/1.0\r\nNats-Msg-Id: copy-1\r\nX-Trace: boundary\r\n\r\n"
			headers := native.Headers{{Name: "X-Trace", Value: "boundary"}}
			body := bytes.Repeat([]byte("b"), int(limit)-len(block))
			published, err := mailbox.Publish(t.Context(), rolelease.NewSendCopy(historySubject, "copy-1", headers, body, time.Now()))
			if err != nil {
				t.Fatalf("a message of exactly %d header and body bytes was refused: %v", limit, err)
			}
			arrived, err := arrivals.NextMsgWithContext(testnats.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			if added := arrived.Header.Get("Nats-Request-Info") != ""; added != row.imported {
				t.Fatalf("the message reached the store's account with a server-added header %t, want %t", added, row.imported)
			}
			stored, err := mailbox.connection.get(t.Context(), native.MailboxStream, getRequest{Sequence: published.Sequence})
			if err != nil || int64(len(stored.Header)+len(stored.Data)) != limit {
				t.Fatalf("stored %d header and %d body bytes, %v; want %d together", len(stored.Header), len(stored.Data), err, limit)
			}
			_, err = mailbox.Publish(t.Context(), rolelease.NewSendCopy(historySubject, "copy-2", headers, append(body, 'b'), time.Now()))
			if !errors.Is(err, row.refusal) {
				t.Fatalf("a message one byte past %d = %v, want %v", limit, err, row.refusal)
			}
			info, err := stream.Info(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if info.State.Msgs != 1 || info.State.LastSeq != published.Sequence {
				t.Fatalf("the refused message changed the stream: %+v", info.State)
			}
		})
	}
}

func TestMailboxMaxMessageBytesDistinguishesZeroFromMissingEvidence(t *testing.T) {
	t.Parallel()
	mailbox, js, stream := testHistoryMailbox(t)
	setMessageLimit(t, js, stream, 4096)
	request := mailbox.connection.requests
	for _, row := range []struct {
		name    string
		rewrite func(page, config map[string]json.RawMessage)
		refused bool
	}{
		{name: "zero limit", rewrite: func(_, config map[string]json.RawMessage) {
			config["max_msg_size"] = json.RawMessage(`0`)
		}},
		{name: "missing limit", refused: true, rewrite: func(_, config map[string]json.RawMessage) {
			delete(config, "max_msg_size")
		}},
		{name: "limit below unlimited", refused: true, rewrite: func(_, config map[string]json.RawMessage) {
			config["max_msg_size"] = json.RawMessage(`-2`)
		}},
		{name: "missing identity", refused: true, rewrite: func(_, config map[string]json.RawMessage) {
			delete(config, "metadata")
		}},
		{name: "no leader", refused: true, rewrite: func(page, _ map[string]json.RawMessage) {
			page["cluster"] = json.RawMessage(`{"name":"test","leader":""}`)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			mailbox.connection.requests = request
			if got, err := mailbox.MaxMessageBytes(t.Context()); err != nil || got != 4096 {
				t.Fatalf("the unmodified leader answer read as %d, %v", got, err)
			}
			mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
				answer, err := request(ctx, msg)
				if err != nil {
					return nil, err
				}
				var page, config map[string]json.RawMessage
				if err := json.Unmarshal(answer.Data, &page); err != nil {
					return nil, err
				}
				if err := json.Unmarshal(page["config"], &config); err != nil {
					return nil, err
				}
				row.rewrite(page, config)
				if page["config"], err = json.Marshal(config); err != nil {
					return nil, err
				}
				answer.Data, err = json.Marshal(page)
				return answer, err
			}
			if got, err := mailbox.MaxMessageBytes(t.Context()); got != 0 || (err != nil) != row.refused {
				t.Fatalf("limit = %d, %v; want 0, refused %t", got, err, row.refused)
			}
		})
	}
}

func TestMailboxMaxMessageBytesRefusesChangedStreamIdentity(t *testing.T) {
	t.Parallel()
	mailbox, js, stream := testHistoryMailbox(t)
	if got, err := mailbox.MaxMessageBytes(t.Context()); err != nil || got <= 0 {
		t.Fatalf("the captured stream's limit = %d, %v", got, err)
	}
	config := stream.CachedInfo().Config
	config.Metadata = map[string]string{bus.StreamIDMetadataKey: "fedcba9876543210fedcba9876543210"}
	if _, err := js.UpdateStream(t.Context(), config); err != nil {
		t.Fatal(err)
	}
	if got, err := mailbox.MaxMessageBytes(t.Context()); err == nil || got != 0 {
		t.Fatalf("another stream identity supplied a limit of %d, %v", got, err)
	}
}

func TestMailboxMaxMessageBytesDiscardsCanceledRead(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"caller", "attempt"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			mailbox, _, _ := testHistoryMailbox(t)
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
			if got, err := mailbox.MaxMessageBytes(ctx); err != nil || got <= 0 {
				t.Fatalf("the limit before cancellation = %d, %v", got, err)
			}
			request := mailbox.connection.requests
			reads := 0
			mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
				reads++
				answer, err := request(ctx, msg)
				cancel()
				return answer, err
			}
			for range 2 {
				if got, err := mailbox.MaxMessageBytes(ctx); got != 0 || !errors.Is(err, context.Canceled) {
					t.Fatalf("a canceled %s read a limit of %d, %v", source, got, err)
				}
			}
			if reads != 1 {
				t.Fatalf("a canceled %s made %d leader reads, want only the read it was canceled during", source, reads)
			}
		})
	}
}

func TestMailboxMaxMessageBytesRefusesServerWithoutPositiveLimit(t *testing.T) {
	t.Parallel()
	mailbox, _, _ := testHistoryMailbox(t)
	if got, err := mailbox.MaxMessageBytes(t.Context()); err != nil || got <= 0 {
		t.Fatalf("the limit under a finite server limit = %d, %v", got, err)
	}
	_, url := testnats.StartConfig(t, "max_payload: -1", []string{"-js"}, true)
	unlimited, err := testnats.AwaitConnectSeed(t, url, "", nats.ReconnectBufSize(-1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unlimited.Close)
	if stated := unlimited.MaxPayload(); stated > 0 {
		t.Fatalf("the server states a payload limit of %d, so this test checks nothing", stated)
	}
	mailbox.connection.conn = unlimited
	if got, err := mailbox.MaxMessageBytes(t.Context()); err == nil || got != 0 {
		t.Fatalf("a server with no positive payload limit supplied %d, %v", got, err)
	}
}
