package roleservice_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/rolemailbox/rolemailboxtest"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	senderNotice = "notice.role."
	roleWake     = "legion.wake.role."
)

func acme(name string) rolelease.Role { return rolelease.Role{Project: "ACME", Name: name} }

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

func randomID(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:16])
}

var storedSender = rolelease.Sender{Kind: rolelease.CallerSession, Session: "ses_sender"}

func (s *passScene) stores(role, id string, projects ...string) string {
	s.Helper()
	return s.storesAs(acme(role).Mailbox()+"."+rolelease.CopyID(storedSender, id, acme(role)), s.recordOf(role, id, projects...))
}

func (s *passScene) recordOf(role, id string, projects ...string) string {
	s.Helper()
	record, err := rolelease.NewCopy(rolelease.Message{
		To: acme(role), Public: func(string) rolelease.Answer { return rolelease.No }, From: storedSender, ID: id, Origin: "envoy.roles.v1.send.session.ses_sender.c", Mentions: rolelease.Mentions{Projects: projects, Placed: true},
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
	header := map[string]string{"Envoy-Role-Record": base64.StdEncoding.EncodeToString([]byte(record))}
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
	if _, third := pass(); first != copies-1 || second != 1 || third != 0 {
		t.Errorf("three passes read %d, %d and %d copies, want the %d there, the new one, and none", first, second, third, copies-1)
	}
}

func TestAPassOfAFullMailboxReadsNoMessageThatIsNotDue(t *testing.T) {
	s := newPassScene(t)
	const old, copies = 10, 20_000
	var due []string
	for i := range old {
		due = append(due, s.stores("reviewer", fmt.Sprint("old", i)))
	}
	s.world.Pass(time.Hour)
	for i := range copies - old {
		s.stores("reviewer", fmt.Sprint("new", i))
	}
	var mu sync.Mutex
	read := map[string]bool{}
	engine := s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == "Mail.Read" {
			mu.Lock()
			read[call.Key] = true
			mu.Unlock()
		}
		return do()
	}))
	pass := func() {
		clear(read)
		if err := engine.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	s.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
	s.world.Pass(71*time.Hour + 30*time.Minute)
	s.world.Seen("ses_a", "p")
	pushes := len(s.world.Pushes())
	pass()
	slices.Sort(due)
	if got := slices.Sorted(maps.Keys(read)); !slices.Equal(got, due) {
		t.Errorf("the pass read %d messages, want the %d that are due", len(got), old)
	}
	told := len(notices(&scene{T: t, world: s.world}))
	if left, pushed := s.waiting("reviewer"), len(s.world.Pushes())-pushes; left != copies-old || told != old || pushed != 2 {
		t.Errorf("the pass left %d messages, told %d senders and gave %d pushes; want %d, %d, and one push for the mail and one for the messages that ended", left, told, pushed, copies-old, old)
	}
}

func TestAPartOfTheMailWithoutALeaderStopsItsOwnRolesAlone(t *testing.T) {
	s := newPassScene(t)
	away := rolemailbox.Name(acme("stopped").Mailbox())
	for _, role := range []string{"reviewer", "stopped"} {
		s.stores(role, "old")
	}
	s.world.Pass(time.Hour)
	s.pass()
	whole := s.signal(wholePassSeries)
	s.world.Pass(71 * time.Hour)
	s.world.Mail.StopLeader(true, away)
	if err := s.engine.Pass(t.Context()); err == nil {
		t.Error("a pass that cannot list a part of the mail is whole")
	}
	s.wants(wholePassSeries, whole)
	s.wants(oldestSeries, 3600)
	s.stores("reviewer", "young")
	s.world.Pass(2 * time.Hour)
	if err := s.engine.Pass(t.Context()); err == nil {
		t.Error("a pass that cannot list a part of the mail is whole")
	}
	s.wants(oldestSeries, 7200)
	send := func(role string) rolelease.SendAnswer {
		got, err := s.engine.Send(t.Context(), sender, roleservice.SendRequest{
			Role: role, Project: "ACME", ID: "new", Origin: "envoy.roles.v1.send.session.ses_sender.c", Mode: rolelease.ModeOrdinary,
			Envelope: envelopeOf(t, func(item *contracts.Envelope) { item.DedupeKey = "new" }),
		})
		if err != nil && !errors.Is(err, rolemailbox.ErrTryAgain) {
			t.Errorf("a send to %s: %v", role, err)
		}
		return got
	}
	if got := send("reviewer"); got.Result != rolelease.SendStored || s.waiting("reviewer") != 2 || s.stored(senderNotice, "reviewer") != 1 {
		t.Errorf("with another part away the send = %+v, %d copies wait and %d senders are told; want it stored beside the young one, and the old one ended and told", got, s.waiting("reviewer"), s.stored(senderNotice, "reviewer"))
	}
	if got := send("stopped"); got.EventID != "" {
		t.Errorf("a send into the part that is away = %+v", got)
	}
	s.claims("stopped", "ses_a", native.RoleClaimModeSoft)
	s.world.Mail.StopLeader(false, away)
	s.pass()
	if s.waiting("stopped") != 0 || s.stored(senderNotice, "stopped") != 1 {
		t.Errorf("once the part is back %d copies wait and %d senders are told, want none and one", s.waiting("stopped"), s.stored(senderNotice, "stopped"))
	}
}

