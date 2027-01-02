//go:build natslive

package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest/driver"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	sessionsSetting = "DRIVER_TEST_SESSIONS"
	driversSetting  = "DRIVER_TEST_DRIVERS"
	readersSetting  = "DRIVER_TEST_READ_SERVICES"
	startSetting    = "DRIVER_TEST_START_SECONDS"
	returnSetting   = "DRIVER_TEST_RETURN_SECONDS"
	lookSetting     = "DRIVER_TEST_LOOK_SECONDS"
	outSetting      = "DRIVER_TEST_OUT"
	word            = "the-word-of-this-run"
	sets            = 10
	play            = time.Second
	withoutReading  = 3 * time.Second
)

func setting(t *testing.T, name string, otherwise int) int {
	t.Helper()
	n, err := strconv.Atoi(cmp.Or(os.Getenv(name), strconv.Itoa(otherwise)))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return n
}

func writesDay(t *testing.T) string {
	t.Helper()
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	began := from.Add(3*time.Hour + 30*time.Minute - play)
	list := func(after time.Duration, session, kind string, topics ...string) fanouttest.ReplayRecord {
		return fanouttest.ReplayRecord{List: &fanouttest.ReplayList{Time: began.Add(after), Session: session, Kind: kind, Topics: append([]string{}, topics...)}}
	}
	sessions := []string{"stays", "changes", "ends", "comes"}
	records := []fanouttest.ReplayRecord{
		{Header: &fanouttest.ReplayHeader{Form: fanouttest.ReplayForm, From: from, To: from.Add(24 * time.Hour), LogFirstSeq: 1, LogEndSeq: 2, Sessions: sessions}},
		list(-time.Hour, "stays", fanouttest.ListKind, "notifications.dispatch.issue.DEMO.>"),
		list(-time.Hour, "changes", fanouttest.ListKind, "notifications.dispatch.issue.DEMO.>"),
		list(-time.Hour, "ends", fanouttest.ListKind, "notifications.dispatch.issue.DEMO.>"),
		list(play/2, "changes", fanouttest.ListKind, "notifications.dispatch.issue.OTHER.>"),
		list(play, "comes", fanouttest.ListKind, "notifications.dispatch.issue.DEMO.>"),
		{Message: &fanouttest.ReplayMessage{Seq: 1, Time: began.Add(play), Subject: "notifications.dispatch.issue.DEMO.DEMO-1.comment", HeaderNames: []string{}, To: []int32{}}},
		list(3*play/2, "ends", fanouttest.OwnEndKind),
		{End: &fanouttest.ReplayEnd{Messages: 1, Lists: 6}},
	}
	path := filepath.Join(t.TempDir(), "day.replay.zst")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	packed, err := zstd.NewWriter(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range records {
		if err := json.NewEncoder(packed).Encode(record); err != nil {
			t.Fatal(err)
		}
	}
	if err := packed.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

type drivers struct {
	t       *testing.T
	s       *servers
	owed    map[mail]bool
	at      []string
	records []string
	done    []*exec.Cmd
	ids     map[mail]string
	ended   []chan error
}

func startDrivers(t *testing.T, s *servers, n, sessions int) *drivers {
	t.Helper()
	t.Setenv("PACE_WORD", word)
	clockOf := httptest.NewServer(fanouttest.NewMember(fanouttest.MemberConfig{Word: word}))
	t.Cleanup(clockOf.Close)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	d := &drivers{t: t, s: s, owed: map[mail]bool{}, ids: map[mail]string{}}
	day := writesDay(t)
	for i := range n {
		out := filepath.Join(cmp.Or(os.Getenv(outSetting), t.TempDir()), fmt.Sprintf("record-%d", i))
		c := exec.CommandContext(context.Background(), self, append([]string{"run", "-listen=127.0.0.1:0", "-out=" + out, "-servers=" + strings.Join(s.urls, ","),
			"-clocks=" + strings.TrimPrefix(clockOf.URL, "http://"), "-replay=" + day, "-arrangement=busiest-15m", "-short-play=" + play.String(),
			"-sessions=" + strconv.Itoa(sessions), fmt.Sprintf("-share=%d/%d", i, n)}, s.login...)...)
		c.Env = append(os.Environ(), asDriver+"=1")
		said, err := c.StderrPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		lines := bufio.NewReader(said)
		built, _ := lines.ReadString('\n')
		first, err := lines.ReadString('\n')
		_, at, isFound := strings.Cut(strings.TrimSpace(first), "commands at ")
		if err != nil || !isFound || built != "driver run: "+driver.Build()+"\n" {
			rest, _ := io.ReadAll(lines)
			t.Fatalf("driver %d says %q%q%s (%v)", i, built, first, rest, err)
		}
		ended := make(chan error, 1)
		go func() {
			rest, _ := io.ReadAll(lines)
			if err := c.Wait(); err != nil || len(rest) != 0 {
				ended <- fmt.Errorf("driver %d: %v\n%s", i, err, rest)
				return
			}
			ended <- nil
		}()
		t.Cleanup(func() { _ = c.Process.Kill() })
		d.at, d.records, d.done, d.ended = append(d.at, at), append(d.records, out), append(d.done, c), append(d.ended, ended)
	}
	return d
}

func (d *drivers) tell(args ...string) driver.State {
	d.t.Helper()
	var said, failed bytes.Buffer
	if code := tell(testwait.Context(d.t), append([]string{"-at=" + strings.Join(d.at, ",")}, args...), &said, &failed); code != 0 {
		d.t.Fatalf("driver tell %s: %s", args, &failed)
	}
	var all driver.State
	for answers := json.NewDecoder(&said); ; {
		var one driver.State
		if err := answers.Decode(&one); err == io.EOF {
			return all
		} else if err != nil {
			d.t.Fatal(err)
		}
		if one.Failed != "" {
			d.t.Fatalf("a driver has failed: %s", one.Failed)
		}
		all.Sessions, all.Here, all.SignedIn = all.Sessions+one.Sessions, all.Here+one.Here, all.SignedIn+one.SignedIn
		all.Returning, all.Got = all.Returning+one.Returning, all.Got+one.Got
	}
}

func (d *drivers) waits(what string, holds func(driver.State) bool) {
	d.t.Helper()
	testwait.UntilPolling(d.t, 200*time.Millisecond, what, func() (driver.State, bool) {
		state := d.tell(driver.AskState)
		return state, holds(state)
	})
}

func (d *drivers) table(name string) [][]string {
	d.t.Helper()
	var all [][]string
	for _, record := range d.records {
		raw, err := os.ReadFile(filepath.Join(record, name))
		if err != nil {
			d.t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")[1:] {
			all = append(all, strings.Split(line, "\t"))
		}
	}
	return all
}

func (d *drivers) number(text string) int64 {
	d.t.Helper()
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		d.t.Fatal(err)
	}
	return n
}

type mail struct {
	session string
	log     int64
}

func (d *drivers) lacks(owed map[mail]bool) (missing, open []mail, wrong []string) {
	d.t.Helper()
	whole, all := map[mail]bool{}, map[mail]bool{}
	for _, line := range d.table(driver.MessagesFile) {
		m := mail{line[0], d.number(line[1])}
		got := d.number(line[2])
		switch {
		case !owed[m]:
			wrong = append(wrong, fmt.Sprintf("%v was sent to nobody of that name", m))
		case d.ids[m] != "" && d.ids[m] != line[4]:
			wrong = append(wrong, fmt.Sprintf("%v has the id %q, and was sent as %q", m, line[4], d.ids[m]))
		case whole[m]:
			wrong = append(wrong, fmt.Sprintf("%v comes again after its receipt", m))
		case line[3] != "" && d.number(line[3]) < got:
			wrong = append(wrong, fmt.Sprintf("%v has its receipt before the session got it", m))
		}
		all[m], whole[m] = true, line[3] != ""
	}
	for m := range owed {
		switch {
		case !all[m]:
			missing = append(missing, m)
		case !whole[m]:
			open = append(open, m)
		}
	}
	return missing, open, wrong
}

func (d *drivers) holds(owed map[mail]bool) {
	d.t.Helper()
	missing, open, wrong := d.lacks(owed)
	if len(missing)+len(open)+len(wrong) != 0 {
		d.t.Fatalf("the record lacks %d of %d messages, such as %v, has %d without a receipt, such as %v, and %d faults, such as %q; the library's words: %v",
			len(missing), len(owed), some(missing), len(open), some(open), len(wrong), some(wrong), d.words())
	}
}

func some[T any](of []T) []T { return of[:min(len(of), 3)] }

func (d *drivers) words() map[string]int {
	words := map[string]int{}
	for _, line := range d.table(driver.WordsFile) {
		words[line[2]]++
	}
	return words
}

type comebacks struct {
	mail, receipts              []time.Duration
	withoutMail, withoutReceipt []string
	whole                       int
}

func (d *drivers) returned(since time.Time) (c comebacks) {
	d.t.Helper()
	began := map[string]int64{}
	for _, line := range d.table(driver.ReturnsFile) {
		asked := d.number(line[1])
		switch {
		case asked < since.UnixNano():
			continue
		case line[2] == "":
			c.withoutMail = append(c.withoutMail, line[0])
			continue
		case line[3] == "":
			c.withoutReceipt = append(c.withoutReceipt, line[0])
		case d.number(line[2]) < asked || d.number(line[3]) < d.number(line[2]):
			d.t.Fatalf("the return of %s goes back in time: %q", line[0], line)
		}
		began[line[0]] = asked
	}
	waited := map[mail]bool{}
	for _, line := range d.table(driver.SentFile) {
		waited[mail{line[0], d.number(line[1])}] = d.number(line[2]) < began[line[0]]
	}
	lastMail, lastReceipt := map[string]int64{}, map[string]int64{}
	for _, line := range d.table(driver.MessagesFile) {
		session, got := line[0], d.number(line[2])
		if !waited[mail{session, d.number(line[1])}] || got < began[session] {
			continue
		}
		lastMail[session] = max(lastMail[session], got)
		if line[3] != "" {
			lastReceipt[session] = max(lastReceipt[session], d.number(line[3]))
		}
	}
	for session, asked := range began {
		if last := lastMail[session]; last != 0 {
			c.mail = append(c.mail, time.Duration(last-asked))
		}
		if slices.Contains(c.withoutReceipt, session) {
			continue
		}
		c.whole++
		if last := lastReceipt[session]; last != 0 {
			c.receipts = append(c.receipts, time.Duration(last-asked))
		}
	}
	slices.Sort(c.mail)
	slices.Sort(c.receipts)
	slices.Sort(c.withoutMail)
	return c
}

func (c comebacks) String() string {
	at := func(of []time.Duration) string {
		if len(of) == 0 {
			return "none"
		}
		part := func(share float64) time.Duration { return of[int(share*float64(len(of)-1))].Round(time.Millisecond) }
		return fmt.Sprintf("%d, after %s for half of them, %s for 99 of 100 and %s for the last", len(of), part(0.5), part(0.99), part(1))
	}
	return fmt.Sprintf("all mail: %s; its last receipt: %s", at(c.mail), at(c.receipts))
}

func sessionsOf(mails []mail) []string {
	names := make([]string, 0, len(mails))
	for _, m := range mails {
		names = append(names, m.session)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func (d *drivers) dispatches(project string, readers ...string) {
	d.t.Helper()
	for set := range sets {
		at := d.s.comments(fmt.Sprintf("%sS%d", project, set))
		for _, reader := range readers {
			d.owed[mail{fanouttest.SetName(reader, set, sets), int64(at)}] = true
		}
	}
}

func (d *drivers) lists(what, session string, holds func(listentry.Entry) bool) {
	d.t.Helper()
	for set := range sets {
		name := fanouttest.SetName(session, set, sets)
		testwait.Until(d.t, fmt.Sprintf("%s of %s", what, name), func() (listentry.Entry, bool) {
			entry, isFound := d.s.listOf(name)
			return entry, isFound && holds(entry)
		})
	}
}

func follows(project string) func(listentry.Entry) bool {
	return func(e listentry.Entry) bool {
		return e.Kind() == listentry.OwnList && len(e.List.Topics) == 1 && strings.HasPrefix(e.List.Topics[0], "notifications.dispatch.issue."+project+"S")
	}
}

func hasEnded(e listentry.Entry) bool { return e.Kind() == listentry.OwnEnd }

func (d *drivers) hasAll() (string, bool) {
	d.t.Helper()
	state := d.tell(driver.AskState)
	if state.Returning != 0 || state.Got < int64(len(d.owed)) {
		return fmt.Sprintf("%d are returning, and the hosts got %d of %d, words %v", state.Returning, state.Got, len(d.owed), d.words()), false
	}
	missing, open, wrong := d.lacks(d.owed)
	return fmt.Sprintf("%d missing, such as %v, %d without a receipt, such as %v, %d faults, such as %q, words %v", len(missing), some(missing), len(open), some(open), len(wrong), some(wrong), d.words()), len(missing)+len(open)+len(wrong) == 0
}

func (d *drivers) haveAll() {
	d.t.Helper()
	testwait.UntilPolling(d.t, 500*time.Millisecond, "each message and its receipt in the record", d.hasAll)
	d.holds(d.owed)
}

func (d *drivers) waitsInTheMailboxes(mails []mail) {
	d.t.Helper()
	rights := map[string]string{}
	for _, line := range d.table(driver.SignInsFile) {
		rights[line[0]] = line[2]
	}
	for _, m := range mails {
		subject, err := native.SessionMailboxSubject(m.session, rights[m.session])
		if err != nil {
			d.t.Fatalf("the last sign-in of %s has the rights %q: %v", m.session, rights[m.session], err)
		}
		testwait.Until(d.t, fmt.Sprintf("message %d as the newest in the mailbox of %s", m.log, m.session), func() (string, bool) {
			newest, err := d.s.js.GetLastMsg(native.MailboxStream, subject, nats.Context(testwait.Context(d.t)))
			if err != nil {
				return err.Error(), false
			}
			at := newest.Header.Get(native.HeaderLogSeq)
			return at, at == strconv.FormatInt(m.log, 10)
		})
	}
}

func TestASessionThatTheDayEndsWhileItIsGoneEndsAtItsReturn(t *testing.T) {
	s := startServers(t, 64<<20)
	s.startsFanout()
	s.startsReadService()
	d, began := startDrivers(t, s, 1, 4*sets), time.Now()
	d.tell(driver.AskCome)
	for _, name := range []string{"changes", "ends"} {
		d.lists("the first list", name, follows("DEMO"))
	}
	d.tell(driver.AskLeave)
	d.tell("-began="+time.Now().Add(-time.Minute).Format(time.RFC3339Nano), driver.AskPlay)
	testwait.Pause(withoutReading)
	d.tell(driver.AskCome)
	d.lists("the own end", "ends", hasEnded)
	d.lists("the other topic", "changes", follows("OTHER"))
	d.lists("the first list", "comes", follows("DEMO"))
	d.waits("the ended sessions to go", func(state driver.State) bool { return state.Here == 3*sets && state.Returning == 0 })
	if words := d.words(); words["not ended"] != 0 {
		t.Errorf("the library's words are %v, and each end got through", words)
	}
	ends := slices.DeleteFunc(d.table(driver.WordsFile), func(line []string) bool { return line[2] != "ended" })
	for _, line := range ends {
		if asked, named := strings.CutPrefix(line[3], "asked_ns="); !named || !strings.HasPrefix(line[0], "ends") || d.number(asked) > d.number(line[1]) || d.number(asked) < began.UnixNano() {
			t.Errorf("the record says %q of an end, want a session that the day ended, when it asked and when it had the answer", line)
		}
	}
	if len(ends) != sets {
		t.Errorf("the record has the times of %d ends, want those of %d", len(ends), sets)
	}
	d.tell(driver.AskEnd)
	if err := testwait.Receive(t, "the driver to end", d.ended[0]); err != nil {
		t.Fatal(err)
	}
}

func TestTheRecordHoldsWhatWasSent(t *testing.T) {
	sessions, n := setting(t, sessionsSetting, 48), setting(t, driversSetting, 2)
	s := startServers(t, int64(max(64, sessions/50))<<20)
	s.startsFanout()
	startsReading := func() (stop func()) {
		var stops []func()
		for range setting(t, readersSetting, 1) {
			stops = append(stops, s.startsReadService())
		}
		return func() {
			for _, stop := range stops {
				stop()
			}
		}
	}
	stopReading := startsReading()
	d := startDrivers(t, s, n, sessions)

	sends := func(each int) (sent []mail) {
		t.Helper()
		before := len(d.table(driver.SentFile))
		d.tell("-each="+strconv.Itoa(each), driver.AskSend)
		lines := d.table(driver.SentFile)
		if got := len(lines) - before; got != each*sessions {
			t.Fatalf("the drivers sent %d messages, want %d to each of %d sessions", got, each, sessions)
		}
		for _, line := range lines {
			m := mail{line[0], d.number(line[1])}
			if strings.HasPrefix(m.session, "ends-") || d.owed[m] {
				continue
			}
			d.owed[m], d.ids[m], sent = true, line[3], append(sent, m)
			if line[3] == "" {
				t.Fatalf("the record has no id of %v", m)
			}
		}
		return sent
	}
	began := time.Now()
	d.tell(fmt.Sprintf("-over=%ds", setting(t, startSetting, 0)), driver.AskCome)
	d.waits("the sessions to sign in", func(state driver.State) bool { return state.SignedIn == int64(sessions-sets) })
	t.Logf("%d sessions signed in within %s", sessions-sets, time.Since(began).Round(time.Millisecond))
	for _, name := range []string{"stays", "changes", "ends"} {
		d.lists("the first list", name, follows("DEMO"))
	}
	d.dispatches("DEMO", "stays", "changes", "ends")
	d.haveAll()
	d.tell("-began="+time.Now().Format(time.RFC3339Nano), driver.AskPlay)
	d.lists("the other topic", "changes", follows("OTHER"))
	d.lists("the first list", "comes", follows("DEMO"))
	d.lists("the own end", "ends", hasEnded)
	d.dispatches("DEMO", "stays", "comes")
	d.dispatches("OTHER", "changes")
	sends(2)
	d.haveAll()

	leaves := func() {
		t.Helper()
		d.tell(driver.AskLeave)
		d.dispatches("OTHER", "changes")
		sends(2)
	}
	comesSlowly := func() (since time.Time) {
		t.Helper()
		since = time.Now()
		d.tell(fmt.Sprintf("-over=%ds", setting(t, returnSetting, 1)), driver.AskCome)
		d.waits("the sessions to have their mail", func(state driver.State) bool { return state.Returning == 0 && state.Here == int64(sessions-sets) })
		d.haveAll()
		return since
	}
	leaves()
	back := d.returned(comesSlowly())
	if back.whole != sessions-sets {
		t.Fatalf("the record has %d whole returns, want %d", back.whole, sessions-sets)
	}
	t.Logf("back over a while: %s", back)

	d.tell(driver.AskLeave)
	waits := sends(1)
	d.waitsInTheMailboxes(waits)
	stopReading()
	d.tell(driver.AskCome)
	testwait.Pause(withoutReading)
	d.tell(driver.AskState)
	missing, _, _ := d.lacks(d.owed)
	byName := func(a, b mail) int { return cmp.Or(strings.Compare(a.session, b.session), cmp.Compare(a.log, b.log)) }
	slices.SortFunc(missing, byName)
	slices.SortFunc(waits, byName)
	if !slices.Equal(missing, waits) {
		t.Fatalf("without the read service the record lacks %d messages, such as %v, want the %d that wait, such as %v", len(missing), some(missing), len(waits), some(waits))
	}
	t.Logf("without the read service the record lacks each of the %d messages that waited", len(waits))
	d.tell(driver.AskLeave)
	startsReading()
	comesSlowly()

	leaves()
	since, look := time.Now(), time.Duration(setting(t, lookSetting, 0))*time.Second
	d.tell(driver.AskCome)
	testwait.UntilPolling(t, 500*time.Millisecond, "the sessions to have their mail", func() (string, bool) {
		if look > 0 && time.Since(since) >= look {
			return "", true
		}
		return d.hasAll()
	})
	d.ends()
	for i, done := range d.done {
		use := done.ProcessState
		t.Logf("driver %d took %s of processor time", i, use.UserTime()+use.SystemTime())
	}
	back = d.returned(since)
	missing, open, wrong := d.lacks(d.owed)
	if lacks := sessionsOf(missing); !slices.Equal(lacks, back.withoutMail) {
		t.Errorf("%d sessions lack mail, such as %v, and the record names %d, such as %v", len(lacks), some(lacks), len(back.withoutMail), some(back.withoutMail))
	}
	for _, session := range sessionsOf(open) {
		if !slices.Contains(back.withoutMail, session) && !slices.Contains(back.withoutReceipt, session) {
			t.Errorf("%s has mail without a receipt, and its return says nothing of it", session)
		}
	}
	if len(wrong) != 0 {
		t.Errorf("the record has %d faults, such as %q", len(wrong), some(wrong))
	}
	t.Logf("back at once, %d sessions without their mail after %s: %s", len(back.withoutMail), time.Since(since).Round(time.Second), back)
	d.readsTheRest()
}

func (d *drivers) ends() {
	d.t.Helper()
	d.tell(driver.AskEnd)
	for _, ended := range d.ended {
		if err := testwait.Receive(d.t, "a driver to end", ended); err != nil {
			d.t.Fatal(err)
		}
	}
}

func (d *drivers) readsTheRest() {
	d.t.Helper()
	var late int64
	for _, line := range d.table(driver.LateFile) {
		late = max(late, d.number(line[1]))
	}
	d.t.Logf("a driver was late by %s at most; the library's words: %v", time.Duration(late), d.words())
	for _, record := range d.records {
		raw, err := os.ReadFile(filepath.Join(record, driver.ClocksFile))
		if err != nil {
			d.t.Fatal(err)
		}
		var reading fanouttest.ClockReading
		if err := json.NewDecoder(bytes.NewReader(raw)).Decode(&reading); err != nil {
			d.t.Fatalf("read the clocks: %v", err)
		}
		if len(reading.Ahead) != 1 || reading.At.IsZero() || max(reading.Ahead[0], -reading.Ahead[0]) > reading.Unknown[0] {
			d.t.Errorf("the clock of this very machine stands apart from itself: %+v", reading)
		}
		raw, err = os.ReadFile(filepath.Join(record, driver.MachineFile))
		if err != nil {
			d.t.Fatal(err)
		}
		var use fanouttest.MachineUse
		if err := json.Unmarshal(raw, &use); err != nil || len(use.Marks) == 0 {
			d.t.Errorf("the record does not say what the machine was busy with: %s (%v)", raw, err)
		}
	}
	d.t.Logf("the library said %v", slices.Sorted(maps.Keys(d.words())))
}
