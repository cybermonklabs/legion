package nativeclient

import (
	"bufio"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsdial"
)

func TestCell8bCallerOptionsCannotEnableBuiltInReconnect(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("INFO {\"server_id\":\"cell8b\",\"version\":\"2.10.0\",\"proto\":1,\"max_payload\":1048576}\r\n"))
		scanner := bufio.NewScanner(conn)
		for scanner.Scan() {
			if strings.TrimSpace(scanner.Text()) == "PING" {
				_, _ = conn.Write([]byte("PONG\r\n"))
			}
		}
	}()
	cfg := SessionConfig{Session: "s1", Servers: []string{"nats://" + listener.Addr().String()}, Plan: natsdial.Plan{DialBound: time.Second, PassBudget: 2 * time.Second, RedialWait: time.Millisecond}, NATS: []nats.Option{func(o *nats.Options) error { o.AllowReconnect = true; return nil }}}
	cid, err := native.ContextID("s1", "scope", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	l, err := dialNATS(&cfg, moduleClock{clocktest.New(time.Now())})(testwait.Context(t), cid, linkEvents{lost: func() {}, failed: func(error) {}})
	if err != nil {
		t.Fatal(err)
	}
	conn := l.(*natsLink).conn
	reconnect := conn.Opts.AllowReconnect
	l.Close()
	<-serverDone
	if reconnect {
		t.Fatal("caller option enabled nats.go reconnect; Session must own every reconnect")
	}
}
