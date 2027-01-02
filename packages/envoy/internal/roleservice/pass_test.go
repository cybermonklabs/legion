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
	s := &passScene{T: t, world: storetest.NewWorld(time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC))}
	put(t, &s.world.Links, "wake-key", strings.Repeat("k", 32))
	s.startsProcess()
	return s
}

func (s *passScene) on(stores roleservice.Stores) *roleservice.Engine {
	log := slog.New(slog.NewTextHandler(&s.log, &slog.HandlerOptions{Level: slog.LevelError}))
	return roleservice.New(stores, roleservice.Options{Now: s.world.Now, Logger: log, Signals: s.signals})
}

func (s *passScene) startsProcess() {
	s.registry = metrics.New()
	s.signals = roleservice.NewSignals(s.registry)
	s.engine = s.on(s.world.Stores())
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

// The pass reads a copy that has come of age, and the receipt of its holder lands before the pass ends it.
// The receipt decides: its sender hears of no expiry, and the copy ends once.
func TestAReceiptThatLandsWhileThePassEndsItsCopyDecidesHowTheCopyEnds(t *testing.T) {
	s := newPassScene(t)
	a := agent("ses_a")
	s.stores("reviewer", "m1")
	s.world.Pass(72*time.Hour - 30*time.Second)
	held := native.HeldRole{Role: "reviewer", Project: "ACME", HolderEpoch: s.claims("reviewer", a.Session, native.RoleClaimModeSoft)}
	page := s.engine.Page(t.Context(), a, native.RoleCatchupRequest{HeldRole: held})
	if len(page.Copies) != 1 {
		t.Fatalf("the page = %+v, want one copy", page)
	}
	taken := native.RoleReceiptRequest{HeldRole: held, Copy: page.Copies[0].Copy, Seq: page.Copies[0].Seq}
	s.world.Pass(30 * time.Second)
	s.world.Seen(a.Session, "p")
	var mu sync.Mutex
	var receipt *native.RoleEndAnswer
	listed := false
	replica := s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		err := do()
		mu.Lock()
		defer mu.Unlock()
		switch {
		case call.Name == "Mail.Subjects" && call.Key == acme("reviewer").Mailbox():
			listed = true
		case call.Name == "Mail.Read" && listed && receipt == nil:
			answer := s.engine.Receipt(t.Context(), a, taken)
			receipt = &answer
		}
		return err
	}))
	if err := replica.Pass(t.Context()); err != nil {
		t.Errorf("Pass = %v", err)
	}
	if receipt == nil {
		t.Fatal("no receipt landed between the read of the copy by the pass and its end")
	}
	if told := s.stored(senderNotice, ""); told != 0 {
		t.Errorf("the sender heard %d times that a message expired whose receipt landed first, want never", told)
	}
	if receipt.Result != native.RoleEndResultDone {
		t.Errorf("the receipt = %+v, want done", *receipt)
	}
	s.wants(endedSeries+`{how="age"}`, 0)
	s.wants(endedSeries+`{how="receipt"}`, 1)
	if left := s.waiting("reviewer"); left != 0 {
		t.Errorf("%d copies are left, want none", left)
	}
	if next := s.engine.Page(t.Context(), a, native.RoleCatchupRequest{HeldRole: held}); next.GapAt != 0 || len(next.Copies) != 0 {
		t.Errorf("the next page = %+v, want no gap and no copy", next)
	}
}

// Two copies wait, and the outcome of the first cannot be read: the release before this one wrote it, without
// the sequence and the time of the end. A page passes over that copy, whose end nobody can know, and hands out
// the second one.
func TestAnOutcomeThatCannotBeReadHidesOnlyItsOwnCopy(t *testing.T) {
	s := newPassScene(t)
	a := agent("ses_a")
	s.stores("reviewer", "m1")
	s.stores("reviewer", "m2")
	first := rolelease.CopyID(storedSender, "m1", acme("reviewer"))
	record, err := s.world.Outcomes.Read(t.Context(), first)
	if err != nil {
		t.Fatal(err)
	}
	earlier := []byte(`{"v":1,"result":"stored","reason":null,"holder":null,"mailbox":"mailbox-1","ended":null}`)
	if _, err := s.world.Outcomes.Write(t.Context(), first, earlier, record.Revision); err != nil {
		t.Fatal(err)
	}
	held := native.HeldRole{Role: "reviewer", Project: "ACME", HolderEpoch: s.claims("reviewer", a.Session, native.RoleClaimModeSoft)}
	page := s.engine.Page(t.Context(), a, native.RoleCatchupRequest{HeldRole: held})
	if second := rolelease.CopyID(storedSender, "m2", acme("reviewer")); len(page.Copies) != 1 || string(page.Copies[0].Copy) != second {
		t.Fatalf("the page = %+v, want only the copy of m2", page)
	}
}

