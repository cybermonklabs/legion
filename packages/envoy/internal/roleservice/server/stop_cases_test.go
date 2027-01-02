package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	listenersConnection  = "envoy-listener "
	roleStoresConnection = "envoy-role-service-stores"

	callWait = 5 * time.Second
)

func TestTheBuiltProgramsServeARoleAfterAStopOfTheListenersServer(t *testing.T) {
	t.Parallel()
	eachActAfterAStop(t, listenersConnection)
}

func TestTheBuiltProgramsServeARoleAfterAStopOfTheRoleServicesServer(t *testing.T) {
	t.Parallel()
	eachActAfterAStop(t, roleStoresConnection)
}

type act func() (said string, done bool, err error)

func eachActAfterAStop(t *testing.T, connection string) {
	t.Helper()
	p := startProgramsOn(t, hubServers, func(servers []string) string { return strings.Join(servers, ",") })
	p.awaitEveryCopy(t)
	holder := p.runs(t)
	taken, held, given := p.role(openProject), p.role(openProject), p.role(openProject)
	epoch, givenEpoch := holder.takes(t, held), holder.takes(t, given)
	at := p.serverOf(t, connection)
	living := p.cluster.Servers[(at+1)%len(p.cluster.Servers)].URL()
	admin, err := testnats.ConnectSeed(t, living, p.adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	p.admin, holder.conn = admin, connect(t, living, holder.credential, holder.inbox)
	mail, item := p.mailboxes(t), p.open.message(held)

	// The acts begin before the stop and repeat until they succeed after it, so that each of them meets the outage.
	answers := make(map[string]string)
	var stopped atomic.Bool
	var mu sync.Mutex
	var acts sync.WaitGroup
	for name, try := range map[string]act{
		"claim": overNATS(t, func(ctx context.Context) (string, bool, error) {
			answer, err := holder.claim(ctx, taken)
			return answer.Result, answer.Result == native.RoleClaimResultHeld, err
		}, native.RoleClaimResultUnavailable),
		"release": overNATS(t, func(ctx context.Context) (string, bool, error) {
			answer, err := ask(ctx, holder.sender, native.RoleCallVerbRelease, native.RoleReleaseRequest{
				HeldRole: native.HeldRole{Role: given, Project: openProject, HolderEpoch: givenEpoch}, Mode: native.RoleReleaseModeRelease,
			}, native.EncodeRoleReleaseRequest, native.DecodeRoleEndAnswer)
			// A repeat of a release that was done hears that the epoch is superseded.
			return answer.Result, answer.Result == native.RoleEndResultDone || answer.Result == native.RoleEndResultSuperseded, err
		}, native.RoleEndResultUnavailable),
		"send":   overHTTP(func() (int, []byte) { return p.publish(t, p.open, item) }),
		"lookup": overHTTP(func() (int, []byte) { return p.lookup(t, held) }),
		"list":   overHTTP(func() (int, []byte) { return p.list(t, holder) }),
	} {
		acts.Go(func() {
			answer := untilDone(t, name, &stopped, try)
			mu.Lock()
			defer mu.Unlock()
			answers[name] = answer
		})
	}
	p.cluster.Servers[at].Stop(t)
	stopped.Store(true)
	acts.Wait()
	if t.Failed() {
		return
	}
	require.NotEqual(t, at, p.serverOf(t, connection), "the server of the connection after the stop")

	requireMail(t, mail, item)
	var sent listenerwire.PublishResponse
	require.NoError(t, json.Unmarshal([]byte(answers["send"]), &sent))
	require.Equal(t, holder.identity, sent.Holder, "%s", answers["send"])
	require.False(t, sent.Kept, "%s", answers["send"])
	var found listenerwire.RoleHolder
	require.NoError(t, json.Unmarshal([]byte(answers["lookup"]), &found))
	require.Equal(t, holder.identity, found.Holder, "%s", answers["lookup"])
	require.Equal(t, epoch, found.HolderEpoch, "%s", answers["lookup"])
	require.Contains(t, rolesListed(t, answers["list"]), held, "the list of the session's roles")
	status, body := p.lookup(t, taken)
	require.Equal(t, http.StatusOK, status, "%s", body)
	status, body = p.lookup(t, given)
	require.Equal(t, http.StatusNotFound, status, "%s", body)
	testwait.Until(t, "the list to name what the session holds once every act succeeded", func() (string, bool) {
		status, body := p.list(t, holder)
		if status != http.StatusOK {
			return string(body), false
		}
		now := rolesListed(t, string(body))
		return string(body), slices.Contains(now, held) && slices.Contains(now, taken) && !slices.Contains(now, given)
	})
}

func (p *programs) awaitEveryCopy(t *testing.T) {
	t.Helper()
	for stream := range p.stream.StreamNames() {
		if stream != bustest.MarkerStream {
			testnats.AwaitStreamCopies(t, p.stream, stream, len(p.cluster.Servers))
		}
	}
}

func overNATS(t *testing.T, call func(ctx context.Context) (result string, done bool, err error), again string) act {
	return func() (string, bool, error) {
		// A request that reaches a connection as it ends is never answered.
		ctx, cancel := context.WithTimeout(testwait.Context(t), callWait)
		defer cancel()
		result, done, err := call(ctx)
		switch {
		case err != nil:
			return err.Error(), false, nil
		case !done && result != again:
			return "", false, fmt.Errorf("the role service answered %q", result)
		}
		return result, done, nil
	}
}

func overHTTP(call func() (int, []byte)) act {
	return func() (string, bool, error) {
		status, body := call()
		if status != http.StatusOK && status != http.StatusServiceUnavailable {
			return "", false, fmt.Errorf("the listener answered %d %s", status, body)
		}
		return string(body), status == http.StatusOK, nil
	}
}

func untilDone(t *testing.T, name string, stopped *atomic.Bool, try act) string {
	t.Helper()
	tries, refused, began := 0, 0, time.Now()
	answer := testwait.Until(t, "the "+name+" to succeed after a server stopped", func() (string, bool) {
		after := stopped.Load()
		said, done, err := try()
		tries++
		if err != nil {
			t.Errorf("the %s after %s: %v, want it done or \"try again\"", name, time.Since(began).Round(time.Millisecond), err)
			return "", true
		}
		if !done {
			refused++
		}
		return said, done && after
	})
	t.Logf("the %s was tried %d times, was not done %d times, and was done after %s", name, tries, refused, time.Since(began).Round(time.Millisecond))
	return answer
}

func (p *programs) serverOf(t *testing.T, connection string) int {
	t.Helper()
	return testwait.Until(t, "one server to have the connection "+connection, func() (int, bool) {
		found := []int{}
		for i, server := range p.cluster.Servers {
			list, err := server.Connz()
			if err != nil {
				continue
			}
			for _, one := range list.Conns {
				if strings.Contains(one.Name, connection) {
					found = append(found, i)
				}
			}
		}
		if len(found) != 1 {
			return -1, false
		}
		return found[0], true
	})
}

func (p *programs) lookup(t *testing.T, role string) (int, []byte) {
	t.Helper()
	return p.call(t, p.open, http.MethodGet, "/v1/roles/"+role, nil)
}

func (p *programs) list(t *testing.T, s *session) (int, []byte) {
	t.Helper()
	return p.call(t, s, http.MethodGet, "/v1/sessions?ids="+s.identity, nil)
}

func rolesListed(t *testing.T, list string) []string {
	t.Helper()
	var rows []listenerwire.SessionInfo
	require.NoError(t, json.Unmarshal([]byte(list), &rows), "%s", list)
	require.Len(t, rows, 1, "%s", list)
	return rows[0].Roles
}
