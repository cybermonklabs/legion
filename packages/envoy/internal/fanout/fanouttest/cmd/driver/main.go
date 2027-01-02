// Command driver holds the sessions of a run of the fan-out harness through the library that agents use, and writes
// down what each host got and when (fanouttest/driver). `driver run` holds them until it is told to end, and
// `driver tell` gives one or several of them a command.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest/driver"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest/pace"
)

const wordVariable = "PACE_WORD"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	code := 2
	switch {
	case len(os.Args) > 1 && os.Args[1] == "run":
		code = run(ctx, os.Args[2:], os.Stderr)
	case len(os.Args) > 1 && os.Args[1] == "tell":
		code = tell(ctx, os.Args[2:], os.Stdout, os.Stderr)
	default:
		fmt.Fprintln(os.Stderr, "usage: driver run|tell [flags]")
	}
	stop()
	os.Exit(code)
}

func addresses(list string) []string {
	var named []string
	for address := range strings.SplitSeq(list, ",") {
		if address = strings.TrimSpace(address); address != "" {
			named = append(named, address)
		}
	}
	return named
}

func run(ctx context.Context, args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("driver run", flag.ContinueOnError)
	flags.SetOutput(stderr)
	cfg := driver.Config{Word: os.Getenv(wordVariable)}
	var listen, servers, logServers, clocks, replay, arrangement, share string
	var short time.Duration
	var login driver.Login
	flags.StringVar(&listen, "listen", "", "the address and port at which it takes commands, whose word is in "+wordVariable+" (required)")
	flags.StringVar(&cfg.Out, "out", "", "the directory of the record, which holds none yet (required)")
	flags.StringVar(&servers, "servers", "", "the URLs of the servers that the sessions sign in to, with a comma between them (required)")
	flags.StringVar(&login.Auth, "auth", "", "the address of the auth service at which each session signs in, such as https://auth.example. Without it none signs in, and the servers let each in as it is")
	flags.StringVar(&login.Pod, "pod-token", "", "the file with the pod's token that each session shows to the auth service (required with -auth)")
	flags.StringVar(&login.ProxyHeader, "auth-proxy-header", "", "the header in which the auth service reads a caller's address, its BROKER_TRUSTED_PROXY_HEADER: each session then names an address of its own. Without it all share the limit of one address, 60 tokens at once and then 2 a second")
	flags.StringVar(&login.Registrar, "registrar-token", "", "the file with the token of an account that may register sessions for that pod: the driver then registers each one before it takes commands")
	flags.StringVar(&logServers, "log-servers", "", "the URLs of the log's servers, where these are others: \"send\" writes there")
	flags.StringVar(&cfg.LogToken, "log-token", "", "the file with the token of a service that may write the agents' topics at the log's servers: \"send\" signs in with it, and reads it anew each time")
	flags.StringVar(&clocks, "clocks", "", "the addresses of each \"pace server\" of the run, with a comma between them, whose clocks it reads every ten seconds")
	flags.StringVar(&replay, "replay", "", "the staged day whose sessions and topics it takes")
	flags.StringVar(&arrangement, "arrangement", "", "the load of \"pace run\" whose window and sets it takes from the day (required with -replay)")
	flags.DurationVar(&short, "short-play", 0, "the -short-play of \"pace run\", where that has one")
	flags.IntVar(&cfg.Sessions, "sessions", 0, "how many sessions there are in all: those that the day lacks are made ones without a topic")
	flags.StringVar(&share, "share", "0/1", "which share of the sessions it holds, such as 0/3, 1/3 and 2/3 of three drivers")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	refuse := func(format string, values ...any) int {
		fmt.Fprintf(stderr, "driver run: "+format+"\n", values...)
		return 2
	}
	switch {
	case listen == "" || cfg.Out == "" || servers == "" || cfg.Word == "" || flags.NArg() > 0:
		return refuse("-listen, -out, -servers and a word in %s are required, and nothing else beside the flags", wordVariable)
	case (replay == "") != (arrangement == ""):
		return refuse("-replay and -arrangement go together")
	case (login.Auth == "") != (login.Pod == "") || login.Registrar+login.ProxyHeader != "" && login.Auth == "":
		return refuse("-auth and -pod-token go together, and -registrar-token and -auth-proxy-header only with them")
	case cfg.Sessions < 0:
		return refuse("-sessions is %d, want 0 or more", cfg.Sessions)
	}
	if n, err := fmt.Sscanf(share, "%d/%d", &cfg.Share, &cfg.Shares); n != 2 || err != nil || cfg.Shares < 1 {
		return refuse("-share is %q, want a share and how many there are, such as 0/1", share)
	}
	if login.Auth != "" {
		cfg.Login = &login
	}
	for _, list := range []struct {
		flag, text string
		into       *[]string
	}{{"-servers", servers, &cfg.Servers}, {"-log-servers", logServers, &cfg.LogServers}, {"-clocks", clocks, &cfg.Clocks}} {
		*list.into = addresses(list.text)
		if list.text != "" && len(*list.into) == 0 {
			return refuse("%s is %q, which names no address", list.flag, list.text)
		}
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "driver run: %v\n", err)
		return 1
	}
	if replay != "" {
		var err error
		if cfg.Arrangement, err = pace.Arrange(arrangement, false, short); err != nil {
			return refuse("%v", err)
		}
		day, err := os.Open(replay)
		if err != nil {
			return fail(err)
		}
		defer day.Close()
		cfg.Replay = day
	}
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(stderr, "driver run: %s\n", driver.Build())
	d, err := driver.New(cfg)
	if err != nil {
		return fail(errors.Join(err, listener.Close()))
	}
	if err := d.Register(ctx); err != nil {
		return fail(errors.Join(err, d.End(), listener.Close()))
	}
	ended := make(chan struct{})
	server := &http.Server{Handler: d.Handler(sync.OnceFunc(func() { close(ended) }))}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	fmt.Fprintf(stderr, "driver run: %d sessions, commands at %s\n", d.State().Sessions, listener.Addr())
	select {
	case <-ctx.Done():
	case <-ended:
	case err = <-served:
	}
	if err := errors.Join(err, d.End(), server.Shutdown(context.Background())); err != nil {
		return fail(err)
	}
	return 0
}

