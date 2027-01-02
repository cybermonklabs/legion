//go:build testhooks && unix

package privateprojects

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

//nolint:paralleltest // it sets bus.BeforeAnsweredStateReadForTest and bus.LifeEndGateForTest, which every bus call in the process reads
func TestAnOpenTheServerAnswersWhileNATSReconnectsReadsAsFailedNotAsAWaitForNATS(t *testing.T) {
	seed, public := testnats.User(t)
	config := fmt.Sprintf("accounts {\n  NOJS {\n    users = [ { nkey: %q, permissions: { publish: { deny: [%q] } } } ]\n  }\n}\n", public, "$JS.API.STREAM.INFO."+bus.Stream)
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
	proxy := testnats.StartProxy(t, uri)
	t.Cleanup(proxy.Restore)
	name := "private-projects-answered-" + t.Name()
	bucket, err := envoybus.ConnectPrivateProjects(name, []string{proxy.URL()}, func(string) (string, bool) { return "", false },
		natscred.Credential{Seed: seed, SeedVariable: natscred.NkeySeedEnvVar})
	if err != nil {
		t.Fatalf("connect the writer: %v", err)
	}
	t.Cleanup(bucket.Close)
	own := func(conn *nats.Conn) bool {
		build, named := strings.CutPrefix(conn.Opts.Name, name+" ")
		return conn.Opts.Name == name || named && build != "" && !strings.Contains(build, " ")
	}
	var gateClosed atomic.Bool
	gateOpened := make(chan struct{})
	openGate := sync.OnceFunc(func() { close(gateOpened) })
	t.Cleanup(openGate)
	t.Cleanup(bus.LifeEndGateForTest(func(conn *nats.Conn) {
		if gateClosed.Load() && own(conn) {
			<-gateOpened
		}
	}))
	testwait.Eventually(t, "the writer's connection to come up", bucket.Connected)

	type handOff struct {
		conn *nats.Conn
		code nats.ErrorCode
	}
	handOffs := make(chan handOff, 1)
	var selected atomic.Int32
	letGo := make(chan struct{})
	release := sync.OnceFunc(func() { close(letGo) })
	t.Cleanup(release)
	restore := sync.OnceFunc(bus.BeforeAnsweredStateReadForTest(func(conn *nats.Conn, err error) {
		var answer *nats.APIError
		if !own(conn) || !errors.As(err, &answer) || answer.ErrorCode != nats.JSErrCodeJetStreamNotEnabledForAccount || selected.Add(1) != 1 {
			return
		}
		handOffs <- handOff{conn: conn, code: answer.ErrorCode}
		<-letGo
	}))
	t.Cleanup(restore)
	var reached atomic.Bool
	syncs := make(chan error, 1)
	go func() {
		_, err := bucket.Sync(testwait.Context(t), func(context.Context, map[string]int64) (map[string]envoybus.ProjectPrivacy, error) {
			reached.Store(true)
			return nil, nil
		})
		syncs <- err
	}()
	handed := testwait.UntilBeforeAnswer(t, "the open's answer to reach the bus's read of the writer's connection's state", "Sync", syncs, func() (handOff, bool) {
		select {
		case handed := <-handOffs:
			return handed, true
		default:
			return handOff{}, false
		}
	})
	t.Logf("the hook selected the call on its own connection %q whose answer was a JetStream API error, code %d, while Sync ran", handed.conn.Opts.Name, handed.code)
	gateClosed.Store(true)
	proxy.Cut()
	status := testwait.Until(t, "the writer's connection to read reconnecting once its proxy was cut", func() (nats.Status, bool) {
		status := handed.conn.Status()
		return status, status == nats.RECONNECTING
	})
	t.Logf("the writer's connection read %v before the hook let the open's answer go", status)
	release()
	restore()
	err = testwait.Receive(t, "Sync's answer once the hook let the open's answer go", syncs)
	openGate()
	proxy.Restore()
	t.Logf("calls on its own connection with that answer that the hook matched: %d, of which it handed off the first; Sync answered: %v", selected.Load(), err)

	var answer *nats.APIError
	switch {
	case reached.Load() || err == nil:
		t.Fatalf("Sync answered %v and read the private projects, want the open's failure: the open was not the server's 10039 answer this test arranged", err)
	case errors.Is(err, bus.ErrRequestLostWithConnection) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		t.Fatalf("Sync answered %v, a loss with the connection or an ended wait: this run is no control evidence", err)
	case !strings.Contains(err.Error(), "open KV bucket") || !errors.As(err, &answer) || answer.ErrorCode != nats.JSErrCodeJetStreamNotEnabledForAccount:
		t.Fatalf("Sync answered %v, want the open's failure holding the server's answer (code %d)", err, nats.JSErrCodeJetStreamNotEnabledForAccount)
	}
	switch state := outcomeOf(envoybus.PrivateProjectsSync{}, err); state {
	case waitingForNATS:
		t.Fatalf("a pass whose open the server answered (code %d) while the connection read as reconnecting came to waitingForNATS (%v), want failed: the server answered the open, so the pass does not wait for NATS", answer.ErrorCode, err)
	case failed:
	default:
		t.Fatalf("a pass whose open the server answered (code %d) while the connection read as reconnecting came to outcome %d (%v), want failed (%d)", answer.ErrorCode, state, err, failed)
	}
}
