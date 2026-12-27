package roleservice_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	passLane     = "notifications.envoy.ownerwake.owner-1"
	senderNotice = "notice.role."
	ownerWake    = "envoy-roles:wake:"
	roleWake     = "legion.wake.role."
	noneWaits    = "envoy-roles:nonewaits:"
)

func acme(name string) rolelease.Role { return rolelease.Role{Project: "ACME", Name: name} }

// passScene is a world with one engine on it, whose log and series a test reads. Its time and the secret
// of its wakes are fixed, so that every world makes the same calls with the same ids.
type passScene struct {
	*testing.T
	world    *storetest.World
	engine   *roleservice.Engine
	registry *metrics.Registry
	signals  *roleservice.Signals
	log      bytes.Buffer
}

func newPassScene(t *testing.T) *passScene {
	s := &passScene{T: t, world: storetest.NewWorld(time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)), registry: metrics.New()}
	put(t, &s.world.Links, "wake-key", strings.Repeat("k", 32))
	s.signals = roleservice.NewSignals(s.registry)
	s.engine = s.on(s.world.Stores())
	return s
}

// on is another replica, whose stores a test can change.
func (s *passScene) on(stores roleservice.Stores) *roleservice.Engine {
	log := slog.New(slog.NewTextHandler(&s.log, &slog.HandlerOptions{Level: slog.LevelError}))
	return roleservice.New(stores, roleservice.Options{Now: s.world.Now, Logger: log, Signals: s.signals})
}

func (s *passScene) pass() {
	s.Helper()
	if err := s.engine.Pass(s.Context()); err != nil {
		s.Fatalf("Pass = %v", err)
	}
}

// claims makes a session that runs the holder of a role.
func (s *passScene) claims(role, session, mode string) uint64 {
	s.Helper()
	s.world.Seen(session, "p")
	by := agent(session)
	by.Context = strings.Repeat("c", 64)
	answer := s.world.Engine().Claim(s.Context(), by, native.RoleClaimRequest{Role: role, Project: "ACME", ClientInstanceID: "p", Mode: mode})
	if answer.Result != native.RoleClaimResultHeld {
		s.Fatalf("the claim of %s by %s = %+v", role, session, answer)
	}
	return answer.HolderEpoch
}

func (s *passScene) releases(role, session, mode string, epoch uint64) {
	s.Helper()
	ask := native.RoleReleaseRequest{Mode: mode, HeldRole: native.HeldRole{Role: role, Project: "ACME", HolderEpoch: epoch}}
	if answer := s.world.Engine().Release(s.Context(), agent(session), ask); answer.Result != native.RoleEndResultDone {
		s.Fatalf("the release of %s = %+v", role, answer)
	}
}

func (s *passScene) marks(session string, number uint64) {
	s.world.Gone(session, "p")
	s.world.Mark(session, rolelease.Mark{
		Stands: rolelease.Yes, Number: number, Actor: "actor-1", Lane: passLane, Sees: native.Visibility{Known: true, Projects: []string{"ACME"}},
	})
}

func randomID(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:16])
}

var storedSender = rolelease.Sender{Kind: rolelease.CallerSession, Principal: "person-1", Session: "ses_sender"}

// stores puts a message that names these projects into the mailbox of a role, and returns its subject.
func (s *passScene) stores(role, id string, projects ...string) string {
	s.Helper()
	return s.storesAs(acme(role).Mailbox()+"."+rolelease.CopyID(storedSender, id, acme(role)), s.recordOf(role, id, projects...))
}

func (s *passScene) recordOf(role, id string, projects ...string) string {
	s.Helper()
	record, err := rolelease.NewCopy(rolelease.Message{
		To: acme(role), From: storedSender, ID: id, Origin: "envoy.roles.v1.send.session.ses_sender.c", Mentions: rolelease.Mentions{Projects: projects, Placed: true},
		NoticeID: randomID(role + id), NoticeEventID: randomID(role + id + "event"),
	})
	if err != nil {
		s.Fatal(err)
	}
	text, err := rolelease.EncodeCopy(record)
	if err != nil {
		s.Fatal(err)
	}
	return string(text)
}

func (s *passScene) storesAs(subject, record string) string {
	s.Helper()
	header := map[string]string{"Envoy-Role-Copy": base64.StdEncoding.EncodeToString([]byte(record))}
	body := `{"event_id":"e1","source":"envoy","source_event_id":"s1","topic":"notifications.role.reviewer","dedupe_key":"k1","payload_summary":"hello","payload":"hello"}`
	if err := s.world.Mail.Put(s.Context(), subject, header, []byte(body)); err != nil {
		s.Fatal(err)
	}
	return subject
}

func (s *passScene) waiting(role string) int {
	s.Helper()
	subjects, err := s.world.Mail.Subjects(s.Context(), rolemailbox.Name(acme(role).Mailbox()))
	if err != nil {
		s.Fatal(err)
	}
	return len(subjects)
}

