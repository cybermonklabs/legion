//go:build unix

package proctest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

func TestTheWireProxyObservesARealKVDelete(t *testing.T) {
	t.Parallel()
	proxy := StartWireProxy(t, testnats.URL(t))
	conn := testnats.Connect(t, proxy.URL())
	kv := testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{Bucket: "wire_delete", Storage: nats.MemoryStorage})
	observed := make(chan *nats.Msg, 2)
	proxy.Set(func(msg *nats.Msg) bool {
		if msg.Subject == "$KV.wire_delete.key" {
			observed <- msg
		}
		return true
	}, nil)
	revision, err := kv.Put("key", []byte("stored through the proxy"))
	if err != nil {
		t.Fatal(err)
	}
	put := testwait.Receive(t, "the real KV put", observed)
	if put.Header.Get("KV-Operation") != "" || string(put.Data) != "stored through the proxy" {
		t.Fatalf("the put was observed as %+v", put)
	}
	entry, err := kv.Get("key")
	if err != nil || string(entry.Value()) != string(put.Data) {
		t.Fatalf("read the stored put: entry=%v error=%v", entry, err)
	}
	if err := kv.Delete("key", nats.LastRevision(revision)); err != nil {
		t.Fatal(err)
	}
	deleted := testwait.Receive(t, "the real KV delete", observed)
	if deleted.Header.Get("KV-Operation") != "DEL" || deleted.Header.Get("Kv-Operation") != "" {
		t.Fatalf("the observer changed the case-sensitive KV operation: %v", deleted.Header)
	}
	if got := deleted.Header.Get(nats.ExpectedLastSubjSeqHdr); got != strconv.FormatUint(revision, 10) {
		t.Fatalf("the delete's revision fence is %q, want %d", got, revision)
	}
	if _, err := kv.Get("key"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("read after the real delete: %v, want no key", err)
	}
}

func TestTheWireProxyDecodesInlineStatusWithoutChangingTheFrame(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ status, description string }{
		{"100", "Idle Heartbeat"},
		{"404", "No Messages"},
	} {
		t.Run(row.description, func(t *testing.T) {
			t.Parallel()
			client, inbound := net.Pipe()
			outbound, server := net.Pipe()
			for _, conn := range []net.Conn{client, inbound, outbound, server} {
				t.Cleanup(func() { _ = conn.Close() })
				if deadline, bounded := testwait.GiveUpAt(t); bounded {
					if err := conn.SetDeadline(deadline); err != nil {
						t.Fatal(err)
					}
				}
			}
			observed := make(chan *nats.Msg, 1)
			proxy := &WireProxy{links: map[net.Conn]bool{}}
			proxy.Set(func(msg *nats.Msg) bool { observed <- msg; return true }, nil)
			var pending sync.Map
			go proxy.relay(inbound, outbound, true, &pending)
			header := "NATS/1.0 " + row.status + " " + row.description + "\r\nNats-Last-Consumer: 7\r\nNats-Last-Stream: 11\r\n\r\n"
			frame := []byte(fmt.Sprintf("HPUB status.reply %d %d\r\n%s\r\n", len(header), len(header), header))
			written := make(chan error, 1)
			go func() { _, err := client.Write(frame); written <- err }()
			forwarded := make([]byte, len(frame))
			if _, err := io.ReadFull(server, forwarded); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the status frame to be written", written); err != nil {
				t.Fatal(err)
			}
			msg := testwait.Receive(t, "the decoded inline status", observed)
			if msg.Header.Get("Status") != row.status || msg.Header.Get("Description") != row.description ||
				msg.Header.Get("Nats-Last-Consumer") != "7" || msg.Header.Get("Nats-Last-Stream") != "11" || len(msg.Data) != 0 {
				t.Fatalf("the inline status was observed as %+v", msg)
			}
			if !bytes.Equal(forwarded, frame) {
				t.Fatalf("the proxy changed the status frame: %q, want %q", forwarded, frame)
			}
		})
	}
}

