package roleservice_test

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/holdermail"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type listenerCalls struct{ *scene }

func throughListener(by native.VerifiedDelegatedCaller) rolelease.Caller {
	caller := agent(by.Session)
	caller.Context, caller.Projects = "", by.Scope.Projects
	return caller
}

func (c listenerCalls) Holders(context.Context, native.RoleHoldersRequest) (native.RoleHoldersAnswer, error) {
	return native.RoleHoldersAnswer{Result: native.RoleHoldersResultPage}, nil
}

func (c listenerCalls) Catchup(ctx context.Context, by native.VerifiedDelegatedCaller, ask native.RoleCatchupRequest) (native.RoleCatchupAnswer, error) {
	return c.engine.Page(ctx, throughListener(by), ask), nil
}

func (c listenerCalls) Receipt(ctx context.Context, by native.VerifiedDelegatedCaller, ask native.RoleReceiptRequest) (native.RoleEndAnswer, error) {
	return c.engine.Receipt(ctx, throughListener(by), ask, noListener), nil
}

func (c listenerCalls) Refuse(ctx context.Context, by native.VerifiedDelegatedCaller, ask native.RoleRefuseRequest) (native.RoleEndAnswer, error) {
	return c.engine.Refuse(ctx, throughListener(by), ask, noListener), nil
}

type listenerLog struct {
	copies []string
	places map[string]uint64
}

func (l *listenerLog) Caller(session string) (native.VerifiedDelegatedCaller, bool) {
	return native.VerifiedDelegatedCaller{Session: session, Scope: native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{"ACME"}}}, true
}

func (l *listenerLog) Store(_ context.Context, m holdermail.Message) error {
	l.copies = append(l.copies, m.Copy.Copy)
	if l.places == nil {
		l.places = map[string]uint64{}
	}
	l.places[m.Copy.Copy] = m.Copy.Seq
	return nil
}

func (l *listenerLog) TellGap(context.Context, string, native.HeldRole, uint64) error { return nil }

func (l *listenerLog) Refusal(string, contracts.Envelope) string { return "" }

func (*listenerLog) ServedHere(context.Context, native.HeldRole) bool { return false }

func TestAListenerKeepsEachMessageWhileNobodyCanJudgeACopy(t *testing.T) {
	const quote = `{"reply_block":{"node":"comment/7","text":"said elsewhere"}}`
	for _, row := range []struct {
		what           string
		issue, payload string
		copy           int
		restarted      bool
	}{
		{"a copy that names a project that nobody can judge", "SECRET-1", `{}`, 0, false},
		{"a comment with a quote, while nobody can say which projects are private", "ACME-7", quote, 0, false},
		{"a copy behind such a one, asked for by a listener that has just started", "SECRET-1", `{}`, 1, true},
	} {
		t.Run(row.what, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, a := plainScene(t), agent(sessionA)
				a.Context = ""
				s.holds(a)
				held := s.epochOf(a)
				s.world.Private("SECRET", rolelease.Yes)
				s.send(dispatch, "m-1", eventIn(t, "m-1", row.issue, "comment.created", row.payload))
				s.send(dispatch, "m-2", eventIn(t, "m-2", "ACME-2", "comment.created", `{}`))
				log := &listenerLog{}
				started := func() *holdermail.Reader {
					r := holdermail.New(listenerCalls{s}, log, holdermail.Options{Clock: clock.Real(), Logger: slog.New(slog.DiscardHandler)})
					t.Cleanup(r.Stop)
					return r
				}
				r := started()
				r.Push(native.RolePassMail{HeldRole: held, Session: a.Session})
				synctest.Wait()
				if len(log.copies) != 2 {
					t.Fatalf("the listener stored %q, want both copies", log.copies)
				}
				if row.restarted {
					r = started()
				}
				asked := log.copies[row.copy]
				s.world.Private("SECRET", rolelease.Unknown)
				if got := r.Judge(t.Context(), a.Session, held, asked, 1); got != holdermail.Wait {
					t.Errorf("while nobody can judge it the verdict is %d, want that the message waits", got)
				}
				if row.restarted && r.Done(t.Context(), a.Session, held, asked, log.places[asked]) {
					t.Error("the receipt counts as taken, and the service never got it")
				}
				s.world.Private("SECRET", rolelease.Yes)
				if s.read(a); !slices.ContainsFunc(s.copies, func(c native.RoleMailCopy) bool { return c.Copy == asked }) {
					t.Fatalf("the mailbox holds %+v, want %s among them", s.copies, asked)
				}
				if row.restarted {
					if !r.Done(t.Context(), a.Session, held, asked, log.places[asked]) {
						t.Error("once everything can be judged the receipt is not taken")
					}
				} else if got := r.Judge(t.Context(), a.Session, held, asked, 1); got != holdermail.Give {
					t.Errorf("once everything can be judged the verdict is %d, want that the message is given out", got)
				}
			})
		})
	}
}
