package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

const (
	dispatchSubject = "notifications.dispatch.>"
	enginePrefix    = "notifications.dispatch.engine."
	tapTimeout      = 3 * time.Second
)

type engineSchemas map[string]*jsonschema.Schema

type recordedEvent struct {
	Subject      string      `json:"subject"`
	EventID      string      `json:"event_id"`
	EventSeq     json.Number `json:"event_seq"`
	Type         string      `json:"type"`
	PayloadKeys  []string    `json:"payload_keys"`
	EnvelopeKeys []string    `json:"envelope_keys,omitempty"`
	Payload      any         `json:"payload"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "engine-tap:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout io.Writer) (err error) {
	flags := flag.NewFlagSet("engine-tap", flag.ContinueOnError)
	server := flags.String("url", "", "scratch NATS server URL for the monitoring user")
	seed := flags.String("seed-file", "", "NATS user seed file, if the rig uses one")
	output := flags.String("output", "", "path to the JSON lines recording")
	check := flags.Bool("check", false, "validate envelopes on engine subjects")
	schema := flags.String("schema", "", "path to engine-events.schema.json (required with -check)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *server == "" || *output == "" || (*check && *schema == "") {
		return errors.New("usage: engine-tap -url URL [-seed-file PATH] -output PATH [-check -schema PATH]")
	}

	var schemas engineSchemas
	if *check {
		schemas, err = loadEngineSchemas(*schema)
		if err != nil {
			return fmt.Errorf("load engine schema %s: %w", *schema, err)
		}
	}
	out, err := os.OpenFile(*output, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	return subscribe(ctx, stdout, json.NewEncoder(out), *server, *seed, schemas)
}

func subscribe(ctx context.Context, stdout io.Writer, out *json.Encoder, server, seed string, schemas engineSchemas) error {
	closed := make(chan struct{})
	failed := make(chan error, 1)
	fail := func(err error) {
		select {
		case failed <- err:
		default:
		}
	}
	opts := []nats.Option{
		nats.Name("engine-tap"), nats.NoReconnect(), nats.Timeout(tapTimeout), nats.DrainTimeout(tapTimeout),
		nats.ClosedHandler(func(*nats.Conn) { close(closed) }),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { fail(err) }),
	}
	if seed != "" {
		auth, err := nats.NkeyOptionFromSeed(seed)
		if err != nil {
			return fmt.Errorf("read NATS user seed: %w", err)
		}
		opts = append(opts, auth)
	}
	conn, err := nats.Connect(server, opts...)
	if err != nil {
		return fmt.Errorf("connect to scratch NATS: %w", err)
	}
	var callbacks sync.Mutex
	stopped := false
	_, err = conn.Subscribe(dispatchSubject, func(msg *nats.Msg) {
		callbacks.Lock()
		defer callbacks.Unlock()
		if stopped {
			return
		}
		if err := recordMessage(out, schemas, msg.Subject, msg.Data); err != nil {
			stopped = true
			fail(err)
		}
	})
	if err != nil {
		conn.Close()
		return fmt.Errorf("subscribe to %s: %w", dispatchSubject, err)
	}
	defer func() {
		conn.Close()
		// Close may leave a callback running or about to start.
		callbacks.Lock()
		stopped = true
		callbacks.Unlock()
	}()
	if err := conn.FlushTimeout(tapTimeout); err != nil {
		return fmt.Errorf("flush subscription to %s: %w", dispatchSubject, err)
	}
	if err := conn.LastError(); err != nil {
		return fmt.Errorf("subscribe to %s: %w", dispatchSubject, err)
	}
	if _, err := fmt.Fprintln(stdout, "ready"); err != nil {
		return err
	}

	select {
	case err := <-failed:
		return err
	case <-closed:
		if err := conn.LastError(); err != nil {
			return fmt.Errorf("NATS connection closed: %w", err)
		}
		return errors.New("NATS connection closed")
	case <-ctx.Done():
	}
	if err := conn.Drain(); err != nil {
		return fmt.Errorf("drain NATS subscription: %w", err)
	}
	select {
	case err := <-failed:
		return err
	case <-closed:
		// A callback may have reported an error while the connection drained.
		select {
		case err := <-failed:
			return err
		default:
			return conn.LastError()
		}
	}
}

func loadEngineSchemas(path string) (engineSchemas, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	doc, err := jsonschema.UnmarshalJSON(file)
	if err != nil {
		return nil, err
	}
	root, _ := doc.(map[string]any)
	defs, _ := root["$defs"].(map[string]any)
	const location = "https://example.invalid/engine-events.schema.json"
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	if err := compiler.AddResource(location, doc); err != nil {
		return nil, err
	}
	schemas := make(engineSchemas)
	for def := range defs {
		if typ, engine := strings.CutSuffix(def, ".engine"); engine {
			schema, err := compiler.Compile(location + "#/$defs/" + def)
			if err != nil {
				return nil, err
			}
			schemas[typ] = schema
		}
	}
	if len(schemas) == 0 {
		return nil, errors.New("no engine event definitions in $defs")
	}
	return schemas, nil
}

func recordMessage(out *json.Encoder, schemas engineSchemas, subject string, data []byte) error {
	wire, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("%s: decode envelope: %w", subject, err)
	}
	outer, _ := wire.(map[string]any)
	wrapped := isTransportEnvelope(outer)
	tail, engine := strings.CutPrefix(subject, enginePrefix)
	if wrapped {
		wire = outer["payload"]
		if text, ok := wire.(string); ok {
			if inner, err := jsonschema.UnmarshalJSON(strings.NewReader(text)); err == nil {
				wire = inner
			}
		}
	}

	event, object := wire.(map[string]any)
	row := recordedEvent{Subject: subject}
	if engine && wrapped {
		row.EnvelopeKeys = sortedKeys(outer)
	}
	row.EventID, _ = event["event_id"].(string)
	if row.EventID == "" && wrapped {
		row.EventID, _ = outer["event_id"].(string)
		if row.EventID == "" {
			row.EventID, _ = outer["id"].(string)
		}
	}
	row.EventSeq, _ = event["event_seq"].(json.Number)
	if row.EventSeq == "" {
		row.EventSeq, _ = event["seq"].(json.Number)
		if row.EventSeq == "" {
			row.EventSeq = "0"
		}
	}
	row.Type, _ = event["type"].(string)
	row.Payload = event["payload"]
	if !object {
		row.Payload = wire
	}
	payload, _ := row.Payload.(map[string]any)
	row.PayloadKeys = sortedKeys(payload)

	// Write directly to the file so the rig can read every row, including the one that fails validation.
	if err := out.Encode(row); err != nil {
		return fmt.Errorf("%s: write JSONL: %w", subject, err)
	}
	if engine && schemas != nil {
		if wrapped {
			if field := firstExtraTransportField(outer, row.EnvelopeKeys); field != "" {
				return fmt.Errorf("%s: transport envelope: extra field %q", subject, field)
			}
		}
		return schemas.validate(subject, tail, wire)
	}
	return nil
}

func sortedKeys(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func firstExtraTransportField(wrapper map[string]any, keys []string) string {
	for _, key := range keys {
		switch key {
		case "event_id", "source", "source_event_id", "topic", "dedupe_key", "issued_at", "trace_id", "payload":
			continue
		}
		switch value := wrapper[key].(type) {
		case nil:
			continue
		case string:
			if value == "" {
				continue
			}
		case []any:
			if len(value) == 0 {
				continue
			}
		case map[string]any:
			if len(value) == 0 {
				continue
			}
		}
		return "/" + pointerEscaper.Replace(key)
	}
	return ""
}

func isTransportEnvelope(outer map[string]any) bool {
	// A typed envelope must be checked whole, even if its payload resembles another envelope.
	for _, key := range [...]string{"type", "event_seq", "issue_key", "project", "revision", "run_epoch", "mode", "mode_epoch", "committed_at"} {
		if _, exists := outer[key]; exists {
			return false
		}
	}
	id, _ := outer["event_id"].(string)
	topic, _ := outer["topic"].(string)
	if outer["source"] == "dispatch" && id != "" && topic != "" {
		return true
	}
	shortID, _ := outer["id"].(string)
	_, hasPayload := outer["payload"]
	return len(outer) == 2 && shortID != "" && hasPayload
}

func (schemas engineSchemas) validate(subject, tail string, wire any) error {
	// The subject decides what this consumer should receive, not the type claimed by the body.
	project, ownerAndType, _ := strings.Cut(tail, ".")
	owner, typ, _ := strings.Cut(ownerAndType, ".")
	schema := schemas[typ]
	if schema == nil {
		return fmt.Errorf("%s: no engine event definition for %q", subject, typ)
	}
	if err := schema.Validate(wire); err != nil {
		var details *jsonschema.ValidationError
		if errors.As(err, &details) {
			if field := firstExtraField(details); field != "" {
				return fmt.Errorf("%s: %s.engine: extra field %q", subject, typ, field)
			}
		}
		return fmt.Errorf("%s: %s.engine: %w", subject, typ, err)
	}
	event, _ := wire.(map[string]any)
	if event["project"] != project {
		return fmt.Errorf("%s: /project %q does not match subject project %q", subject, event["project"], project)
	}
	var issueKey any
	if owner != "project" {
		issueKey = owner
	}
	if event["issue_key"] != issueKey {
		return fmt.Errorf("%s: /issue_key %v does not match subject owner %q", subject, event["issue_key"], owner)
	}
	return nil
}

var pointerEscaper = strings.NewReplacer("~", "~0", "/", "~1")

func firstExtraField(err *jsonschema.ValidationError) string {
	var first string
	if extra, ok := err.ErrorKind.(*kind.AdditionalProperties); ok {
		var prefix strings.Builder
		for _, part := range err.InstanceLocation {
			prefix.WriteByte('/')
			prefix.WriteString(pointerEscaper.Replace(part))
		}
		prefix.WriteByte('/')
		for _, property := range extra.Properties {
			field := prefix.String() + pointerEscaper.Replace(property)
			if first == "" || field < first {
				first = field
			}
		}
	}
	_, oneOf := err.ErrorKind.(*kind.OneOf)
	_, anyOf := err.ErrorKind.(*kind.AnyOf)
	for _, cause := range err.Causes {
		if (oneOf || anyOf) && rejectsDiscriminator(cause, len(err.InstanceLocation)+1) {
			continue
		}
		if field := firstExtraField(cause); field != "" && (first == "" || field < first) {
			first = field
		}
	}
	return first
}

func rejectsDiscriminator(err *jsonschema.ValidationError, depth int) bool {
	// A request answer's other variants may flag fields that its own variant allows.
	if len(err.InstanceLocation) == depth {
		switch err.ErrorKind.(type) {
		case *kind.Const, *kind.Enum:
			return true
		}
	}
	for _, cause := range err.Causes {
		if rejectsDiscriminator(cause, depth) {
			return true
		}
	}
	return false
}
