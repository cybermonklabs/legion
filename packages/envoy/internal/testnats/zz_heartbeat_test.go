package testnats_test

import (
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestZZHeartbeat(t *testing.T) {
	for _, row := range []struct{ servers, copies int }{{1, 1}, {3, 1}, {3, 3}} {
		copies := row.copies
		t.Run(fmt.Sprintf("servers=%d,copies=%d", row.servers, copies), func(t *testing.T) {
			var url string
			if row.servers == 1 {
				_, url = testnats.Start(t)
			} else {
				url = testnats.StartCluster(t, 3).URLs()[0]
			}
			nc := testnats.Connect(t, url)
			js, err := nc.JetStream(natsgo.MaxWait(10 * time.Second))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := js.AddStream(&natsgo.StreamConfig{Name: "HB", Subjects: []string{"hb.>"}, Replicas: copies, MaxAge: time.Hour}); err != nil {
				t.Fatal(err)
			}
			config := &natsgo.ConsumerConfig{Durable: "c", AckPolicy: natsgo.AckExplicitPolicy, FilterSubjects: []string{"hb.mine"}, MaxAckPending: 2}
			if _, err := js.AddConsumer("HB", config); err != nil {
				t.Fatal(err)
			}
			inbox := natsgo.NewInbox()
			sub, err := nc.SubscribeSync(inbox)
			if err != nil {
				t.Fatal(err)
			}
			publish := func(subject string, count int) {
				t.Helper()
				for range count {
					if _, err := js.Publish(subject, []byte("x")); err != nil {
						t.Fatal(err)
					}
				}
			}
			pull := func() {
				t.Helper()
				if err := nc.PublishRequest("$JS.API.CONSUMER.MSG.NEXT.HB.c", inbox, []byte(`{"batch":16,"expires":60000000000,"idle_heartbeat":300000000}`)); err != nil {
					t.Fatal(err)
				}
			}
			show := func(what string, answer bool) {
				t.Helper()
				var beat *natsgo.Msg
				beats, handed := 0, []uint64{}
				for end := time.Now().Add(1500 * time.Millisecond); time.Now().Before(end); {
					msg, err := sub.NextMsg(400 * time.Millisecond)
					if err != nil {
						continue
					}
					switch status := msg.Header.Get("Status"); status {
					case "100":
						beat, beats = msg, beats+1
					case "":
						meta, err := msg.Metadata()
						if err != nil {
							t.Fatal(err)
						}
						handed = append(handed, meta.Sequence.Stream)
						if answer {
							if err := nc.Publish(msg.Reply, []byte("+ACK")); err != nil {
								t.Fatal(err)
							}
						}
					default:
						t.Logf("HB status %s %s", status, msg.Header.Get("Description"))
					}
				}
				info, err := js.ConsumerInfo("HB", "c")
				if err != nil {
					t.Fatal(err)
				}
				stream, err := js.StreamInfo("HB")
				if err != nil {
					t.Fatal(err)
				}
				named, count := "none", "none"
				if beat != nil {
					named, count = beat.Header.Get("Nats-Last-Stream"), beat.Header.Get("Nats-Last-Consumer")
				}
				t.Logf("HB servers=%d copies=%d | %s | stream %d-%d | heartbeats %d, name stream %s, delivery %s | info delivered %d, floor %d, pending %d, unanswered %d | handed %v",
					row.servers, copies, what, stream.State.FirstSeq, stream.State.LastSeq, beats, named, count, info.Delivered.Stream, info.AckFloor.Stream, info.NumPending, info.NumAckPending, handed)
			}
			t.Logf("HB servers=%d copies=%d server %s", row.servers, copies, nc.ConnectedServerVersion())
			pull()
			show("nothing stored", true)
			publish("hb.mine", 1)
			show("own 1, answered", true)
			publish("hb.other", 5)
			show("5 of others behind it", true)
			publish("hb.other", 1)
			show("1 more of others", true)
			publish("hb.mine", 1)
			show("own 8, handed out, not answered", false)
			publish("hb.other", 2)
			show("2 of others behind it", false)
			publish("hb.mine", 2)
			show("own 11 handed out, own 12 waits for a place", false)
			publish("hb.other", 3)
			show("3 of others behind the waiting one", false)
			if err := js.PurgeStream("HB", &natsgo.StreamPurgeRequest{Sequence: 13}); err != nil {
				t.Fatal(err)
			}
			show("the waiting one has left the stream unread", false)
			config.FilterSubjects = []string{"hb.mine", "hb.other"}
			if _, err := js.UpdateConsumer("HB", config); err != nil {
				t.Fatal(err)
			}
			pull()
			show("the filter takes others' mail too, nothing new", true)
			publish("hb.other", 1)
			show("1 more under the new filter", true)
		})
	}
}
