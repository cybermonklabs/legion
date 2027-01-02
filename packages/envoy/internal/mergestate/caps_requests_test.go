package mergestate

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

var capsRequestLimits = map[string]int{
	"github-failing-1h":    34,
	"unknown-30m0s":        24,
	"unknown-3h0m0s":       54,
	"uninstalled-topic-2h": 30,
	"uninstalled-pull-2h":  14,
	"down-13h-fails":       34,
	"down-13h-answers":     2,
}

type capsRequests struct {
	r        *pacedRig
	lookups  int
	catalog  *mergeCatalog
	upFrom   time.Duration
	upQuery  int
	upLookup int
	upList   int
}

func newCapsRequests(t *testing.T, pulls ...PullRequest) *capsRequests {
	c := &capsRequests{r: newPacedRig(t, pulls...), catalog: &mergeCatalog{}}
	c.r.reader.Installation = func(ctx context.Context, owner, repo string) (int64, error) {
		c.lookups++
		return byOwner(ctx, owner, repo)
	}
	return c
}

func (c *capsRequests) from(at time.Duration) {
	c.upFrom, c.upQuery, c.upLookup, c.upList = at, len(c.r.queries), c.lookups, c.catalogReads()
}

func (c *capsRequests) catalogReads() int {
	return c.catalog.installationLists + len(c.catalog.installationsRead)
}

func (c *capsRequests) report(t *testing.T, path string) {
	t.Helper()
	queries, lookups, catalog := len(c.r.queries)-c.upQuery, c.lookups-c.upLookup, c.catalogReads()-c.upList
	total := queries + lookups + catalog
	t.Logf("requests path=%q from=%s until=%s queries=%d lookups=%d catalog=%d total=%d", path, c.upFrom, c.r.at(), queries, lookups, catalog, total)
	limit, ok := capsRequestLimits[path]
	switch {
	case !ok:
		t.Errorf("%s: no request limit is set for this path; measured %d", path, total)
	case total > limit:
		t.Errorf("%s: %d requests to GitHub, over the %d of the capped reader", path, total, limit)
	}
}

func TestMergeStateRequestsStayUnderTheCaps(t *testing.T) {
	t.Parallel()
	failing := errors.New("502")
	t.Run("GitHub fails for an hour while a session subscribes", func(t *testing.T) {
		t.Parallel()
		pulls := pullsOf("acme", 3)
		c := newCapsRequests(t, pulls...)
		c.r.answer = func([]PullRequest) (Read, error) { return Read{Sent: true}, failing }
		subscribers := staticSubscribers{}
		for _, p := range pulls {
			subscribers[p] = []string{"s1"}
		}
		c.r.scansUntil(rigListener(c.r, subscribers), time.Hour)
		c.report(t, "github-failing-1h")
	})
	for _, runs := range []time.Duration{30 * time.Minute, 3 * time.Hour} {
		t.Run(fmt.Sprintf("UNKNOWN for %s while one session renews", runs), func(t *testing.T) {
			t.Parallel()
			p := pullsOf("acme", 1)[0]
			c := newCapsRequests(t, p)
			c.r.answer = func(pulls []PullRequest) (Read, error) { return c.r.all(pulls, Unknown), nil }
			c.r.scansUntil(rigListener(c.r, staticSubscribers{p: {"s1"}}), runs)
			c.report(t, fmt.Sprintf("unknown-%s", runs))
		})
	}
	t.Run("a topic of an uninstalled repository for 2 hours, then installed", func(t *testing.T) {
		t.Parallel()
		const installed = 2 * time.Hour
		subject := PullRequest{Owner: "acme", Repo: "site_io", Number: "1", TopicOnly: true}
		c := newCapsRequests(t)
		c.catalog.repositories = []string{"acme/other"}
		c.r.reader.NewResolver = func() RepositoryResolver { return NewRepositoryResolver(c.catalog) }
		c.r.answer = func(pulls []PullRequest) (Read, error) { return c.r.all(pulls, Mergeable), nil }
		listener := rigListener(c.r, namespaceSubscribers{subject: subject})
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
		c.r.scansUntil(listener, installed)
		c.catalog.repositories = []string{"acme/other", "acme/site_io"}
		c.r.scansUntil(listener, installed+UnresolvedWait+lookLate)
		if len(c.r.queries) == 0 {
			t.Errorf("the pull request was not read within %s of its installation", UnresolvedWait)
		}
		c.report(t, "uninstalled-topic-2h")
	})
	t.Run("a pull request of an uninstalled repository for 2 hours, then installed", func(t *testing.T) {
		t.Parallel()
		const installed = 2 * time.Hour
		p := pullsOf("acme", 1)[0]
		c := newCapsRequests(t, p)
		c.r.answer = func(pulls []PullRequest) (Read, error) { return c.r.all(pulls, Mergeable), nil }
		c.r.reader.Installation = func(ctx context.Context, owner, repo string) (int64, error) {
			c.lookups++
			if c.r.at() < installed {
				return 0, fmt.Errorf("%w: 404", ErrNoInstalledRepository)
			}
			return byOwner(ctx, owner, repo)
		}
		c.r.scansUntil(rigListener(c.r, staticSubscribers{p: {"s1"}}), installed+UnresolvedWait+lookLate)
		if len(c.r.queries) == 0 {
			t.Errorf("the pull request was not read within %s of its installation", UnresolvedWait)
		}
		c.report(t, "uninstalled-pull-2h")
	})
	for name, fails := range map[string]bool{"answers": false, "fails": true} {
		t.Run(fmt.Sprintf("the reader was down 13 hours and GitHub %s", name), func(t *testing.T) {
			t.Parallel()
			const down = 13 * time.Hour
			pulls := pullsOf("acme", 3)
			c := newCapsRequests(t, pulls...)
			c.r.answer = func(asked []PullRequest) (Read, error) {
				if fails {
					return Read{Sent: true}, failing
				}
				return c.r.all(asked, Mergeable), nil
			}
			subscribers := staticSubscribers{}
			for _, p := range pulls {
				subscribers[p] = []string{"s1"}
			}
			listener := rigListener(c.r, subscribers)
			for c.r.at() < down {
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
				c.r.now = c.r.now.Add(ScanInterval)
			}
			c.from(c.r.at())
			c.r.scansUntil(listener, down+time.Hour)
			c.report(t, "down-13h-"+name)
		})
	}
}
