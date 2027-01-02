package driver

import (
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestALeaveEndsASlowCome(t *testing.T) {
	d, err := New(Config{Servers: []string{"nats://127.0.0.1:1"}, Sessions: 3, Out: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	came := make(chan error, 1)
	go func() { came <- d.Come(time.Hour) }()
	testwait.UntilPolling(t, time.Millisecond, "the first session to come", func() (State, bool) {
		state := d.State()
		return state, state.Here == 1
	})
	left := make(chan error, 1)
	go func() { left <- d.Leave() }()
	if err := testwait.Receive(t, "the leave to end", left); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the come to end", came); err == nil {
		t.Error("the come does not say that not all came")
	}
	if state := d.State(); state.Here != 0 {
		t.Fatalf("after the leave %d sessions are here", state.Here)
	}
	if err := d.End(); err != nil {
		t.Fatal(err)
	}
}

func TestTheRecordIsWholeOnceEndHasAnswered(t *testing.T) {
	out := t.TempDir()
	d, err := New(Config{Servers: []string{"nats://127.0.0.1:1"}, Sessions: 3, Out: out, Word: "w"})
	if err != nil {
		t.Fatal(err)
	}
	isOver := false
	server := httptest.NewServer(d.Handler(func() { isOver = true }))
	if _, err := Tell(testwait.Context(t), strings.TrimPrefix(server.URL, "http://"), "w", AskEnd, Ask{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, MachineFile)); err != nil {
		t.Errorf("the record lacks its last file: %v", err)
	}
	if server.Close(); !isOver {
		t.Error("nobody hears that the driver has ended")
	}
	if err := d.End(); err != nil {
		t.Fatal(err)
	}
}

func TestTheRecordSaysWhichGapCameWhichWayAndEachNumberOfAMessage(t *testing.T) {
	out := t.TempDir()
	d, err := New(Config{Servers: []string{"nats://127.0.0.1:1"}, Sessions: 1, Out: out})
	if err != nil {
		t.Fatal(err)
	}
	s := d.sessions[0]
	gap := nativeclient.SessionGap{Gap: native.SessionMailPageGap{GapID: "the-gap", Kind: "lost", Since: 1_798_000_000_123, LastLost: 7}}
	copied := native.SessionMailCopy{MessageID: "the-message", LogSeq: 40, Seq: 8}
	for _, item := range []nativeclient.SessionItem{{Gap: &gap}, {Message: &nativeclient.SessionMessage{Mail: copied}}} {
		if err := s.Give(t.Context(), nativeclient.Item{Mail: &item}, func(nativeclient.Answer) uint64 { return 0 }); err != nil {
			t.Fatal(err)
		}
	}
	s.Save(t.Context(), nativeclient.SessionNews{Gap: &gap}, func(error) {})
	for _, m := range s.open {
		s.writes(m, time.Time{})
	}
	if err := d.End(); err != nil {
		t.Fatal(err)
	}
	rows := func(name string) (all []map[string]string) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
		names := strings.Split(lines[0], "\t")
		for _, line := range lines[1:] {
			row := map[string]string{}
			for i, value := range strings.Split(line, "\t") {
				row[names[i]] = value
			}
			all = append(all, row)
		}
		return all
	}
	words := map[string]string{}
	for _, row := range rows(WordsFile) {
		words[row["word"]] = row["about"]
	}
	const about = "the-gap kind=lost since=1798000000123 last_lost=7"
	if want := map[string]string{"gap in the mail": about, "gap with the list": about}; !maps.Equal(words, want) {
		t.Errorf("the words are %v, want %v", words, want)
	}
	messages := rows(MessagesFile)
	if len(messages) != 1 || messages[0]["log_seq"] != "40" || messages[0]["mailbox_seq"] != "8" || messages[0]["message_id"] != "the-message" {
		t.Errorf("the messages are %v, want one with the numbers 40 in the log and 8 in the mailbox", messages)
	}
}
