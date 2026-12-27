package roleservice

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolelease"
)

const hiddenProject = "OTHER"

type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return &net.UnixAddr{Name: "dispatch.test", Net: "unix"} }

func (l *pipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

type publicDispatch struct {
	mu     sync.Mutex
	first  []int
	status int
	public map[string]bool
	asked  []string
}

func (d *publicDispatch) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	project, found := strings.CutPrefix(r.URL.Path, "/api/v2/projects/")
	project, route := strings.CutSuffix(project, "/public-visibility")
	if !found || !route || r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer role-account" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.asked = append(d.asked, project)
	status := d.status
	if len(d.first) > 0 {
		status, d.first = d.first[0], d.first[1:]
	}
	if status != http.StatusOK {
		w.WriteHeader(status)
		return
	}
	visibility := "private"
	if d.public[project] {
		visibility = "public"
	}
	_, _ = fmt.Fprintf(w, `{"project":%q,"visibility":%q}`, project, visibility)
}

func (d *publicDispatch) answer(status int, first ...int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.status, d.first = status, first
}

func (d *publicDispatch) classify(project string, public bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.public[project] = public
}

func (d *publicDispatch) takeAsked() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	asked := d.asked
	d.asked = nil
	slices.Sort(asked)
	return asked
}

func newPublicReaderRig(t *testing.T) (*ownerMarksRig, *publicDispatch) {
	t.Helper()
	r := newOwnerMarksRig(t)
	d := &publicDispatch{status: http.StatusOK, public: map[string]bool{}}
	listener := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	server := &http.Server{Handler: d}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = server.Serve(listener)
	}()
	t.Cleanup(func() {
		_ = server.Close()
		<-served
	})
	client := &http.Client{Transport: &http.Transport{DialContext: listener.dial, DisableKeepAlives: true}}
	access := projectaccess.NewOn(clock.Real(), "http://dispatch.test", projectaccesstest.StaticAccount("role-account"), client)
	r.e.cfg.IsPublicProject = func(ctx context.Context, project string) (bool, error) {
		return access.Public(projectaccess.Fresh(ctx), project)
	}
	r.e.cfg.PublicAnswered = func() bool { return false }
	return r, d
}

func (r *ownerMarksRig) suspend(t *testing.T, sid, role string) native.MarkRecord {
	t.Helper()
	if role != "" {
		r.putHeldLease(t, role, sid, map[string]rolelease.ProjectState{"INFRA": {}, hiddenProject: {}})
	}
	r.setApplicability(sid, "INFRA", rolelease.ApplicabilityIncluded)
	r.setApplicability(sid, hiddenProject, rolelease.ApplicabilityExcluded)
	r.recoverySessions = append(r.recoverySessions, sid)
	return r.setStandingMark(sid, 1, 7, nil)
}

func (r *ownerMarksRig) heartbeat(sid, process string, storedAt time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions[sid] = append(r.sessions[sid], presence.PresenceEntry{ClientInstanceID: process, InstanceMissing: process == "", StoredAt: storedAt})
}

func (r *ownerMarksRig) logWakes() *bytes.Buffer {
	logged := new(bytes.Buffer)
	r.e.cfg.Logger = slog.New(slog.NewJSONHandler(logged, nil))
	return logged
}

func requireWakeLines(t *testing.T, what string, logged *bytes.Buffer, sessions ...string) {
	t.Helper()
	assertWakeDisclosesNothing(t, logged.Bytes(), "reviewer", hiddenProject, "INFRA", "hidden-mail")
	var got, want []map[string]any
	for line := range bytes.Lines(logged.Bytes()) {
		var fields map[string]any
		if err := json.Unmarshal(line, &fields); err != nil {
			t.Fatal(err)
		}
		for _, common := range []string{slog.TimeKey, slog.LevelKey, slog.MessageKey} {
			delete(fields, common)
		}
		got = append(got, fields)
	}
	for _, sid := range sessions {
		want = append(want, map[string]any{"session": sid, "owner": "theorem-session", "binding_generation": 1.0, "n": 7.0})
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: logged wakes %v, want %v", what, got, want)
	}
}

