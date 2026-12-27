package testnats_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

func setting(t *testing.T, name string) int {
	t.Helper()
	value, err := strconv.Atoi(os.Getenv(name))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return value
}

// Each subtest is one server that testnats.URL starts and stops, whose durable consumers acknowledge last.
func TestCountStops(t *testing.T) {
	consumers, workers := setting(t, "COUNT_CONSUMERS"), setting(t, "COUNT_WORKERS")
	end := time.Now().Add(time.Duration(setting(t, "COUNT_SECONDS")) * time.Second)
	var stops, reached, failed atomic.Int64
	var running sync.WaitGroup
	for worker := range workers {
		running.Go(func() {
			for turn := 0; time.Now().Before(end); turn++ {
				passed := t.Run(fmt.Sprintf("w%d-%d", worker, turn), func(t *testing.T) {
					acknowledgeLast(t, consumers)
					reached.Add(1)
				})
				stops.Add(1)
				if !passed {
					failed.Add(1)
				}
			}
		})
	}
	running.Wait()
	fmt.Printf("COUNT stops=%d reached_the_acknowledgement=%d failed=%d\n", stops.Load(), reached.Load(), failed.Load())
}

func acknowledgeLast(t *testing.T, consumers int) {
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "COUNT", Subjects: []string{"count.>"}, Storage: natsgo.FileStorage}); err != nil {
		t.Fatal(err)
	}
	var subscriptions []*natsgo.Subscription
	for i := range consumers {
		durable := fmt.Sprintf("durable-%d", i)
		if _, err := js.AddConsumer("COUNT", &natsgo.ConsumerConfig{Durable: durable, AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
			t.Fatal(err)
		}
		subscription, err := js.PullSubscribe("", durable, natsgo.Bind("COUNT", durable))
		if err != nil {
			t.Fatal(err)
		}
		subscriptions = append(subscriptions, subscription)
	}
	for range 3 {
		if _, err := js.Publish("count.one", []byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	var held []*natsgo.Msg
	for _, subscription := range subscriptions {
		messages, err := subscription.Fetch(3)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, messages...)
	}
	for _, message := range held {
		if err := message.Ack(); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
}

// The control: something still writes into the store after the server is down, so the removal must fail.
func TestCountControl(t *testing.T) {
	for i := range 20 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			server, _ := testnats.Start(t)
			late := filepath.Join(server.StoreDir(), "late")
			stop := time.Now().Add(1500 * time.Millisecond)
			go func() {
				for n := 0; time.Now().Before(stop); n++ {
					_ = os.MkdirAll(late, 0o700)
					_ = os.WriteFile(filepath.Join(late, strconv.Itoa(n)), nil, 0o600)
				}
			}()
		})
	}
}