// A send stores its copy and loses its outcome, so its sender hears that the service is unavailable. The
// holder takes the copy and confirms it before the sender sends again. The repeat stores no second copy.
func TestARepeatOfASendWhoseCopyWasConfirmedStoresNoSecondCopy(t *testing.T) {
	s, a := plainScene(t), agent(sessionA)
	s.holds(a)
	s.engine = s.world.EngineOn(storetest.Around(s.world.Stores(), refuses("Outcomes.Write")))
	if got := s.send(sender, "m-1", nil); got.Result != rolelease.SendUnavailable {
		t.Fatalf("a send whose outcome is lost = %+v, want unavailable", got)
	}
	s.engine = s.world.Engine()
	s.read(a)
	if len(s.copies) != 1 {
		t.Fatalf("the holder is handed %d copies, want the one that was stored", len(s.copies))
	}
	if got := s.receipt(a); got.Result != native.RoleEndResultDone {
		t.Fatalf("the receipt = %+v, want done", got)
	}
	repeat := s.send(sender, "m-1", nil)
	s.read(a)
	if len(s.copies) != 0 {
		t.Errorf("the holder is handed %d copies of a message that it confirmed, want none", len(s.copies))
	}
	if repeat.Result != rolelease.SendStored {
		t.Errorf("the repeat = %+v, want stored", repeat)
	}
}

// The pass tells the sender that a message expired and cannot delete its copy. The sender sends the message
// again under a new id. A page hands out the new copy and not the old one.
func TestAPageHandsOutNoCopyWhoseSenderMayHearItExpired(t *testing.T) {
	s, a := plainScene(t), agent(sessionA)
	first := s.send(sender, "m-1", nil)
	if first.EventID == "" {
		t.Fatalf("the send of m-1 = %+v, want it stored", first)
	}
	s.world.Pass(72 * time.Hour)
	s.holds(a)
	if err := s.world.EngineOn(storetest.Around(s.world.Stores(), refuses("Mail.End"))).Pass(t.Context()); err == nil {
		t.Error("a pass that cannot delete a copy is whole")
	}
	if told, expired := s.told(first.EventID); !told || !expired {
		t.Fatalf("the sender of m-1 heard %t that it expired, want true", told && expired)
	}
	if waiting(t, s) != 1 {
		t.Fatalf("%d copies wait, want the one that the pass could not delete", waiting(t, s))
	}
	again := s.send(sender, "m-1:r1", nil)
	s.read(a)
	var events []string
	for _, c := range s.copies {
		events = append(events, eventOf(t, c.Body))
	}
	if !slices.Equal(events, []string{again.EventID}) {
		t.Errorf("the holder is handed the events %q, want only %q, the new publication", events, again.EventID)
	}
}

func (s *passScene) holder() (rolelease.Caller, native.HeldRole) {
	s.Helper()
	a := agent("ses_a")
	return a, native.HeldRole{Role: "reviewer", Project: "ACME", HolderEpoch: s.claims("reviewer", a.Session, native.RoleClaimModeSoft)}
}

func (s *passScene) page(e *roleservice.Engine, a rolelease.Caller, held native.HeldRole) native.RoleCatchupAnswer {
	s.world.Seen(a.Session, "p")
	return e.Page(s.Context(), a, native.RoleCatchupRequest{HeldRole: held})
}

func (s *passScene) passAt(d time.Duration) {
	s.Helper()
	s.world.Pass(d)
	s.world.Seen("ses_a", "p")
	if err := s.engine.Pass(s.Context()); err != nil {
		s.Errorf("Pass = %v", err)
	}
}