func TestTheFakeGitHubPaginatesPullListings(t *testing.T) {
	t.Parallel()
	fake := NewFakeGitHub(t, nil)
	fake.SetPageSize(2)
	now := time.Date(2026, time.December, 7, 12, 0, 0, 0, time.UTC)
	for _, state := range []string{"open", "closed"} {
		for _, number := range []int64{3, 1, 2} {
			fake.SetListed("acme", state, ListedPull{Number: number, State: state, SHA: "head", UpdatedAt: now.Add(time.Duration(number) * time.Hour)})
		}
	}
	client := &http.Client{Transport: fake.Transport()}
	for _, state := range []string{"open", "closed"} {
		var numbers []int64
		for page := 1; page <= 3; page++ {
			query := url.Values{"state": {state}, "page": {strconv.Itoa(page)}, "per_page": {"100"}}
			if state == "closed" {
				query.Set("sort", "updated")
				query.Set("direction", "desc")
			}
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, fake.URL+"/repos/acme/"+state+"/pulls?"+query.Encode(), nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			var pulls []struct{ Number int64 }
			if err := json.Unmarshal(body, &pulls); err != nil {
				t.Fatal(err)
			}
			wantSize := []int{2, 1, 0}[page-1]
			if response.StatusCode != http.StatusOK || len(pulls) != wantSize {
				t.Fatalf("%s page %d: status=%d body=%s, want %d pulls", state, page, response.StatusCode, body, wantSize)
			}
			for _, pull := range pulls {
				numbers = append(numbers, pull.Number)
			}
			link := response.Header.Get("Link")
			if page == 1 {
				query.Set("page", "2")
				want := fmt.Sprintf(`<%s/repos/acme/%s/pulls?%s>; rel="next"`, fake.URL, state, query.Encode())
				if link != want {
					t.Fatalf("%s page 1 Link=%q, want %q", state, link, want)
				}
			} else if link != "" {
				t.Fatalf("%s page %d carries an unexpected next page: %q", state, page, link)
			}
			if page == 3 && strings.TrimSpace(string(body)) != "[]" {
				t.Fatalf("the empty %s page is %s, want []", state, body)
			}
		}
		want := []int64{1, 2, 3}
		if state == "closed" {
			want = []int64{3, 2, 1}
		}
		if !slices.Equal(numbers, want) {
			t.Fatalf("%s listing=%v, want %v", state, numbers, want)
		}
	}
}

func TestTheCutRouteClusterKeepsItsTriangleAcrossCutAndRestore(t *testing.T) {
	// Not parallel: this row owns three native JetStream servers in the shared test process.
	cluster := StartCutRouteCluster(t)
	conns := make([]*nats.Conn, 3)
	for i := range conns {
		conns[i] = testnats.Connect(t, cluster.URL(i))
	}
	kv := testnats.CreateKeyValueOn(t, conns[1], &nats.KeyValueConfig{Bucket: "route_fixture", Replicas: 3, Storage: nats.MemoryStorage})
	js, err := conns[1].JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	testnats.AwaitSettledStream(t, js, "KV_route_fixture")
	if _, err := kv.Put("key", []byte("before the cut")); err != nil {
		t.Fatal(err)
	}
	sub, err := conns[2].SubscribeSync("triangle.messages")
	if err != nil {
		t.Fatal(err)
	}
	if err := conns[2].FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the surviving edge to hold the subscriber's interest", func() (bool, bool) {
		interested := cluster.Servers[1].GlobalAccount().SubscriptionInterest("triangle.messages")
		return interested, interested
	})
	cluster.Isolate(t, 0)
	testwait.Until(t, "only the two majority members to remain routed", func() ([]int, bool) {
		routes := []int{cluster.Servers[0].NumRemotes(), cluster.Servers[1].NumRemotes(), cluster.Servers[2].NumRemotes()}
		return routes, slices.Equal(routes, []int{0, 1, 1})
	})
	for _, conn := range conns {
		if err := conn.FlushWithContext(testwait.Context(t)); err != nil || !conn.IsConnected() {
			t.Fatalf("a route cut closed a member's client socket: connected=%v error=%v", conn.IsConnected(), err)
		}
	}
	if err := conns[1].Publish("triangle.messages", []byte("through the surviving edge")); err != nil {
		t.Fatal(err)
	}
	msg, err := sub.NextMsgWithContext(testwait.Context(t))
	if err != nil || string(msg.Data) != "through the surviving edge" {
		t.Fatalf("delivery over the surviving edge: message=%v error=%v", msg, err)
	}
	testnats.AwaitStreamLeader(t, js, "KV_route_fixture", "reclaim-0")
	if _, err := kv.Put("key", []byte("committed by the majority")); err != nil {
		t.Fatal(err)
	}
	cluster.Restore()
	cluster.AwaitReady(t)
	testnats.AwaitSettledStream(t, js, "KV_route_fixture")
	for i, conn := range conns {
		memberJS, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		memberKV, err := memberJS.KeyValue("route_fixture")
		if err != nil {
			t.Fatal(err)
		}
		entry, err := memberKV.Get("key")
		if err != nil || string(entry.Value()) != "committed by the majority" {
			t.Fatalf("member %d after restore: entry=%v error=%v", i, entry, err)
		}
	}
}
