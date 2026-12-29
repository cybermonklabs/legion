package delivery

import (
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	unreadCountEvery = 30 * time.Second
	unreadCountLimit = 5 * time.Second
)

const countUnreadPullRequests = `
	select count(*), count(*) filter (where u.refused), coalesce(greatest(extract(epoch from clock_timestamp() - min(u.since)), 0), 0)::bigint
	from (
		select i.item_claims_gone_since is not null as refused, i.first_unread_at as since from pull_request_items i
		where i.item_claims_unread or i.item_words_unread or i.own_words_owed_head is not null
		union all
		select false, h.unread_since from (` + headsWithoutItem + `) h
	) u`

type unreadCounts struct {
	pool *store.Pool
	mu   sync.Mutex
	at   time.Time
	held bool

	unread, refused, oldest int64
}

// RegisterUnreadPullRequestMetrics gives operators the number of stored pull requests whose words Dispatch has not read,
// refused ones included, how many of them GitHub refuses, and the seconds that the oldest has waited. RunUnreadWords is done
// with the stored ones when the first two are equal. Where the database gives no count, none of the three has a value.
func RegisterUnreadPullRequestMetrics(registry *metrics.Registry, pool *store.Pool) {
	counts := &unreadCounts{pool: pool}
	gauge := func(name, help string, of func() int64) {
		registry.NewOptionalGaugeFunc(name, help, func() (int64, bool) {
			counts.mu.Lock()
			defer counts.mu.Unlock()
			counts.read()
			return of(), counts.held
		})
	}
	gauge("envoy_dispatch_unread_pull_requests",
		"Stored pull requests whose title, body, branch or commits Dispatch has not read, those that GitHub refuses included",
		func() int64 { return counts.unread })
	gauge("envoy_dispatch_unread_pull_requests_refused",
		"Unread stored pull requests whose words GitHub refuses; Dispatch asks for each again at most once a day after a while",
		func() int64 { return counts.refused })
	gauge("envoy_dispatch_unread_pull_requests_oldest_seconds",
		"Seconds since the write that left the longest waiting unread pull request unread; 0 when none is unread",
		func() int64 { return counts.oldest })
}

func (c *unreadCounts) read() {
	if time.Since(c.at) < unreadCountEvery {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), unreadCountLimit)
	defer cancel()
	c.held = c.pool.QueryRow(ctx, countUnreadPullRequests).Scan(&c.unread, &c.refused, &c.oldest) == nil
	c.at = time.Now()
}