// A send stores its copy and loses its outcome. The holder confirms the copy while the sender's repeat is
// about to store it, so the repeat stores it again. No page hands out that second copy, and the repeat
// deletes it.
func TestARepeatThatStoresItsCopyAgainAfterTheReceiptLeavesNoCopyToHandOut(t *testing.T) {
	s, a := plainScene(t), agent(sessionA)
	s.holds(a)
	s.engine = s.world.EngineOn(storetest.Around(s.world.Stores(), refuses("Outcomes.Write")))
	if got := s.send(sender, "m-1", nil); got.Result != rolelease.SendUnavailable {
		t.Fatalf("a send whose outcome is lost = %+v, want unavailable", got)
	}
	plain := s.world.Engine()
	s.engine = plain
	s.read(a)
	if len(s.copies) != 1 {
		t.Fatalf("the holder is handed %d copies, want the one that was stored", len(s.copies))
	}
	taken := s.ref(a)
	var receipt native.RoleEndAnswer
	var between native.RoleCatchupAnswer
	held := false
	s.engine = s.world.EngineOn(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name != "Mail.Put" || held {
			return do()
		}
		held = true
		receipt = plain.Receipt(t.Context(), a, taken)
		err := do()
		between = plain.Page(t.Context(), a, native.RoleCatchupRequest{HeldRole: s.epochOf(a)})
		return err
	}))
	repeat := s.send(sender, "m-1", nil)
	s.engine = plain
	if !held {
		t.Fatal("the repeat stored no copy")
	}
	if receipt.Result != native.RoleEndResultDone {
		t.Errorf("the receipt = %+v, want done", receipt)
	}
	if len(between.Copies) != 0 {
		t.Errorf("a page after the repeat stored its copy again hands out %d copies of a confirmed message, want none", len(between.Copies))
	}
	if repeat.Result != rolelease.SendStored {
		t.Errorf("the repeat = %+v, want stored", repeat)
	}
	if n := waiting(t, s); n != 0 {
		t.Errorf("%d copies of a confirmed message wait after its repeat, want none", n)
	}
	s.read(a)
	if len(s.copies) != 0 {
		t.Errorf("the holder is handed %d copies of a message that it confirmed, want none", len(s.copies))
	}
}

// A receipt records its end, and its service stops before it deletes the copy. Nobody sends that receipt
// again. No page hands the copy out, and the pass finishes the receipt in the copy's last hour, before the
// outcome that records the receipt goes: the sender hears of no expiry.
func TestAReceiptWhoseServiceStopsBeforeTheDeleteIsFinishedBeforeItsOutcomeGoes(t *testing.T) {
	s := newPassScene(t)
	a, held := s.holder()
	s.stores("reviewer", "m1")
	s.pass()
	page := s.page(s.engine, a, held)
	if len(page.Copies) != 1 {
		t.Fatalf("the page = %+v, want one copy", page)
	}
	s.world.Pass(time.Second)
	taken := native.RoleReceiptRequest{HeldRole: held, Copy: page.Copies[0].Copy, Seq: page.Copies[0].Seq}
	if got := s.on(storetest.Around(s.world.Stores(), refuses("Mail.End"))).Receipt(t.Context(), a, taken); got.Result != native.RoleEndResultUnavailable {
		t.Fatalf("a receipt that cannot delete its copy = %+v, want unavailable", got)
	}
	if again := s.page(s.engine, a, held); len(again.Copies) != 0 {
		t.Errorf("a page after the receipt was recorded hands out %d copies, want none", len(again.Copies))
	}
	s.passAt(time.Hour)
	s.passAt(70*time.Hour + 30*time.Minute)
	s.passAt(30*time.Minute + 30*time.Second)
	if told := s.stored(senderNotice, ""); told != 0 {
		t.Errorf("the sender heard %d times of the end of a message that its holder confirmed, want never", told)
	}
	s.wants(endedSeries+`{how="receipt"}`, 1)
	s.wants(endedSeries+`{how="age"}`, 0)
	if left := s.waiting("reviewer"); left != 0 {
		t.Errorf("%d copies are left, want none", left)
	}
}

