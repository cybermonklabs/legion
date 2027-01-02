package nativeclient_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func wantIDAlone(t testing.TB, p *post) {
	t.Helper()
	if got := senderOf(t, p); len(got) != 1 || got["session_id"] != mySession {
		t.Errorf("the message names the sender %v, want the session's id alone", got)
	}
	for _, own := range []string{sender.Machine, sender.Cwd, sender.Title} {
		if strings.Contains(p.Body, own) {
			t.Errorf("the message shows %q", own)
		}
	}
}

func TestOwnSend_WithoutTheWordTheCallerUsesTheListener(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME")
		r.config.Rights.OwnSends = false
		r.start(t)
		after(time.Second)
		for _, send := range []func() (*nativeclient.OwnSend, error){
			func() (*nativeclient.OwnSend, error) {
				return r.SendToAgent(sender, toOther, secretText, named(1))
			},
			func() (*nativeclient.OwnSend, error) {
				return r.SendToTeam(sender, "notifications.team.builders", secretText, named(1))
			},
			func() (*nativeclient.OwnSend, error) {
				return r.SendToRole(sender, toReviewer, secretText, named(1))
			},
		} {
			m, err := send()
			if _, isRefusal := errors.AsType[*native.SessionSendRefused](err); m != nil || isRefusal || !errors.Is(err, nativeclient.ErrNotOwnSends) {
				t.Errorf("the call gives %v and %v, want ErrNotOwnSends", m, err)
			}
		}
		after(time.Minute)
		wantPosts(t, box, 0)
	})
}

// A message that the session has taken stays kept when the token's word goes away, and goes on over the same connection.
func TestOwnSend_AKeptMessageOutlivesTheWord(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME")
		r.start(t)
		after(time.Second)
		m := toAgent(t, r, 1)
		after(native.SessionSendAnswerWaitMs * time.Millisecond)
		without := sendRights(t, "ACME")
		without.OwnSends = false
		r.SetRights(without)
		box.answer(storesAll)
		if _, err := r.SendToAgent(sender, toOther, secretText, named(2)); !errors.Is(err, nativeclient.ErrNotOwnSends) {
			t.Errorf("a new message gets %v, want ErrNotOwnSends", err)
		}
		after(time.Minute)
		wantSend(t, m, native.SessionSendStored, "", true, false)
		if r.svc.conns != 1 {
			t.Errorf("the word alone made %d connections", r.svc.conns)
		}
	})
}

// A message that was said under two projects shows neither title, directory nor machine, before and after one is lost.
func TestOwnSend_AMessageUnderTwoProjectsShowsTheIDAloneOnceOneIsLost(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME", "OPS")
		r.start(t)
		after(time.Second)
		m := toAgent(t, r, 1)
		after(time.Second)
		r.SetRights(sendRights(t, "ACME"))
		box.answer(storesAll)
		after(time.Minute)
		wantSend(t, m, native.SessionSendStored, "", true, false)
		all := wantPosts(t, box, 2)
		if all[1].Subject != all[0].Subject || all[1].Body != all[0].Body {
			t.Errorf("the message changes from %+v to %+v", all[0], all[1])
		}
		wantIDAlone(t, all[0])
		wantIDAlone(t, all[1])
	})
}

// A message whose one project is lost before any try goes out under no project, with the session's id alone.
func TestOwnSend_AMessageOfALostProjectGoesOutUnderNone(t *testing.T) {
	for name, to := range map[string]native.AgentSendTarget{"by itself": toOther, "as named": {Session: otherSession, Project: "ACME"}} {
		t.Run(name, func(t *testing.T) {
			plays(t, func(t *testing.T) {
				r, box := newSendRig(t, "ACME")
				box.answer(storesAll)
				r.svc.refuse = errors.New("no server answers")
				r.start(t)
				after(time.Second)
				m, err := r.SendToAgent(sender, to, secretText, named(1))
				if err != nil {
					t.Fatal(err)
				}
				r.SetRights(sendRights(t, "OPS"))
				r.svc.with(func() { r.svc.refuse = nil })
				after(time.Minute)
				wantSend(t, m, native.SessionSendStored, "", true, false)
				p := wantPosts(t, box, 1)[0]
				if p.Subject != "notifications.agent._."+otherSession {
					t.Errorf("the message goes to %s, want it under no project", p.Subject)
				}
				wantIDAlone(t, p)
			})
		})
	}
}

