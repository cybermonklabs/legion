//go:build unix

package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type probeAuthority struct {
	status atomic.Int64
	body   atomic.Value
}

func (a *probeAuthority) answer(status int, body string) {
	a.body.Store(body)
	a.status.Store(int64(status))
}

func (a *probeAuthority) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || r.RequestURI != "/api/v2/projects/ENVOY/public-visibility" || r.Header.Get("Authorization") != "Bearer "+visibilityAccount {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.WriteHeader(int(a.status.Load()))
	_, _ = io.WriteString(w, a.body.Load().(string))
}

type servingGeneration struct{}

func (servingGeneration) State() (generation.Result, bool) {
	return generation.Result{Answer: rolelease.StartServe, Copy: rolelease.GenerationCopy{
		Body:  rolelease.GenerationBody{Generation: 1, RecoveryID: rolelease.BootstrapRecoveryID, State: rolelease.GenerationServing},
		Token: "public-reader",
	}}, true
}

func (servingGeneration) RightToAnswer(ctx context.Context, _ generation.Result, _ uint64) (rolelease.RightToAnswer, error) {
	return rolelease.AnswerPermitted, ctx.Err()
}

func quietSupervisor(values Values) *Supervisor {
	return New(Config{Values: values, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
}

func requireReaderReady(t *testing.T, s *Supervisor, when, want string) {
	t.Helper()
	scrape := httptest.NewRecorder()
	s.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(scrape.Body.String(), "\nenvoy_roles_marks_reader_ready "+want+"\n") {
		t.Fatalf("%s: envoy_roles_marks_reader_ready is not %s:\n%s", when, want, scrape.Body.String())
	}
}

func publicReaderConfig(t *testing.T, r *intakeTestRig, s *Supervisor) roleservice.Config {
	t.Helper()
	mailbox, err := jsstore.NewMailbox(r.ctx, r.conn, native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	notifications, err := jsstore.NewMailbox(r.ctx, r.conn, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	isPublicProject, publicAnswered := s.publicReader(r.ctx)
	return roleservice.Config{
		Attempt: r.ctx, Generation: servingGeneration{}, Store: r.bucket, Mailbox: mailbox, Notifications: notifications,
		Presence: leasetest.NewPresence(), Clock: clock.Real(), StoreTimeout: time.Second,
		Legacy: func(context.Context, string) (*rolelease.HolderSnapshot, error) { return nil, nil },
		Budget: func(context.Context, string) (bool, time.Duration, error) { return true, 0, nil },
		Execute: func(context.Context, native.RoleExecuteRequest) error {
			return errors.New("unexpected legacy execution")
		},
		Wake: roleWake, IsPublicProject: isPublicProject, PublicAnswered: publicAnswered,
	}
}

func publicReaderEngine(t *testing.T, r *intakeTestRig, s *Supervisor) *roleservice.Engine {
	t.Helper()
	engine, err := roleservice.New(publicReaderConfig(t, r, s))
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

type noRepeat struct{ clock.Clock }

func (noRepeat) Sleep(context.Context, time.Duration) error { return context.DeadlineExceeded }

func openAccountMoveGate(t *testing.T, r *intakeTestRig) {
	t.Helper()
	moved, err := rolelease.EncodeAccountsMoved(rolelease.AccountsMovedKey, rolelease.AccountsMoved{MovedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.js.Publish("$KV."+rolelease.LeaseBucket+"."+rolelease.AccountsMovedKey, moved, nats.Context(r.ctx)); err != nil {
		t.Fatal(err)
	}
}

func TestPublicReaderReadsSessionPresenceUnderTheStorageGrant(t *testing.T) {
	r := newIntakeTestRig(t, nil)
	if _, err := r.js.CreateKeyValue(&nats.KeyValueConfig{Bucket: native.PresenceBucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	const present, absent = "ses_present", "ses_absent"
	for _, sid := range []string{present, absent} {
		r.mark(t, sid, 7, false)
	}
	if _, err := presence.Write(r.ctx, r.admin, present, native.Presence{
		SessionID: present, ClientInstanceID: "proc-1", Plugin: "@sjawhar/pi-envoy", PluginVersion: "0.42.0", Host: "devbox", Dir: "/work",
	}); err != nil {
		t.Fatal(err)
	}
	js, err := jetstream.New(r.conn)
	if err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	cfg := publicReaderConfig(t, r, quietSupervisor(Values{}))
	cfg.Logger = slog.New(slog.NewJSONHandler(&logged, nil))
	cfg.RetryClock = noRepeat{clock.Real()}
	cfg.Capacity = func(context.Context, string) (int64, error) { return 0, errors.New("unexpected capacity read") }
	cfg.OwnerMarks = &roleservice.OwnerMarksConfig{
		ReadMark:             r.reader.Read,
		ReadMarkForRecovery:  r.reader.ReadForWakeRecovery,
		ListRecoverySessions: func(context.Context) ([]string, error) { return []string{present, absent}, nil },
		ReadPresence: func(ctx context.Context, sid string) (presence.SessionPresence, error) {
			return presence.ReadSession(ctx, js, sid)
		},
		WakeKey: func(context.Context) ([]byte, error) { return bytes.Repeat([]byte{0x42}, native.WakeKeyBytes), nil },
	}
	engine, err := roleservice.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Pass(r.ctx); !errors.Is(err, roleservice.ErrUnavailable) {
		t.Fatalf("pass with no answer = %v", err)
	}
	messages := r.messages(t)
	if len(messages) != 1 || messages[0].Wake == nil || messages[0].Wake.Session != absent {
		t.Fatalf("owner messages = %+v, want one wake for %s", messages, absent)
	}
	if lines := logged.String(); strings.Count(lines, "\n") != 1 || !strings.Contains(lines, `"session":"`+absent+`"`) {
		t.Fatalf("logged %q, want one line for %s", lines, absent)
	}
}

func TestPublicReaderFirstAnswerOpensReadinessAndOperatorMoves(t *testing.T) {
	r := newIntakeTestRig(t, nil)
	var dispatch probeAuthority
	server := httptest.NewServer(&dispatch)
	t.Cleanup(server.Close)
	values := projectAccessValues(t, server.URL)
	s := quietSupervisor(values)
	engine := publicReaderEngine(t, r, s)
	openAccountMoveGate(t, r)
	leaseTail := func() uint64 {
		t.Helper()
		info, err := r.js.StreamInfo("KV_"+rolelease.LeaseBucket, nats.Context(r.ctx))
		if err != nil {
			t.Fatal(err)
		}
		return info.State.LastSeq
	}
	activation := strings.Repeat("a", 32)
	caller := roleservice.Caller{
		Outer: native.RoleServiceCaller{Kind: native.RoleCallerSession, Identity: "ses_server", ContextID: strings.Repeat("c", 64)},
		Effective: native.VerifiedDelegatedCaller{Kind: native.RoleCallerSession, Identity: "ses_server", Session: "ses_server",
			Scope: native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{"INFRA"}}},
	}

	s.readMarks(r.ctx, r.reader)
	for _, row := range []struct {
		name   string
		status int
		body   string
	}{
		{"401", http.StatusUnauthorized, ""},
		{"403", http.StatusForbidden, ""},
		{"500", http.StatusInternalServerError, ""},
		{"another project's answer", http.StatusOK, `{"project":"PUBLIC","visibility":"public"}`},
		{"unknown visibility", http.StatusOK, `{"project":"ENVOY","visibility":"hidden"}`},
	} {
		dispatch.answer(row.status, row.body)
		if err := engine.Start(r.ctx); !errors.Is(err, roleservice.ErrUnavailable) {
			t.Fatalf("%s: start = %v, want the missing answer reported", row.name, err)
		}
		requireReaderReady(t, s, row.name, "0")
		before := leaseTail()
		if _, err := engine.PrepareMove(r.ctx, "INFRA.reviewer", activation, rolelease.MoverOperator); !errors.Is(err, roleservice.ErrUnavailable) {
			t.Fatalf("%s: operator's move = %v, want unavailable", row.name, err)
		}
		if after := leaseTail(); after != before {
			t.Fatalf("%s: the refused move wrote %d -> %d", row.name, before, after)
		}
		if read, err := engine.HandleRead(r.ctx, caller, native.RoleLeaseReadRequest{Role: "reviewer", Project: "INFRA"}); err != nil || read.Result != native.LeaseResultNoLease {
			t.Fatalf("%s: a named read = %+v, %v; want it served", row.name, read, err)
		}
	}
	if _, err := engine.PrepareMove(r.ctx, "INFRA.implementer", activation, rolelease.MoverFirstUse); err != nil {
		t.Fatalf("first-use move before any answer = %v", err)
	}

	dispatch.answer(http.StatusOK, `{"project":"ENVOY","visibility":"private"}`)
	if err := engine.Start(r.ctx); err != nil {
		t.Fatalf("start with an answer = %v", err)
	}
	requireReaderReady(t, s, "after the first answer", "1")
	if _, err := engine.PrepareMove(r.ctx, "INFRA.reviewer", activation, rolelease.MoverOperator); err != nil {
		t.Fatalf("operator's move after the first answer = %v", err)
	}

	server.Close()
	if err := engine.Start(r.ctx); !errors.Is(err, roleservice.ErrUnavailable) {
		t.Fatalf("start after Dispatch stopped = %v, want no cached answer", err)
	}
	requireReaderReady(t, s, "after a later failure", "1")
	if _, answered := s.publicReader(r.ctx); !answered() {
		t.Fatal("another serving attempt of the process forgot the first answer")
	}

	replaced := quietSupervisor(values)
	replaced.readMarks(r.ctx, r.reader)
	requireReaderReady(t, replaced, "in a new process", "0")
	if _, answered := replaced.publicReader(r.ctx); answered() {
		t.Fatal("a new process started with an answer")
	}
}

func TestPublicReaderReadinessNeedsTheFencedMarksRead(t *testing.T) {
	r := newIntakeTestRig(t, nil)
	values, err := ReadSettings(namedOnlyEnvironment())
	if err != nil {
		t.Fatal(err)
	}
	named := quietSupervisor(values)
	if ask, answered := named.publicReader(r.ctx); ask != nil || answered != nil {
		t.Fatal("named-only holds a way to ask Dispatch")
	}
	requireReaderReady(t, named, "named-only before its marks read", "0")
	named.readMarks(r.ctx, r.reader)
	requireReaderReady(t, named, "named-only after its marks read", "1")
	openAccountMoveGate(t, r)
	engine := publicReaderEngine(t, r, named)
	if err := engine.Start(r.ctx); err != nil {
		t.Fatalf("named-only start = %v, want no missing answer", err)
	}
	for _, move := range []struct {
		role  string
		mover rolelease.Mover
	}{{"INFRA.reviewer", rolelease.MoverOperator}, {"INFRA.implementer", rolelease.MoverFirstUse}} {
		if _, err := engine.PrepareMove(r.ctx, move.role, strings.Repeat("a", 32), move.mover); err != nil {
			t.Fatalf("named-only %s move waited for Dispatch: %v", move.mover, err)
		}
	}

	inferred := quietSupervisor(Values{})
	ask, answered := inferred.publicReader(r.ctx)
	if ask == nil || answered == nil {
		t.Fatal("missing settings selected named-only")
	}
	if public, err := ask(r.ctx, roleservice.PublicProbeProject); err == nil || public || answered() {
		t.Fatalf("missing settings answered %t, %v", public, err)
	}
	inferred.readMarks(r.ctx, r.reader)
	requireReaderReady(t, inferred, "with no authority", "0")

	if err := r.js.DeleteStream(intakeMarksStream, nats.Context(r.ctx)); err != nil {
		t.Fatal(err)
	}
	unread := quietSupervisor(values)
	unread.readMarks(r.ctx, r.reader)
	requireReaderReady(t, unread, "with no marks bucket", "0")
}
