//go:build unix

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/rolegeneration"
	"github.com/sjawhar/envoy/rolelease"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

const serverStreamID = "0123456789abcdef0123456789abcdef"

type memoryAuthority struct {
	mu       sync.Mutex
	versions map[string]rolegeneration.Version
	current  string
	next     int
}

func (a *memoryAuthority) Address() string { return "postgres://authority.invalid/roles" }
func (a *memoryAuthority) Current(ctx context.Context) (rolegeneration.Version, error) {
	if err := ctx.Err(); err != nil {
		return rolegeneration.Version{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.current == "" {
		return rolegeneration.Version{}, rolegeneration.ErrNoObject
	}
	return a.versions[a.current], nil
}
func (a *memoryAuthority) At(ctx context.Context, token string) (rolegeneration.Version, error) {
	if err := ctx.Err(); err != nil {
		return rolegeneration.Version{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	version, found := a.versions[token]
	if !found {
		return rolegeneration.Version{}, rolegeneration.ErrNoObject
	}
	return version, nil
}
func (a *memoryAuthority) store(raw []byte) rolegeneration.Version {
	a.next++
	v := rolegeneration.Version{Raw: append([]byte(nil), raw...), Token: fmt.Sprint(a.next), Created: time.Now().UTC()}
	if a.versions == nil {
		a.versions = map[string]rolegeneration.Version{}
	}
	a.versions[v.Token], a.current = v, v.Token
	return v
}
func (a *memoryAuthority) Create(ctx context.Context, raw []byte) (rolegeneration.Version, error) {
	if err := ctx.Err(); err != nil {
		return rolegeneration.Version{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.current != "" {
		return rolegeneration.Version{}, rolegeneration.ErrPrecondition
	}
	return a.store(raw), nil
}
func (a *memoryAuthority) Replace(ctx context.Context, token string, raw []byte) (rolegeneration.Version, error) {
	if err := ctx.Err(); err != nil {
		return rolegeneration.Version{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if token == "" || token != a.current {
		return rolegeneration.Version{}, rolegeneration.ErrPrecondition
	}
	return a.store(raw), nil
}

type serverRig struct {
	t           *testing.T
	s           *Supervisor
	admin       *nats.Conn
	js          nats.JetStreamContext
	url         string
	ctx         context.Context
	cancel      context.CancelFunc
	done        chan error
	backend     *memoryAuthority
	credentials Credentials
}

func serverGrant(g natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{Publish: testnats.GrantRules{Allow: g.Publish, Deny: g.PublishDeny}, Subscribe: testnats.GrantRules{Allow: g.Subscribe, Deny: g.SubscribeDeny}}
}

func newServerRig(t *testing.T, omit string) *serverRig {
	t.Helper()
	rpcSeed, rpcKey := testnats.User(t)
	storageSeed, storageKey := testnats.User(t)
	hub := testnats.StartGranted(t,
		testnats.GrantedUser{Public: rpcKey, Grant: serverGrant(natsgrant.RoleRPC())},
		testnats.GrantedUser{Public: storageKey, Grant: serverGrant(natsgrant.RoleStorage())},
	)
	return newServerRigOn(t, omit, hub.URL(), hub.AdminURL, testnats.SeedOption(t, rpcSeed), testnats.SeedOption(t, storageSeed))
}

func newServerRigOn(t *testing.T, omit, url, adminURL string, rpcOption, storageOption nats.Option) *serverRig {
	t.Helper()
	admin := testnats.Connect(t, adminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	modern, err := jetstream.New(admin)
	if err != nil {
		t.Fatal(err)
	}
	stores, err := requiredStores(false)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range stores {
		if row.Name() == omit {
			continue
		}
		if row.Bucket != nil {
			row.Bucket.Replicas = 1
		} else {
			row.Stream.Replicas = 1
		}
		raw, err := json.Marshal(row.CreateConfig())
		if err != nil {
			t.Fatal(err)
		}
		var cfg jetstream.StreamConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			t.Fatal(err)
		}
		if row.MaxMsgSizeOwed != nil {
			cfg.MaxMsgSize = int32(row.MaxMsgSizeOwed.Floor)
		}
		if cfg.MaxBytes <= 0 {
			cfg.MaxBytes = 1 << 20
		}
		if cfg.Metadata == nil {
			cfg.Metadata = map[string]string{}
		}
		cfg.Metadata[bus.StreamIDMetadataKey] = serverStreamID
		if _, err := modern.CreateStream(t.Context(), cfg); err != nil {
			t.Fatal(err)
		}
	}
	_, err = js.AddStream(&nats.StreamConfig{
		Name: bus.Stream, Subjects: []string{"notifications.envoy.kept.>", bus.LegionWakeTopic}, Storage: nats.MemoryStorage,
		Duplicates: 72 * time.Hour, AllowMsgTTL: true, MaxBytes: 1 << 20, Metadata: map[string]string{bus.StreamIDMetadataKey: serverStreamID},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, bucket := range []string{bus.RoleClaimBucket, bus.SessionBucket, native.PresenceBucket} {
		if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
			t.Fatal(err)
		}
	}
	credentials := func() (nats.Option, nats.Option, natscred.Keeper, natscred.Keeper) {
		return rpcOption, storageOption, nil, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	r := &serverRig{t: t, admin: admin, js: js, url: url, ctx: ctx, cancel: cancel, backend: &memoryAuthority{}, credentials: credentials}
	r.s = New(Config{Values: Values{NATSURLs: []string{url}, ProjectAccessMode: projectAccessNamedOnly, environment: map[string]string{}}, Authority: rolegeneration.NewAuthority(r.backend), Credentials: credentials, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), RecheckPeriod: 20 * time.Millisecond})
	r.done = make(chan error, 1)
	t.Cleanup(func() {
		cancel()
		if err := testwait.Receive(t, "the role supervisor to stop", r.done); err != nil {
			t.Error(err)
		}
	})
	return r
}

func (r *serverRig) start(createAuthority bool) {
	r.t.Helper()
	if createAuthority {
		_, err := rolegeneration.NewAuthority(r.backend).Create(r.ctx, rolegeneration.Body{Generation: 1, RecoveryID: "bootstrap", State: rolegeneration.Moving})
		if err != nil {
			r.t.Fatal(err)
		}
	}
	go func() { r.done <- r.s.Run(r.ctx) }()
	if createAuthority {
		defer func() {
			if r.t.Failed() {
				r.t.Logf("role service readiness: %+v", r.s.snapshot())
			}
		}()
		testwait.Eventually(r.t, "the role service to become ready", r.s.Ready)
	}
}

func (r *serverRig) session() (*nats.Conn, string, native.RoleRequestAuthority) {
	r.t.Helper()
	return r.sessionScope(native.CanonicalScope{Scope: "named", Projects: []string{"INFRA"}})
}

func (r *serverRig) sessionScope(scope native.CanonicalScope) (*nats.Conn, string, native.RoleRequestAuthority) {
	r.t.Helper()
	contextID, err := native.ContextID("ses_server", scope.Scope, false, scope.Projects, "", 0)
	if err != nil {
		r.t.Fatal(err)
	}
	subject, err := native.RoleReadSubject("session", "ses_server", contextID)
	if err != nil {
		r.t.Fatal(err)
	}
	prefix, err := native.RoleServiceReplyPrefix("session", "ses_server", contextID)
	if err != nil {
		r.t.Fatal(err)
	}
	conn, err := nats.Connect(r.admin.ConnectedUrl(), nats.NoReconnect(), nats.CustomInboxPrefix(prefix))
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(conn.Close)
	return conn, subject, native.RoleRequestAuthority{Scope: &scope}
}

func TestSupervisorMissingAuthorityNeverAdmitsAndCreatesNothing(t *testing.T) {
	r := newServerRig(t, "")
	r.start(false)
	before, err := r.js.StreamInfo("KV_" + rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	conn, subject, authority := r.session()
	body, err := native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: "reviewer", Project: "INFRA"})
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := native.EncodeRoleRequestAuthority(authority)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(r.ctx, 100*time.Millisecond)
	defer cancel()
	_, err = conn.RequestMsgWithContext(ctx, &nats.Msg{Subject: subject, Data: body, Header: nats.Header{native.HeaderRoleAuthority: []string{string(metadata)}}})
	if err == nil {
		t.Fatal("missing authority answered a fresh operation")
	}
	if r.s.Ready() {
		t.Fatal("missing authority became ready")
	}
	after, err := r.js.StreamInfo("KV_" + rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	if after.State.LastSeq != before.State.LastSeq {
		t.Fatal("missing authority wrote role state")
	}
}

func TestSupervisorReadAndForeignReplyBoundary(t *testing.T) {
	r := newServerRig(t, "")
	r.start(true)
	conn, subject, authority := r.session()
	metadata, err := native.EncodeRoleRequestAuthority(authority)
	if err != nil {
		t.Fatal(err)
	}
	body, err := native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: "reviewer", Project: "INFRA"})
	if err != nil {
		t.Fatal(err)
	}
	answer, err := conn.RequestMsgWithContext(r.ctx, &nats.Msg{Subject: subject, Data: body, Header: nats.Header{native.HeaderRoleAuthority: []string{string(metadata)}}})
	if err != nil {
		t.Fatal(err)
	}
	read, err := native.DecodeRoleLeaseRead(answer.Data)
	if err != nil || read.Result != native.LeaseResultNoLease {
		t.Fatalf("read = %+v, %v: %s", read, err, answer.Data)
	}
	answer, err = conn.RequestMsgWithContext(r.ctx, &nats.Msg{Subject: subject, Data: body})
	if err != nil || answer.Header.Get(micro.ErrorCodeHeader) != "403" {
		t.Fatalf("missing authority header = %+v, %v", answer, err)
	}
	foreign := "_INBOX_envoy.session.ses_foreign." + strings.Repeat("a", 64) + ".reply"
	replies, err := r.admin.SubscribeSync(foreign)
	if err != nil {
		t.Fatal(err)
	}
	defer replies.Unsubscribe()
	sendSubject := strings.Replace(subject, ".read.", ".send.", 1)
	send := r.sendRequest(authority, "foreign-publication")
	sendBody, err := native.EncodeRoleSendRequest(send)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.admin.PublishMsg(&nats.Msg{Subject: sendSubject, Reply: foreign, Data: sendBody}); err != nil {
		t.Fatal(err)
	}
	if err := r.admin.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(r.ctx, 100*time.Millisecond)
	defer cancel()
	if msg, err := replies.NextMsgWithContext(ctx); err == nil {
		t.Fatalf("foreign reply received %s", msg.Data)
	}
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: r.s.snapshot().Generation, IDHash: rolelease.SendKeyHash(rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: "ses_server", Session: "ses_server"}, send.PublicationID)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.js.GetLastMsg("KV_"+rolelease.LeaseBucket, "$KV."+rolelease.LeaseBucket+"."+key); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("foreign reply admission lookup = %v", err)
	}
}

func (r *serverRig) sendRequest(authority native.RoleRequestAuthority, id string) native.RoleSendRequest {
	return native.RoleSendRequest{PublicationID: id, Role: "reviewer", Project: "INFRA", Authority: authority, DeliveryMode: "ordinary", Envelope: []byte(`{"event_id":"e-1","source":"agent","source_event_id":"se-1","source_session":"ses_server","topic":"notifications.role.INFRA.reviewer","dedupe_key":"dk-server","issued_at":1766597581000,"payload_summary":"a summary","payload":"hello","trace_id":"t-1","sender":{"session_id":"ses_server"}}`)}
}

func (r *serverRig) projectAccess(server *projectaccesstest.Server, token string) {
	r.t.Helper()
	path := filepath.Join(r.t.TempDir(), "project-access-token")
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		r.t.Fatal(err)
	}
	values, err := ReadSettings(settingsEnvironment(
		"NATS_URLS="+r.url,
		"ENVOY_ROLE_PROJECT_ACCESS_URL="+server.URL,
		"ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE="+path,
	))
	if err != nil {
		r.t.Fatal(err)
	}
	r.s.values.ProjectAccessMode = values.ProjectAccessMode
	r.s.values.ProjectAccessURL = values.ProjectAccessURL
	r.s.values.ProjectAccessTokenFile = values.ProjectAccessTokenFile
}

func (r *serverRig) readProject(conn *nats.Conn, subject string, authority native.RoleRequestAuthority, project string) (native.RoleLeaseRead, string) {
	r.t.Helper()
	body, err := native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: "reviewer", Project: project})
	if err != nil {
		r.t.Fatal(err)
	}
	metadata, err := native.EncodeRoleRequestAuthority(authority)
	if err != nil {
		r.t.Fatal(err)
	}
	response, err := conn.RequestMsgWithContext(testnats.Context(r.t), &nats.Msg{
		Subject: subject, Data: body, Header: nats.Header{native.HeaderRoleAuthority: []string{string(metadata)}},
	})
	if err != nil {
		r.t.Fatal(err)
	}
	if code := response.Header.Get(micro.ErrorCodeHeader); code != "" {
		return native.RoleLeaseRead{}, code
	}
	answer, err := native.DecodeRoleLeaseRead(response.Data)
	if err != nil {
		r.t.Fatal(err)
	}
	return answer, ""
}

func (r *serverRig) storeExecutions() <-chan error {
	r.t.Helper()
	ceiling := native.CanonicalScope{Scope: "all", Projects: []string{}}
	contextID, err := native.ListenerContextID("listener-visibility", ceiling)
	if err != nil {
		r.t.Fatal(err)
	}
	prefix, err := native.RoleServiceReplyPrefix("listener", "listener-visibility", contextID)
	if err != nil {
		r.t.Fatal(err)
	}
	subject, err := native.RoleCompletionSubject("listener-visibility", contextID)
	if err != nil {
		r.t.Fatal(err)
	}
	listener, err := nats.Connect(r.admin.ConnectedUrl(), nats.NoReconnect(), nats.CustomInboxPrefix(prefix))
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(listener.Close)
	failures := make(chan error, 8)
	_, err = listener.QueueSubscribe(native.RoleExecuteSubject, native.RoleExecuteQueue, func(msg *nats.Msg) {
		action, err := native.DecodeRoleExecuteRequest(msg.Data)
		if err != nil {
			failures <- err
			return
		}
		if action.Kind != "keep" {
			failures <- fmt.Errorf("visibility fixture received action %q", action.Kind)
			return
		}
		ack, err := r.js.PublishMsg(&nats.Msg{Subject: action.Target, Data: action.Envelope, Header: nats.Header{
			nats.MsgIdHdr:                  []string{action.MsgID},
			native.HeaderPublicationDigest: []string{action.PublicationDigest},
			native.HeaderOriginSubject:     []string{action.OriginSubject},
		}})
		if err != nil {
			failures <- err
			return
		}
		stored, err := r.js.GetMsg(bus.Stream, ack.Sequence)
		if err != nil {
			failures <- err
			return
		}
		body, err := native.EncodeRoleCompletionRequest(native.RoleCompletionRequest{
			Action: action, Outcome: "own_copy",
			Copy:      &native.RoleExecutionCopy{StreamID: serverStreamID, Sequence: ack.Sequence, StoredAt: stored.Time},
			Authority: native.RoleRequestAuthority{Ceiling: &ceiling},
		})
		if err != nil {
			failures <- err
			return
		}
		answer, err := listener.RequestWithContext(r.ctx, subject, body)
		if err != nil {
			failures <- err
			return
		}
		completed, err := native.DecodeRoleCompletionAnswer(answer.Data)
		if err != nil || completed.Outcome != "accepted" {
			failures <- fmt.Errorf("visibility completion = %+v, %v", completed, err)
			return
		}
		if err := msg.Respond(nil); err != nil {
			failures <- err
		}
	})
	if err != nil {
		r.t.Fatal(err)
	}
	if err := listener.FlushWithContext(testnats.Context(r.t)); err != nil {
		r.t.Fatal(err)
	}
	return failures
}

func TestSupervisorProjectVisibilityUsesDispatchAuthority(t *testing.T) {
	for _, tc := range []struct {
		name       string
		visibility string
		down       bool
		token      string
		wantCode   string
		wantSend   string
		admitted   bool
	}{
		{name: "explicit public", visibility: "public", admitted: true},
		{name: "unlisted private", visibility: "private", wantCode: "403", wantSend: "refused"},
		{name: "unknown visibility", visibility: "unknown", wantCode: "503", wantSend: "unavailable"},
		{name: "missing visibility", wantCode: "503", wantSend: "unavailable"},
		{name: "unavailable service", visibility: "public", down: true, wantCode: "503", wantSend: "unavailable"},
		{name: "foreign service credential", visibility: "public", token: "not-the-access-account", wantCode: "503", wantSend: "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{"INFRA": {Visibility: tc.visibility}}, nil)
			dispatch.SetDown(tc.down)
			r := newServerRig(t, "")
			token := tc.token
			if token == "" {
				token = dispatch.Token
			}
			r.projectAccess(dispatch, token)
			executorErrors := r.storeExecutions()
			r.start(true)
			conn, subject, authority := r.sessionScope(native.CanonicalScope{Scope: "public", Projects: []string{}})
			answer, code := r.readProject(conn, subject, authority, "INFRA")
			if code != tc.wantCode || code == "" && answer.Result != native.LeaseResultNoLease {
				t.Fatalf("public-scope read = %+v, %q; want code %q", answer, code, tc.wantCode)
			}
			request := r.sendRequest(authority, "visibility-publication")
			body, err := native.EncodeRoleSendRequest(request)
			if err != nil {
				t.Fatal(err)
			}
			response, err := conn.RequestWithContext(testnats.Context(t), strings.Replace(subject, ".read.", ".send.", 1), body)
			if err != nil {
				t.Fatal(err)
			}
			send, err := native.DecodeRoleSendAnswer(response.Data)
			if err != nil {
				t.Fatal(err)
			}
			key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: r.s.snapshot().Generation, IDHash: rolelease.SendKeyHash(rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: "ses_server", Session: "ses_server"}, request.PublicationID)})
			if err != nil {
				t.Fatal(err)
			}
			stored, err := r.js.GetLastMsg("KV_"+rolelease.LeaseBucket, "$KV."+rolelease.LeaseBucket+"."+key)
			if tc.admitted {
				if send.Outcome != "stored" || send.Sequence == 0 {
					select {
					case executionErr := <-executorErrors:
						t.Fatal(executionErr)
					default:
					}
					t.Fatalf("explicit public send = %+v; want stored copy", send)
				}
				if err != nil {
					t.Fatalf("explicit public send did not reach admission: %v; answer %+v", err, send)
				}
				record, err := rolelease.DecodeAdmissionRecord(key, stored.Data)
				if err != nil || record.Send == nil || record.Send.Project != "INFRA" {
					t.Fatalf("public send record = %+v, %v", record, err)
				}
				dispatch.SetDown(true)
				if answer, code := r.readProject(conn, subject, authority, "INFRA"); code != "503" {
					t.Fatalf("unavailable authority retained public reach: %+v, %q", answer, code)
				}
			} else {
				if send.Outcome != tc.wantSend || send.Outcome == "refused" && send.Reason != "forbidden_caller" {
					t.Fatalf("unverified project send = %+v; want %s", send, tc.wantSend)
				}
				if tc.wantSend == "refused" {
					if err != nil {
						t.Fatalf("private refusal has no admission: %v", err)
					}
					record, err := rolelease.DecodeAdmissionRecord(key, stored.Data)
					if err != nil || record.Send == nil || record.Send.State != rolelease.SendRefused || record.Send.Answer == nil || record.Send.Answer.Reason != rolelease.ReasonForbiddenCaller || record.Send.Copy != nil || record.Send.Action != nil {
						t.Fatalf("private refusal record = %+v, %v", record, err)
					}
				} else if !errors.Is(err, nats.ErrMsgNotFound) {
					t.Fatalf("unknown project reached admission: %v", err)
				}
			}
			named, namedSubject, namedAuthority := r.session()
			if answer, code := r.readProject(named, namedSubject, namedAuthority, "INFRA"); code != "" || answer.Result != native.LeaseResultNoLease {
				t.Fatalf("verified named reach depended on public authority: %+v, %q", answer, code)
			}
		})
	}
}