// stored counts the stored messages whose id starts so, and whose text holds this.
func (s *passScene) stored(id, text string) int {
	n := 0
	for _, notice := range s.world.Notices() {
		if strings.HasPrefix(notice.ID, id) && strings.Contains(string(notice.Body), text) {
			n++
		}
	}
	return n
}

func (s *passScene) signal(series string) float64 {
	s.Helper()
	name, _, _ := strings.Cut(series, "{")
	for line := range strings.Lines(string(s.registry.Text(name))) {
		if value, ok := strings.CutPrefix(line, series+" "); ok {
			var number float64
			if _, err := fmt.Sscan(value, &number); err != nil {
				s.Fatal(err)
			}
			return number
		}
	}
	s.Fatalf("no series %s", series)
	return 0
}

func record(t *testing.T, bucket roleservice.Bucket, key string) roleservice.Record {
	t.Helper()
	got, err := bucket.Read(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestAPassWakesTheOwnerOfARoleThatOnlyAKeyKeeps(t *testing.T) {
	s := newPassScene(t)
	suspendedByKey(s)
	s.stores("reviewer", "m1")
	s.pass()
	if owner, role := s.stored(ownerWake, ""), s.stored(roleWake, ""); owner != 1 || role != 0 {
		t.Errorf("%d wakes of the owner and %d of the role, want 1 and 0", owner, role)
	}
}

func TestThePassesReadEachCopyOnce(t *testing.T) {
	s := newPassScene(t)
	s.world.Private("OTHER", rolelease.No)
	s.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
	const copies = 3000
	for i := range copies - 1 {
		s.stores("reviewer", fmt.Sprint("hidden", i), "OTHER")
	}
	var reads atomic.Int64
	engine := s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == "Mail.Read" {
			reads.Add(1)
		}
		return do()
	}))
	pass := func() (pushes int, read int64) {
		before := reads.Load()
		if err := engine.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		return len(s.world.Pushes()), reads.Load() - before
	}
	hidden, first := pass()
	s.stores("reviewer", "seen")
	seen, second := pass()
	if hidden != 0 || seen != 1 {
		t.Errorf("%d pushes for copies that the holder may not see, and %d once it may see the last one; want 0 and 1", hidden, seen)
	}
	s.marks("ses_a", 1)
	if _, third := pass(); first != copies-1 || second != 1 || third != 0 {
		t.Errorf("three passes read %d, %d and %d copies, want the %d there, the new one, and none", first, second, third, copies-1)
	}
}

func TestALaterMessageMakesNoSecondWakeInTheSameHour(t *testing.T) {
	s := newPassScene(t)
	for i := range 10 {
		s.stores("reviewer", fmt.Sprint("m", i))
		s.pass()
	}
	if wakes := s.stored(roleWake, "reviewer"); wakes != 1 {
		t.Errorf("%d wakes while the first message waits, want 1", wakes)
	}
}

func TestAMessageWhoseSenderCannotBeToldStaysAndStopsNoPush(t *testing.T) {
	s := newPassScene(t)
	s.stores("reviewer", "old")
	s.world.Pass(72 * time.Hour)
	s.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
	s.stores("reviewer", "young")
	engine := s.on(storetest.Around(s.world.Stores(), refuses("Notices.Store")))
	if err := engine.Pass(t.Context()); err == nil {
		t.Error("a pass that cannot tell a sender is whole")
	}
	if s.waiting("reviewer") != 2 || len(s.world.Pushes()) != 1 {
		t.Errorf("%d copies wait and %d pushes went out, want 2 and 1", s.waiting("reviewer"), len(s.world.Pushes()))
	}
}

// busy is a world in which a pass has every kind of work, for several roles each. One of the suspended
// sessions' roles has only its key.
func busy(t *testing.T) (*passScene, []work) {
	s := newPassScene(t)
	var all []work
	epochs := map[string]uint64{}
	for i := range 3 {
		mail, released := fmt.Sprint("mail", i), fmt.Sprint("released", i)
		s.stores(mail, "old")
		s.releases(released, "ses_r", native.RoleReleaseModeRelease, s.claims(released, "ses_r", native.RoleClaimModeSoft))
		all = append(all, work{mail, func() bool {
			return s.stored(senderNotice+randomID(mail+"old"), "") == 1 && s.stored(roleWake, mail) >= 1 && s.waiting(mail) == 1
		}}, work{released, func() bool { return !record(t, &s.world.Leases, "ACME."+released).Found }})
	}
	s.world.Pass(72 * time.Hour)
	for i := range 3 {
		s.stores(fmt.Sprint("mail", i), "young")
		role, session := fmt.Sprint("suspended", i), fmt.Sprint("ses_s", i)
		epochs[role] = s.claims(role, session, native.RoleClaimModeSoft)
		s.marks(session, 5)
		all = append(all, work{role, func() bool {
			return record(t, &s.world.Links, "suspended.ACME."+role).Found && s.stored(noneWaits, session) == 1
		}})
	}
	key, err := rolelease.EncodeSuspendedRole(rolelease.SuspendedRole{
		Role: acme("suspended0"), Session: "ses_s0", Process: "p", Principal: "person-1", Epoch: epochs["suspended0"], Mark: 5,
	})
	if err != nil {
		t.Fatal(err)
	}
	put(t, &s.world.Links, "suspended.ACME.suspended0", string(key))
	lease := record(t, &s.world.Leases, "ACME.suspended0")
	if landed, err := s.world.Leases.Delete(t.Context(), "ACME.suspended0", lease.Revision); err != nil || !landed {
		t.Fatalf("lose a lease: %t (%v)", landed, err)
	}
	return s, all
}

