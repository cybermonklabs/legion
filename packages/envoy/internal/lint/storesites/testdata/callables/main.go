package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/siterecord"
)

type lookup func(string, ...nats.JSOpt) (*nats.StreamInfo, error)

var panicSiblings bool
var siblingPanic string

func savedSiblings(js nats.JetStreamContext) (first, second error) {
	current, other := js.StreamInfo, js.StreamInfo
	saved := lookup(current)
	current = other
	if panicSiblings {
		defer func() { siblingPanic = fmt.Sprint(recover()) }()
		defer current("S")
		defer saved("S")
		panic("sentinel")
	}
	_, first = saved("S")
	_, second = current("S")
	return first, second
}

func run() error {
	url := flag.String("nats", "", "fixture hub URL")
	records := flag.String("records", "", "request evidence destination")
	flag.Parse()
	if flag.NArg() != 1 || *url == "" {
		return fmt.Errorf("usage: callables -nats URL -records FILE CASE")
	}
	setLegacy := false
	switch flag.Arg(0) {
	case "saved-siblings":
	case "saved-siblings-nonnil":
		panicSiblings = true
	case "saved-siblings-setenv":
		setLegacy = true
	case "saved-siblings-setenv-nonnil":
		setLegacy, panicSiblings = true, true
	default:
		return fmt.Errorf("unknown callables case %q", flag.Arg(0))
	}
	if err := os.Unsetenv("ENVOY_STOREAUDIT_SITES"); err != nil {
		return err
	}
	conn, err := bus.Dial("generated-callables", []string{*url}, func(string) (string, bool) { return "", false })
	if err != nil {
		return err
	}
	defer func() {
		siterecord.Closing(conn)
		conn.Close()
	}()
	js, err := bus.RecordedJetStream(conn, nats.MaxWait(5*time.Second))
	if err != nil {
		return err
	}
	if err := os.Setenv("ENVOY_STOREAUDIT_SITES", *records); err != nil {
		return err
	}
	if setLegacy {
		if err := os.Setenv("GODEBUG", "panicnil=1"); err != nil {
			return err
		}
	}
	first, second := savedSiblings(js)
	output := []string{fmt.Sprint(first), fmt.Sprint(second)}
	if panicSiblings {
		output = append(output, siblingPanic)
	}
	return json.NewEncoder(os.Stdout).Encode(output)
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
