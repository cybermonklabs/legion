// Command mirrororigin serves one case of the copier harness, .github/scripts/mirror-ci-tools.test.sh:
// a real Distribution v3.0.0 registry on a store under the state directory, behind the front
// that adds the harness's token service, credential classes, release host, file-driven faults
// and request log (citoolsproof.NewMirrorOrigin).
//
//	mirrororigin <state-directory> <ready-file>
//
// It reads the three dummy credentials from ORIGIN_PULL_TOKEN, ORIGIN_PUSH_TOKEN and
// ORIGIN_BASIC, and the Distribution executable from CI_TOOLS_PROOF_REGISTRY_BINARY, which it
// holds to the pinned executable for this machine before it runs it. Distribution runs with
// none of this process's environment, keeps its store and its configuration under
// <state-directory>/registry, and writes its output to distribution.log there. Once both
// listen on 127.0.0.1, the ready file holds the front's port and Distribution's address,
// written whole, so a reader never sees half of it. SIGTERM or an interrupt stops the front,
// then Distribution.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/sjawhar/legion/tools/citoolsproof"
)

func main() {
	if err := mirrorRun(); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func mirrorRun() error {
	if len(os.Args) != 3 {
		return errors.New("usage: mirrororigin <state-directory> <ready-file>")
	}
	for _, name := range []string{"ORIGIN_PULL_TOKEN", "ORIGIN_PUSH_TOKEN", "ORIGIN_BASIC"} {
		if _, ok := os.LookupEnv(name); !ok {
			return fmt.Errorf("missing %s", name)
		}
	}
	state, readyfile := os.Args[1], os.Args[2]
	binary := os.Getenv("CI_TOOLS_PROOF_REGISTRY_BINARY")
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := citoolsproof.CheckDistribution(ctx, binary); err != nil {
		return err
	}
	work := filepath.Join(state, "registry")
	if err := os.MkdirAll(work, 0o755); err != nil {
		return err
	}
	output, err := os.Create(filepath.Join(work, "distribution.log"))
	if err != nil {
		return err
	}
	defer output.Close()
	// Distribution's lifetime is this process's, ended by stopRegistry rather than by a signal's
	// cancellation, so the front shuts down before its backend does.
	backend, stopRegistry, err := citoolsproof.StartDistribution(context.Background(), binary, work, []string{"OTEL_TRACES_EXPORTER=none"}, true, output)
	if err != nil {
		return err
	}
	defer stopRegistry()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	ready, err := os.CreateTemp(filepath.Dir(readyfile), ".mirror-origin-ready-*")
	if err != nil {
		return err
	}
	defer os.Remove(ready.Name())
	_, writeErr := fmt.Fprintf(ready, "%d %s\n", listener.Addr().(*net.TCPAddr).Port, backend)
	closeErr := ready.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(ready.Name(), readyfile); err != nil {
		return err
	}
	server := &http.Server{
		Handler:           citoolsproof.NewMirrorOrigin(state, backend, os.Getenv("ORIGIN_PULL_TOKEN"), os.Getenv("ORIGIN_PUSH_TOKEN"), os.Getenv("ORIGIN_BASIC")),
		ReadHeaderTimeout: 10 * time.Second,
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			return err
		}
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
