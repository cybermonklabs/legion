package store

import (
	"net"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheTemplateDropsEndByTheirDeadlineWhenTheServerNeverAnswers(t *testing.T) {
	t.Parallel()
	admin := url.URL{Scheme: "postgres", User: url.User("dispatch_test"), Host: silentServer(t), Path: "/postgres", RawQuery: "sslmode=disable"}
	names := []string{"dispatch_template_unanswered_a", "dispatch_template_unanswered_b"}
	deadline := time.Now().Add(time.Second)
	dropped := make(chan error, 1)
	go func() { dropped <- dropTemplates(admin, names, deadline) }()
	err, returned := testwait.Within(dropped, time.Until(deadline.Add(testwait.Margin()/2)))
	if !returned {
		t.Fatalf("the drops on a server that never answers had not returned %s past their deadline: they wait past it", testwait.Margin()/2)
	}
	if err == nil {
		t.Fatal("the drops on a server that never answers returned no error")
	}
	for _, name := range names {
		if !strings.Contains(err.Error(), "drop template database "+name+":") {
			t.Errorf("the drops' error does not name the template %s: %v", name, err)
		}
	}
}

func silentServer(t *testing.T) string {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen on a loopback address: %v", err)
	}
	var (
		mu       sync.Mutex
		accepted []net.Conn
		serving  sync.WaitGroup
	)
	serving.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			accepted = append(accepted, conn)
			mu.Unlock()
		}
	})
	t.Cleanup(func() {
		_ = listener.Close()
		serving.Wait()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range accepted {
			_ = conn.Close()
		}
	})
	return listener.Addr().String()
}
