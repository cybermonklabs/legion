// Command fixturesessions holds sessions that no agent runs on a rig's NATS server, by the package
// internal/fixturesession: each has a list in the log and a presence, which it repeats until it is stopped.
// Then it removes the presences.
//
//	fixturesessions -url nats://127.0.0.1:4222 [-hear] [-projects CORE,VAULT] [-capabilities aside] -session ses_a=notifications.github.example-org.example-repo.> -session ses_b
//
// The server already needs the log and the presence bucket (fixturebuckets -native-stores). Each -session gives
// one session and, after '=', the topics of its list with ',' between them. -projects and -capabilities go for
// every session of the command: the projects that its rights name, none when not given, and the delivery modes
// that it takes, all of them when not given. -hear also keeps the record of a read service, for a server where
// none runs: without that record nobody can say that another session is gone.
// Once every session stands it prints one line to standard output.
//
// Set FIXTURESESSIONS_NKEY_SEED_FILE for a server that requires an NKey. It refuses a server that is not on this
// machine's loopback.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fixturesession"
)

const (
	writeTimeout = 10 * time.Second
	seedFile     = "FIXTURESESSIONS_NKEY_SEED_FILE"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Getenv); err != nil {
		fmt.Fprintf(os.Stderr, "fixturesessions: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout io.Writer, getenv func(string) string) error {
	flags := flag.NewFlagSet("fixturesessions", flag.ContinueOnError)
	url := flags.String("url", "", "the rig's own NATS server, on loopback")
	hear := flags.Bool("hear", false, "also keep the record of a read service that has heard every session, for a server where none runs")
	projects := flags.String("projects", "", "the projects that the rights of each session name, with ',' between them")
	capabilities := flags.String("capabilities", "", "the delivery modes that each session takes, with ',' between them (all of them when not given)")
	var sessions []fixturesession.Session
	flags.Func("session", "one session, as id or id=topic,topic; repeat it for each", func(value string) error {
		sessionID, list, _ := strings.Cut(value, "=")
		var topics []string
		if list != "" {
			topics = strings.Split(list, ",")
		}
		sessions = append(sessions, fixturesession.New(sessionID, topics...))
		return nil
	})
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 || len(sessions) == 0 {
		return errors.New("usage: fixturesessions -url nats://127.0.0.1:<port> [-hear] [-projects <key>,<key>] [-capabilities <mode>,<mode>] -session <id>[=<topic>,<topic>] ...")
	}
	for i := range sessions {
		if *projects != "" {
			sessions[i].Projects = strings.Split(*projects, ",")
		}
		if *capabilities != "" {
			sessions[i].Capabilities = strings.Split(*capabilities, ",")
		}
	}
	if _, local := bus.LoopbackNATSServer(*url); !local {
		return errors.New("-url names no server on this machine's loopback")
	}
	options := []nats.Option{nats.Name("fixturesessions")}
	if file := getenv(seedFile); file != "" {
		option, err := nats.NkeyOptionFromSeed(file)
		if err != nil {
			return fmt.Errorf("%s must name a readable NATS user seed file", seedFile)
		}
		options = append(options, option)
	}
	conn, err := nats.Connect(*url, options...)
	if err != nil {
		return err
	}
	defer conn.Close()

	for _, session := range sessions {
		if err := write(ctx, conn, session.List); err != nil {
			return err
		}
	}
	if err := beat(ctx, conn, sessions, *hear); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(stdout, "fixturesessions: %d sessions stand\n", len(sessions)); err != nil {
		return err
	}
	ticker := time.NewTicker(fixturesession.BeatEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return end(conn, sessions)
		case <-ticker.C:
			// A rig can stop its server, and its sessions come back with it.
			if err := beat(ctx, conn, sessions, *hear); err != nil && ctx.Err() == nil {
				fmt.Fprintf(os.Stderr, "fixturesessions: %v\n", err)
			}
		}
	}
}

func write(ctx context.Context, conn *nats.Conn, one func(context.Context, *nats.Conn) error) error {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return one(ctx, conn)
}

func beat(ctx context.Context, conn *nats.Conn, sessions []fixturesession.Session, hear bool) error {
	for _, session := range sessions {
		if err := write(ctx, conn, session.Beat); err != nil {
			return err
		}
	}
	if !hear {
		return nil
	}
	return write(ctx, conn, fixturesession.Hear)
}

func end(conn *nats.Conn, sessions []fixturesession.Session) error {
	if !conn.IsConnected() {
		return nil
	}
	for _, session := range sessions {
		if err := write(context.Background(), conn, session.End); err != nil {
			return err
		}
	}
	return nil
}