// A message that the log has not taken follows each loss: it stays with its project while the session has it, and goes
// out under none once that is lost too.
func TestOwnSend_ASecondLostProjectCountsAsTheFirst(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME", "OPS")
		box.answer(func(*post, int) *postReply {
			return &postReply{body: []byte(`{"error":{"code":400,"err_code":10077,"description":"maximum messages exceeded"}}`)}
		})
		r.start(t)
		after(time.Second)
		m, err := r.SendToAgent(sender, native.AgentSendTarget{Session: otherSession, Project: "OPS"}, secretText, named(1))
		if err != nil {
			t.Fatal(err)
		}
		after(time.Second)
		wantAt := func(project string) {
			t.Helper()
			all := box.posts()
			p := all[len(all)-1]
			if p.Subject != "notifications.agent."+project+"."+otherSession {
				t.Errorf("the message goes to %s, want it under %s", p.Subject, project)
			}
			wantIDAlone(t, p)
		}
		r.SetRights(sendRights(t, "OPS"))
		after(time.Minute)
		wantAt("OPS")
		r.SetRights(sendRights(t, "THIRD"))
		box.answer(storesAll)
		after(time.Minute)
		wantSend(t, m, native.SessionSendStored, "", true, false)
		wantAt("_")
	})
}

// Rights that cannot be read say nothing against the message. It stays kept until the session has others.
func TestOwnSend_RightsThatCannotBeReadKeepTheMessage(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME")
		r.start(t)
		after(time.Second)
		m, err := r.SendToRole(sender, toReviewer, secretText, named(1))
		if err != nil {
			t.Fatal(err)
		}
		after(time.Second)
		unreadable := sendRights(t, "OPS")
		unreadable.Authority = "{"
		r.SetRights(unreadable)
		after(time.Minute)
		wantSend(t, m, native.SessionSendAgain, native.SessionSendWaitUnavailable, false, true)
		wantPosts(t, box, 1)
		wantWarning(t, r, "the session's rights")
		r.SetRights(sendRights(t, "OPS"))
		box.answer(func(*post, int) *postReply {
			return &postReply{body: must(native.EncodeRoleSendAnswer(native.RoleSendAnswer{
				PublicationID: "publish." + sendID(1), Outcome: native.RoleSendOutcomeStored, EventID: "e1",
			}))}
		})
		after(time.Minute)
		wantSend(t, m, native.SessionSendStored, "", true, false)
	})
}

// A message that the log may hold keeps its address and its name there when its project is lost, so the log never
// stores it twice, and shows the session's id alone.
func TestOwnSend_AMessageInDoubtKeepsItsNameWhenItsProjectIsLost(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME")
		r.start(t)
		after(time.Second)
		m := toAgent(t, r, 1)
		after(time.Second)
		r.SetRights(sendRights(t, "OPS"))
		after(time.Minute)
		r.SetRights(sendRights(t, "ACME"))
		box.answer(storesAll)
		after(time.Minute)
		wantSend(t, m, native.SessionSendStored, "", true, false)
		all := box.posts()
		if len(all) < 3 {
			t.Fatalf("%d tries went out, want one or more under each rights", len(all))
		}
		for _, p := range all[1:] {
			if p.Subject != all[0].Subject || p.Header.Get(native.HeaderNatsMsgID) != all[0].Header.Get(native.HeaderNatsMsgID) {
				t.Errorf("the log takes %s %v for another message than %s %v", p.Subject, p.Header, all[0].Subject, all[0].Header)
			}
			if len(p.Body) > len(all[0].Body) {
				t.Errorf("the message grew from %d to %d bytes", len(all[0].Body), len(p.Body))
			}
			wantIDAlone(t, p)
		}
	})
}