// work is what a pass has to do for one role.
type work struct {
	role string
	done func() bool
}

func left(all []work) []string {
	var roles []string
	for _, w := range all {
		if !w.done() {
			roles = append(roles, w.role)
		}
	}
	return roles
}

func put(t *testing.T, bucket roleservice.Bucket, key, value string) {
	t.Helper()
	if landed, err := bucket.Write(t.Context(), key, []byte(value), record(t, bucket, key).Revision); err != nil || !landed {
		t.Fatalf("write %s: %t (%v)", key, landed, err)
	}
}

func TestAnErrorAtOneStoreCallStopsNoOtherRole(t *testing.T) {
	clean, all := busy(t)
	calls := &oneLoss{made: map[storetest.Call]int{}}
	if err := clean.on(storetest.Around(clean.world.Stores(), calls.hook)).Pass(t.Context()); err != nil || left(all) != nil {
		t.Fatalf("without an error Pass = %v, and it leaves %v", err, left(all))
	}
	for call, times := range calls.made {
		for nth := 1; nth <= times; nth++ {
			what := fmt.Sprintf("the loss of %s %s, time %d", call.Name, call.Key, nth)
			s, all := busy(t)
			loss := &oneLoss{call: call, nth: nth, made: map[storetest.Call]int{}}
			engine := s.on(storetest.Around(s.world.Stores(), loss.hook))
			err := engine.Pass(t.Context())
			loss.end()
			if roles := left(all); len(roles) > 1 {
				t.Errorf("%s leaves the work of %v (Pass = %v)", what, roles, err)
			}
			s.world.Pass(time.Hour)
			if err := engine.Pass(t.Context()); err != nil || left(all) != nil {
				t.Errorf("the pass after %s = %v, and leaves the work of %v", what, err, left(all))
			}
		}
	}
}

func TestMailThatCannotBeReadIsCountedAndStopsNothing(t *testing.T) {
	s := newPassScene(t)
	noRole := s.storesAs("notifications.envoy.mailbox.role.acme.reviewer.c0", "{}")
	undecodable := s.storesAs(acme("reviewer").Mailbox()+".c1", "{}")
	s.stores("reviewer", "m1")
	s.world.Mail.Break(s.stores("tester", "broken"), true)
	s.stores("tester", "m2")
	s.pass()
	for _, role := range []string{"reviewer", "tester"} {
		if s.stored(roleWake, role) != 1 {
			t.Errorf("the copy that cannot be read stops the wake of %s", role)
		}
	}
	s.wants(unreadableSeries, 3)
	for _, name := range []string{strings.TrimSuffix(noRole, ".c0"), undecodable[len(undecodable)-2:], "ACME.tester"} {
		if !strings.Contains(s.log.String(), name) {
			t.Errorf("no error names %s:\n%s", name, &s.log)
		}
	}
	s.world.Pass(72 * time.Hour)
	s.pass()
	if s.waiting("reviewer") != 1 || s.waiting("tester") != 1 {
		t.Errorf("after 72 hours %d and %d copies are left, want the one of each role that cannot be read", s.waiting("reviewer"), s.waiting("tester"))
	}
	s.wants(unreadableSeries, 3)
}

func TestRunPassesAtOnceAndThenEachMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &passScene{T: t, world: storetest.NewWorldOn(time.Now)}
		s.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
		s.stores("reviewer", "m1")
		ctx, stop := context.WithCancel(t.Context())
		ended := make(chan struct{})
		go func() { s.world.Engine().Run(ctx); close(ended) }()
		for minute := range 3 {
			synctest.Wait()
			if pushes := len(s.world.Pushes()); pushes != minute+1 {
				t.Errorf("%d pushes after %d minutes, want %d", pushes, minute, minute+1)
			}
			time.Sleep(time.Minute)
		}
		stop()
		<-ended
	})
}

// oneLoss counts the calls of the stores, and loses the nth of one of them.
type oneLoss struct {
	call storetest.Call
	nth  int

	mu   sync.Mutex
	made map[storetest.Call]int
}

func (l *oneLoss) hook(_ context.Context, call storetest.Call, do func() error) error {
	l.mu.Lock()
	l.made[call]++
	lost := call == l.call && l.made[call] == l.nth
	l.mu.Unlock()
	if lost {
		return rolemailbox.ErrTryAgain
	}
	return do()
}

// end keeps the loss out of the next pass. The roles go side by side, so a call that they share can be
// made less often than in the run that counted.
func (l *oneLoss) end() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.nth = 0
}
