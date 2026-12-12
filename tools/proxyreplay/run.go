package proxyreplay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

type invocation struct {
	// The command's env variable holds prefix, the loopback URL, then suffix: GOSUMDB names its
	// database before the URL ("sum.golang.org http://…"), and GOPROXY can end ",off".
	env, prefix, suffix string
	command             []string
	stdin               io.Reader
	stdout, stderr      io.Writer
}

// serveCommand owns one loopback listener for exactly one command. Cancellation
// kills its process group, including descendants that inherited the proxy URL.
// Shutdown marks the server as stopping before Close can cut any connections;
// handlers have all returned when the caller inspects the capture or latch.
func serveCommand(ctx context.Context, handler http.Handler, call invocation) error {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listen on loopback: %w", err)
	}
	commandCtx, cancelCommand := context.WithCancel(ctx)
	defer cancelCommand()
	requestCtx, cancelRequests := context.WithCancel(ctx)
	defer cancelRequests()
	var handlers sync.WaitGroup
	server := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return requestCtx },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handlers.Add(1)
			defer handlers.Done()
			handler.ServeHTTP(w, r)
		}),
	}
	served := make(chan error, 1)
	go func() {
		err := server.Serve(listener)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		if err != nil {
			cancelCommand()
		}
		served <- err
	}()
	cmd := exec.CommandContext(commandCtx, call.command[0], call.command[1:]...)
	cmd.Env = append(os.Environ(), call.env+"="+call.prefix+"http://"+listener.Addr().String()+call.suffix)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = call.stdin, call.stdout, call.stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	commandErr := cmd.Run()
	cancelRequests()
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), time.Second)
	shutdownErr := server.Shutdown(shutdownCtx)
	cancelShutdown()
	closeErr := server.Close()
	handlers.Wait()
	serveErr := <-served
	if errors.Is(shutdownErr, context.DeadlineExceeded) {
		// Close has stopped requests left behind by the command; their handlers
		// have finished above, so no request can arrive after latch inspection.
		shutdownErr = nil
	}
	return errors.Join(commandErr, serveErr, shutdownErr, closeErr)
}

func commandStatus(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 128 + int(status.Signal())
		}
		if code := exit.ExitCode(); code > 0 {
			return code
		}
	}
	return 1
}
