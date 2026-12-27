package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/rootcomposition"
	"github.com/sjawhar/envoy/internal/siterecord"
)

type forwarder struct{ js nats.JetStreamContext }

func (f forwarder) StreamInfo(name string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return f.js.StreamInfo(name, opts...)
}
func Run(js nats.JetStreamContext) { rootcomposition.Invoke(forwarder{js}) }
func run() error {
	url := flag.String("nats", "", "fixture hub URL")
	records := flag.String("records", "", "evidence destination")
	flag.Parse()
	if flag.NArg() != 1 || flag.Arg(0) != "Run" || *url == "" {
		return fmt.Errorf("usage: rootcomposition -nats URL -records FILE Run")
	}
	if err := os.Unsetenv("ENVOY_STOREAUDIT_SITES"); err != nil {
		return err
	}
	conn, err := bus.Dial("generated-rootcomposition", []string{*url}, func(string) (string, bool) { return "", false })
	if err != nil {
		return err
	}
	defer func() { siterecord.Closing(conn); conn.Close() }()
	var sent, answered []string
	js, err := bus.RecordedJetStream(conn, nats.MaxWait(5*time.Second), nats.ClientTrace{RequestSent: func(subject string, _ []byte) { sent = append(sent, subject) }, ResponseReceived: func(subject string, _ []byte, _ nats.Header) { answered = append(answered, subject) }})
	if err != nil {
		return err
	}
	if err := os.Setenv("ENVOY_STOREAUDIT_SITES", *records); err != nil {
		return err
	}
	Run(js)
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"case": "Run", "sent": sent, "answered": answered})
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
