//go:build unix

package server

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func rpcImportRequest(t *testing.T, conn *nats.Conn, msg *nats.Msg) *nats.Msg {
	t.Helper()
	ctx, cancel := context.WithTimeout(testnats.Context(t), 2*time.Second)
	defer cancel()
	answer, err := conn.RequestMsgWithContext(ctx, msg)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

func (f *rpcImportRig) readRequest(t *testing.T) *nats.Msg {
	t.Helper()
	body, err := native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: "reviewer", Project: "INFRA"})
	if err != nil {
		t.Fatal(err)
	}
	authority, err := native.EncodeRoleRequestAuthority(f.authority)
	if err != nil {
		t.Fatal(err)
	}
	return &nats.Msg{Subject: f.read, Data: body, Header: nats.Header{native.HeaderRoleAuthority: []string{string(authority)}}}
}

func (f *rpcImportRig) endpoint(t *testing.T, name string) micro.EndpointStats {
	t.Helper()
	answer := rpcImportRequest(t, f.serving, &nats.Msg{Subject: "$SRV.STATS." + native.RoleServiceName})
	var stats micro.Stats
	if err := json.Unmarshal(answer.Data, &stats); err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range stats.Endpoints {
		if endpoint.Name == name {
			return *endpoint
		}
	}
	t.Fatalf("service has no %q endpoint: %s", name, answer.Data)
	return micro.EndpointStats{}
}

func (f *rpcImportRig) waitRequests(t *testing.T, name string, want int) micro.EndpointStats {
	t.Helper()
	var stats micro.EndpointStats
	testwait.Eventually(t, "the actual RPC endpoint to finish its requests", func() bool {
		stats = f.endpoint(t, name)
		return stats.NumRequests >= want
	})
	if stats.NumRequests != want {
		t.Fatalf("%s endpoint requests = %d, want %d", name, stats.NumRequests, want)
	}
	return stats
}

func (f *rpcImportRig) noAdmission(t *testing.T, publicationID string) {
	t.Helper()
	key, err := rolelease.FormatKey(rolelease.KeyInfo{
		Kind: rolelease.KindAdmission, Generation: f.generation,
		IDHash: rolelease.SendKeyHash(rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: "ses_server", Session: "ses_server"}, publicationID),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.js.GetLastMsg("KV_"+rolelease.LeaseBucket, "$KV."+rolelease.LeaseBucket+"."+key); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("refused request admission %q = %v", publicationID, err)
	}
}

func TestRPCDirectAndImportedReadUseActualHandler(t *testing.T) {
	f := newRPCImportRig(t)
	seen, err := f.serving.SubscribeSync(f.read)
	if err != nil {
		t.Fatal(err)
	}
	defer seen.Unsubscribe()
	if err := f.serving.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name     string
		conn     *nats.Conn
		imported bool
	}{
		{name: "direct", conn: f.direct},
		{name: "imported", conn: f.imported, imported: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := rpcImportRequest(t, row.conn, f.readRequest(t))
			read, err := native.DecodeRoleLeaseRead(answer.Data)
			if err != nil || read.Result != native.LeaseResultNoLease || answer.Header.Get(micro.ErrorCodeHeader) != "" {
				t.Fatalf("actual role read = %+v, %v: %s", read, err, answer.Data)
			}
			request, err := seen.NextMsgWithContext(testnats.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			if request.Subject != f.read {
				t.Fatalf("delivered subject = %q, want %q", request.Subject, f.read)
			}
			if row.imported {
				if !strings.HasPrefix(request.Reply, "_R_.") || len(request.Reply) <= len("_R_.") {
					t.Fatalf("service import did not supply a mapped reply: %q", request.Reply)
				}
			} else if !strings.HasPrefix(request.Reply, f.prefix+".") {
				t.Fatalf("direct request lost its original reply: %q", request.Reply)
			}
		})
	}
	f.waitRequests(t, "read", 2)
	lease := rolelease.Lease{
		Generation: f.generation, Role: "INFRA.reviewer",
		Active: &rolelease.Active{
			Pair: rolelease.Pair{Generation: f.generation, Count: 7}, Side: rolelease.SideListener,
			Projects: map[string]rolelease.ProjectState{},
		},
	}
	key, err := lease.Key()
	if err != nil {
		t.Fatal(err)
	}
	body, err := rolelease.EncodeLease(lease)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.js.Publish("$KV."+rolelease.LeaseBucket+"."+key, body); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		conn *nats.Conn
	}{{"direct_stored_lease", f.direct}, {"imported_stored_lease", f.imported}} {
		t.Run(row.name, func(t *testing.T) {
			answer := rpcImportRequest(t, row.conn, f.readRequest(t))
			read, err := native.DecodeRoleLeaseRead(answer.Data)
			if err != nil || read.Result != native.LeaseResultLease || read.HolderGeneration != 1 || read.HolderEpoch != 7 || read.ServingSide != native.ServingListener || read.Holder != nil || answer.Header.Get(micro.ErrorCodeHeader) != "" {
				t.Fatalf("actual stored role read = %+v, %v: %s", read, err, answer.Data)
			}
		})
	}
	f.waitRequests(t, "read", 4)
}

