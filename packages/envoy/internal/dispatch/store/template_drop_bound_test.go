package store

import (
	"net"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testport/testloopback"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheTemplateDropsEndByTheirDeadlineWhenTheServerNeverAnswers holds TestMain's drops of the
// templates openMigratedTestStore built to their bound (dropTemplates, which TestMain gives
// testdb.TeardownDeadline): go test's alarm stops once m.Run returns, so a drop on a server that
// stops answering held the binary until cmd/go killed it ("ran too long"), naming no template. The
// server here takes each connection and never answers it (silentServer), so each drop's login
// waits for ever. The drops of two templates, given a deadline a second ahead, must return with an
// error naming each of them. It needs no database. Its hang guard ends the wait testwait.Margin/2
// past the deadline, which correct code reaches only by stalling.
// Control: make dropTemplates connect and run its statements on context.Background() in place of
// its deadline's context, and the drops never return: the row fails by name at its hang guard.
func TestTheTemplateDropsEndByTheirDeadlineWhenTheServerNeverAnswers(t *testing.T) {
	t.Parallel()
	admin := url.URL{Scheme: "postgres", User: url.User("dispatch_test"), Host: silentServer(t), Path: "/postgres", RawQuery: "sslmode=disable"}
	names := []string{"dispatch_template_unanswered_a", "dispatch_template_unanswered_b"}
	deadline := time.Now().Add(time.Second)
	dropped := make(chan error, 1)
	go func() { dropped <- dropTemplates(admin, names, deadline) }()
	err, returned := testwait.Within(dropped, time.Until(deadline.Add(testwait.Margin/2)))
	if !returned {
		t.Fatalf("the drops on a server that never answers had not returned %s past their deadline: they wait past it", testwait.Margin/2)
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

// silentServer is the address of a loopback listener (testloopback.ListenLoopback) that accepts every
// connection and never writes to it, holding each open until the test ends: a Postgres server that
// takes a connection and never answers its login.
func silentServer(t *testing.T) string {
	t.Helper()
	listener, err := testloopback.ListenLoopback()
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