// A refusal records its end, and its service stops before it tells the sender. An engine that starts later
// finishes the refusal at its first pass: the sender hears that the holder refused the message, once.
func TestAnEngineThatStartsFinishesARefusalThatAnotherLeftUndone(t *testing.T) {
	s := newPassScene(t)
	a, held := s.holder()
	s.stores("reviewer", "m1")
	page := s.page(s.engine, a, held)
	if len(page.Copies) != 1 {
		t.Fatalf("the page = %+v, want one copy", page)
	}
	s.world.Pass(time.Second)
	refusal := native.RoleRefuseRequest{
		RoleReceiptRequest: native.RoleReceiptRequest{HeldRole: held, Copy: page.Copies[0].Copy, Seq: page.Copies[0].Seq},
		Reason:             native.DeadLetterReason{Kind: "unreadable"},
	}
	if got := s.on(storetest.Around(s.world.Stores(), refuses("Notices.Store"))).Refuse(t.Context(), a, refusal); got.Result != native.RoleEndResultUnavailable {
		t.Fatalf("a refusal that cannot tell its sender = %+v, want unavailable", got)
	}
	s.engine = s.on(s.world.Stores())
	s.passAt(time.Hour)
	if left := s.waiting("reviewer"); left != 0 {
		t.Errorf("%d copies are left after the first pass of the new engine, want none", left)
	}
	s.passAt(71*time.Hour + 30*time.Second)
	if told, expired := s.stored(senderNotice, ""), s.stored(senderNotice, "no read was recorded"); told != 1 || expired != 0 {
		t.Errorf("the sender heard %d times of the end, %d of them that it expired, want once that its holder refused it", told, expired)
	}
	s.wants(endedSeries+`{how="refusal"}`, 1)
	s.wants(endedSeries+`{how="age"}`, 0)
}

// A receipt of the first copy of a message waits while that copy is confirmed and deleted, its outcome goes,
// and the message is sent again. The late receipt ends nothing of the second copy: the pass tells the
// sender that the second one expired.
func TestAReceiptOfAnOldCopyDecidesNothingForTheNextOne(t *testing.T) {
	s, a := plainScene(t), agent(sessionA)
	s.holds(a)
	if first := s.send(sender, "m-1", nil); first.EventID == "" {
		t.Fatalf("the send of m-1 = %+v, want it stored", first)
	}
	s.read(a)
	old, plain := s.ref(a), s.engine
	var second rolelease.SendAnswer
	waited := false
	late := s.world.EngineOn(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		err := do()
		if call.Name != "Mail.Read" || waited {
			return err
		}
		waited = true
		if got := plain.Receipt(t.Context(), a, old); got.Result != native.RoleEndResultDone {
			t.Errorf("the first receipt = %+v, want done", got)
		}
		s.world.Pass(rolelease.CopyAge + time.Minute)
		s.world.Seen(a.Session, "p")
		delete(s.sent, "m-1")
		second = s.send(sender, "m-1", nil)
		s.world.Pass(time.Minute)
		return err
	}))
	if got := late.Receipt(t.Context(), a, old); got.Result != native.RoleEndResultDone {
		t.Errorf("the late receipt = %+v, want done", got)
	}
	if !waited || second.EventID == "" {
		t.Fatalf("the message was not stored again while the late receipt waited: %+v", second)
	}
	s.world.Seen(a.Session, "p")
	s.read(a)
	if len(s.copies) != 1 || s.copies[0].Seq == old.Seq {
		t.Fatalf("the holder is handed %+v, want the second copy", s.copies)
	}
	s.world.Pass(rolelease.CopyAge - time.Minute)
	if err := s.engine.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if told, expired := s.told(second.EventID); !told || !expired {
		t.Errorf("the sender of the second copy heard %t that it expired, want true", told && expired)
	}
}

