//go:build odatrace && unix

package testnats

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// HasExactSubscription is for the default cluster's globally unique pull subjects: only $G has
// consumers, and the system account holds API wildcards. Subsz omits routes and matches wildcards.
func HasExactSubscription(t testing.TB, conn *natsgo.Conn, subject string) bool {
	t.Helper()
	_, srv, account := connectedServer(t, conn)
	present, err := hasExactSubscription(srv, account, subject)
	if err != nil {
		t.Fatalf("testnats: read exact subscription %s in account %s: %v", subject, account, err)
	}
	return present
}

func hasExactSubscription(srv *natsserver.Server, account, subject string) (bool, error) {
	local, err := srv.Subsz(&natsserver.SubszOptions{
		Subscriptions: true, Account: account, Test: subject, Limit: math.MaxInt32,
	})
	if err != nil {
		return false, err
	}
	for _, sub := range local.Subs {
		if sub.Subject == subject {
			return true, nil
		}
	}
	routes, err := srv.Routez(&natsserver.RoutezOptions{Subscriptions: true})
	if err != nil {
		return false, err
	}
	for _, route := range routes.Routes {
		if route.Account != "" && route.Account != account {
			continue
		}
		for _, routed := range route.Subs {
			if routed == subject {
				return true, nil
			}
		}
	}
	return false, nil
}

type RoutedSubscriptionHold struct {
	natsserver.Logger
	srv     *natsserver.Server
	account string
	subject string
	reached chan struct{}
	release chan struct{}
	seen    sync.Once
	once    sync.Once
}

// WithholdRoutedSubscription pauses the parser before it inserts the exact pooled-route RS+.
// The cluster must start with trace enabled: changing the logger does not enable existing routes'
// trace flags. The system account's separate routes keep consumer-info requests answering.
func WithholdRoutedSubscription(t testing.TB, conn *natsgo.Conn, subject string) *RoutedSubscriptionHold {
	t.Helper()
	server, srv, account := connectedServer(t, conn)
	hold := &RoutedSubscriptionHold{
		Logger: server.log, srv: srv, account: account, subject: subject,
		reached: make(chan struct{}), release: make(chan struct{}),
	}
	srv.SetLoggerV2(hold, true, true, false)
	t.Cleanup(func() {
		hold.Release()
		// SetLogger takes the logging write lock; the paused Tracef holds its read lock.
		srv.SetLoggerV2(server.log, false, true, false)
	})
	return hold
}

func (h *RoutedSubscriptionHold) Tracef(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	if _, incoming, ok := strings.Cut(line, "<<- "); ok {
		fields := strings.Fields(strings.Trim(incoming, "[]"))
		if len(fields) == 3 && fields[0] == "RS+" && fields[1] == h.account && fields[2] == h.subject {
			h.seen.Do(func() { close(h.reached) })
			<-h.release
		}
	}
	h.Logger.Tracef(format, args...)
}

func (h *RoutedSubscriptionHold) Reached(t testing.TB) {
	t.Helper()
	testwait.Receive(t, "the exact routed subscription on "+h.subject+" to be withheld before insertion", h.reached)
}

func (h *RoutedSubscriptionHold) Release() {
	h.once.Do(func() { close(h.release) })
}

// ReleaseAndAwait keeps a held pull publish paused until the parser has installed the released
// subscription, so a premature pull is judged by its order, not by a race with the release.
func (h *RoutedSubscriptionHold) ReleaseAndAwait() error {
	h.Release()
	var readErr error
	err := testwait.InHelper("RoutedSubscriptionHold.ReleaseAndAwait", "the released exact subscription on "+h.subject, func() bool {
		present, err := hasExactSubscription(h.srv, h.account, h.subject)
		readErr = err
		return present || err != nil
	})
	return errors.Join(err, readErr)
}