func unmatchedID(session string) string {
	mac := hmac.New(sha256.New, bytes.Repeat([]byte{0x42}, 32))
	_, _ = fmt.Fprintf(mac, `["unmatched",%q,"notifications.envoy.ownerwake.theorem-session","7"]`, session)
	return "envoy-roles:wake:" + hex.EncodeToString(mac.Sum(nil))
}

func daemonSend(r *ownerMarksRig) {
	scope := native.CanonicalScope{Scope: native.RoleScopeAll}
	r.caller = Caller{
		Outer:     native.RoleServiceCaller{Kind: native.RoleCallerDaemon, Identity: "daemon-one"},
		Effective: native.VerifiedDelegatedCaller{Kind: native.RoleCallerDaemon, Identity: "daemon-one", Scope: scope},
	}
	r.request.Authority = native.RoleRequestAuthority{Scope: &scope}
}

func TestPublicReaderSendStoresOnlyOnAFreshAnswer(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, d := newPublicReaderRig(t)
				r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{})
				r.setStandingMark(ownerMarkTestSession, 1, 7, nil)
				r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityExcluded)
				d.classify("INFRA", true)
				d.answer(status)
				sequence, writes := r.store.LastSequence(), len(r.journal.Landed())
				answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
				want := native.RoleSendAnswer{PublicationID: "publication-one", Outcome: "unavailable", RetryAfterMS: 1000}
				if err != nil || !reflect.DeepEqual(answer, want) {
					t.Fatalf("send with no answer = %+v, %v; want %+v", answer, err, want)
				}
				if r.store.LastSequence() != sequence || len(r.journal.Landed()) != writes {
					t.Fatalf("send with no answer wrote %+v", r.journal.Landed()[writes:])
				}
				d.takeAsked()

				d.answer(status, http.StatusOK)
				answer, err = r.e.HandleSend(t.Context(), r.caller, r.request)
				if err != nil || answer.Outcome != "stored" || answer.Sequence != 1 {
					t.Fatalf("send of a public project = %+v, %v; want stored at 1", answer, err)
				}
				copies := r.ownerLaneCopies()
				if len(copies) != 1 || decodeOwnerLane(t, copies[0]).Wake == nil {
					t.Fatalf("the send's own answer gave %d owner wakes, want 1", len(copies))
				}
				if asked := d.takeAsked(); !slices.Equal(asked, []string{"INFRA"}) {
					t.Fatalf("the stored send asked %v, want its project once", asked)
				}
			})
		})
	}
}

func TestPublicReaderSendToAPrivateProjectIsStoredUnseen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _ := newPublicReaderRig(t)
		r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{})
		r.setStandingMark(ownerMarkTestSession, 1, 7, nil)
		r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityExcluded)
		answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
		if err != nil || answer.Outcome != "stored" {
			t.Fatalf("send of a private project = %+v, %v; want stored", answer, err)
		}
		if copies := r.ownerLaneCopies(); len(copies) != 0 {
			t.Fatalf("a project that the holder cannot see gave %d owner wakes", len(copies))
		}
	})
}