// Two passes end one copy at once: both record and tell its end before either deletes it. The copy counts
// once, and the gap moves once.
func TestTwoPassesThatEndOneCopyCountItOnceAndNoteOneGap(t *testing.T) {
	s := newPassScene(t)
	a, held := s.holder()
	s.stores("reviewer", "m1")
	s.world.Pass(rolelease.CopyAge)
	var gap uint64
	helped := false
	first := s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == "Mail.End" && !helped {
			helped = true
			gap = s.page(s.engine, a, held).GapAt
			s.passAt(time.Second)
		}
		return do()
	}))
	if err := first.Pass(t.Context()); err != nil {
		t.Errorf("Pass = %v", err)
	}
	if !helped {
		t.Fatal("no second pass ran while the first one ended the copy")
	}
	s.wants(endedSeries+`{how="age"}`, 1)
	if told := s.stored(senderNotice, ""); told != 1 {
		t.Errorf("the sender heard %d times that the message expired, want once", told)
	}
	if next := s.page(s.engine, a, held); gap == 0 || next.GapAt != gap {
		t.Errorf("the gap moved from %d to %d, want it to stay", gap, next.GapAt)
	}
}

// A pass records that the holder's only message expired, and the end is not finished for 10 minutes. The
// pass that finishes it finds no mail left, and it still tells the holder that runs of the gap, and so do
// the passes of the next 5 minutes.
func TestTheHolderHearsOfAGapThatWasNotedLate(t *testing.T) {
	for _, fails := range []string{"Notices.Store", "Leases.Write"} {
		t.Run(fails, func(t *testing.T) {
			s := newPassScene(t)
			a, held := s.holder()
			s.stores("reviewer", "m1")
			s.world.Pass(rolelease.CopyAge)
			broken := s.on(storetest.Around(s.world.Stores(), refuses(fails)))
			for range 10 {
				s.world.Seen(a.Session, "p")
				if err := broken.Pass(t.Context()); err == nil {
					t.Error("a pass that cannot finish an end is whole")
				}
				s.world.Pass(time.Minute)
			}
			s.engine = s.on(s.world.Stores())
			before := len(s.world.Pushes())
			s.passAt(0)
			if got := len(s.world.Pushes()) - before; got != 1 || s.waiting("reviewer") != 0 {
				t.Errorf("the pass that finishes the end leaves %d copies and tells the holder %d times, want none and once", s.waiting("reviewer"), got)
			}
			gap := s.page(s.engine, a, held).GapAt
			for range 6 {
				s.passAt(time.Minute)
			}
			if got := len(s.world.Pushes()) - before; got != 5 {
				t.Errorf("the holder is told %d times, want once a minute for 5 minutes", got)
			}
			if next := s.page(s.engine, a, held).GapAt; gap == 0 || next != gap {
				t.Errorf("the gap moved from %d to %d, want it to stay", gap, next)
			}
		})
	}
}

// A pass notes the gap and cannot delete the copy. The pass that deletes it 10 minutes later moves no gap and
// tells the holder nothing more.
func TestAnEndThatIsFinishedLateMovesItsGapOnce(t *testing.T) {
	s := newPassScene(t)
	a, held := s.holder()
	s.stores("reviewer", "m1")
	s.world.Pass(rolelease.CopyAge)
	s.world.Seen(a.Session, "p")
	if err := s.on(storetest.Around(s.world.Stores(), refuses("Mail.End"))).Pass(t.Context()); err == nil {
		t.Error("a pass that cannot delete a copy is whole")
	}
	gap, told := s.page(s.engine, a, held).GapAt, len(s.world.Pushes())
	s.engine = s.on(s.world.Stores())
	s.passAt(10 * time.Minute)
	if got := len(s.world.Pushes()); told == 0 || got != told || s.waiting("reviewer") != 0 {
		t.Errorf("%d copies are left, and the holder is told %d times and then %d, want none left, and nothing more", s.waiting("reviewer"), told, got-told)
	}
	if next := s.page(s.engine, a, held).GapAt; gap == 0 || next != gap {
		t.Errorf("the gap moved from %d to %d, want it to stay", gap, next)
	}
}