func TestSupervisorVerifiedPrivateSendNeedsNoPublicAuthority(t *testing.T) {
	for _, configured := range []bool{false, true} {
		t.Run(fmt.Sprintf("unavailable-authority=%t", configured), func(t *testing.T) {
			r := newServerRig(t, "")
			if configured {
				dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{"INFRA": {Visibility: "private"}}, nil)
				dispatch.SetDown(true)
				r.projectAccess(dispatch, dispatch.Token)
			}
			executorErrors := r.storeExecutions()
			r.start(true)
			conn, subject, authority := r.session()
			request := r.sendRequest(authority, "named-private-publication")
			body, err := native.EncodeRoleSendRequest(request)
			if err != nil {
				t.Fatal(err)
			}
			response, err := conn.RequestWithContext(testnats.Context(t), strings.Replace(subject, ".read.", ".send.", 1), body)
			if err != nil {
				t.Fatal(err)
			}
			answer, err := native.DecodeRoleSendAnswer(response.Data)
			if err != nil || answer.Outcome != "stored" || answer.Sequence == 0 {
				select {
				case executionErr := <-executorErrors:
					t.Fatal(executionErr)
				default:
				}
				t.Fatalf("verified private send = %+v, %v", answer, err)
			}
			stored, err := r.js.GetMsg(bus.Stream, answer.Sequence)
			if err != nil || stored.Subject != bus.KeptRoleSubject("INFRA.reviewer") || string(stored.Data) != string(request.Envelope) {
				t.Fatalf("verified private copy = %+v, %v", stored, err)
			}
			select {
			case executionErr := <-executorErrors:
				t.Fatal(executionErr)
			default:
			}
		})
	}
}

