package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/objectcausal"
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/objectfolded"
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/requestboundary"
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/callbackflow"
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/executionflow"
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/flowsemantics"
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/language"
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/objectrepeated"
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/rawparked"
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/rawpublication"
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/returnedorigins"
	"github.com/sjawhar/envoy/internal/siterecord"
)

type effects struct {
	Case     string   `json:"case"`
	Payload  any      `json:"payload,omitempty"`
	Errors   []string `json:"errors,omitempty"`
	Sent     []string `json:"sent"`
	Answered []string `json:"answered"`
	Effects  any      `json:"effects,omitempty"`
}

type objectCleanup struct {
	create string
	phase  uint8
}

const (
	cleanupCreateSent uint8 = iota
	cleanupCreateAnswered
	cleanupDeleteSent
	cleanupDeleteAnswered
)

type observations struct {
	mu             sync.Mutex
	sent, answered []string
	pendingDeletes map[string]objectCleanup
	cleanupErr     error
	changed        chan struct{}
}

func ephemeralObjectDelete(subject string) (string, bool) {
	parts := strings.Split(subject, ".")
	if len(parts) != 10 || parts[0] != "$JS" || parts[1] != "API" || parts[2] != "CONSUMER" || parts[3] != "CREATE" ||
		parts[6] != "$O" || parts[7] == "" || parts[8] != "C" || parts[4] != "OBJ_"+parts[7] ||
		len(parts[5]) != 8 || len(parts[9]) != 22 {
		return "", false
	}
	return "$JS.API.CONSUMER.DELETE." + parts[4] + "." + parts[5], true
}

func (o *observations) sentRequest(subject string, _ []byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sent = append(o.sent, subject)
	if deletion, ok := ephemeralObjectDelete(subject); ok {
		if _, exists := o.pendingDeletes[deletion]; exists {
			o.cleanupErr = fmt.Errorf("duplicate object consumer create %s", subject)
		} else {
			o.pendingDeletes[deletion] = objectCleanup{create: subject, phase: cleanupCreateSent}
		}
	} else if cleanup, ok := o.pendingDeletes[subject]; ok {
		if cleanup.phase != cleanupCreateAnswered {
			o.cleanupErr = fmt.Errorf("object consumer cleanup send %s in phase %d", subject, cleanup.phase)
		} else {
			cleanup.phase = cleanupDeleteSent
			o.pendingDeletes[subject] = cleanup
		}
	}
	select {
	case o.changed <- struct{}{}:
	default:
	}
}

func (o *observations) receivedResponse(subject string, _ []byte, _ nats.Header) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.answered = append(o.answered, subject)
	if deletion, ok := ephemeralObjectDelete(subject); ok {
		cleanup, exists := o.pendingDeletes[deletion]
		if !exists || cleanup.create != subject || cleanup.phase != cleanupCreateSent {
			o.cleanupErr = fmt.Errorf("unmatched object consumer create response %s", subject)
		} else {
			cleanup.phase = cleanupCreateAnswered
			o.pendingDeletes[deletion] = cleanup
		}
	} else if cleanup, ok := o.pendingDeletes[subject]; ok {
		if cleanup.phase != cleanupDeleteSent {
			o.cleanupErr = fmt.Errorf("object consumer cleanup response %s in phase %d", subject, cleanup.phase)
		} else {
			cleanup.phase = cleanupDeleteAnswered
			o.pendingDeletes[subject] = cleanup
		}
	}
	select {
	case o.changed <- struct{}{}:
	default:
	}
}

func (o *observations) waitForPendingDeletes(ctx context.Context) error {
	for {
		o.mu.Lock()
		err := o.cleanupErr
		done := true
		for _, cleanup := range o.pendingDeletes {
			if cleanup.phase != cleanupDeleteAnswered {
				done = false
				break
			}
		}
		o.mu.Unlock()
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		select {
		case <-o.changed:
		case <-ctx.Done():
			o.mu.Lock()
			var pending []string
			for subject, cleanup := range o.pendingDeletes {
				if cleanup.phase != cleanupDeleteAnswered {
					pending = append(pending, subject)
				}
			}
			o.mu.Unlock()
			slices.Sort(pending)
			return fmt.Errorf("waiting for object consumer cleanup %v: %w", pending, ctx.Err())
		}
	}
}
func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func setupObjects(ctx context.Context, js nats.JetStreamContext, modern jetstream.JetStream) error {
	var err error
	objectcausal.Legacy[0], err = js.ObjectStore("A")
	if err != nil {
		return err
	}
	objectcausal.Legacy[1], err = js.ObjectStore("B")
	if err != nil {
		return err
	}
	objectcausal.Modern[0], err = modern.ObjectStore(ctx, "A")
	if err != nil {
		return err
	}
	objectcausal.Modern[1], err = modern.ObjectStore(ctx, "B")
	if err != nil {
		return err
	}
	objectrepeated.Legacy = objectcausal.Legacy[0]
	objectrepeated.Modern = objectcausal.Modern[0]
	return nil
}

