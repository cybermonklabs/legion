package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/natsconn"
)

const (
	intakeHandledBucket = "envoy_webhook_handled"
	intakeHandledAge    = 72 * time.Hour
	intakeHandledBytes  = 25 << 30

	intakeFillPending = 512
	intakeFillWait    = 10 * time.Minute
)

type intakeFillRecord struct {
	Records  int    `json:"records"`
	Held     uint64 `json:"held"`
	Bytes    uint64 `json:"bytes"`
	Checks   int    `json:"checks"`
	Replicas int    `json:"replicas"`
}

func madeCIRecord(head prHead, checks int, at time.Time) ([]byte, error) {
	owner, repo, _ := strings.Cut(head.Repo, "/")
	stamp, suite := at.UTC().Format(time.RFC3339), strconv.Itoa(head.Number)
	runs := make(map[string]any, checks)
	for i := range checks {
		name, id := "loadgen check "+strconv.Itoa(i), head.Number*1000+i
		runs[name] = map[string]any{"name": name, "check_run_id": id, "url": fmt.Sprintf("https://github.com/%s/runs/%d", head.Repo, id),
			"status": "completed", "conclusion": "success", "app_id": "15368", "suite_id": suite,
			"observed_at": stamp, "started_at": stamp, "completed_at": stamp}
	}
	return json.Marshal(map[string]any{
		"owner": owner, "repo": repo, "number": strconv.Itoa(head.Number), "sha": head.SHA,
		"repository_id": fmt.Sprint(webhookDraw{head: head}.repository()["id"]), "checks": runs,
		"suites": map[string]any{suite: map[string]any{"id": suite, "app_id": "15368", "status": "completed", "conclusion": "success",
			"observed_at": stamp, "completed_attempt": 1}},
		"last_event_at": at.UnixMilli(), "generation": 2 * checks, "emitted_count": 1, "settled_emitted": true, "runs_whole": true,
		"webhook": true, "webhook_at": at.UnixMilli(), "schema": 1,
	})
}

func fillCIStore(js nats.JetStreamContext, records, checks int, at time.Time) (intakeFillRecord, error) {
	filled := intakeFillRecord{Records: records, Checks: checks}
	bucket := "$KV." + bus.CIStateBucket + "."
	for n := range records {
		head := madeHead(n + 1)
		value, err := madeCIRecord(head, checks, at)
		if err != nil {
			return filled, err
		}
		owner, repo, _ := strings.Cut(head.Repo, "/")
		if _, err := js.PublishAsync(bucket+cistore.Key(owner, repo, strconv.Itoa(head.Number), head.SHA), value, nats.StallWait(intakeFillWait)); err != nil {
			return filled, fmt.Errorf("CI record %d of %d: %w", n+1, records, err)
		}
	}
	select {
	case <-js.PublishAsyncComplete():
	case <-time.After(intakeFillWait):
		return filled, fmt.Errorf("the hub confirmed the CI records not within %s: %d are open", intakeFillWait, js.PublishAsyncPending())
	}
	return filled, nil
}

func runIntakeFill(args []string, stdout io.Writer) error {
	fs := newCommandFlagSet("intake-fill", "-nats <url> -records <n> -out <file>",
		"Prepares an empty hub for the webhook intake's load: it makes the bucket "+intakeHandledBucket+", in which the listener\n"+
			"keeps the id of each delivery it handled, and fills "+bus.CIStateBucket+", which must exist and be empty, with made-up CI records of the\n"+
			"heads that loadgen webhooks -made-heads names. It writes and prints {\"records\",\"held\",\"bytes\",\"checks\",\"replicas\"}, where held\n"+
			"is the hub's own count, and ends with an error where that is not -records.")
	natsURL := fs.String("nats", "", "the hub (required)")
	records := fs.Int("records", 0, "how many CI records are written (required)")
	checks := fs.Int("checks", 55, "how many finished checks each record holds; 55 make a record of about 20 kB")
	replicas := fs.Int("replicas", 3, "the servers that hold "+intakeHandledBucket)
	handledBytes := fs.Int64("handled-max-bytes", intakeHandledBytes, "the bound of "+intakeHandledBucket+" on each server; a listener that reads the queues refuses a lower one than the default")
	out := fs.String("out", "", "where the record is written (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *natsURL == "" || *out == "":
		return errors.New("-nats and -out are required")
	case *records < 1 || *checks < 1 || *checks > 1000 || *replicas < 1 || *handledBytes < 1:
		return errors.New("-records, -checks (at most 1000), -replicas and -handled-max-bytes must be at least 1")
	}
	nc, err := nats.Connect(*natsURL, nats.Name("loadgen-intake-fill"))
	if err != nil {
		return fmt.Errorf("nats connect: %w", natsconn.ConnectionError(err))
	}
	defer nc.Close()
	var mu sync.Mutex
	var refused error
	js, err := nc.JetStream(nats.PublishAsyncMaxPending(intakeFillPending), nats.PublishAsyncErrHandler(func(_ nats.JetStream, m *nats.Msg, err error) {
		mu.Lock()
		defer mu.Unlock()
		if refused == nil {
			refused = fmt.Errorf("the hub refused %s: %w", m.Subject, err)
		}
	}))
	if err != nil {
		return err
	}
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: intakeHandledBucket, History: 1, TTL: intakeHandledAge, Storage: nats.FileStorage,
		Replicas: *replicas, MaxBytes: *handledBytes}); err != nil {
		return fmt.Errorf("make the bucket %s: %w", intakeHandledBucket, err)
	}
	before, err := js.StreamInfo("KV_" + bus.CIStateBucket)
	if err != nil {
		return fmt.Errorf("read the bucket %s: %w", bus.CIStateBucket, err)
	}
	if before.State.Msgs != 0 {
		return fmt.Errorf("the bucket %s holds %d records already, so its count would not be this fill's", bus.CIStateBucket, before.State.Msgs)
	}
	filled, err := fillCIStore(js, *records, *checks, time.Now())
	if err != nil {
		return err
	}
	mu.Lock()
	err = refused
	mu.Unlock()
	if err != nil {
		return err
	}
	after, err := js.StreamInfo("KV_" + bus.CIStateBucket)
	if err != nil {
		return fmt.Errorf("count the bucket %s: %w", bus.CIStateBucket, err)
	}
	filled.Held, filled.Bytes, filled.Replicas = after.State.Msgs, after.State.Bytes, after.Config.Replicas
	if err := writeIndentedJSON(*out, filled); err != nil {
		return err
	}
	if err := json.NewEncoder(stdout).Encode(filled); err != nil {
		return err
	}
	if filled.Held != uint64(*records) {
		return fmt.Errorf("the hub counts %d CI records, not the %d written", filled.Held, *records)
	}
	return nil
}
