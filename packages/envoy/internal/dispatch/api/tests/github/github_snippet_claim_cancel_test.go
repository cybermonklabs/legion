//go:build testhooks

package github_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiMoveGithub "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/github"
	dispatchgithub "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestASnippetReadTheExitDeadlineCutsWhileItTakesItsClaimLeavesNoClaim(t *testing.T) {
	t.Parallel()
	owner, name, _ := strings.Cut(apitest.SnippetRepository, "/")
	for _, row := range []struct {
		name string
		read func(t *testing.T, served *api.ServerForTest, held *store.Pool, authority dispatchgithub.RepositoryAuthority) error
	}{
		{"the file read", func(t *testing.T, served *api.ServerForTest, held *store.Pool, authority dispatchgithub.RepositoryAuthority) error {
			blob := apitest.SnippetCommit + "/main.go"
			_, err := api.ServerGithubSnippetsForTest(served).Read(t.Context(), served.Deps.GitHub, held, dispatchgithub.Reader{}, githubapp.Credential{},
				authority.Generation, owner, name, blob, strings.Split(blob, "/"))
			return err
		}},
		{"the authority recheck", func(t *testing.T, served *api.ServerForTest, held *store.Pool, authority dispatchgithub.RepositoryAuthority) error {
			verdict, _ := dispatchgithub.Judge(authority.State)
			return apiMoveGithub.ServerRecheckSnippetAuthorityForTest(&apiMoveGithub.Server{Server: served.Server}, t.Context(), held, apitest.SnippetRepository, owner, name, dispatchgithub.Reader{}, githubapp.Credential{}, verdict)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSnippetAuthorityRig(t, "PUBLIC")
			served := rig.servers[0]
			core.GitHubSnippetFilesInitForTest(api.ServerGithubSnippetsForTest(served))
			claims := func() int {
				t.Helper()
				var count int
				if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from github_read_claims`).Scan(&count); err != nil {
					t.Fatalf("count the GitHub read claims: %v", err)
				}
				return count
			}
			authority, err := dispatchgithub.Authority(t.Context(), rig.database.Pool, apitest.SnippetRepository, dispatchgithub.Reader{})
			if err != nil {
				t.Fatalf("read the repository's authority: %v", err)
			}
			hold := &claimAnswerHold{giveUp: testwait.Context(t), executed: make(chan struct{}), deadline: make(chan struct{})}
			held := claimHeldPool(t, rig.database.Pool.Config(), hold)

			answered := make(chan error, 1)
			go func() { answered <- row.read(t, served, held, authority) }()
			testwait.Receive(t, "the claim's statement to reach the database", hold.executed)
			testwait.Until(t, "the held claim's statement to commit", func() (int, bool) {
				count := claims()
				return count, count == 1
			})
			api.ServerBackgroundForTest(served).ArmExit(time.Now())
			err = testwait.Receive(t, "the read's end once the exit deadline cut its claim", answered)
			if !hold.deadlineSet.Load() {
				t.Fatalf("the exit deadline set no deadline on the claim's connection before the test binary's give-up, so the cut did not reach the claim (the read returned %v)", err)
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("the read whose claim the exit deadline cut returned %v, want an error that wraps %v", err, context.Canceled)
			}
			if count := claims(); count != 0 {
				t.Fatalf("%d GitHub read claims held once the exit deadline cut the claim's answer, want none: the claim committed, and another process would wait out its lease", count)
			}
		})
	}
}

func claimHeldPool(t *testing.T, config *pgxpool.Config, hold *claimAnswerHold) *store.Pool {
	t.Helper()
	config.MinConns, config.MinIdleConns = 0, 0
	config.ConnConfig.TLSConfig, config.ConnConfig.Fallbacks = nil, nil
	dial := config.ConnConfig.DialFunc
	config.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &claimHeldConn{Conn: conn, hold: hold}, nil
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the pool whose claim answer is held: %v", err)
	}
	testcleanup.Add(t, pool.Close)
	return store.NewPool(pool)
}

type claimAnswerHold struct {
	giveUp       context.Context
	once         sync.Once
	deadlineOnce sync.Once
	deadlineSet  atomic.Bool
	executed     chan struct{}
	deadline     chan struct{}
}

type claimHeldConn struct {
	net.Conn
	hold    *claimAnswerHold
	parsed  atomic.Bool
	holding atomic.Bool
}

func (c *claimHeldConn) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte("insert into github_read_claims")) {
		c.parsed.Store(true)
	}
	n, err := c.Conn.Write(b)
	if c.parsed.Load() && carriesExecute(b) {
		c.hold.once.Do(func() {
			c.holding.Store(true)
			close(c.hold.executed)
		})
	}
	return n, err
}

func (c *claimHeldConn) Read(b []byte) (int, error) {
	if c.holding.Load() {
		select {
		case <-c.hold.deadline:
		case <-c.hold.giveUp.Done():
		}
	}
	return c.Conn.Read(b)
}

func (c *claimHeldConn) SetDeadline(at time.Time) error {
	err := c.Conn.SetDeadline(at)
	if c.holding.Load() && !at.IsZero() {
		c.hold.deadlineOnce.Do(func() {
			c.hold.deadlineSet.Store(true)
			close(c.hold.deadline)
		})
	}
	return err
}

func carriesExecute(b []byte) bool {
	for len(b) >= 5 {
		kind, length := b[0], int(binary.BigEndian.Uint32(b[1:5]))
		if kind == 'E' {
			return true
		}
		if length < 4 || 1+length > len(b) {
			return false
		}
		b = b[1+length:]
	}
	return false
}
