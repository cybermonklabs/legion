package mergestate

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Every call of the merge-state bucket (Bound, over KV) whose reply the drop of its connection lost
// answers the loss (bus.ErrRequestLostWithConnection) while the connection is still down, and the
// call its caller makes next once the connection is back finds what the lost one left: a record's
// read (KV.Get) reads it again; a create's or an update's (KV.Create, KV.Update) record is the one
// the next read finds, from which update goes on; and a retirement's purge (KV.Delete) leaves the
// key gone, which the next prune's read finds. The bucket's handle is on a client that connects
// through a hold (testnats.ReplyHold); each row withholds one reply, then cuts the connection and
// refuses every reconnect until the call has answered, so a call that waited for the reconnect
// never answers and the row gives up.
func TestEveryMergeStateBucketCallLostWithItsConnectionAnswersTheLossAndTheNextCallFindsItsEffect(t *testing.T) {
	t.Parallel()
	const (
		bucket = bus.MergeStateBucket
		purge  = "$JS.API.STREAM.PURGE.KV_" + bucket
	)
	key := Key(testPR)
	write := "$KV." + bucket + "." + key
	read := "$JS.API.DIRECT.GET.KV_" + bucket + "." + write
	for _, row := range []struct {
		name string
		run  func(t *testing.T, r *mergeLossRig)
	}{
		{"KV.Get", func(t *testing.T, r *mergeLossRig) {
			r.create(t, key, `{"owed":true}`)
			requireLost(t, "the record's read", r.lose(t, read, func() error {
				_, _, err := r.bound.Get(key)
				return err
			}))
			r.requireValue(t, key, `{"owed":true}`)
		}},
		{"KV.Create", func(t *testing.T, r *mergeLossRig) {
			requireLost(t, "the record's create", r.lose(t, write, func() error {
				_, err := r.bound.Create(key, []byte(`{"owed":true}`))
				return err
			}))
			r.requireValue(t, key, `{"owed":true}`)
		}},
		{"KV.Update", func(t *testing.T, r *mergeLossRig) {
			revision := r.create(t, key, `{"owed":true}`)
			requireLost(t, "the record's update", r.lose(t, write, func() error {
				_, err := r.bound.Update(key, []byte(`{"owed":false}`), revision)
				return err
			}))
			r.requireValue(t, key, `{"owed":false}`)
		}},
		{"KV.Delete", func(t *testing.T, r *mergeLossRig) {
			revision := r.create(t, key, `{"owed":true}`)
			requireLost(t, "the record's purge", r.lose(t, purge, func() error {
				return r.bound.Delete(key, revision)
			}))
			if _, _, err := r.bound.Get(key); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatalf("the record's read once the connection was back answered %v, want nats.ErrKeyNotFound: the lost purge landed", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t, newMergeLossRig(t))
		})
	}
}

// mergeLossRig is the merge-state bucket of a row of
// TestEveryMergeStateBucketCallLostWithItsConnectionAnswersTheLossAndTheNextCallFindsItsEffect:
// opened on a client of the test's own, and a Bound on a client that connects through a hold, so
// the row can lose the reply of one call with its connection.
type mergeLossRig struct {
	hold  *testnats.ReplyHold
	conn  *nats.Conn
	bound *Bound
}

func newMergeLossRig(t *testing.T) *mergeLossRig {
	t.Helper()
	direct, err := bus.Connect([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect to the test's server: %v", err)
	}
	t.Cleanup(direct.Close)
	if err := Open(testwait.Context(t), direct, 1); err != nil {
		t.Fatalf("open the merge-state bucket: %v", err)
	}
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	return &mergeLossRig{hold: hold, conn: client.Connection(), bound: &Bound{Client: client}}
}

// create writes value under key through the rig's Bound, which opens its handle, and answers the
// record's revision.
func (r *mergeLossRig) create(t *testing.T, key, value string) uint64 {
	t.Helper()
	revision, err := r.bound.Create(key, []byte(value))
	if err != nil {
		t.Fatalf("create the record %s: %v", key, err)
	}
	return revision
}

// requireValue requires the read of key once the connection is back to find value.
func (r *mergeLossRig) requireValue(t *testing.T, key, value string) {
	t.Helper()
	got, _, err := r.bound.Get(key)
	if err != nil || string(got) != value {
		t.Fatalf("the record's read once the connection was back: %q, %v; want %q", got, err, value)
	}
}

// lose holds the replies to the requests whose subject starts with prefix, runs call, waits until
// the hold has withheld its reply, cuts the connection, and returns call's answer, which must come
// while the hold still refuses every reconnect. It then restores the hold and waits for the client
// to reconnect, for the call the row makes next.
func (r *mergeLossRig) lose(t *testing.T, prefix string, call func() error) error {
	t.Helper()
	held := r.hold.Hold(prefix)
	answered := make(chan error, 1)
	go func() { answered <- call() }()
	testwait.Until(t, "the hold to withhold the reply of a request on "+prefix, func() (struct{}, bool) {
		select {
		case <-held.Withheld():
			return struct{}{}, true
		case err := <-answered:
			t.Fatalf("the call answered %v before the hold withheld a reply on %s", err, prefix)
		default:
		}
		return struct{}{}, false
	})
	r.hold.Cut()
	err := testwait.Receive(t, "the answer of the call whose reply on "+prefix+" the drop lost", answered)
	r.hold.Restore()
	testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
		return r.conn.Status().String(), r.conn.IsConnected()
	})
	return err
}

