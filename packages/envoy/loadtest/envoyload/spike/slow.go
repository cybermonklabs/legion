//go:build ignore

// Command slow is the spike's slow audit subscriber: a nats.go subscriber, as the audit tally's
// connections are, whose one subscription has a pending limit of one message
// (SetPendingLimits(1, -1)) and a handler that takes 10 ms a message, so the client drops
// messages while the server sends advisories faster. It prints one JSON line for each error the
// client's error handler gets (with whether it is nats.ErrSlowConsumer and the subscription's
// Dropped count then) and, after -for, one line with the subscription's Delivered, Dropped and
// Pending counts. These are the shapes of the dropped count and the slow-consumer error the
// tally refuses a step on. The build constraint keeps it out of every package build; spike.sh
// builds it by its file name from packages/envoy, with that module's nats.go:
//
//	go build -o "$BIN/spike-slow" ./loadtest/envoyload/spike/slow.go
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

func main() {
	url := flag.String("url", "", "the server's client URL; discovery is off and the client never reconnects")
	user := flag.String("user", "", "the fixture user, whose password is the fixture's")
	subject := flag.String("subject", ">", "the subject of the one subscription")
	wait := flag.Duration("for", 30*time.Second, "how long the subscription runs")
	flag.Parse()
	if err := run(*url, *user, *subject, *wait); err != nil {
		fmt.Fprintln(os.Stderr, "slow:", err)
		os.Exit(1)
	}
}

func run(url, user, subject string, wait time.Duration) error {
	var mu sync.Mutex
	out := json.NewEncoder(os.Stdout)
	emit := func(line map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		line["at"] = time.Now().UTC().Format(time.RFC3339Nano)
		_ = out.Encode(line)
	}
	nc, err := nats.Connect(url, nats.UserInfo(user, "test"), nats.Name(user+" slow"),
		nats.NoReconnect(), nats.IgnoreDiscoveredServers(),
		nats.ErrorHandler(func(_ *nats.Conn, sub *nats.Subscription, err error) {
			line := map[string]any{"event": "async_error", "error": err.Error(), "slow_consumer": errors.Is(err, nats.ErrSlowConsumer)}
			if sub != nil {
				line["subject"] = sub.Subject
				if dropped, derr := sub.Dropped(); derr == nil {
					line["dropped"] = dropped
				}
			}
			emit(line)
		}))
	if err != nil {
		return err
	}
	defer nc.Close()
	sub, err := nc.Subscribe(subject, func(*nats.Msg) { time.Sleep(10 * time.Millisecond) })
	if err != nil {
		return err
	}
	if err := sub.SetPendingLimits(1, -1); err != nil {
		return err
	}
	if err := nc.Flush(); err != nil {
		return err
	}
	emit(map[string]any{"event": "subscribed", "subject": subject, "server_id": nc.ConnectedServerId(), "pending_msgs_limit": 1, "pending_bytes_limit": -1})
	time.Sleep(wait)
	delivered, derr := sub.Delivered()
	dropped, perr := sub.Dropped()
	msgs, bytes, qerr := sub.Pending()
	if err := errors.Join(derr, perr, qerr); err != nil {
		return err
	}
	emit(map[string]any{"event": "summary", "subject": subject, "delivered": delivered, "dropped": dropped, "pending_msgs": msgs, "pending_bytes": bytes})
	return nil
}
