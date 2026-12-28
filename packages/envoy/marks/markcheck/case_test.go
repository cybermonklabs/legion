//go:build natslive

package markcheck_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

// rigCase is one case of a check: fresh stores, one process of each part, and the owner A.
type rigCase struct {
	*world
	fanout *fanout
	reads  *reads
	roles  *roles
	owner  *owner
	agents map[string]*agent
}

// begin gives a case its stores and its services.
func (w *world) begin(t *testing.T) *rigCase {
	t.Helper()
	inCase := *w
	inCase.t = t
	inCase.holds = &holds{at: map[string]*hold{}}
	c := &rigCase{world: &inCase, agents: map[string]*agent{}}
	c.fresh()
	c.reads = c.startReads()
	c.fanout = c.startFanout("fanout-1", 0, 1)
	c.roles = c.startRoles("roles-1")
	t.Cleanup(func() {
		if t.Failed() {
			c.describe()
		}
	})
	return c
}

func (c *rigCase) describe() {
	c.t.Logf("ages: %+v", c.ages)
	for name, p := range map[string]*process{"the read service": c.reads.process, "fan-out": c.fanout.process, "the role service": c.roles.process} {
		c.t.Logf("%s failed with:\n%s", name, p)
	}
	for i, run := range c.fanout.runs {
		c.t.Logf("fan-out's run %d failed with:\n%s", i, run)
	}
	if c.owner != nil {
		c.t.Logf("the owner failed with:\n%s", c.owner.process)
		for _, session := range c.owner.book.sessions() {
			c.t.Logf("%s: %+v", session, c.owner.book.see(session))
		}
	}
}

func (c *rigCase) agent(session string, said statement) *agent {
	c.t.Helper()
	a := c.startAgent(c.reads, session, said)
	c.agents[session] = a
	return a
}

// owns starts the owner A over agents.
func (c *rigCase) owns(agents ...*agent) {
	c.t.Helper()
	c.owner = c.startOwner("owner-1", ownerA, newBook(agents...))
}

func (c *rigCase) holdsRole(session, role string) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	require.NoError(c.t, c.roles.claims(ctx, role, ownerA, session, false))
}

func (c *rigCase) sends(role, text string) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	require.NoError(c.t, c.roles.sends(ctx, role, text))
}

func (c *rigCase) takes(role string, texts ...string) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	got, err := c.roles.takes(ctx, role)
	require.NoError(c.t, err)
	require.Equal(c.t, texts, got)
}

// freezes has the owner suspend each session, and returns once each is frozen.
func (c *rigCase) freezes(sessions ...string) {
	c.t.Helper()
	for _, session := range sessions {
		c.owner.suspends(session)
	}
	for _, session := range sessions {
		testwait.Eventually(c.t, session+" is frozen", c.agents[session].frozen)
	}
}
