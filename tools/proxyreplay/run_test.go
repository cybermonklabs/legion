package proxyreplay

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestInvocationOwnsAnEphemeralLoopbackListenerAndStopsIt(t *testing.T) {
	t.Parallel()
	address := make(chan string, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		address <- r.Host
		writeEmpty(w, 200)
	})
	var stdout, stderr bytes.Buffer
	err := serveCommand(testContext(t), handler, invocation{env: clientEnv, command: clientCommand(t, clientSpec{Requests: []clientRequest{{"GET", "/known"}}}), stdout: &stdout, stderr: &stderr})
	if err != nil {
		t.Fatalf("command error %v, stderr %s", err, stderr.String())
	}
	addr := <-address
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" || port == "" || port == "0" {
		t.Fatalf("listener %q, %v", addr, err)
	}
	// A loopback stack can still complete a handshake on a listener it is closing and reset the
	// connection afterwards (gVisor does), so a stopped listener is one that answers no request.
	connection, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		return
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(time.Second))
	if _, err := io.WriteString(connection, "GET /known HTTP/1.1\r\nHost: "+addr+"\r\n\r\n"); err == nil {
		if response, err := http.ReadResponse(bufio.NewReader(connection), nil); err == nil {
			_ = response.Body.Close()
			t.Fatalf("listener outlived its command: it answered %s", response.Status)
		}
	}
	select {
	case host := <-address:
		t.Fatalf("listener outlived its command: a request for %s reached the handler", host)
	default:
	}
}

func TestCancellationStopsTheCommandsOwnProcessGroup(t *testing.T) {
	t.Parallel()
	type process struct{ pid, group int }
	ready := make(chan process, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pid, pidErr := strconv.Atoi(r.URL.Query().Get("pid"))
		group, groupErr := strconv.Atoi(r.URL.Query().Get("group"))
		if pidErr != nil || groupErr != nil {
			t.Error("stand-in did not report its process and group")
		}
		ready <- process{pid, group}
		writeEmpty(w, 200)
	})
	ctx, cancel := context.WithCancel(testContext(t))
	defer cancel()
	var stdout, stderr bytes.Buffer
	command := clientCommand(t, clientSpec{Ready: true})
	done := make(chan error, 1)
	go func() {
		done <- serveCommand(ctx, handler, invocation{env: clientEnv, command: command, stdout: &stdout, stderr: &stderr})
	}()
	var child process
	select {
	case child = <-ready:
	case err := <-done:
		t.Fatalf("command exited before readiness: %v, %s", err, stderr.String())
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled command succeeded")
		}
	case <-testContext(t).Done():
		t.Fatal("cancelled command did not stop")
	}
	if child.pid <= 0 || child.group != child.pid || child.group == syscall.Getpgrp() {
		t.Fatalf("command did not own its process group: %#v", child)
	}
	if err := syscall.Kill(-child.group, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("command process group remains after cancellation: %v", err)
	}
}

func TestCommandsRejectInvalidArgumentsWithoutStartingAnything(t *testing.T) {
	t.Parallel()
	for _, recording := range []bool{false, true} {
		for _, args := range [][]string{nil, {"--unknown"}, {"--env", "NAME", "--"}, {"--env", "A=B", "--", "unused"}} {
			var stdout, stderr bytes.Buffer
			execute := ExecuteReplay
			if recording {
				execute = ExecuteRecord
			}
			if status := execute(testContext(t), args, nil, &stdout, &stderr); status != 2 || !strings.Contains(stderr.String(), "usage:") {
				t.Errorf("recording %v, args %q: status %d, stderr %q", recording, args, status, stderr.String())
			}
		}
	}
}

func TestCommandHelpExitsSuccessfully(t *testing.T) {
	t.Parallel()
	for _, recording := range []bool{false, true} {
		execute := ExecuteReplay
		if recording {
			execute = ExecuteRecord
		}
		var stdout, stderr bytes.Buffer
		if status := execute(testContext(t), []string{"--help"}, nil, &stdout, &stderr); status != 0 || !strings.Contains(stdout.String(), "usage:") || stderr.Len() != 0 {
			t.Errorf("recording %v: status %d, stdout %q, stderr %q", recording, status, stdout.String(), stderr.String())
		}
	}
}
