//go:build unix

package testnats

import (
	"sync"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// StartOptions starts a nats-server in this process from options the caller made, for a test whose
// subject is those options, and returns it once it takes connections. It changes no option. The
// server stops when the test ends, or earlier when the caller calls stop; both wait until nothing
// of the server still writes in its store directory. A start that gave up is shut down only once
// nats-server's Start has returned, because a Start that still runs goes on past a Shutdown and
// makes the store again. Make a directory the server writes in before the call, so that the test
// removes it after the stop.
func StartOptions(t testing.TB, opts *natsserver.Options) (srv *natsserver.Server, stop func()) {
	t.Helper()
	requireKnownServer(t)
	srv, err := natsserver.NewServer(opts)
	if err != nil {
		t.Fatalf("create the NATS server: %v", err)
	}
	server := &Server{name: opts.ServerName, url: opts.Host, store: opts.StoreDir, log: &logCapture{}}
	failed := server.log.newRun()
	srv.SetLoggerV2(server.log, opts.Debug, opts.Trace, false)
	returned := make(chan struct{})
	stop = sync.OnceFunc(func() {
		t.Helper()
		end, description, bounded := testwait.BeforeDeadline(t)
		stopping := newServerStop(server, srv)
		stopping.begin(func(srv shutdownServer) {
			<-returned
			srv.Shutdown()
		})
		if !stopping.endedBy(end, bounded) {
			t.Errorf("%s, at %s", stopping.late(), description)
		}
	})
	t.Cleanup(stop)
	go func() {
		defer close(returned)
		srv.Start()
	}()
	if err := awaitStart(t, returned, failed); err != nil {
		t.Fatalf("NATS did not start: %v: %s", err, server.log.String())
	}
	if err := awaitReady(t, srv, server.log); err != nil {
		t.Fatalf("NATS did not accept connections: %v: %s", err, server.log.String())
	}
	return srv, stop
}

// ReloadOptions gives a server that StartOptions started other options. While it reloads, nats-server
// reads with no lock the flags that it keeps of the last command line it read, and each server of Start
// writes them, so none does meanwhile. It also reads with no lock what each client said in its CONNECT:
// let no client connect meanwhile.
func ReloadOptions(t testing.TB, srv *natsserver.Server, opts *natsserver.Options) error {
	t.Helper()
	flagsMu.Lock()
	defer flagsMu.Unlock()
	return srv.ReloadOptions(opts)
}

// ReloadFile gives a server that StartOptions started the options of the configuration file at path, as
// ReloadOptions does.
func ReloadFile(t testing.TB, srv *natsserver.Server, path string) error {
	t.Helper()
	opts, err := natsserver.ProcessConfigFile(path)
	if err != nil {
		return err
	}
	return ReloadOptions(t, srv, opts)
}