func boundary(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, observed *observations, name string, args []string, result *effects) error {
	requestboundary.Legacy = js
	var err error
	switch name {
	case "Named", "Literal":
		if len(args) != 1 {
			return fmt.Errorf("%s requires one boolean", name)
		}
		value, parse := strconv.ParseBool(args[0])
		if parse != nil {
			return parse
		}
		if name == "Named" {
			_, err = requestboundary.Named(value)
		} else {
			_, err = requestboundary.Literal(value)
		}
	case "Transparent":
		_, err = requestboundary.Transparent()
	case "Interface":
		_, err = requestboundary.Interface()
	case "Asserted":
		_, err = requestboundary.Asserted()
	case "NativeInterface":
		_, err = requestboundary.NativeInterface()
	case "MultiOperation":
		err = requestboundary.MultiOperation()
	case "SiblingOperations":
		err = requestboundary.SiblingOperations()
	case "RawUnhooked", "RawCallback":
		var reply *nats.Msg
		if name == "RawUnhooked" {
			reply, err = requestboundary.RawUnhooked(ctx, conn)
		} else {
			reply, err = requestboundary.RawCallback(ctx, conn)
		}
		if reply != nil {
			result.Payload = string(reply.Data)
		}
	default:
		if !strings.HasPrefix(name, "observer-") {
			return fmt.Errorf("unknown requestboundary case %q", name)
		}
		parts := strings.Split(name, "-")
		if len(parts) != 3 {
			return fmt.Errorf("invalid observer case %q", name)
		}
		entered := false
		var inner error
		reenter := func() {
			if !entered {
				entered = true
				_, inner = requestboundary.ObserverInner()
			}
		}
		traced, makeErr := bus.RecordedJetStream(conn, nats.MaxWait(5*time.Second), nats.ClientTrace{
			RequestSent: func(subject string, data []byte) {
				observed.sentRequest(subject, data)
				if subject == "$JS.API.STREAM.INFO.S" && parts[1] == "sent" {
					reenter()
				}
			},
			ResponseReceived: func(subject string, data []byte, header nats.Header) {
				observed.receivedResponse(subject, data, header)
				if subject == "$JS.API.STREAM.INFO.S" && parts[1] == "received" {
					reenter()
				}
			},
		})
		if makeErr != nil {
			return makeErr
		}
		requestboundary.Legacy = traced
		filter := ""
		if parts[1] == "sent" {
			filter = strings.Repeat("x", int(conn.MaxPayload())+1)
		}
		if parts[2] == "direct" {
			_, err = requestboundary.ObserverOuter(filter)
		} else if parts[2] == "helper" {
			_, err = requestboundary.ObserverHelperOuter(filter)
		} else {
			return fmt.Errorf("invalid observer case %q", name)
		}
		result.Errors = []string{errorText(err), errorText(inner)}
		result.Effects = map[string]bool{"entered": entered}
		return nil
	}
	result.Errors = []string{errorText(err)}
	return nil
}

func objectCase(ctx context.Context, js nats.JetStreamContext, modern jetstream.JetStream, family, name string, result *effects) error {
	var err error
	switch family + "/" + name {
	case "objectcausal/ReadLegacy":
		result.Payload, err = objectcausal.ReadLegacy()
	case "objectcausal/ReadModern":
		result.Payload, err = objectcausal.ReadModern(ctx)
	case "objectcausal/SameLegacy":
		result.Payload, err = objectcausal.SameLegacy()
	case "objectcausal/SameModern":
		result.Payload, err = objectcausal.SameModern(ctx)
	case "objectcausal/ReadHelpersLegacy":
		result.Payload, err = objectcausal.ReadHelpersLegacy()
	case "objectcausal/ReadHelpersModern":
		result.Payload, err = objectcausal.ReadHelpersModern(ctx)
	case "objectcausal/SameHelpersLegacy":
		result.Payload, err = objectcausal.SameHelpersLegacy()
	case "objectcausal/SameHelpersModern":
		result.Payload, err = objectcausal.SameHelpersModern(ctx)
	case "objectcausal/MixedStreamAPIs":
		err = objectcausal.MixedStreamAPIs(ctx, js, modern)
	case "objectcausal/MixedOperationsLegacy":
		result.Payload, err = objectcausal.MixedOperationsLegacy()
	case "objectcausal/MixedOperationsModern":
		result.Payload, err = objectcausal.MixedOperationsModern(ctx)
	case "objectcausal/MixedReadAPIs":
		result.Payload, err = objectcausal.MixedReadAPIs(ctx)
	case "objectfolded/FoldedLegacy":
		result.Payload, err = objectfolded.ReadLegacy(js)
	case "objectfolded/FoldedModern":
		result.Payload, err = objectfolded.ReadModern(ctx, modern)
	default:
		if family != "objectrepeated" {
			return fmt.Errorf("unknown object case %s/%s", family, name)
		}
		err = objectrepeated.Run(ctx, js, name)
	}
	result.Errors = []string{errorText(err)}
	return err
}