func TestSupervisorMissingInitialProjectListingAddsNoReach(t *testing.T) {
	for _, missing := range []string{"bucket", "marker"} {
		t.Run(missing, func(t *testing.T) {
			r := newServerRig(t, "")
			if missing == "marker" {
				bucket, err := r.js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.PrivateProjectsBucket, Storage: nats.MemoryStorage})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := bucket.Put("SECRET", []byte("private")); err != nil {
					t.Fatal(err)
				}
			}
			r.start(true)
			conn, subject, authority := r.sessionScope(native.CanonicalScope{Scope: "public", Projects: []string{}})
			if answer, code := r.readProject(conn, subject, authority, "INFRA"); code != "503" {
				t.Fatalf("missing first %s granted public reach: %+v, %q", missing, answer, code)
			}
			request := r.sendRequest(authority, "missing-listing-publication")
			body, err := native.EncodeRoleSendRequest(request)
			if err != nil {
				t.Fatal(err)
			}
			response, err := conn.RequestWithContext(testnats.Context(t), strings.Replace(subject, ".read.", ".send.", 1), body)
			if err != nil {
				t.Fatal(err)
			}
			send, err := native.DecodeRoleSendAnswer(response.Data)
			if err != nil || send.Outcome != "unavailable" {
				t.Fatalf("missing first %s send = %+v, %v", missing, send, err)
			}
			key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: r.s.snapshot().Generation, IDHash: rolelease.SendKeyHash(rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: "ses_server", Session: "ses_server"}, request.PublicationID)})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.js.GetLastMsg("KV_"+rolelease.LeaseBucket, "$KV."+rolelease.LeaseBucket+"."+key); !errors.Is(err, nats.ErrMsgNotFound) {
				t.Fatalf("missing first %s reached admission: %v", missing, err)
			}
			if missing == "bucket" {
				if _, err := r.js.StreamInfo("KV_" + bus.PrivateProjectsBucket); !errors.Is(err, nats.ErrStreamNotFound) {
					t.Fatalf("role service created the private-projects bucket: %v", err)
				}
			}
			named, namedSubject, namedAuthority := r.session()
			if answer, code := r.readProject(named, namedSubject, namedAuthority, "INFRA"); code != "" || answer.Result != native.LeaseResultNoLease {
				t.Fatalf("verified private reach required an initial listing: %+v, %q", answer, code)
			}
		})
	}
}