// The service stops while it ends the holder's only message, and no replica runs for a while. The first pass of the
// next process finds no mail, and it still tells the holder that runs, also of a gap that was noted long before.
func TestTheHolderHearsOfAGapThatAStopCut(t *testing.T) {
	for _, stop := range []struct {
		what, call string
		after      bool
	}{
		{"before the sender is told", "Notices.Store", false},
		{"before the gap is noted", "Leases.Write", false},
		{"before the delete", "Mail.End", false},
		{"before the push", "Mail.End", true},
	} {
		for _, away := range []time.Duration{time.Minute, 10 * time.Minute, 71 * time.Hour} {
			t.Run(stop.what+", for "+away.String(), func(t *testing.T) {
				s := newPassScene(t)
				a, held := s.holder()
				s.stores("reviewer", "m1")
				s.world.Pass(rolelease.CopyAge)
				s.world.Seen(a.Session, "p")
				stopped := false
				stops := s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
					stops := !stopped && call.Name == stop.call
					if !stopped && (!stops || stop.after) {
						if err := do(); err != nil || !stops {
							return err
						}
					}
					stopped = true
					return rolemailbox.ErrTryAgain
				}))
				if err := stops.Pass(t.Context()); err == nil || len(s.world.Pushes()) != 0 {
					t.Fatalf("the pass that stops = %v with %d pushes, want an error and none", err, len(s.world.Pushes()))
				}
				s.startsProcess()
				s.passAt(away)
				if told := len(s.world.Pushes()); told != 1 || s.waiting("reviewer") != 0 || s.page(s.engine, a, held).GapAt == 0 {
					t.Errorf("the first pass leaves %d copies and tells the holder %d times, want none and once", s.waiting("reviewer"), told)
				}
				for range 5 {
					s.passAt(time.Minute)
				}
				told := len(s.world.Pushes())
				if s.passAt(time.Minute); len(s.world.Pushes()) != told {
					t.Error("after 5 minutes the holder is still told of the gap")
				}
			})
		}
	}
}

// The service makes an engine for each connection, and a process has many of them.
func TestAProcessTellsOfAnOldGapOnceOverAllItsConnections(t *testing.T) {
	s := newPassScene(t)
	a, _ := s.holder()
	s.stores("reviewer", "m1")
	s.passAt(rolelease.CopyAge)
	for range 9 {
		s.engine = s.on(s.world.Stores())
		s.passAt(time.Minute)
	}
	if told := len(s.world.Pushes()); told != 5 {
		t.Errorf("one process tells the holder %d times, want once a minute for 5 minutes", told)
	}
	before := len(s.world.Pushes())
	s.world.Gone(a.Session, "p")
	s.startsProcess()
	s.pass()
	if told := len(s.world.Pushes()) - before; told != 0 {
		t.Errorf("the next process tells a holder that is gone %d times, want never", told)
	}
	for range 3 {
		s.engine = s.on(s.world.Stores())
		s.passAt(time.Minute)
	}
	if told := len(s.world.Pushes()) - before; told != 1 {
		t.Errorf("the next process tells the holder %d times once it runs again, want once", told)
	}
}

// An old gap costs no read of its role while no record says that its holder is there, since there can be one for
// each role of a group. The holder is told once its record is back.
func TestAPassReadsNothingOfAnOldGapWhoseHolderHasNoPresence(t *testing.T) {
	s := newPassScene(t)
	s.holder()
	s.stores("reviewer", "m1")
	s.passAt(rolelease.CopyAge)
	before := len(s.world.Pushes())
	s.startsProcess()
	s.world.LosePresence()
	s.world.Pass(10 * time.Minute)
	s.pass()
	var reads atomic.Int64
	s.engine = s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == "Leases.Read" || call.Name == "Presence.Read" {
			reads.Add(1)
		}
		return do()
	}))
	s.world.Pass(time.Minute)
	s.pass()
	if told := len(s.world.Pushes()) - before; told != 0 || reads.Load() != 0 {
		t.Errorf("without a record of the holder a pass makes %d reads, and the holder was told %d times, want none", reads.Load(), told)
	}
	for range 3 {
		s.passAt(time.Minute)
	}
	if told := len(s.world.Pushes()) - before; told != 1 {
		t.Errorf("the holder is told %d times once its record is back, want once", told)
	}
}