func TestPublicReaderSendAsksOnlyWhereItWouldStore(t *testing.T) {
	for _, row := range []struct {
		name    string
		setup   func(*ownerMarksRig)
		outcome string
		reason  string
		wakes   int
	}{
		{name: "unmarked holder", setup: func(r *ownerMarksRig) { r.setAbsentMark(ownerMarkTestSession, true) }, outcome: "stored"},
		{name: "named project", setup: func(r *ownerMarksRig) {
			r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityIncluded)
		}, outcome: "stored", wakes: 1},
		{name: "running recipient required", setup: func(r *ownerMarksRig) { r.request.DeliveryMode = string(rolelease.ModeConnectedOnly) }, outcome: "refused", reason: "session_stopped"},
		{name: "too large", setup: func(r *ownerMarksRig) { r.e.cfg.Mailbox = &sendLimitMailbox{Mailbox: r.mail, limit: 1} }, outcome: "refused", reason: "too_large"},
		{name: "daemon that takes no stored answer", setup: daemonSend, outcome: "refused", reason: "holder_lapsed"},
		{name: "named-only", setup: func(r *ownerMarksRig) { r.e.cfg.IsPublicProject, r.e.cfg.PublicAnswered = nil, nil }, outcome: "stored"},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, d := newPublicReaderRig(t)
				r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{})
				r.setStandingMark(ownerMarkTestSession, 1, 7, nil)
				r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityExcluded)
				d.classify("INFRA", true)
				d.answer(http.StatusInternalServerError)
				row.setup(r)
				answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
				if err != nil || answer.Outcome != row.outcome || answer.Reason != row.reason {
					t.Fatalf("send = %+v, %v; want %s %q", answer, err, row.outcome, row.reason)
				}
				if asked := d.takeAsked(); len(asked) != 0 {
					t.Errorf("the send asked Dispatch for %v", asked)
				}
				if copies := r.ownerLaneCopies(); len(copies) != row.wakes {
					t.Errorf("the send gave %d owner wakes, want %d", len(copies), row.wakes)
				}
			})
		})
	}
}

func TestPublicReaderDecidesAMarkedDaemonSend(t *testing.T) {
	for _, row := range []struct {
		name    string
		status  int
		public  bool
		outcome string
		reason  string
	}{
		{"public", http.StatusOK, true, "stored", ""},
		{"private", http.StatusOK, false, "refused", "holder_lapsed"},
		{"no answer", http.StatusForbidden, true, "unavailable", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, d := newPublicReaderRig(t)
				r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{})
				r.setStandingMark(ownerMarkTestSession, 1, 7, nil)
				r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityExcluded)
				r.e.cfg.Mark = func(_ context.Context, session string, _ bool) (rolelease.MarkEvidence, error) {
					return rolelease.MarkEvidence{Session: session, State: rolelease.MarkStanding, Basis: rolelease.MarkDecisionFence}, nil
				}
				daemonSend(r)
				d.classify("INFRA", row.public)
				d.answer(row.status)
				sequence := r.store.LastSequence()
				answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
				if err != nil || answer.Outcome != row.outcome || answer.Reason != row.reason {
					t.Fatalf("daemon send = %+v, %v; want %s %q", answer, err, row.outcome, row.reason)
				}
				if row.outcome == "unavailable" && (answer.RetryAfterMS != 1000 || r.store.LastSequence() != sequence) {
					t.Fatalf("unanswered daemon send = %+v, store %d -> %d", answer, sequence, r.store.LastSequence())
				}
				if asked := d.takeAsked(); !slices.Equal(asked, []string{"INFRA"}) {
					t.Fatalf("the daemon send asked %v, want its project once", asked)
				}
			})
		})
	}
}

func TestPublicReaderNoneWaitsNeedsAFreshAnswerEachTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, d := newPublicReaderRig(t)
		r.suspend(t, ownerMarkTestSession, testRole)
		observed := native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: 7}
		ask := func(what string, published int, wantAsked ...string) error {
			t.Helper()
			err := r.e.ReconcileNoneWaits(t.Context(), ownerMarkTestSession, 0, observed)
			if copies := r.ownerLaneCopies(); len(copies) != published {
				t.Fatalf("%s: %d owner messages, want %d", what, len(copies), published)
			}
			if asked := d.takeAsked(); !slices.Equal(asked, wantAsked) {
				t.Fatalf("%s: asked %v, want %v", what, asked, wantAsked)
			}
			return err
		}
		last := func() native.LaneMessage {
			copies := r.ownerLaneCopies()
			return decodeOwnerLane(t, copies[len(copies)-1])
		}
		if err := ask("first answer", 1, PublicProbeProject); err != nil || last().NoneWaits == nil {
			t.Fatalf("none waits with an answer = %+v, %v", last(), err)
		}
		d.answer(http.StatusServiceUnavailable)
		if err := ask("no answer after an earlier one", 1, PublicProbeProject); !errors.Is(err, ErrUnavailable) || r.e.MarkDecisionsOwed() != 1 {
			t.Fatalf("none waits with no answer = %v, owed %d; want it withheld", err, r.e.MarkDecisionsOwed())
		}
		d.answer(http.StatusOK)
		r.putStoredSend(t, testRole, hiddenProject, "hidden-mail", 5, r.clock.now)
		if err := ask("hidden private mail", 2, PublicProbeProject, hiddenProject); err != nil || last().NoneWaits == nil {
			t.Fatalf("none waits beside private mail = %+v, %v", last(), err)
		}
		d.answer(http.StatusServiceUnavailable)
		if err := ask("hidden mail and no answer", 2, PublicProbeProject, hiddenProject); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("none waits beside unclassified mail = %v; want it withheld", err)
		}
		d.answer(http.StatusOK)
		d.classify(hiddenProject, true)
		if err := ask("public mail", 3, PublicProbeProject, hiddenProject); err != nil || last().Wake == nil || last().NoneWaits != nil {
			t.Fatalf("none waits beside public mail = %+v, %v; want the wake", last(), err)
		}
	})
}

