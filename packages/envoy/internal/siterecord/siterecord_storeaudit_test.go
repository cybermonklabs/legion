//go:build storeaudit

package siterecord

import (
	"context"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
)

// recordFromAGoroutine sends Raw from a goroutine it starts, as internal/bus's startBounded sends a
// bounded call, with its own callers adopted there.
func recordFromAGoroutine(conn *nats.Conn) {
	caller := Spawn()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer caller.Adopt()()
		Raw(context.Background(), conn, "$JS.API.STREAM.MSG.GET.KV_b")
	}()
	<-done
}

// TestARecordHoldsTheFramesOfTheGoroutineThatStartedItsCall: a request sent on a goroutine that
// adopted its starter's callers (Spawn, Adopt) is recorded with its own frames, outward from the
// callee's, then the frames of the function that started the goroutine and of that function's
// callers, so the audit finds the site outside the goroutine. It fails where Adopt hands the
// goroutine nothing.
func TestARecordHoldsTheFramesOfTheGoroutineThatStartedItsCall(t *testing.T) {
	path := recorderFile(t)
	conn := &nats.Conn{}
	registerConnection(conn, Transport{})
	recordFromAGoroutine(conn)
	lines := recorderLines(t, path)
	if len(lines) != 1 || lines[0].Event != "candidate" {
		t.Fatalf("want one candidate, got %+v", lines)
	}
	got := lines[0]
	if got.Verb != "MSG.GET" || got.Store != "KV_b" || got.Subject != "$JS.API.STREAM.MSG.GET.KV_b" {
		t.Errorf("record of %s, verb %s, store %s", got.Subject, got.Verb, got.Store)
	}
	var functions []string
	for _, f := range got.Frames {
		functions = append(functions, f.Function)
	}
	const pkg = "github.com/sjawhar/envoy/internal/siterecord."
	want := []string{pkg + "Raw", pkg + "recordFromAGoroutine.func1", pkg + "recordFromAGoroutine",
		pkg + "TestARecordHoldsTheFramesOfTheGoroutineThatStartedItsCall"}
	at := 0
	for _, function := range functions {
		if at < len(want) && function == want[at] {
			at++
		}
	}
	if at < len(want) {
		t.Errorf("the record's frames hold %v in order only up to %s:\n%s", want, want[at], strings.Join(functions, "\n"))
	}
}
