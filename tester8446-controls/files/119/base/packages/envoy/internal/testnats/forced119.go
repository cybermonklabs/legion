package testnats

// INFRA-8446's forcing of rows-md 119 (INFRA-7852): the same file at the base and the head of
// #4719. launch calls forced119Start where it ran `go srv.Start()`. Every start runs at once but
// the first start of the package's shared server (the start whose test is the sharedTB that URL
// makes), which runs forced119Hold later: a delayed start of the shared NATS server, past the 30 s
// the base's launch waits (connectTimeout) and short of the wait the head's launch gives it
// (awaitReady, to the test's deadline less startMargin).

import (
	"fmt"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
)

// forced119Hold is how long the shared server's first start waits before it runs.
const forced119Hold = 45 * time.Second

var forced119Once sync.Once

// forced119Start runs srv.Start in a goroutine of its own, as launch did, after forced119Hold for
// the shared server's first start, at once for every other. It prints the guard line FORCED 119
// once, when it holds a start.
func forced119Start(t testing.TB, srv *natsserver.Server) {
	held := false
	if _, shared := t.(*sharedTB); shared {
		forced119Once.Do(func() { held = true })
	}
	if !held {
		go srv.Start()
		return
	}
	fmt.Println("FORCED 119")
	go func() {
		time.Sleep(forced119Hold)
		srv.Start()
	}()
}