func TestPublicReaderPassWithNoAnswerWakesEverySuspendedSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, d := newPublicReaderRig(t)
		markedAt := r.suspend(t, ownerMarkTestSession, testRole).MarkedAt
		r.suspend(t, "ses_idle", "INFRA.implementer")
		r.suspend(t, "ses_unheld", "")
		r.suspend(t, "ses_live", "INFRA.planner")
		r.suspend(t, "ses_ended", "INFRA.tester")
		r.setEndedMark("ses_ended", 1, 7)
		r.heartbeat("ses_live", "proc-1", r.clock.now)
		logged := r.logWakes()
		r.putStoredSend(t, testRole, hiddenProject, "hidden-mail", 5, r.clock.now.Add(-time.Minute))
		d.answer(http.StatusForbidden)
		wakes := func() map[string]string {
			t.Helper()
			ids := map[string]string{}
			for _, c := range r.ownerLaneCopies() {
				message := decodeOwnerLane(t, c)
				if message.Wake == nil || !message.Wake.OldestWaitingAt.Equal(markedAt) {
					t.Fatalf("unmatched wake = %+v, want the mark's time %s", message, markedAt)
				}
				assertWakeDisclosesNothing(t, c.Body, testRole, hiddenProject, "INFRA", "hidden-mail")
				ids[c.MsgID] = message.Wake.Session
			}
			return ids
		}

		started := time.Now()
		if err := r.e.Pass(t.Context()); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("pass with no answer = %v, want it reported", err)
		}
		if elapsed := time.Since(started); elapsed != 30*time.Second {
			t.Errorf("the pass repeated its reads for %s, want 30s", elapsed)
		}
		want := map[string]string{
			unmatchedID(ownerMarkTestSession): ownerMarkTestSession, unmatchedID("ses_idle"): "ses_idle", unmatchedID("ses_unheld"): "ses_unheld",
		}
		if got := wakes(); !maps.Equal(got, want) {
			t.Fatalf("wakes = %v, want %v", got, want)
		}
		requireWakeLines(t, "the first pass", logged, ownerMarkTestSession, "ses_idle", "ses_unheld")

		if err := r.e.Pass(t.Context()); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("second pass with no answer = %v", err)
		}
		if got := wakes(); !maps.Equal(got, want) {
			t.Fatalf("a second pass in the interval gave %v, want %v", got, want)
		}

		r.clock.now = r.clock.now.Add(r.restoreInterval + time.Second)
		r.heartbeat("ses_live", "proc-1", r.clock.now)
		if err := r.e.Pass(t.Context()); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("pass in the next interval = %v", err)
		}
		for _, sid := range []string{ownerMarkTestSession, "ses_idle", "ses_unheld"} {
			id, err := native.RoleRestoreWakeMsgID(r.wakeKey, sid, ownerMarkTestLane, 7, uint64(r.clock.now.Unix()/3600))
			if err != nil {
				t.Fatal(err)
			}
			want[id] = sid
		}
		if got := wakes(); !maps.Equal(got, want) {
			t.Fatalf("the next interval gave %v, want %v", got, want)
		}
		requireWakeLines(t, "after a repeat and a restore", logged, ownerMarkTestSession, "ses_idle", "ses_unheld")
	})
}

