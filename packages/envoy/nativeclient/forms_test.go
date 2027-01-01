package nativeclient_test

import (
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

func TestTheHostIsToldOfTheWholeHolder(t *testing.T) {
	t.Parallel()
	seen := time.Date(1999, 12, 31, 23, 59, 50, 0, time.UTC).UnixMilli()
	holder := native.RoleLeaseHolder{Session: otherSession, ClientInstanceID: "other", HolderState: native.HolderUnresponsive, LastSeen: &seen}
	gone := holder
	gone.HandedBack = true
	for _, run := range []struct {
		name   string
		word   nativeclient.WordKind
		holder native.RoleLeaseHolder
		answer func(q request) []byte
	}{
		{"by the answer to a claim", nativeclient.WordPending, gone, func(q request) []byte {
			if q.Verb != native.RoleCallVerbClaim {
				return nil
			}
			return claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, Holder: &gone})
		}},
		{"by the answer to a read", nativeclient.WordLost, holder, func(q request) []byte {
			if q.Verb != native.RoleCallVerbRead {
				return nil
			}
			return leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultLease, Holder: &holder, HolderEpoch: 5000})
		}},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, _ int) *treatment { return &treatment{answer: run.answer(q)} }
				r.start(t)
				after(time.Second)
				if old := r.svc.leaseOf(reviewer).epoch; old != 0 {
					r.svc.take(reviewer)
					pushRaw(r, reviewer.Name, old)
				}
				after(time.Second)
				words := wordsOf(r, reviewer)
				if len(words) == 0 || words[len(words)-1].Kind != run.word {
					t.Fatalf("the words are %+v, want %q at last", words, run.word)
				}
				if got := words[len(words)-1].Holder; !reflect.DeepEqual(got, &run.holder) {
					t.Errorf("the host is told of the holder %+v, want %+v", got, run.holder)
				}
			})
		})
	}
}

func TestARoleWhoseNameTheContractsRefuseIsRefused(t *testing.T) {
	t.Parallel()
	for _, role := range []nativeclient.Role{{Project: "ACME"}, {Project: "ACME", Name: "ACME.reviewer"}, {Project: "acme", Name: "reviewer"}} {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, role)
			if s, err := nativeclient.Start(r.config); err == nil {
				s.Close()
				t.Errorf("a session started with the role %+v", role)
			}
			r = newRig(t)
			r.start(t)
			if err := r.Claim(role, false); err == nil {
				t.Errorf("the role %+v was claimed", role)
			}
		})
	}
}

func TestASessionWhoseIDTheContractsRefuseDoesNotStart(t *testing.T) {
	t.Parallel()
	for _, id := range []string{strings.Repeat("a", native.NativeSessionIDMaxBytes+1), "a session"} {
		for _, with := range []func(*nativeclient.Config){
			func(c *nativeclient.Config) { c.Session = id }, func(c *nativeclient.Config) { c.PreviousSession = id },
		} {
			r := newRig(t)
			with(&r.config)
			if s, err := nativeclient.Start(r.config); err == nil {
				s.Close()
				t.Errorf("a session started with the ids %q and %q", r.config.Session, r.config.PreviousSession)
			} else if !strings.Contains(err.Error(), id) {
				t.Errorf("the error is %q, want one that names %q", err, id)
			}
		}
	}
}

func TestTheHeartbeatCarriesTheWholePresence(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		want := native.Presence{
			Plugin: "test", PluginVersion: "1", MachineID: "m", Host: "h", Dir: "/", Title: "t", Capabilities: []string{"role-mail", "steer"},
			TmuxPlace: &native.TmuxPlace{
				Socket: "/tmp/tmux", ServerPID: "7", SessionName: "s", WindowID: "@1", WindowIndex: 3, WindowName: "w", PaneID: "%2", PaneIndex: 4, Layout: "tiled", Zoomed: true,
			},
		}
		r.config.Presence = func() native.Presence { return want }
		r.start(t)
		after(time.Second)
		want.SessionID, want.ClientInstanceID = mySession, myProcess
		beats := r.svc.sent(native.HeartbeatVerb, nativeclient.Role{})
		if len(beats) == 0 || !reflect.DeepEqual(beats[0].beat.Presence, &want) {
			t.Errorf("the heartbeats are %+v, want the presence %+v: %s", beats, want, r.logs)
		}
	})
}

func TestTheRightsStateWhatTheSignInForbids(t *testing.T) {
	t.Parallel()
	for _, readOnly := range []bool{true, false} {
		text, answer := signIn(t, "", 0)
		answer.ReadOnly, answer.ApproveOnly = readOnly, !readOnly
		if readOnly {
			text = strings.Replace(text, `"read_only":false`, `"read_only":true`, 1)
		} else {
			text = strings.Replace(text, `"approve_only":false`, `"approve_only":true`, 1)
		}
		got, err := nativeclient.NewRights(mySession, answer)
		if want := `{"scope":` + text + `}`; err != nil || got.Authority != want {
			t.Errorf("the calls state %s (%v), want %s", got.Authority, err, want)
		}
	}
}