// requireLost requires the call what names to have answered err, the loss of its request with its
// connection.
func requireLost(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("%s answered %v, want bus.ErrRequestLostWithConnection", what, err)
	}
}

// Open's own calls of the merge-state bucket's stream, the read of its config and the update of
// its age, each answer the loss of its reply with the drop of its connection
// (bus.ErrRequestLostWithConnection) while the connection is still down, which fails the open; the
// open made again once the connection is back reads the config again and leaves the stream with no
// age, a lost update that landed being read back. Each row ages the stream from a connection of
// its own so the open updates it. The read row arms the hold at Open's first use of its client
// after the bucket's own open (bus.EnsureKeyValue), which reads the same stream itself and takes
// the client's connection and JetStream context once each; the update row arms it right before the
// update (armingJS).
func TestAMergeStateOpenWhoseStreamReadOrUpdateTheDropLostAnswersTheLoss(t *testing.T) {
	t.Parallel()
	const stream = "KV_" + bus.MergeStateBucket
	for _, row := range []struct {
		name, prefix string
		read         bool
	}{
		{name: "the read of the stream's config", prefix: "$JS.API.STREAM.INFO." + stream, read: true},
		{name: "the update of the stream's age", prefix: "$JS.API.STREAM.UPDATE." + stream},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newMergeLossRig(t)
			js, err := testnats.Connect(t, testnats.URL(t)).JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open the test's own JetStream context: %v", err)
			}
			info, err := js.StreamInfo(stream)
			if err != nil {
				t.Fatalf("read the merge-state stream: %v", err)
			}
			aged := info.Config
			aged.MaxAge = 7 * 24 * time.Hour
			if _, err := js.UpdateStream(&aged); err != nil {
				t.Fatalf("age the merge-state stream: %v", err)
			}

			armed := make(chan *testnats.HeldReplies, 1)
			arm := func() { armed <- r.hold.Hold(row.prefix) }
			client := &armedConnection{client: r.bound.Client, read: row.read, arm: arm,
				js: armingJS{JetStreamContext: r.bound.Client.JS(), update: !row.read, arm: arm}}
			answered := make(chan error, 1)
			go func() { answered <- Open(testwait.Context(t), client, 1) }()
			held := testwait.Receive(t, "Open to make its call on "+row.prefix, armed)
			testwait.Receive(t, "the hold to withhold the reply of Open's call on "+row.prefix, held.Withheld())
			r.hold.Cut()
			err = testwait.Receive(t, "Open's answer once the drop lost its call's reply", answered)
			requireLost(t, "Open's call on "+row.prefix, err)
			if row.read && !strings.Contains(err.Error(), "read merge-state retention") {
				t.Fatalf("the open answered %v, want the loss of its own read of the stream's config", err)
			}
			r.hold.Restore()
			testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
				return r.conn.Status().String(), r.conn.IsConnected()
			})

			if err := Open(testwait.Context(t), r.bound.Client, 1); err != nil {
				t.Fatalf("the open made again once the connection was back: %v", err)
			}
			if info, err := js.StreamInfo(stream); err != nil || info.Config.MaxAge != 0 {
				t.Fatalf("the merge-state stream after the open made again: %+v, %v; want no age", info, err)
			}
		})
	}
}

// armedConnection is client with its JetStream context replaced by js. With read, it runs arm at
// the third use of its connection or its JetStream context.
type armedConnection struct {
	client Connection
	js     nats.JetStreamContext
	read   bool
	arm    func()
	uses   int
}

func (c *armedConnection) Connection() *nats.Conn {
	c.used()
	return c.client.Connection()
}

func (c *armedConnection) JS() nats.JetStreamContext {
	c.used()
	return c.js
}

func (c *armedConnection) used() {
	if c.uses++; c.read && c.uses == 3 {
		c.arm()
	}
}

// armingJS runs arm right before the update of a stream, with update, and makes every call as the
// JetStream context it wraps does.
type armingJS struct {
	nats.JetStreamContext
	update bool
	arm    func()
}

func (j armingJS) UpdateStream(config *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if j.update {
		j.arm()
	}
	return j.JetStreamContext.UpdateStream(config, opts...)
}
