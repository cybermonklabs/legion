package dispatchstack

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"syscall"

	"github.com/sjawhar/envoy/cipherfake"
	"github.com/sjawhar/envoy/internal/dispatch/embed/embedtest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/listenerfake"
)

// The products' fakes a stack serves, each in the launcher's own process on a loopback listener
// the launcher binds itself: the port its variable names, or one the kernel chooses with the
// variable unset, so no port is found free and let go. Each fake is held to its product by a
// contract test, which fakes.json names beside it, for the census and for
// TestEachFakeTheLauncherStartsHasItsContractTest.

// fakeHandler is a fake as the launcher serves it: its routes, and a Close that releases every
// request it holds and every connection it opened, which may be called more than once.
type fakeHandler interface {
	http.Handler
	Close()
}

// fakeInput is what a stack builds its fakes from.
type fakeInput struct {
	// natsURLs are the stack's bus, nil for a stack with none.
	natsURLs []string
}

// fakeProduct is one product's fake in the registry.
type fakeProduct struct {
	// product is its name in fakes.json.
	product string
	// name is what a log line and a refusal call it, after "stack <index>'s".
	name string
	// portVariable is the variable whose port it binds when set, and under which the stack's
	// variables carry the port it serves on.
	portVariable string
	// starts is whether a stack of a run with these settings starts it.
	starts func(Settings) bool
	// build makes it for one stack.
	build func(fakeInput) fakeHandler
}

// fakeProducts are the fakes, in the order a stack starts them.
var fakeProducts = []fakeProduct{
	{
		product:      "envoy",
		name:         "fake Envoy",
		portVariable: fakeEnvoyPortVariable,
		// Every stack, a deployed run's too: the deployed server is tested with it.
		starts: func(Settings) bool { return true },
		build: func(in fakeInput) fakeHandler {
			return listenerfake.New(listenerfake.Config{NATSURLs: in.natsURLs})
		},
	},
	{
		product:      "github",
		name:         "fake GitHub",
		portVariable: fakeGitHubPortVariable,
		// Only a server the run starts reads it.
		starts: func(s Settings) bool { return !s.Deployed() },
		build:  func(fakeInput) fakeHandler { return githubtest.NewFake(githubtest.FakeConfig{}) },
	},
	{
		product:      "broker",
		name:         "fake secrets broker",
		portVariable: fakeBrokerPortVariable,
		starts:       Settings.UsesFakeBroker,
		build:        func(fakeInput) fakeHandler { return cipherfake.New(cipherfake.Config{}) },
	},
	{
		product:      "embedder",
		name:         "fake embedder",
		portVariable: fakeEmbedderPortVariable,
		starts:       Settings.UsesFakeEmbedder,
		build:        func(fakeInput) fakeHandler { return embedtest.NewBedrockServer() },
	},
}

// runningFake is one fake a stack serves.
type runningFake struct {
	product fakeProduct
	// port is the port it serves on, at 127.0.0.1.
	port    int
	handler fakeHandler
	server  *http.Server
	// served is closed when the server stops serving, on its stop or on a failure of its
	// listener.
	served   chan struct{}
	serveErr error
}

// startFake starts product's fake for stack index, built from in, and returns it once it answers
// its /healthz with 200, or fails naming the fake (awaitReady). With its port variable set it binds
// exactly that port, and a port another process holds fails with "address already in use" naming
// the variable rather than moving elsewhere; unset, it binds a port the kernel chooses.
func startFake(ctx context.Context, product fakeProduct, s Settings, index int, in fakeInput) (*runningFake, error) {
	what := fmt.Sprintf("stack %d's %s", index, product.name)
	address := "127.0.0.1:0"
	port, given := s.Ports[product.portVariable]
	if given {
		address = net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		if given && errors.Is(err, syscall.EADDRINUSE) {
			return nil, fmt.Errorf("%s cannot listen on %s=%d: address already in use; free the port, or unset %s to have the OS choose one", what, product.portVariable, port, product.portVariable)
		}
		return nil, fmt.Errorf("%s cannot listen on %s: %w", what, address, err)
	}
	fake := &runningFake{
		product: product,
		port:    listener.Addr().(*net.TCPAddr).Port,
		handler: product.build(in),
		served:  make(chan struct{}),
	}
	fake.server = &http.Server{Handler: fake.handler}
	go func() {
		fake.serveErr = fake.server.Serve(listener)
		close(fake.served)
	}()
	ready := httpReadiness(what, "http://"+listener.Addr().String()+"/healthz", fakeBound)
	ready.ended = fake.served
	ready.howEnded = func() string { return "it stopped serving: " + fake.serveErr.Error() }
	if err := awaitReady(ctx, ready); err != nil {
		fake.stop(context.WithoutCancel(ctx))
		return nil, err
	}
	return fake, nil
}

// stop stops the fake: its server stops taking connections, its Close releases each request it
// holds (a held send, a held check-runs read), and the stop returns once every request has ended
// or ctx has.
func (f *runningFake) stop(ctx context.Context) {
	shutDown := make(chan struct{})
	go func() {
		_ = f.server.Shutdown(ctx)
		close(shutDown)
	}()
	f.handler.Close()
	<-shutDown
	<-f.served
}