func TestSupervisorCompletionReentersWhileSendWaitsAndReplayKeepsAnswerAnchor(t *testing.T) {
	r := newServerRig(t, "")
	r.start(true)
	conn, readSubject, authority := r.session()
	ceiling := native.CanonicalScope{Scope: "all", Projects: []string{}}
	cctx, err := native.ListenerContextID("listener-a", ceiling)
	if err != nil {
		t.Fatal(err)
	}
	completeSubject, err := native.RoleCompletionSubject("listener-a", cctx)
	if err != nil {
		t.Fatal(err)
	}
	prefix, err := native.RoleServiceReplyPrefix("listener", "listener-a", cctx)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := nats.Connect(r.admin.ConnectedUrl(), nats.NoReconnect(), nats.CustomInboxPrefix(prefix))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var executions atomic.Int64
	executorErrors := make(chan error, 8)
	_, err = listener.QueueSubscribe(native.RoleExecuteSubject, native.RoleExecuteQueue, func(msg *nats.Msg) {
		executions.Add(1)
		action, err := native.DecodeRoleExecuteRequest(msg.Data)
		if err != nil {
			executorErrors <- err
			return
		}
		binding, err := rolelease.EncodeFenceBinding(rolelease.FenceBinding{Digest: action.PublicationDigest, Kind: rolelease.BindingRefused, Answer: &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonUnclaimed}})
		if err != nil {
			executorErrors <- err
			return
		}
		if _, err := r.js.Publish("notifications.envoy.kept.binding."+action.PublicationDigest, binding); err != nil {
			executorErrors <- err
			return
		}
		completion, err := native.EncodeRoleCompletionRequest(native.RoleCompletionRequest{Action: action, Outcome: "binding", Binding: binding, Authority: native.RoleRequestAuthority{Ceiling: &ceiling}})
		if err != nil {
			executorErrors <- err
			return
		}
		response, err := listener.RequestWithContext(r.ctx, completeSubject, completion)
		if err != nil {
			executorErrors <- err
			return
		}
		completed, err := native.DecodeRoleCompletionAnswer(response.Data)
		if err != nil || completed.Outcome != "accepted" {
			executorErrors <- fmt.Errorf("completion = %+v, %v", completed, err)
			return
		}
		if err := msg.Respond(nil); err != nil {
			executorErrors <- err
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	request := r.sendRequest(authority, "completed-publication")
	body, err := native.EncodeRoleSendRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	sendSubject := strings.Replace(readSubject, ".read.", ".send.", 1)
	response, err := conn.RequestWithContext(r.ctx, sendSubject, body)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := native.DecodeRoleSendAnswer(response.Data)
	if err != nil || answer.Outcome != "refused" || answer.Reason != "unclaimed" {
		t.Fatalf("answer = %+v, %v: %s", answer, err, response.Data)
	}
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: r.s.snapshot().Generation, IDHash: rolelease.SendKeyHash(rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: "ses_server", Session: "ses_server"}, request.PublicationID)})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := r.js.GetLastMsg("KV_"+rolelease.LeaseBucket, "$KV."+rolelease.LeaseBucket+"."+key)
	if err != nil {
		t.Fatal(err)
	}
	record, err := rolelease.DecodeAdmissionRecord(key, stored.Data)
	if err != nil || record.Send == nil || record.Send.AnsweredAt.IsZero() {
		t.Fatalf("answer record = %+v, %v", record, err)
	}
	before, err := json.Marshal(record.Send)
	if err != nil {
		t.Fatal(err)
	}
	response, err = conn.RequestWithContext(r.ctx, sendSubject, body)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := native.DecodeRoleSendAnswer(response.Data); err != nil {
		t.Fatal(err)
	}
	after, err := r.js.GetLastMsg("KV_"+rolelease.LeaseBucket, "$KV."+rolelease.LeaseBucket+"."+key)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := rolelease.DecodeAdmissionRecord(key, after.Data)
	if err != nil {
		t.Fatal(err)
	}
	afterBytes, err := json.Marshal(replayed.Send)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(afterBytes) || executions.Load() != 1 {
		t.Fatalf("retry changed record or reexecuted: executions=%d", executions.Load())
	}
	select {
	case err := <-executorErrors:
		t.Fatal(err)
	default:
	}
}

