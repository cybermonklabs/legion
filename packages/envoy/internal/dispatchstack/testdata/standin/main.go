// Command standin stands in for each process the launcher starts, in the launcher's tests, so they
// need no real Dispatch, issuer, broker or bun: it plays the role its own name (argv[0]'s base
// name) gives it, as a test's bin directory and PATH link it under each name.
//
//   - dev-oidc-issuer: reads --code-flow's client secret from its file (the launcher's pipe),
//     serves GET /.well-known/openid-configuration and GET /_standin/secret (the secret it read)
//     on a loopback port of its own, and prints the captured issuer output, its port in place of
//     the captured one.
//   - cipherd: serves GET /healthz on BROKER_LISTEN_ADDR and prints the captured broker output, its
//     port in place of the captured one.
//   - bun: plays the proxy its first argument names (e2e/round-robin-proxy.ts or
//     e2e/plain-http-proxy.ts) on the port that proxy's variable names, or one the kernel chooses,
//     and prints that proxy's captured line, its port in place of the captured one.
//   - any other name: a Dispatch server, serving GET /healthz and GET /exit?status=<n>, which ends
//     the process with status n, on the socket DISPATCH_LISTEN_FD names, as dispatchd-test does.
//
// Its other settings come from the environment:
//
//   - STANDIN_RECORD names a file each process appends "<role> <pid> <port>" to once it serves,
//     and a held server "<role> held" at each readiness ask it answers 503;
//   - STANDIN_HOLD=<role>=<file> makes that role's server answer GET /healthz 503 until file
//     exists;
//   - STANDIN_CAPTURES names the directory of the captured lines (internal/dispatchstack/testdata),
//     and STANDIN_CAPTURED_PORTS=<role>=<port>,… the port each capture holds;
//   - STANDIN_GRANDCHILD=1 makes a server start `sleep 3600` in the server's own process group,
//     the one the launcher started it in, and record "sleep <pid> 0".
package main

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenfd"
)

func main() {
	role := filepath.Base(os.Args[0])
	var err error
	switch role {
	case "dev-oidc-issuer":
		err = issuer()
	case "cipherd":
		err = broker()
	case "bun":
		err = proxy()
	default:
		err = server(role)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "standin %s: %v\n", role, err)
		os.Exit(1)
	}
}

// record appends line to STANDIN_RECORD's file, when it names one.
func record(format string, args ...any) error {
	path := os.Getenv("STANDIN_RECORD")
	if path == "" {
		return nil
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(file, format+"\n", args...)
	if closed := file.Close(); err == nil {
		err = closed
	}
	return err
}

// serve serves handler on listener for the rest of the process, once its listening is recorded as
// role's.
func serve(role string, listener net.Listener, handler http.Handler) error {
	if err := record("%s %d %d", role, os.Getpid(), listener.Addr().(*net.TCPAddr).Port); err != nil {
		return err
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: time.Minute}
	return server.Serve(listener)
}

// printCapture prints the captured output of role with port in place of the port it holds, on
// standard error, as the process it stands in for prints it.
func printCapture(role, file string, port int) error {
	captured, err := os.ReadFile(filepath.Join(os.Getenv("STANDIN_CAPTURES"), file))
	if err != nil {
		return err
	}
	old := ""
	for pair := range strings.SplitSeq(os.Getenv("STANDIN_CAPTURED_PORTS"), ",") {
		if name, value, _ := strings.Cut(pair, "="); name == role {
			old = value
		}
	}
	if old == "" {
		return fmt.Errorf("STANDIN_CAPTURED_PORTS names no port for %s", role)
	}
	text := string(captured)
	for _, host := range []string{"127.0.0.1:", "dispatch-e2e.test:"} {
		text = strings.Replace(text, host+old, host+strconv.Itoa(port), 1)
	}
	_, err = fmt.Fprint(os.Stderr, text)
	return err
}

func issuer() error {
	flags := flag.NewFlagSet("dev-oidc-issuer", flag.ContinueOnError)
	codeFlow := flags.String("code-flow", "", "")
	flags.String("sign-in-as", "", "")
	flags.String("sign-in-group", "", "")
	if err := flags.Parse(os.Args[1:]); err != nil {
		return err
	}
	parts := strings.SplitN(*codeFlow, "=", 3)
	if len(parts) != 3 {
		return fmt.Errorf("--code-flow %q is not <client id>=<secret file>=<callback>", *codeFlow)
	}
	secret, err := os.ReadFile(parts[1])
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"issuer":"http://127.0.0.1:%d"}`, port)
	})
	mux.HandleFunc("GET /_standin/secret", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(secret) })
	if err := printCapture("dev-oidc-issuer", "dev-oidc-issuer-listening.txt", port); err != nil {
		return err
	}
	return serve("dev-oidc-issuer", listener, mux)
}

func broker() error {
	listener, err := net.Listen("tcp", os.Getenv("BROKER_LISTEN_ADDR"))
	if err != nil {
		return err
	}
	if err := printCapture("cipherd", "cipherd-listening.json", listener.Addr().(*net.TCPAddr).Port); err != nil {
		return err
	}
	return serve("cipherd", listener, healthz("cipherd"))
}

func proxy() error {
	if len(os.Args) < 2 {
		return errors.New("bun takes the script it runs")
	}
	role := strings.TrimSuffix(filepath.Base(os.Args[1]), ".ts")
	variable := map[string]string{"round-robin-proxy": "DISPATCH_E2E_PORT", "plain-http-proxy": "PLAIN_HTTP_PORT"}[role]
	if variable == "" {
		return fmt.Errorf("no proxy is %s", os.Args[1])
	}
	port := os.Getenv(variable)
	if port == "" {
		port = "0"
	}
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		return err
	}
	if err := printCapture(role, role+"-listening.txt", listener.Addr().(*net.TCPAddr).Port); err != nil {
		return err
	}
	return serve(role, listener, healthz(role))
}

func server(role string) error {
	socket, err := listenfd.Inspect("DISPATCH_LISTEN_FD", os.Getenv("DISPATCH_LISTEN_FD"))
	if err != nil {
		return err
	}
	listener, err := listenfd.Adopt(socket)
	if err != nil {
		return err
	}
	if os.Getenv("STANDIN_GRANDCHILD") == "1" {
		sleep := exec.Command("sleep", "3600")
		if err := sleep.Start(); err != nil {
			return err
		}
		if err := record("sleep %d 0", sleep.Process.Pid); err != nil {
			return err
		}
	}
	fmt.Fprintf(os.Stderr, "time=%s level=INFO msg=\"dispatch: listening\" addr=%s\n", time.Now().Format(time.RFC3339), listener.Addr())
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", healthz(role))
	mux.HandleFunc("GET /exit", func(w http.ResponseWriter, r *http.Request) {
		status, err := strconv.Atoi(r.URL.Query().Get("status"))
		if err != nil {
			http.Error(w, "status must be a number", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		w.(http.Flusher).Flush()
		os.Exit(status)
	})
	return serve(role, listener, mux)
}

// healthz answers 200, or 503 while STANDIN_HOLD holds role.
func healthz(role string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if held, file, _ := strings.Cut(os.Getenv("STANDIN_HOLD"), "="); held == role {
			if _, err := os.Stat(file); err != nil {
				_ = record("%s held", role)
				http.Error(w, "held", http.StatusServiceUnavailable)
				return
			}
		}
		_, _ = w.Write([]byte("ok"))
	})
}