func TestOwnSend_MoreProjectsChangeNothingOfAMessage(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME")
		r.start(t)
		after(time.Second)
		toAgent(t, r, 1)
		after(time.Second)
		r.SetRights(sendRights(t, "ACME", "OPS"))
		after(time.Second)
		all := wantPosts(t, box, 2)
		if all[1].Subject != all[0].Subject || all[1].Body != all[0].Body {
			t.Errorf("the message changes from %+v to %+v", all[0], all[1])
		}
	})
}

// A request to the role service states the rights of its connection, so new rights form it anew under the same name.
func TestOwnSend_AMessageToARoleIsFormedAnewUnderNewRights(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME")
		box.answer(func(_ *post, n int) *postReply {
			if n == 1 {
				return nil
			}
			return &postReply{body: must(native.EncodeRoleSendAnswer(native.RoleSendAnswer{
				PublicationID: "publish." + sendID(1), Outcome: native.RoleSendOutcomeStored, EventID: "e1",
			}))}
		})
		r.start(t)
		after(time.Second)
		m, err := r.SendToRole(sender, toReviewer, secretText, named(1))
		if err != nil {
			t.Fatal(err)
		}
		after(time.Second)
		next := sendRights(t, "ACME", "OPS")
		r.SetRights(next)
		after(time.Second)
		wantSend(t, m, native.SessionSendStored, "", true, false)
		all := wantPosts(t, box, 2)
		for i, under := range []nativeclient.Rights{r.config.Rights, next} {
			want, err := native.RoleSendSubject(native.RoleCallerSession, mySession, under.Context)
			if err != nil {
				t.Fatal(err)
			}
			request, err := native.DecodeRoleSendRequest([]byte(all[i].Body))
			if err != nil {
				t.Fatal(err)
			}
			if all[i].Subject != want || request.PublicationID != "publish."+sendID(1) || len(request.Authority.Scope.Projects) != len(under.Projects) {
				t.Errorf("try %d goes to %s as %s under %v, want %s", i+1, all[i].Subject, request.PublicationID, request.Authority.Scope, want)
			}
		}
	})
}

// A permissions error names one subject. It ends the messages of that subject alone, and no later one: a new token can
// bring the right.
func TestOwnSend_APermissionsErrorRefusesTheMessagesOfItsSubjectAlone(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME")
		r.start(t)
		after(time.Second)
		refused := toAgent(t, r, 1)
		longer, err := r.SendToAgent(sender, native.AgentSendTarget{Session: otherSession + "0"}, secretText, named(2))
		if err != nil {
			t.Fatal(err)
		}
		after(time.Second)
		subject := box.posts()[0].Subject
		r.svc.conn.events.Failed(fmt.Errorf("%w: Permissions Violation for Publish to %q", nats.ErrPermissionViolation, subject))
		r.svc.conn.events.Failed(fmt.Errorf("%w: Permissions Violation for Subscription to %q", nats.ErrPermissionViolation, subject+"0"))
		after(time.Second)
		wantSend(t, refused, native.SessionSendRefusedForGood, native.SessionSendRefusalOutsideGrant, true, false)
		wantSend(t, longer, native.SessionSendAgain, "", false, true)
		box.answer(storesAll)
		later := toAgent(t, r, 3)
		after(time.Minute)
		wantSend(t, later, native.SessionSendStored, "", true, false)
		wantSend(t, longer, native.SessionSendStored, "", true, false)
	})
}

// On the old path no connection comes any more, so every kept message ends at once and its caller hears it.
func TestOwnSend_TheOldPathGivesUpWhatIsKept(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, _ := newSendRig(t, "ACME")
		r.start(t)
		after(time.Second)
		m := toAgent(t, r, 1)
		after(time.Second)
		r.svc.lose(nativeclient.ErrOldPath)
		after(time.Minute)
		wantSend(t, m, native.SessionSendAgain, native.SessionSendWaitUnavailable, true, true)
		if _, err := r.SendToAgent(sender, toOther, secretText, named(2)); !errors.Is(err, nativeclient.ErrNotOwnSends) {
			t.Errorf("a new message gets %v, want ErrNotOwnSends", err)
		}
	})
}