func tell(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	commands := []string{driver.AskCome, driver.AskLeave, driver.AskForget, driver.AskPlay, driver.AskSend, driver.AskState, driver.AskEnd}
	usage := "usage: driver tell -at=<address>[,<address>] [flags] " + strings.Join(commands, "|")
	flags := flag.NewFlagSet("driver tell", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var at, began string
	var ask driver.Ask
	flags.StringVar(&at, "at", "", "the addresses of the drivers, with a comma between them, which hear the command at one moment (required)")
	flags.DurationVar(&ask.Over, "over", 0, "for come: over how long the sessions come, where they do not come at once")
	flags.StringVar(&began, "began", "", "for play: the time at which the day's mail began to play, such as 2027-01-01T12:00:00Z")
	flags.IntVar(&ask.Each, "each", 1, "for send: how many messages each session gets")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if at == "" || flags.NArg() != 1 || !slices.Contains(commands, flags.Arg(0)) || ask.Over < 0 || ask.Each < 1 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if began != "" {
		var err error
		if ask.Began, err = time.Parse(time.RFC3339Nano, strings.TrimSpace(began)); err != nil {
			fmt.Fprintf(stderr, "driver tell: -began: %v\n", err)
			return 2
		}
	}
	all := strings.Split(at, ",")
	states, errs := make([]driver.State, len(all)), make([]error, len(all))
	var each sync.WaitGroup
	for i, one := range all {
		each.Go(func() { states[i], errs[i] = driver.Tell(ctx, one, os.Getenv(wordVariable), flags.Arg(0), ask) })
	}
	each.Wait()
	for i, one := range all {
		if errs[i] == nil {
			_ = json.NewEncoder(stdout).Encode(struct {
				At string `json:"at"`
				driver.State
			}{one, states[i]})
		}
	}
	if err := errors.Join(errs...); err != nil {
		fmt.Fprintf(stderr, "driver tell: %v\n", err)
		return 1
	}
	return 0
}