func TestPublicReaderUnmatchedWakeWaitsForExpiredPresence(t *testing.T) {
	type record struct {
		process string
		age     time.Duration
	}
	unreadable := errors.New("the presence stream names no leader")
	for _, row := range []struct {
		name    string
		held    bool
		process string
		claimed time.Duration
		records []record
		err     error
		woken   bool
	}{
		{name: "live", held: true, process: "proc-1", records: []record{{"proc-1", 0}}},
		{name: "past the live window", held: true, process: "proc-1", records: []record{{"proc-1", 5*time.Minute + time.Second}}},
		{name: "a second before expiry", held: true, process: "proc-1", records: []record{{"proc-1", time.Hour - time.Second}}},
		{name: "at expiry", held: true, process: "proc-1", records: []record{{"proc-1", time.Hour}}, woken: true},
		{name: "no record", held: true, process: "proc-1", woken: true},
		{name: "another process present", held: true, process: "proc-1", records: []record{{"proc-1", 2 * time.Hour}, {"proc-2", 10 * time.Minute}}},
		{name: "no role and present", records: []record{{"proc-9", 10 * time.Minute}}},
		{name: "no role and expired", records: []record{{"proc-9", time.Hour}}, woken: true},
		{name: "no process id, claimed within the hour", held: true, claimed: time.Hour - time.Second},
		{name: "no process id, claimed an hour ago", held: true, claimed: time.Hour, woken: true},
		{name: "no process id, expired record and new claim", held: true, records: []record{{"", time.Hour}}, woken: true},
		{name: "unreadable", held: true, process: "proc-1", err: unreadable},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, d := newPublicReaderRig(t)
				r.suspend(t, ownerMarkTestSession, "")
				if row.held {
					putEngineLease(t, r.engineRig, rolelease.Lease{Generation: 1, Role: testRole, Active: &rolelease.Active{
						Pair: rolelease.Pair{Generation: 1, Count: 1}, Side: rolelease.SideListener, Projects: map[string]rolelease.ProjectState{},
						Holder: &rolelease.Holder{Session: ownerMarkTestSession, ClientInstanceID: row.process, LivePushContext: strings.Repeat("c", 64),
							ClaimedAt: rolelease.RecordTime(r.clock.now.Add(-row.claimed))},
					}})
				}
				for _, record := range row.records {
					r.heartbeat(ownerMarkTestSession, record.process, r.clock.now.Add(-record.age))
				}
				r.presenceErr = row.err
				logged := r.logWakes()
				d.answer(http.StatusForbidden)
				if err := r.e.Pass(t.Context()); !errors.Is(err, ErrUnavailable) || row.err != nil && !errors.Is(err, row.err) {
					t.Fatalf("pass with no answer = %v", err)
				}
				copies := r.ownerLaneCopies()
				if !row.woken {
					if len(copies) != 0 {
						t.Fatalf("a session whose presence has not expired got %d wakes", len(copies))
					}
					requireWakeLines(t, row.name, logged)
					return
				}
				if len(copies) != 1 || copies[0].MsgID != unmatchedID(ownerMarkTestSession) {
					t.Fatalf("an expired suspended session got %+v, want its unmatched wake", copies)
				}
				requireWakeLines(t, row.name, logged, ownerMarkTestSession)
			})
		})
	}
}

func TestPublicReaderLogsAnUnmatchedWakeOnceItIsStored(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, d := newPublicReaderRig(t)
		r.suspend(t, ownerMarkTestSession, testRole)
		logged := r.logWakes()
		d.answer(http.StatusForbidden)
		pass := func(what string, engine *Engine, stored int, lines ...string) {
			t.Helper()
			if err := engine.Pass(t.Context()); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("%s: pass = %v", what, err)
			}
			if copies := r.ownerLaneCopies(); len(copies) != stored {
				t.Fatalf("%s: %d stored wakes, want %d", what, len(copies), stored)
			}
			requireWakeLines(t, what, logged, lines...)
		}
		r.notesGate.setFail(rolelease.ErrAnswerLost)
		pass("a lost publication", r.e, 0)
		r.notesGate.setFail(nil)
		r.notes.LoseNextAnswer()
		pass("a stored wake whose answer was lost", r.e, 1)
		other, err := New(r.e.cfg)
		if err != nil {
			t.Fatal(err)
		}
		pass("another replica", other, 1)
		pass("the replica that stored it", r.e, 1, ownerMarkTestSession)
		pass("a later pass", r.e, 1, ownerMarkTestSession)
	})
}