func run() error {
	url := flag.String("nats", "", "fixture hub URL")
	records := flag.String("records", "", "request evidence destination")
	flag.Parse()
	if flag.NArg() < 1 || *url == "" {
		return fmt.Errorf("usage: runner -nats URL -records FILE FAMILY/CASE [args...]")
	}
	family, name, ok := strings.Cut(flag.Arg(0), "/")
	if !ok {
		return fmt.Errorf("case requires FAMILY/CASE")
	}
	args := flag.Args()[1:]
	if family == "rawparked" {
		if len(args) != 0 {
			return fmt.Errorf("rawparked/%s takes no arguments", name)
		}
		return rawparked.Run(*url, *records, name)
	}
	if err := os.Unsetenv("ENVOY_STOREAUDIT_SITES"); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := bus.Dial("generated-runner", []string{*url}, func(string) (string, bool) { return "", false })
	if err != nil {
		return err
	}
	defer func() { siterecord.Closing(conn); conn.Close() }()
	observed := &observations{sent: []string{}, answered: []string{}, pendingDeletes: map[string]objectCleanup{}, changed: make(chan struct{}, 1)}
	js, err := bus.RecordedJetStream(conn, nats.MaxWait(5*time.Second), nats.ClientTrace{RequestSent: observed.sentRequest, ResponseReceived: observed.receivedResponse})
	if err != nil {
		return err
	}
	var modern jetstream.JetStream
	var kv bus.KeyValue
	if family == "objectcausal" || family == "objectfolded" || family == "objectrepeated" || family == "language" && name == "watched-status" {
		bucket := "causal_handles"
		if family == "language" {
			bucket = "envoy_sessions"
		}
		kv, err = bus.OpenKeyValue(ctx, conn, js, bucket)
		if err != nil {
			return err
		}
		modern = kv.Streams()
		if strings.HasPrefix(family, "object") {
			if err := setupObjects(ctx, js, modern); err != nil {
				return err
			}
		}
	}
	observed.mu.Lock()
	observed.sent, observed.answered, observed.pendingDeletes, observed.cleanupErr = []string{}, []string{}, map[string]objectCleanup{}, nil
	observed.mu.Unlock()
	if err := os.Setenv("ENVOY_STOREAUDIT_SITES", *records); err != nil {
		return err
	}
	result := effects{Case: flag.Arg(0)}
	switch family {
	case "callbackflow":
		err = callbackflow.Run(js, name, args...)
	case "executionflow":
		err = executionflow.Run(js, name, args...)
	case "returnedorigins":
		err = returnedorigins.Run(js, name, args...)
	case "flowsemantics":
		var recovered string
		recovered, err = flowsemantics.Run(js, name, args...)
		if recovered != "" {
			result.Effects = map[string]string{"recovered": recovered}
		}
	case "requestboundary":
		err = boundary(ctx, conn, js, observed, name, args, &result)
	case "objectcausal", "objectfolded", "objectrepeated":
		err = objectCase(ctx, js, modern, family, name, &result)
	case "language":
		result.Effects, err = language.Run(ctx, conn, js, kv, name, args...)
	case "raw":
		result.Effects, err = rawpublication.Run(ctx, conn, name, args...)
	default:
		err = fmt.Errorf("unknown fixture family %q", family)
	}
	if err != nil {
		return err
	}
	if (family == "objectcausal" || family == "objectfolded" || family == "objectrepeated") && !strings.Contains(name, "Modern") {
		if err := observed.waitForPendingDeletes(ctx); err != nil {
			return err
		}
	}
	siterecord.Closing(conn)
	if err := os.Unsetenv("ENVOY_STOREAUDIT_SITES"); err != nil {
		return err
	}
	observed.mu.Lock()
	result.Sent, result.Answered = observed.sent, observed.answered
	observed.mu.Unlock()
	return json.NewEncoder(os.Stdout).Encode(result)
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
