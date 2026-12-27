//go:build unix

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/authority"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/internal/senderbudget"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/rolegeneration"
	"github.com/sjawhar/envoy/rolelease"
)

type rpcImportRig struct {
	url        string
	js         nats.JetStreamContext
	generation uint64
	serving    *nats.Conn
	direct     *nats.Conn
	imported   *nats.Conn
	read       string
	send       string
	prefix     string
	authority  native.RoleRequestAuthority
	directSeed string
	importSeed string
	budget     senderbudget.Limit
}

type rpcImportOptions struct {
	maxPayload int
	budget     senderbudget.Limit
}

func newRPCImportRig(t *testing.T, options ...rpcImportOptions) *rpcImportRig {
	t.Helper()
	var option rpcImportOptions
	if len(options) != 0 {
		option = options[0]
	}
	scope := native.CanonicalScope{Scope: "named", Projects: []string{"INFRA"}}
	contextID, err := native.ContextID("ses_server", scope.Scope, false, scope.Projects, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	read, err := native.RoleReadSubject("session", "ses_server", contextID)
	if err != nil {
		t.Fatal(err)
	}
	send, err := native.RoleSendSubject("session", "ses_server", contextID)
	if err != nil {
		t.Fatal(err)
	}
	prefix, err := native.RoleServiceReplyPrefix("session", "ses_server", contextID)
	if err != nil {
		t.Fatal(err)
	}
	callerGrant, err := natsgrant.RoleSession("ses_server", contextID)
	if err != nil {
		t.Fatal(err)
	}
	rpcSeed, rpcKey := testnats.User(t)
	storageSeed, storageKey := testnats.User(t)
	directSeed, directKey := testnats.User(t)
	importSeed, importKey := testnats.User(t)
	user := func(key string, grant natsgrant.Permissions) string {
		var raw bytes.Buffer
		encoder := json.NewEncoder(&raw)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(serverGrant(grant)); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("{nkey: %q, permissions: %s}", key, strings.TrimSpace(raw.String()))
	}
	layout, err := natslayout.Declared(natslayout.StepContainment, natslayout.Inputs{})
	if err != nil {
		t.Fatal(err)
	}
	clients, ok := layout.Account(natslayout.ClientsAccount)
	if !ok {
		t.Fatal("declared layout has no CLIENTS account")
	}
	serving, ok := layout.Account(natslayout.ServingAccount)
	if !ok {
		t.Fatal("declared layout has no SERVING account")
	}
	var imports, exports []string
	for _, imp := range clients.ServiceImports {
		if imp.From != natslayout.ServingAccount || !strings.HasPrefix(imp.Subject, native.RoleServicePrefix) {
			continue
		}
		if imp.Alias != "" {
			t.Fatalf("role RPC import remaps %q onto %q", imp.Subject, imp.Alias)
		}
		imports = append(imports, fmt.Sprintf("{service: {account: %q, subject: %q}}", imp.From, imp.Subject))
		for _, export := range serving.ServiceExports {
			if export.Subject == imp.Subject {
				accounts, err := json.Marshal(export.To)
				if err != nil {
					t.Fatal(err)
				}
				exports = append(exports, fmt.Sprintf("{service: %q, accounts: %s, response_type: Singleton}", export.Subject, accounts))
			}
		}
	}
	if len(imports) == 0 || len(imports) != len(exports) {
		t.Fatalf("declared role RPC crossings: imports=%d exports=%d", len(imports), len(exports))
	}
	config := fmt.Sprintf(`jetstream {}
accounts {
  SERVING {
    users: [{user: "rpc-admin", password: "rpc-admin"}, %s, %s]
    exports: [%s]
  }
  CLIENTS {
    users: [%s]
    imports: [%s]
  }
  STORAGE {
    jetstream: enabled
    users: [{user: "storage-admin", password: "storage-admin"}, %s]
  }
}
`, user(rpcKey, natsgrant.RoleRPC()), user(directKey, callerGrant), strings.Join(exports, ","), user(importKey, callerGrant), strings.Join(imports, ","), user(storageKey, natsgrant.RoleStorage()))
	if option.maxPayload != 0 {
		config = fmt.Sprintf("max_payload: %d\n", option.maxPayload) + config
	}
	_, url := testnats.StartConfig(t, config, nil, false)
	f := &rpcImportRig{
		url: url, read: read, send: send, prefix: prefix,
		authority: native.RoleRequestAuthority{Scope: &scope}, directSeed: directSeed, importSeed: importSeed,
		budget: option.budget,
	}
	f.startComponent(t, rpcSeed, storageSeed)
	f.serving, err = nats.Connect(url, nats.NoReconnect(), nats.UserInfo("rpc-admin", "rpc-admin"), nats.CustomInboxPrefix("_INBOX_envoy.rpc-import.admin"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.serving.Close)
	f.direct, _ = f.connect(t, false)
	f.imported, _ = f.connect(t, true)
	return f
}

func (f *rpcImportRig) startComponent(t *testing.T, rpcSeed, storageSeed string) {
	t.Helper()
	admin := testnats.Connect(t, f.url, nats.UserInfo("storage-admin", "storage-admin"))
	t.Cleanup(admin.Close)
	var err error
	f.js, err = admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	js, err := jetstream.New(admin)
	if err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []jetstream.StreamConfig{
		{
			Name: "KV_" + rolelease.LeaseBucket, Subjects: []string{"$KV." + rolelease.LeaseBucket + ".>"},
			Storage: jetstream.MemoryStorage, MaxMsgsPerSubject: 1, Discard: jetstream.DiscardNew,
			AllowDirect: true, AllowAtomicPublish: true, MaxBytes: 1 << 20,
			Metadata: map[string]string{bus.StreamIDMetadataKey: serverStreamID},
		},
		{
			Name: native.MailboxStream, Subjects: []string{native.RoleMailboxPrefix + ">"},
			Storage: jetstream.MemoryStorage, AllowMsgTTL: true, Duplicates: rolelease.CopyWindow,
			MaxBytes: 1 << 20, Metadata: map[string]string{bus.StreamIDMetadataKey: serverStreamID},
		},
		{
			Name: bus.Stream, Subjects: []string{bus.KeptTopicPrefix + ">", bus.LegionWakeTopic},
			Storage: jetstream.MemoryStorage, AllowMsgTTL: true, Duplicates: rolelease.CopyWindow,
			MaxBytes: 1 << 20, Metadata: map[string]string{bus.StreamIDMetadataKey: serverStreamID},
		},
	} {
		if _, err := js.CreateStream(testnats.Context(t), cfg); err != nil {
			t.Fatal(err)
		}
	}
	for _, bucket := range []string{bus.RoleClaimBucket, bus.SessionBucket, native.PresenceBucket} {
		if _, err := f.js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
			t.Fatal(err)
		}
	}
	attempt, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	storage, err := testnats.ConnectSeed(t, f.url, storageSeed, nats.NoReconnect(), nats.ReconnectBufSize(-1), nats.CustomInboxPrefix(natsgrant.RoleStorageInbox))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(storage.Close)
	rpcConn, err := testnats.ConnectSeed(t, f.url, rpcSeed, nats.NoReconnect(), nats.ReconnectBufSize(-1), nats.CustomInboxPrefix(natsgrant.RoleRPCInbox))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rpcConn.Close)
	leaseBucket, err := jsstore.NewBucket(attempt, storage, rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	mailbox, err := jsstore.NewMailbox(attempt, storage, native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	notifications, err := jsstore.NewMailbox(attempt, storage, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	object := rolegeneration.NewAuthority(&memoryAuthority{})
	if _, err := object.Create(attempt, rolegeneration.Body{Generation: 1, RecoveryID: "bootstrap", State: rolegeneration.Moving}); err != nil {
		t.Fatal(err)
	}
	timer := clock.Real()
	records, err := newLeaderRecords(attempt, storage)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := jsstore.NewBucket(attempt, storage, bus.RoleClaimBucket)
	if err != nil {
		t.Fatal(err)
	}
	succession, err := jsstore.NewBucket(attempt, storage, rolelease.SuccessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	driver := generation.New(authority.New(object), leaseBucket, mailbox, notifications, generation.Sources{
		Succession: succession, Claims: claims, Presence: presenceReader{records},
		Action: func(ctx context.Context, key string, record rolelease.SendRecord, now time.Time) (rolelease.ActionRead, rolelease.StreamPosition, error) {
			return roleservice.ActionEvidence(ctx, notifications, key, record, now)
		},
		Unattributed: func(context.Context, string, uint64) {},
	}, timer)
	t.Cleanup(driver.Invalidate)
	started, err := driver.Start(testnats.Context(t))
	if err != nil || !started.Serving() {
		t.Fatalf("component generation start = %+v, %v", started, err)
	}
	f.generation = started.Copy.Body.Generation
	budget, err := senderbudget.NewOn(attempt, storage, f.budget, timer.Now)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := roleservice.New(roleservice.Config{
		Attempt: attempt, Generation: driver, Store: leaseBucket, Mailbox: mailbox, Notifications: notifications,
		Presence: presenceReader{records}, Clock: timer, Legacy: legacyOn(records, timer).resolve,
		Budget: budgetAdapter(budget), Execute: executeOn(attempt, storage), Wake: roleWake,
		StoreTimeout: storeTimeout, LegacyRoleRoute: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	rpc, err := startRPC(attempt, rpcConn, Values{}, engine, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		rpc.stop()
	})
	if err := rpcConn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
}

func (f *rpcImportRig) connect(t *testing.T, imported bool, options ...nats.Option) (*nats.Conn, <-chan error) {
	t.Helper()
	seed := f.directSeed
	if imported {
		seed = f.importSeed
	}
	errs := make(chan error, 16)
	opts := []nats.Option{nats.NoReconnect(), nats.CustomInboxPrefix(f.prefix), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		errs <- err
	})}
	opts = append(opts, options...)
	conn, err := testnats.ConnectSeed(t, f.url, seed, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	return conn, errs
}

func rpcImportSendRequest(authority native.RoleRequestAuthority, id string) native.RoleSendRequest {
	return native.RoleSendRequest{PublicationID: id, Role: "reviewer", Project: "INFRA", Authority: authority, DeliveryMode: "ordinary", Envelope: []byte(`{"event_id":"e-1","source":"agent","source_event_id":"se-1","source_session":"ses_server","topic":"notifications.role.INFRA.reviewer","dedupe_key":"dk-server","issued_at":1766597581000,"payload_summary":"a summary","payload":"hello","trace_id":"t-1","sender":{"session_id":"ses_server"}}`)}
}
