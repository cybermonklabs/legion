package driver

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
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
