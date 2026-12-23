package nativeclient_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natsdial"
)

// The rig of go-v-connection-build. Its two cases need two test binaries: an ordinary one, which
// runs case 2 (//go:build natslive), and one whose link stamps a commit into buildversion, built
// with the natslive_stamped tag alone and so without the natslive files, which runs case 1. So this
// file has no build tag, and both cases call it.

// namedSession is the session whose connections the rig reads, and namedReconnect its
// ReconnectPeriod.
const (
	namedSession   = "ses_native_named"
	namedReconnect = 5 * time.Second
)

// connectionNames are the names the server's own list of connections (/connz) gives the three
// connections a session holds in turn: its first, the one it dials again after the server closed
// the first, and its new context's after ChangeScope.
type connectionNames struct {
	first, redial, moved string
}

// heldConnectionNames starts a session on a NATS server of the test's own, its connections named
// host by the session's NATS options (nats.Name), and reads each connection's name from the
// server's /connz while the session holds it: the connection subscribed to the context's live
// subject; once the server has kicked that one ($SYS.REQ.SERVER.<id>.KICK) and the session's clock
// has moved one ReconnectPeriod, the other connection subscribed to that subject; and after
// ChangeScope the one subscribed to the new context's live subject. The server has JetStream with
// the positions and presence buckets a session's start reads and writes, and a system account for
// the kick. No catch-up service answers: none of the three dials waits for one.
func heldConnectionNames(t *testing.T, host string) connectionNames {
	t.Helper()
	systemSeed, systemUser := testnats.User(t)
	_, sessionUser := testnats.User(t)
	server, uri := testnats.StartConfig(t, fmt.Sprintf(`jetstream {}
accounts {
  SESSION { jetstream: enabled, users: [ { nkey: %q } ] }
  SYS { users: [ { nkey: %q } ] }
}
system_account: SYS
no_auth_user: %q
`, sessionUser, systemUser, sessionUser), []string{"-js"}, true)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the admin's JetStream: %v", err)
	}
	for _, bucket := range []string{native.PositionsBucket, native.PresenceBucket} {
		if _, err := js.CreateKeyValue(testwait.Context(t), jetstream.KeyValueConfig{Bucket: bucket}); err != nil {
			t.Fatalf("create the bucket %s: %v", bucket, err)
		}
	}
	system, err := testnats.ConnectSeed(t, uri, systemSeed)
	if err != nil {
		t.Fatalf("connect as the system account's user: %v", err)
	}
	t.Cleanup(system.Close)

	clock := clocktest.Held()
	token := native.TokenAnswer{Scope: "person", Projects: []string{"INFRA"}}
	topics := []string{contracts.AgentSubject("INFRA", namedSession)}
	s, err := nativeclient.Start(testwait.Context(t), nativeclient.SessionConfig{
		Session:         namedSession,
		Token:           token,
		Topics:          topics,
		Servers:         []string{uri},
		Plan:            natsdial.Plan{DialBound: 10 * time.Second, PassBudget: 30 * time.Second, RedialWait: time.Second},
		NATS:            []nats.Option{nats.Name(host)},
		Clock:           nativeclient.AdaptClock(clock),
		Host:            newFakeHost(),
		Presence:        native.Presence{ClientInstanceID: "instance-1", Plugin: "nativeclient-named", PluginVersion: "1"},
		Periods:         sessionPeriods,
		PresencePeriod:  time.Hour,
		ReconnectPeriod: namedReconnect,
	})
	if err != nil {
		t.Fatalf("start the session: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx, err := token.ContextID(namedSession)
	if err != nil {
		t.Fatal(err)
	}

	first := listedConnection(t, server, liveSubjectOf(t, ctx), 0)
	kick(t, system, first)
	testwait.Until(t, "the session's loss of its first connection", func() (nativeclient.ContextView, bool) {
		v, err := s.View(testwait.Context(t))
		if err != nil {
			t.Fatalf("the session's view: %v", err)
		}
		return v, !v.Subscribed
	})
	clock.Advance(namedReconnect)
	redial := listedConnection(t, server, liveSubjectOf(t, ctx), first.cid)

	moved, err := s.ChangeScope(testwait.Context(t), native.TokenAnswer{Scope: "person", Projects: []string{"DOCS", "INFRA"}}, topics)
	if err != nil {
		t.Fatalf("change the session's scope: %v", err)
	}
	if moved == ctx {
		t.Fatalf("ChangeScope kept the session's context %s", ctx)
	}
	return connectionNames{first: first.name, redial: redial.name, moved: listedConnection(t, server, liveSubjectOf(t, moved), 0).name}
}

// liveSubjectOf is the live subject of the named session's context ctx.
func liveSubjectOf(t *testing.T, ctx string) string {
	t.Helper()
	live, err := native.SessionLiveSubject(namedSession, ctx)
	if err != nil {
		t.Fatal(err)
	}
	return live
}

// listed is one connection of a server's /connz: the server's id, the connection's id there and
// its name.
type listed struct {
	server string
	cid    uint64
	name   string
}

// listedConnection waits until the server's /connz lists an open connection, other than the one
// whose id is other, subscribed to subject, and returns it.
func listedConnection(t *testing.T, server *testnats.Server, subject string, other uint64) listed {
	t.Helper()
	endpoint := server.MonitorURL() + "/connz?subs=1&limit=1024"
	return testwait.Until(t, "a connection subscribed to "+subject+" in "+endpoint, func() (listed, bool) {
		response, err := http.Get(endpoint)
		if err != nil {
			t.Fatalf("read %s: %v", endpoint, err)
		}
		var connz struct {
			Server      string `json:"server_id"`
			Connections []struct {
				CID  uint64   `json:"cid"`
				Name string   `json:"name"`
				Subs []string `json:"subscriptions_list"`
			} `json:"connections"`
		}
		err = json.NewDecoder(response.Body).Decode(&connz)
		response.Body.Close()
		if err != nil {
			t.Fatalf("decode %s: %v", endpoint, err)
		}
		for _, c := range connz.Connections {
			if c.CID != other && slices.Contains(c.Subs, subject) {
				return listed{server: connz.Server, cid: c.CID, name: c.Name}, true
			}
		}
		return listed{}, false
	})
}

// kick has the server close connection c ($SYS.REQ.SERVER.<id>.KICK) as system, a connection of
// the server's system account, and fails the test unless the server answers that it did.
func kick(t *testing.T, system *nats.Conn, c listed) {
	t.Helper()
	reply, err := system.RequestWithContext(testwait.Context(t), "$SYS.REQ.SERVER."+c.server+".KICK", fmt.Appendf(nil, `{"cid":%d}`, c.cid))
	if err != nil {
		t.Fatalf("kick connection %d: %v", c.cid, err)
	}
	var answer struct {
		Error *struct {
			Description string `json:"description"`
		} `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil || answer.Error != nil {
		t.Fatalf("the server's answer to the kick of connection %d is %s (%v), not a kick", c.cid, reply.Data, err)
	}
}