func TestAPassPushesACopyOnlyIfTheHoldersLoginNamesAProjectThatItAsksFor(t *testing.T) {
	s := newPassScene(t)
	s.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
	for _, row := range []struct {
		login  native.LoginEntry
		pushes int
	}{{"login:", 0}, {"login:CORE", 0}, {"login:ACME,CORE", 1}} {
		id := string(row.login)
		record, err := rolelease.DecodeCopy([]byte(s.recordOf("reviewer", id)))
		if err != nil {
			t.Fatal(err)
		}
		record.Login = row.login
		text, err := rolelease.EncodeCopy(record)
		if err != nil {
			t.Fatal(err)
		}
		s.storesAs(acme("reviewer").Mailbox()+"."+rolelease.CopyID(storedSender, id, acme("reviewer")), string(text))
		s.pass()
		if got := len(s.world.Pushes()); got != row.pushes {
			t.Errorf("%d pushes to a holder whose login names ACME after a copy that asks %q, want %d", got, row.login, row.pushes)
		}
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

func busy(t *testing.T) (*passScene, []work) {
	s := newPassScene(t)
	var all []work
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
	}
	return s, all
}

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
			if call.Name == "Groups.MakeWhole" && (err == nil || left(all) != nil) {
				t.Errorf("%s: Pass = %v, and it leaves the work of %v, want an error and no work left", what, err, left(all))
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

func TestMailThatCannotBeReadIsCountedWhicheverSideServes(t *testing.T) {
	for name, side := range map[string]roleservice.Side{"the service": roleservice.SideService, "a listener": roleservice.SideListener} {
		t.Run(name, func(t *testing.T) {
			s := newPassScene(t)
			s.world.Serve(roleservice.Groups{Small: roleservice.Group{Side: side}, Rest: roleservice.Group{Side: side}})
			s.world.Mail.Break(s.stores("reviewer", "broken"), true)
			s.stores("reviewer", "m1")
			for _, waiting := range []int{2, 1} {
				s.log.Reset()
				s.pass()
				s.wants(unreadableSeries, 1)
				if !strings.Contains(s.log.String(), "ACME.reviewer") {
					t.Errorf("no error names the role:\n%s", &s.log)
				}
				if left := s.waiting("reviewer"); left != waiting {
					t.Errorf("%d copies are left, want %d", left, waiting)
				}
				s.world.Pass(72 * time.Hour)
			}
		})
	}
}

func TestAPassLeavesTheOperatorsBarrierAlone(t *testing.T) {
	const stray = "notifications.agent.ses_1"
	barrier := rolemailboxtest.Barrier(1)
	s := plainScene(t)
	s.world.Mail.Aim(barrier)
	s.world.Mail.Aim(stray)
	if err := s.engine.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if left := s.world.Mail.Stored(); !slices.Equal(left, []string{barrier}) {
		t.Errorf("after a pass the mailboxes' streams hold %q, want the barrier", left)
	}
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

func (l *oneLoss) end() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.nth = 0
}