func TestPublicReaderLogsALostPublicationThatNeverLandedOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, d := newPublicReaderRig(t)
		r.suspend(t, ownerMarkTestSession, testRole)
		logged := r.logWakes()
		d.answer(http.StatusForbidden)
		r.notesGate.setFail(rolelease.ErrAnswerLost)
		for pass := range 3 {
			if err := r.e.Pass(t.Context()); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("pass %d = %v", pass, err)
			}
			r.notesGate.setFail(nil)
		}
		requireWakeLines(t, "after two passes that found it stored", logged, ownerMarkTestSession)
	})
}

func TestPublicReaderPassAsksAgainBeforeItWakesAnyone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, d := newPublicReaderRig(t)
		r.suspend(t, ownerMarkTestSession, testRole)
		r.suspend(t, "ses_idle", "INFRA.implementer")
		storedAt := r.clock.now.Add(-time.Minute)
		record := r.putStoredSend(t, testRole, hiddenProject, "hidden-mail", 5, storedAt)

		if err := r.e.Pass(t.Context()); err != nil || len(r.ownerLaneCopies()) != 0 {
			t.Fatalf("pass over private mail = %v with %d wakes, want none", err, len(r.ownerLaneCopies()))
		}
		d.classify(hiddenProject, true)
		d.answer(http.StatusOK, http.StatusServiceUnavailable, http.StatusServiceUnavailable, http.StatusServiceUnavailable)
		started := time.Now()
		if err := r.e.Pass(t.Context()); err != nil {
			t.Fatalf("pass whose repeated reads answered = %v", err)
		}
		if elapsed := time.Since(started); elapsed <= 0 || elapsed >= 30*time.Second {
			t.Errorf("the pass took %s, want a repeat inside its limit", elapsed)
		}
		digest, err := rolelease.RecordDigest(record)
		if err != nil {
			t.Fatal(err)
		}
		id, err := native.RoleWakeMsgID(r.wakeKey, ownerMarkTestSession, ownerMarkTestLane, 7, digest.String())
		if err != nil {
			t.Fatal(err)
		}
		copies := r.ownerLaneCopies()
		if len(copies) != 1 || copies[0].MsgID != id || !decodeOwnerLane(t, copies[0]).Wake.OldestWaitingAt.Equal(storedAt) {
			t.Fatalf("the project that turned public gave %+v, want its own wake %s alone", copies, id)
		}
		if owed := r.e.MarkDecisionsOwed(); owed != 0 {
			t.Errorf("%d decisions stay owed after the reads answered", owed)
		}
	})
}

func TestPublicReaderPassAsksWithNoMailWaiting(t *testing.T) {
	for _, row := range []struct {
		name  string
		named bool
		run   func(*Engine, context.Context) error
		asked []string
		fails bool
	}{
		{name: "minute pass", run: (*Engine).Pass, asked: []string{PublicProbeProject}},
		{name: "start with no answer", run: (*Engine).Start, asked: []string{PublicProbeProject}, fails: true},
		{name: "named-only", named: true, run: (*Engine).Pass},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, d := newPublicReaderRig(t)
				r.suspend(t, ownerMarkTestSession, testRole)
				if row.fails {
					d.answer(http.StatusUnauthorized)
				}
				if row.named {
					r.putStoredSend(t, testRole, hiddenProject, "hidden-mail", 5, r.clock.now)
					d.classify(hiddenProject, true)
					r.e.cfg.IsPublicProject, r.e.cfg.PublicAnswered = nil, nil
				}
				started := time.Now()
				if err := row.run(r.e, t.Context()); errors.Is(err, ErrUnavailable) != row.fails || !row.fails && err != nil {
					t.Fatalf("run = %v, want a missing answer reported: %t", err, row.fails)
				}
				if elapsed := time.Since(started); elapsed != 0 {
					t.Errorf("the run waited %s, want no repeat", elapsed)
				}
				if asked := d.takeAsked(); !slices.Equal(asked, row.asked) {
					t.Errorf("asked %v, want %v", asked, row.asked)
				}
				if copies := r.ownerLaneCopies(); len(copies) != 0 {
					t.Errorf("the run gave %d owner messages, want none", len(copies))
				}
			})
		})
	}
}