func TestRPCDirectReplyRefusalsHaveNoAdmission(t *testing.T) {
	f := newRPCImportRig(t)
	conn, _ := f.connect(t, false, nats.SkipSubjectValidation())
	foreign := "_INBOX_envoy.session.ses_foreign." + strings.Repeat("a", 64) + ".reply"
	ownReplies, err := f.serving.SubscribeSync(f.prefix + ".>")
	if err != nil {
		t.Fatal(err)
	}
	defer ownReplies.Unsubscribe()
	foreignReplies, err := f.serving.SubscribeSync(foreign)
	if err != nil {
		t.Fatal(err)
	}
	defer foreignReplies.Unsubscribe()
	if err := f.serving.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	before, err := f.js.StreamInfo("KV_" + rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	rows := []struct{ name, reply string }{
		{"foreign", foreign},
		{"missing", ""},
		{"empty_suffix", f.prefix + "."},
		{"empty_token", f.prefix + "..reply"},
		{"wildcard", f.prefix + ".*"},
		{"tail_wildcard", f.prefix + ".>"},
		{"bare_reserved_word", "_R_"},
		{"reserved_lookalike", "_R_reply.token"},
	}
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			read := f.readRequest(t)
			read.Reply = row.reply
			if err := conn.PublishMsg(read); err != nil {
				t.Fatal(err)
			}
			if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			if stats := f.waitRequests(t, "read", index+1); stats.NumErrors != 0 {
				t.Fatalf("invalid reply reached the read handler: %+v", stats)
			}
			publicationID := "reply-refused-" + row.name
			body, err := native.EncodeRoleSendRequest(rpcImportSendRequest(f.authority, publicationID))
			if err != nil {
				t.Fatal(err)
			}
			if err := conn.PublishMsg(&nats.Msg{Subject: f.send, Reply: row.reply, Data: body}); err != nil {
				t.Fatal(err)
			}
			if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			f.waitRequests(t, "send", index+1)
			f.noAdmission(t, publicationID)
		})
	}
	if err := f.serving.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []*nats.Subscription{ownReplies, foreignReplies} {
		pending, _, err := sub.Pending()
		if err != nil || pending != 0 {
			t.Fatalf("refused requests produced replies: pending=%d err=%v", pending, err)
		}
	}
	after, err := f.js.StreamInfo("KV_" + rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	if after.State.LastSeq != before.State.LastSeq {
		t.Fatalf("refused replies changed role state: %d -> %d", before.State.LastSeq, after.State.LastSeq)
	}
}

