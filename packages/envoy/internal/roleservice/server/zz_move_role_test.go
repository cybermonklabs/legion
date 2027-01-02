package server_test

import (
	"bytes"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const moverAccount = "system:serviceaccount:example-ns:example-session-move"

func (p *programs) makesMoves(t *testing.T) {
	t.Helper()
	config := nats.StreamConfig{
		Name: "KV_" + native.TransfersBucket, Subjects: []string{"$KV." + native.TransfersBucket + ".>"}, MaxMsgsPerSubject: 1,
		Discard: nats.DiscardNew, AllowRollup: true, DenyDelete: true, AllowDirect: true, Replicas: p.copies, Storage: nats.FileStorage,
		Metadata: map[string]string{bus.StreamIDMetadataKey: "the-moves"},
	}
	_, err := p.stream.AddStream(&config)
	require.NoError(t, err)
}

type saidNow struct {
	t     *testing.T
	began time.Time
	mu    sync.Mutex
	text  bytes.Buffer
}

func (s *saidNow) Write(line []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.t.Logf("MOVE %s: %s", time.Since(s.began).Round(time.Second), strings.TrimSpace(string(line)))
	return s.text.Write(line)
}

func TestZARoleInAMove(t *testing.T) {
	p, holder := startSides(t)
	p.leaveTo(t, roles.Group{Side: roles.GroupService})
	other := p.register(t, "epoch-1")
	names := map[string]string{"kept": p.role(openProject), "taken by an ordinary claim": p.role(openProject), "asked for softly": p.role(openProject)}
	epochs := map[string]uint64{}
	for what, role := range names {
		epochs[what] = p.takes(t, holder, role)
		t.Logf("RESULT the role that is %s is %s: %s holds it with epoch %d", what, role, holder.identity, epochs[what])
	}
	mail := p.mailboxes(t)
	began := time.Now()
	since := func() time.Duration { return time.Since(began).Round(time.Second) }
	beats := func(when string) {
		for what, s := range map[string]*session{"the agent that moves": holder, "the other agent": other} {
			status, body := p.heartbeat(t, s)
			t.Logf("RESULT %s (%s), a heartbeat of %s: %d %.300s", when, since(), what, status, body)
		}
	}
	lookups := func(when string) {
		for what, role := range names {
			status, body := p.lookup(t, role)
			t.Logf("RESULT %s (%s), a lookup of the role that is %s: %d %.400s", when, since(), what, status, body)
		}
	}
	sent := map[string]contracts.Envelope{}
	sends := func(when string) {
		item := messageOf(p.open)(t, names["kept"])
		status, body := p.publish(t, p.open, item)
		t.Logf("RESULT %s (%s), another agent sends to the role that is kept: %d %.400s", when, since(), status, body)
		sent[when] = item
		own := messageOf(holder)(t, names["kept"])
		free := p.role(openProject)
		own.Topic = contracts.RoleTopicPrefix + free
		status, body = p.publish(t, holder, own)
		t.Logf("RESULT %s (%s), the agent that moves sends to a role that nobody holds: %d %.400s", when, since(), status, body)
	}
	asks := func(when, what string, s *session, soft bool) {
		status, body := p.post(t, s, "/v1/roles/set", listenerwire.RoleSetRequest{SessionID: s.identity, Role: names[what], ClientInstanceID: s.process, Soft: soft})
		t.Logf("RESULT %s (%s), %s asks for the role that is %s (soft %t): %d %.400s", when, since(), s.identity, what, soft, status, body)
	}
	beats("before the move")
	lookups("before the move")
	sends("before the move")
	said := &saidNow{t: t, began: time.Now()}
	began = said.began
	admin := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-admin", Target: "../../../cmd/envoy-admin"})
	command := exec.CommandContext(t.Context(), admin, "session", "move", holder.identity, "--to", "native", "--served-roles", "all",
		"--servers", p.hub, "--sign-in-url", p.broker, "--token-file", p.tokenFile(t, moverAccount, hubAudience, ""))
	command.Stdout, command.Stderr = said, said
	began = time.Now()
	require.NoError(t, command.Start())
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	at := func(minute float64) {
		t.Helper()
		select {
		case <-time.After(time.Until(began.Add(time.Duration(minute * float64(time.Minute))))):
		case err := <-done:
			t.Fatalf("the move ended after %s: %v", since(), err)
		}
	}
	for minute := 1.0; minute < 11.5; minute += 1.5 {
		at(minute)
		beats(fmt.Sprintf("minute %.1f", minute))
		switch minute {
		case 1:
			lookups("minute 1")
			sends("minute 1")
			asks("minute 1", "asked for softly", other, true)
		case 5.5:
			at(6)
			lookups("minute 6")
			asks("minute 6", "asked for softly", other, true)
			asks("minute 6", "taken by an ordinary claim", other, false)
		case 7:
			lookups("minute 7")
			sends("minute 7")
			asks("minute 7", "kept", holder, true)
		}
	}
	err := <-done
	t.Logf("RESULT the move ended after %s: %v", since(), err)
	if err != nil {
		t.Errorf("the move failed: %v", err)
	}
	lookups("right after the move")
	sends("right after the move")
	beats("right after the move")
	stored := map[string]int{}
	_ = p.admin.FlushWithContext(testnats.Context(t))
	for {
		message, err := mail.NextMsg(3 * time.Second)
		if err != nil {
			break
		}
		for when, item := range sent {
			if strings.Contains(string(message.Data), item.PayloadSummary) {
				stored[when]++
			}
		}
	}
	for when, item := range sent {
		t.Logf("RESULT the message to the role that was sent %s: %d times in the role's mailbox, %d times in the listener's log", when, stored[when], len(p.stored(t, item.PayloadSummary, "")))
		if stored[when] != 1 {
			t.Errorf("the message of %s is %d times in the role's mailbox, want once", when, stored[when])
		}
	}
	token, err := holder.broker.Token(testwait.Context(t))
	t.Logf("RESULT the token of the agent that moved names the path %q: %v", token.Path, err)
	for what, role := range names {
		lease, err := p.stream.GetLastMsg("KV_"+bus.RoleLeasesBucket, "$KV."+bus.RoleLeasesBucket+"."+role)
		if err != nil {
			t.Logf("RESULT the lease of the role that is %s: %v", what, err)
			continue
		}
		t.Logf("RESULT the lease of the role that is %s, whose first epoch was %d: %.500s", what, epochs[what], lease.Data)
	}
	received := 0
	for waiting := true; waiting; {
		select {
		case frame := <-holder.frames:
			received++
			t.Logf("RESULT the old side gave the agent that moves %.200s", frame.item.PayloadSummary)
		default:
			waiting = false
		}
	}
	t.Logf("RESULT the old side gave the agent that moves %d messages in all", received)
}