func TestPublicReaderHoldsBackOnlyAnOperatorsMove(t *testing.T) {
	r := newEngineRig(t)
	r.gen.state.Copy.Body.RecoveryID = rolelease.BootstrapRecoveryID
	answered := false
	r.e.cfg.IsPublicProject = func(context.Context, string) (bool, error) { return false, errors.New("no answer") }
	r.e.cfg.PublicAnswered = func() bool { return answered }
	first, second := strings.Repeat("a", 32), strings.Repeat("b", 32)
	refuse := func(role, id string, mover rolelease.Mover, want error) {
		t.Helper()
		sequence, writes := r.store.LastSequence(), len(r.journal.Landed())
		if _, err := r.e.PrepareMove(t.Context(), role, id, mover); !errors.Is(err, want) {
			t.Fatalf("%s's move of %s = %v, want %v", mover, role, err, want)
		}
		if r.store.LastSequence() != sequence || len(r.journal.Landed()) != writes {
			t.Fatalf("%s's refused move of %s wrote", mover, role)
		}
	}
	prepare := func(role, id string, mover rolelease.Mover) {
		t.Helper()
		activating, err := r.e.PrepareMove(t.Context(), role, id, mover)
		if err != nil || activating.ActivationID != id || activating.Mover != mover || activating.Phase != rolelease.PhasePrepared {
			t.Fatalf("%s's move of %s = %+v, %v", mover, role, activating, err)
		}
		record, err := rolelease.ReadRoleRecord(t.Context(), r.store, 1, role)
		if err != nil || record.State != rolelease.RecordPrepared {
			t.Fatalf("%s after its prepare reads %q, %v", role, record.State, err)
		}
		if _, head, err := r.e.controlHead(t.Context(), 1, role); err != nil || head == nil || head.Closed != id {
			t.Fatalf("CONTROL head of %s = %+v, %v; want it closed by the move", role, head, err)
		}
	}

	refuse("INFRA.implementer", first, rolelease.MoverFirstUse, rolelease.ErrGateClosed)
	moved, err := rolelease.EncodeAccountsMoved(rolelease.AccountsMovedKey, rolelease.AccountsMoved{MovedAt: r.clock.now})
	if err != nil {
		t.Fatal(err)
	}
	r.store.Put(rolelease.AccountsMovedKey, moved)
	refuse(testRole, first, rolelease.MoverOperator, ErrUnavailable)
	prepare("INFRA.implementer", first, rolelease.MoverFirstUse)

	answered = true
	prepare(testRole, first, rolelease.MoverOperator)
	sequence := r.store.LastSequence()
	r.clock.now = r.clock.now.Add(time.Second)
	prepare(testRole, first, rolelease.MoverOperator)
	if r.store.LastSequence() != sequence {
		t.Fatal("a repeated prepare wrote again")
	}
	answered = false
	prepare(testRole, first, rolelease.MoverOperator)
	if r.store.LastSequence() != sequence {
		t.Fatal("resuming an in-flight prepare without Dispatch wrote again")
	}
	refuse("INFRA.architect", second, rolelease.MoverOperator, ErrUnavailable)
	answered = true
	refuse(testRole, second, rolelease.MoverOperator, rolelease.ErrConflictingPreparation)
	r.e.cfg.IsPublicProject, r.e.cfg.PublicAnswered = nil, nil
	prepare("INFRA.planner", second, rolelease.MoverOperator)
	prepare("INFRA.tester", second, rolelease.MoverFirstUse)
}