func TestAttemptCancellationRefusesCapturedOldStorageHelper(t *testing.T) {
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url, nats.ReconnectBufSize(-1))
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.SessionBucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	attempt, cancel := context.WithCancel(t.Context())
	records, err := newLeaderRecords(attempt, conn)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := records.get(t.Context(), bus.SessionBucket, "ses_old"); !errors.Is(err, context.Canceled) {
		t.Fatalf("old helper = %v", err)
	}
	bucket, err := jsstore.NewBucket(attempt, conn, rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.Apply(t.Context(), rolelease.NewBatch(rolelease.LeaseBucket, nil, rolelease.PutOp("probe", []byte("forbidden")))); !errors.Is(err, context.Canceled) {
		t.Fatalf("old write = %v", err)
	}
	if err := executeOn(attempt, conn)(t.Context(), native.RoleExecuteRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("old executor = %v", err)
	}
	lateCalls := atomic.Int64{}
	sub, err := conn.QueueSubscribe(native.RoleExecuteSubject, native.RoleExecuteQueue, func(msg *nats.Msg) {
		lateCalls.Add(1)
		_ = msg.Respond(nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	expired, cancelExpired := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancelExpired()
	if err := executeOn(t.Context(), conn)(expired, native.RoleExecuteRequest{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired request executor = %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	if lateCalls.Load() != 0 {
		t.Fatalf("expired caller deadline still published %d executions", lateCalls.Load())
	}
}

func TestLegacyReaderDoesNotTreatMalformedSessionAsAbsent(t *testing.T) {
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url, nats.ReconnectBufSize(-1))
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	claims, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.SessionBucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := claims.Put("INFRA.reviewer", []byte(`{"holder_session_id":"ses_holder"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := sessions.Put("ses_holder", []byte(`{"session_id":"somebody_else"}`)); err != nil {
		t.Fatal(err)
	}
	records, err := newLeaderRecords(t.Context(), conn)
	if err != nil {
		t.Fatal(err)
	}
	holder, err := legacyOn(records, clock.Real()).resolve(t.Context(), "INFRA.reviewer")
	if err == nil || holder != nil {
		t.Fatalf("malformed holder became absence: %+v, %v", holder, err)
	}
}

var _ rolegeneration.Backend = (*memoryAuthority)(nil)

func TestSupervisorMissingRequiredStoreFailsClosedAndCreatesNothing(t *testing.T) {
	r := newServerRig(t, native.MailboxStream)
	r.start(false)
	if _, err := rolegeneration.NewAuthority(r.backend).Create(r.ctx, rolegeneration.Body{Generation: 1, RecoveryID: "bootstrap", State: rolegeneration.Moving}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the supervisor to record the missing mailbox store", func() bool {
		return strings.Contains(r.s.snapshot().Reason, native.MailboxStream)
	})
	if r.s.Ready() {
		t.Fatal("missing required store became ready")
	}
	if _, err := r.js.StreamInfo(native.MailboxStream); err == nil {
		t.Fatal("serving role service created missing mailbox stream")
	}
}

func TestSupervisorAuthorityChangeEndsAttemptAndReopensOnNewGeneration(t *testing.T) {
	r := newServerRig(t, "")
	r.start(true)
	if got := r.s.snapshot().Generation; got != 1 {
		t.Fatalf("initial generation = %d, want 1", got)
	}
	if _, err := rolegeneration.NewAuthority(r.backend).Advance(r.ctx, "recheck-advance"); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the supervisor to move onto generation 2 after authority change", func() bool {
		h := r.s.snapshot()
		return h.Ready && h.Generation == 2
	})
}

func TestSupervisorRefusedHubBuildBlocksReadinessWritesSubscriptionsAndCollectors(t *testing.T) {
	for _, which := range []string{"rpc", "storage"} {
		t.Run(which, func(t *testing.T) {
			r := newServerRig(t, "")
			refusedRule := natsversion.HubRule{Minimum: "99.0.0"}
			r.s.hubGate = func(rpc, storage *nats.Conn) *bus.HubGate {
				if which == "rpc" {
					return bus.NewHubGateForTest(t, natsversion.ServiceRoleService, refusedRule, func() *nats.Conn { return rpc })
				}
				return bus.NewHubGateForTest(t, natsversion.ServiceRoleService, refusedRule, func() *nats.Conn { return storage })
			}
			beforeLease, err := r.js.StreamInfo("KV_" + rolelease.LeaseBucket)
			if err != nil {
				t.Fatal(err)
			}
			beforeSucc, err := r.js.StreamInfo("KV_" + rolelease.SuccessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			r.start(false)
			if _, err := rolegeneration.NewAuthority(r.backend).Create(r.ctx, rolegeneration.Body{Generation: 1, RecoveryID: "bootstrap", State: rolegeneration.Moving}); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the refused hub gate to record its refusal", func() bool {
				return strings.Contains(r.s.snapshot().Reason, "hub compatibility check failed")
			})
			readyz := httptest.NewRecorder()
			r.s.Handler().ServeHTTP(readyz, httptest.NewRequest(http.MethodGet, "/readyz", nil))
			if readyz.Code != http.StatusServiceUnavailable || r.s.Ready() {
				t.Fatalf("refused hub build readiness = %d ready=%t", readyz.Code, r.s.Ready())
			}
			scrape := httptest.NewRecorder()
			r.s.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			for _, want := range []string{
				`envoy_role_marker_collection_passes_total{bucket="envoy_role_leases"} 0`,
				`envoy_role_marker_collection_passes_total{bucket="envoy_role_succession"} 0`,
			} {
				if !strings.Contains(scrape.Body.String(), want) {
					t.Fatalf("refused hub build metrics missing %s:\n%s", want, scrape.Body.String())
				}
			}
			conn, subject, authority := r.session()
			body, err := native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: "reviewer", Project: "INFRA"})
			if err != nil {
				t.Fatal(err)
			}
			metadata, err := native.EncodeRoleRequestAuthority(authority)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(r.ctx, 100*time.Millisecond)
			defer cancel()
			if _, err := conn.RequestMsgWithContext(ctx, &nats.Msg{Subject: subject, Data: body, Header: nats.Header{native.HeaderRoleAuthority: []string{string(metadata)}}}); !errors.Is(err, nats.ErrNoResponders) && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("refused hub build registered RPC subscription: %v", err)
			}
			afterLease, err := r.js.StreamInfo("KV_" + rolelease.LeaseBucket)
			if err != nil {
				t.Fatal(err)
			}
			afterSucc, err := r.js.StreamInfo("KV_" + rolelease.SuccessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			if afterLease.State.LastSeq != beforeLease.State.LastSeq || afterSucc.State.LastSeq != beforeSucc.State.LastSeq {
				t.Fatalf("refused hub build wrote to role stores: lease %d->%d, succession %d->%d", beforeLease.State.LastSeq, afterLease.State.LastSeq, beforeSucc.State.LastSeq, afterSucc.State.LastSeq)
			}
		})
	}
}
