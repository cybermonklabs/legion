package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/natsconn"
)

const (
	intakeVerifiers      = 64
	intakeVerifyErrors   = 20
	intakeVerifyInterval = 100 * time.Millisecond
)

func answerVerifies(ctx context.Context, writer *cistore.Writer, lg *log.Logger) (answered int64) {
	var done, failed atomic.Int64
	fail := func(what string, err error) {
		if ctx.Err() == nil && failed.Add(1) <= intakeVerifyErrors {
			lg.Printf("%s: %v", what, err)
		}
	}
	slots := make(chan struct{}, intakeVerifiers)
	for {
		requests, err := writer.VerifyRequests(ctx)
		if err != nil {
			fail("list the verify requests", err)
		}
		var wg sync.WaitGroup
		for _, request := range requests {
			slots <- struct{}{}
			wg.Go(func() {
				defer func() { <-slots }()
				_, err := writer.MarkVerified(ctx, request.Head, request.Revision, request.Stream)
				if err == nil {
					err = writer.DoneVerifying(ctx, request.Head, request.Revision)
				}
				if err != nil {
					fail("answer for pull request "+request.Head.Number, err)
					return
				}
				done.Add(1)
			})
		}
		wg.Wait()
		if !sleepUntil(ctx, time.Now().Add(intakeVerifyInterval)) {
			return done.Load()
		}
	}
}

func runIntakeVerifier(args []string) error {
	fs := newCommandFlagSet("intake-verifier", "-nats <url>",
		"Stands in for Dispatch on a hub that has none: it answers each question of the listener whether a pull request's checks\n"+
			"have settled, with the writer that Dispatch uses and without asking GitHub, until SIGTERM or SIGINT.")
	natsURL := fs.String("nats", "", "the hub (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *natsURL == "":
		return errors.New("-nats is required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	nc, err := nats.Connect(*natsURL, nats.Name("loadgen-intake-verifier"), nats.MaxReconnects(-1))
	if err != nil {
		return fmt.Errorf("nats connect: %w", natsconn.ConnectionError(err))
	}
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		return err
	}
	logger := logging.New("intake-verifier")
	requests := cistore.NewVerifyWatch(logger)
	defer requests.End(context.Background())
	writer, err := cistore.OpenWriter(nc, js, logger, requests)
	if err != nil {
		return err
	}
	lg := newLogger("intake-verifier")
	lg.Printf("answering the listener's verify requests")
	lg.Printf("ended: %d answered", answerVerifies(ctx, writer, lg))
	return nil
}