func TestRPCImportedAndDirectReadPreserveAuthorityChecks(t *testing.T) {
	f := newRPCImportRig(t)
	wrongScope := native.CanonicalScope{Scope: "named", Projects: []string{"OTHER"}}
	wrongAuthority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &wrongScope})
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []struct {
		name string
		conn *nats.Conn
	}{{"direct", f.direct}, {"imported", f.imported}} {
		t.Run(route.name, func(t *testing.T) {
			for _, row := range []struct {
				name string
				code string
				edit func(*nats.Msg)
			}{
				{"missing", "403", func(msg *nats.Msg) { msg.Header = nil }},
				{"duplicate", "403", func(msg *nats.Msg) {
					msg.Header[native.HeaderRoleAuthority] = append(msg.Header[native.HeaderRoleAuthority], msg.Header.Get(native.HeaderRoleAuthority))
				}},
				{"malformed", "400", func(msg *nats.Msg) { msg.Header.Set(native.HeaderRoleAuthority, "{") }},
				{"wrong_context_authority", "403", func(msg *nats.Msg) { msg.Header.Set(native.HeaderRoleAuthority, string(wrongAuthority)) }},
				{"malformed_read", "400", func(msg *nats.Msg) { msg.Data = []byte("{}") }},
				{"outside_project", "403", func(msg *nats.Msg) { msg.Data = []byte(`{"protocol":1,"role":"reviewer","project":"OTHER"}`) }},
				{"other_scope_authority", "403", func(msg *nats.Msg) {
					msg.Header.Set(native.HeaderRoleAuthority, `{"scope":{"scope":"person","read_only":false,"approve_only":false,"projects":["INFRA"],"owner":"owner-one","binding_generation":0}}`)
				}},
			} {
				t.Run(row.name, func(t *testing.T) {
					request := f.readRequest(t)
					row.edit(request)
					answer := rpcImportRequest(t, route.conn, request)
					if code := answer.Header.Get(micro.ErrorCodeHeader); code != row.code {
						t.Fatalf("authority refusal = %q, want %q: headers=%v body=%s", code, row.code, answer.Header, answer.Data)
					}
				})
			}
		})
	}
	for _, route := range []struct {
		name string
		conn *nats.Conn
	}{{"direct", f.direct}, {"imported", f.imported}} {
		t.Run(route.name+"_send_authority", func(t *testing.T) {
			publicationID := "wrong-authority-" + route.name
			request := rpcImportSendRequest(native.RoleRequestAuthority{Scope: &wrongScope}, publicationID)
			body, err := native.EncodeRoleSendRequest(request)
			if err != nil {
				t.Fatal(err)
			}
			answer := rpcImportRequest(t, route.conn, &nats.Msg{Subject: f.send, Data: body})
			if code := answer.Header.Get(micro.ErrorCodeHeader); code != "403" {
				t.Fatalf("send authority refusal = %q, want 403: %s", code, answer.Data)
			}
			f.noAdmission(t, publicationID)
		})
	}
}