// Two receipts of one copy land at once: both find its end recorded before either deletes it. The copy
// counts once.
func TestTwoReceiptsOfOneCopyCountItOnce(t *testing.T) {
	s := newPassScene(t)
	a, held := s.holder()
	s.stores("reviewer", "m1")
	page := s.page(s.engine, a, held)
	if len(page.Copies) != 1 {
		t.Fatalf("the page = %+v, want one copy", page)
	}
	taken := native.RoleReceiptRequest{HeldRole: held, Copy: page.Copies[0].Copy, Seq: page.Copies[0].Seq}
	var second native.RoleEndAnswer
	first := s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == "Mail.End" && second.Result == "" {
			second = s.engine.Receipt(t.Context(), a, taken)
		}
		return do()
	})).Receipt(t.Context(), a, taken)
	if first.Result != native.RoleEndResultDone || second.Result != native.RoleEndResultDone {
		t.Errorf("the receipts = %+v and %+v, want both done", first, second)
	}
	s.wants(endedSeries+`{how="receipt"}`, 1)
}

// The pass cannot delete a copy that expired. While the outcome that records its end is kept, each pass
// finishes that end again and the sender hears of it once, with one gap. Once the outcome goes, the pass
// records the end again, and the sender can hear of it a second time: 72 hours have passed, and the stream
// of notices keeps no id that long.
func TestAnEndThatCannotDeleteItsCopyIsToldAgainOnlyAfterItsOutcomeGoes(t *testing.T) {
	s := newPassScene(t)
	a, held := s.holder()
	s.stores("reviewer", "m1")
	s.world.Pass(rolelease.CopyAge)
	stuck := s.on(storetest.Around(s.world.Stores(), refuses("Mail.End")))
	passes := func(d time.Duration) {
		s.world.Pass(d)
		s.world.Seen(a.Session, "p")
		if err := stuck.Pass(t.Context()); err == nil {
			t.Error("a pass that cannot delete a copy is whole")
		}
	}
	passes(0)
	gap := s.page(s.engine, a, held).GapAt
	passes(time.Minute)
	passes(rolelease.CopyAge - 2*time.Minute)
	if told := s.stored(senderNotice, ""); told != 1 {
		t.Errorf("the sender heard %d times that the message expired while its end was kept, want once", told)
	}
	if next := s.page(s.engine, a, held).GapAt; gap == 0 || next != gap {
		t.Errorf("the gap moved from %d to %d while the end was kept, want it to stay", gap, next)
	}
	passes(2 * time.Minute)
	if told := s.stored(senderNotice, ""); told != 2 {
		t.Errorf("the sender heard %d times that the message expired after its outcome went, want twice", told)
	}
}

// A replica whose clock is 30 seconds behind answers no page: by its clock, a copy whose age another
// replica ends now is younger than the cutoff of a page.
func TestAReplicaWhoseClockIsOffAnswersNoPage(t *testing.T) {
	s := newPassScene(t)
	a, held := s.holder()
	s.stores("reviewer", "m1")
	s.world.Pass(rolelease.CopyAge)
	slow := roleservice.New(s.world.Stores(), roleservice.Options{
		Now: func() time.Time { return s.world.Now().Add(-30 * time.Second) }, Logger: slog.New(slog.DiscardHandler), Signals: s.signals,
	})
	if page := s.page(slow, a, held); page.Result != native.RoleCatchupResultUnavailable || len(page.Copies) != 0 {
		t.Errorf("the page of a replica whose clock is 30 seconds behind = %+v, want unavailable", page)
	}
}

// The pass ends a copy by its age after a page has judged the copy's age and before the page answers. The
// page hands out nothing of the copy.
func TestAPageThatThePassOvertakesHandsOutNoCopyThatExpired(t *testing.T) {
	s := newPassScene(t)
	a, held := s.holder()
	s.stores("reviewer", "m1", "OTHER")
	s.world.Pass(rolelease.CopyAge - 2*roleservice.ClockLimit - time.Second)
	var read atomic.Bool
	overtaken := false
	page := s.page(s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		switch {
		case call.Name == "Mail.Read":
			read.Store(true)
		case call.Name == "Projects.Public" && read.Load() && !overtaken:
			overtaken = true
			s.passAt(2*roleservice.ClockLimit + time.Second)
		}
		return do()
	})), a, held)
	if !overtaken || s.stored(senderNotice, "") != 1 {
		t.Fatalf("the pass did not end the copy while the page judged it: %t, %d notices", overtaken, s.stored(senderNotice, ""))
	}
	if len(page.Copies) != 0 {
		t.Errorf("the page hands out %d copies whose sender heard that they expired, want none", len(page.Copies))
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
