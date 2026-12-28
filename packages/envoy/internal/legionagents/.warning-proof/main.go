package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	storeDir, err := os.MkdirTemp("", "native-warning-proof-")
	if err != nil {
		return err
	}
	ns, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: storeDir, NoLog: true, NoSigs: true})
	if err != nil {
		return err
	}
	go ns.Start()
	defer ns.Shutdown()
	if !ns.ReadyForConnections(5 * time.Second) {
		return fmt.Errorf("private NATS did not become ready")
	}
	conn, err := nats.Connect(ns.ClientURL())
	if err != nil {
		return err
	}
	defer conn.Close()
	var logs bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	registry, err := legionagents.Open(ctx, conn, legionagents.WithReplicas(1), legionagents.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	if err != nil {
		return err
	}
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	bucket, err := js.KeyValue(bus.LegionAgentBucket)
	if err != nil {
		return err
	}
	const issue, session, key = "PROOF-11", "ses-proof-actual", "issue.PROOF-11.ses-proof-other"
	entry := legionagents.Entry{SessionID: session, Issue: issue, LegionProject: "proof", Role: "tester", RoleToken: legionclaim.RoleToken("proof", issue, "tester")}
	wire, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	if _, err := bucket.Put(key, wire); err != nil {
		return err
	}
	listed, err := registry.ByIssue(ctx, issue)
	if err != nil {
		return err
	}
	for line := range bytes.SplitSeq(logs.Bytes(), []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var record map[string]json.RawMessage
		if err := json.Unmarshal(line, &record); err != nil {
			return fmt.Errorf("could not read structured warning")
		}
		if string(record["key"]) != fmt.Sprintf("%q", key) {
			continue
		}
		_, hasRoleField := record["role_token"]
		if len(listed) != 0 || string(record["session_id"]) != fmt.Sprintf("%q", session) || string(record["issue"]) != fmt.Sprintf("%q", issue) || hasRoleField {
			return fmt.Errorf("registry read or warning did not preserve the expected row identification")
		}
		fmt.Printf("Registry skipped bad row; warning identifies key=%s session_id=%s issue=%s; explicit role-token field present=%t\n", key, session, issue, hasRoleField)
		return nil
	}
	return fmt.Errorf("registry did not warn for the deliberately mis-keyed entry")
}