func TestRPCServerRefusesForgedReservedReplyBeforeHandler(t *testing.T) {
	f := newRPCImportRig(t)
	seen, err := f.serving.SubscribeSync(f.send)
	if err != nil {
		t.Fatal(err)
	}
	defer seen.Unsubscribe()
	if err := f.serving.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	for index, imported := range []bool{false, true} {
		name := "direct"
		if imported {
			name = "importing_account"
		}
		t.Run(name, func(t *testing.T) {
			conn, errs := f.connect(t, imported)
			publicationID := "forged-" + name
			body, err := native.EncodeRoleSendRequest(rpcImportSendRequest(f.authority, publicationID))
			if err != nil {
				t.Fatal(err)
			}
			forged := "_R_.forged." + name
			if err := conn.PublishMsg(&nats.Msg{Subject: f.send, Reply: forged, Data: body}); err != nil {
				t.Fatal(err)
			}
			if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			refusal := testwait.Receive(t, "the running NATS server to refuse a reserved reply", errs)
			if !strings.Contains(refusal.Error(), "Permissions Violation for Publish with Reply of") || !strings.Contains(refusal.Error(), forged) {
				t.Fatalf("reserved reply refusal = %v", refusal)
			}
			answer := rpcImportRequest(t, conn, &nats.Msg{Subject: f.send, Data: []byte("{}")})
			if answer.Header.Get(micro.ErrorCodeHeader) != "400" {
				t.Fatalf("handler barrier = %v: %s", answer.Header, answer.Data)
			}
			f.waitRequests(t, "send", index+1)
			request, err := seen.NextMsgWithContext(testnats.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			if string(request.Data) != "{}" {
				t.Fatalf("forged reserved reply reached the actual handler subscription: %q", request.Reply)
			}
			pending, _, err := seen.Pending()
			if err != nil || pending != 0 {
				t.Fatalf("unexpected handler deliveries: pending=%d err=%v", pending, err)
			}
			f.noAdmission(t, publicationID)
		})
	}
}

type rpcImportDeliveredRequest struct {
	micro.Request
	subject string
	reply   string
}

func (r rpcImportDeliveredRequest) Subject() string { return r.subject }
func (r rpcImportDeliveredRequest) Reply() string   { return r.reply }

func TestRPCDispatchReplyAndAttemptGuards(t *testing.T) {
	contextID := strings.Repeat("a", 64)
	subject := "envoy.roles.v1.read.session.ses_server." + contextID
	prefix := "_INBOX_envoy.session.ses_server." + contextID
	for _, row := range []struct {
		name    string
		reply   string
		allowed bool
	}{
		{"direct", prefix + ".reply", true},
		{"imported", "_R_.mapped.reply", true},
		{"minimal_imported", "_R_.x", true},
		{"imported_at_limit", "_R_." + strings.Repeat("a", native.SubjectMaxBytes-len("_R_.")), true},
		{"missing", "", false},
		{"bare_reserved", "_R_", false},
		{"empty_imported_suffix", "_R_.", false},
		{"imported_empty_token", "_R_..reply", false},
		{"imported_trailing_token", "_R_.reply.", false},
		{"imported_star", "_R_.*", false},
		{"imported_tail", "_R_.>", false},
		{"imported_space", "_R_.a b", false},
		{"imported_unicode_space", "_R_.a\u00a0b", false},
		{"imported_control", "_R_.a\x00b", false},
		{"imported_invalid_utf8", "_R_.\xff", false},
		{"imported_over_limit", "_R_." + strings.Repeat("a", native.SubjectMaxBytes-len("_R_.")+1), false},
		{"foreign_direct", "_INBOX_envoy.session.ses_foreign." + contextID + ".reply", false},
		{"malformed_direct", prefix + "..reply", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := &rpcService{attempt: t.Context()}
			called := false
			r.dispatch(native.RoleReadVerb, rpcImportDeliveredRequest{subject: subject, reply: row.reply}, func(caller native.RoleServiceCaller, _ micro.Request) {
				called = true
				if caller.Kind != native.RoleCallerSession || caller.Identity != "ses_server" || caller.ContextID != contextID {
					t.Fatalf("dispatch changed the caller: %+v", caller)
				}
			})
			if called != row.allowed {
				t.Fatalf("dispatch admitted %q = %v, want %v", row.reply, called, row.allowed)
			}
		})
	}
	for _, row := range []struct {
		name      string
		expected  string
		subject   string
		cancelled bool
	}{
		{"wrong_verb", native.RoleSendVerb, subject, false},
		{"malformed_subject", native.RoleReadVerb, "envoy.roles.v1.read.session.ses_server", false},
		{"nonlistener_completion", native.RoleCompleteVerb, "envoy.roles.v1.complete.session.ses_server." + contextID, false},
		{"cancelled_attempt", native.RoleReadVerb, subject, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			attempt, cancel := context.WithCancel(t.Context())
			defer cancel()
			if row.cancelled {
				cancel()
			}
			r := &rpcService{attempt: attempt}
			r.dispatch(row.expected, rpcImportDeliveredRequest{subject: row.subject, reply: "_R_.mapped.reply"}, func(native.RoleServiceCaller, micro.Request) {
				t.Fatal("invalid subject or cancelled attempt reached the handler")
			})
		})
	}
}
