package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics"
)

const apiOperationEvent = "api_operation"

type apiOperationSessions interface {
	operationClient(context.Context, string) (OperationClient, error)
	operationRequest(ctx context.Context, instance, method, path string, body []byte, want int) ([]byte, error)
	storeOperationEvidence(ctx context.Context, name string, body []byte) (ObjectRef, error)
}

var _ apiOperationSessions = (*workloadSessions)(nil)

func init() {
	RegisterEventMaker(apiOperationEvent, "event", makeAPIOperation)
}

func (s *workloadSessions) operationClient(ctx context.Context, instance string) (OperationClient, error) {
	return (&DriverView{w: s.work}).OperationClient(ctx, instance)
}

func (s *workloadSessions) operationRequest(ctx context.Context, instance, method, path string, body []byte, want int) ([]byte, error) {
	log, err := s.listenerLog(ctx, instance)
	if err != nil {
		return nil, err
	}
	if log.ControlAddr == "" {
		return nil, fmt.Errorf("listener %s: %w", instance, listenertest.ErrNoControl)
	}
	return apiOperationRequest(ctx, s.work.opts.HTTP, log.ControlAddr, method, path, body, want)
}

func (s *workloadSessions) storeOperationEvidence(ctx context.Context, name string, body []byte) (ObjectRef, error) {
	return s.work.oc.Recorder.Store.InsertOnce(ctx, name, octetStream, body)
}

// The context-only Control API has no raw jsapi call or raw event reader. Keep the response bytes
// here so the object cited by the comparison is the listener's report, not a reconstructed one.
func apiOperationRequest(ctx context.Context, client *http.Client, address, method, path string, body []byte, want int) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, method, "http://"+address+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := httpClientOr(client).Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return raw, err
	}
	if response.ContentLength >= 0 && int64(len(raw)) != response.ContentLength {
		return raw, fmt.Errorf("%s %s: read %d of %d bytes", method, path, len(raw), response.ContentLength)
	}
	if response.StatusCode != want {
		return raw, &listenertest.ControlError{Method: method, Path: path, Status: response.StatusCode, Want: want, Body: raw}
	}
	return raw, nil
}

func apiOperationParameters(params map[string]any) error {
	if eventString(params, "listener") == "" {
		return errors.New("api_operation names no listener")
	}
	if eventString(params, "method") != "raw_consumer_names" || eventString(params, "caller") != "stream_subjects" || eventString(params, "kind") != "api" {
		return errors.New("api_operation requires method raw_consumer_names, caller stream_subjects and kind api: one native CONSUMER.NAMES page")
	}
	return nil
}

func makeAPIOperation(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	operations := []APIOperationEvidence{}
	defer func() {
		record.Fields["api_operations"] = operations
		record, err = finishEvent(e, record, err)
	}()
	if err := apiOperationParameters(event.Params); err != nil {
		return record, err
	}
	actions, err := makerExtension[apiOperationSessions](e, event.Name, "apiOperationSessions")
	if err != nil {
		return record, err
	}
	control, err := makerExtension[MakerControl](e, event.Name, "MakerControl")
	if err != nil {
		return record, err
	}
	scrapes, err := makerExtension[MakerScrapes](e, event.Name, "MakerScrapes")
	if err != nil {
		return record, err
	}
	instance := eventString(event.Params, "listener")
	var replica ReplicaProcess
	for _, r := range e.liveReplicas() {
		if r.InstanceID == instance {
			replica = r
			break
		}
	}
	if replica.InstanceID == "" {
		return record, fmt.Errorf("api_operation: %s is no live listener generation", instance)
	}
	ctx, cancel := context.WithTimeout(ctx, e.bound())
	defer cancel()
	credentials, err := actions.operationClient(ctx, instance)
	if err != nil {
		return record, err
	}
	call := "operation-" + uuid.NewString()
	base := "api-operations/" + call + "/"
	record.Fields["listener"], record.Fields["call"] = instance, call
	record.Fields["operation_client"] = map[string]string{"nats_user": credentials.NATSUser, "inbox_prefix": credentials.InboxPrefix}
	command := func(command listenertest.APICommand, want int) ([]byte, error) {
		body, err := json.Marshal(command)
		if err != nil {
			return nil, err
		}
		return actions.operationRequest(ctx, instance, http.MethodPost, "/test/jsapi", body, want)
	}
	opened, err := command(listenertest.APICommand{Action: "open", Client: call, URL: credentials.URL, Prefix: credentials.InboxPrefix, Seed: credentials.Seed}, http.StatusOK)
	if err != nil {
		return record, err
	}
	var open struct { Opened bool `json:"opened"` }
	if err := json.Unmarshal(opened, &open); err != nil || !open.Opened {
		return record, fmt.Errorf("api_operation: the listener did not open its native client: %s", opened)
	}
	defer func() {
		closeCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), e.bound())
		defer stop()
		body, encodeErr := json.Marshal(listenertest.APICommand{Action: "stop", Client: call})
		if encodeErr != nil {
			err = errors.Join(err, encodeErr)
			return
		}
		_, closeErr := actions.operationRequest(closeCtx, instance, http.MethodPost, "/test/jsapi", body, http.StatusNoContent)
		err = errors.Join(err, closeErr)
	}()
	prior, err := control.Events(ctx, instance, 0)
	if err != nil {
		return record, err
	}
	var after uint64
	if len(prior) > 0 {
		after = prior[len(prior)-1].Seq
	}
	cut := func(index int, name string) (APICut, []byte, error) {
		started := e.now()
		scrape, err := scrapes.ScrapeListener(ctx, replica)
		ended := e.now()
		if err != nil {
			return APICut{}, nil, err
		}
		if scrape.Status != http.StatusOK || scrape.Body == "" {
			return APICut{}, nil, fmt.Errorf("api_operation: %s scrape answered %d with %d bytes", name, scrape.Status, len(scrape.Body))
		}
		body := []byte(scrape.Body)
		ref, err := actions.storeOperationEvidence(ctx, base+name+".prom", body)
		if err != nil {
			return APICut{}, nil, err
		}
		c := ReadAPICut(APICutRead{Index: index, Body: body, Response: &ref, RequestStartedAt: started, ResponseCompletedAt: &ended, HostBefore: started, HostAfter: &ended})
		record.Fields[name+"_cut"] = c
		return c, body, nil
	}
	opening, openBody, err := cut(0, "opening")
	if err != nil {
		return record, err
	}
	script := listenertest.APICommand{Action: "call", Client: call, Call: call, Method: eventString(event.Params, "method"), Timeout: e.bound().String()}
	record.Fields["command"] = script
	nativeBody, err := command(script, http.StatusOK)
	if err != nil {
		return record, err
	}
	nativeRef, err := actions.storeOperationEvidence(ctx, base+"native.json", nativeBody)
	if err != nil {
		return record, err
	}
	record.Fields["native_result"] = nativeRef
	native, err := ReadAPINativeResult(nativeBody)
	if err != nil {
		return record, err
	}
	closing, closeBody, err := cut(1, "closing")
	if err != nil {
		return record, err
	}
	rawEvents, err := actions.operationRequest(ctx, instance, http.MethodGet, "/test/events?after="+strconv.FormatUint(after, 10), nil, http.StatusOK)
	if err != nil {
		return record, err
	}
	var answer struct { Events []json.RawMessage `json:"events"` }
	if err := json.Unmarshal(rawEvents, &answer); err != nil {
		return record, err
	}
	var settled *APISettledOperation
	var settledRaw json.RawMessage
	completed, reports := false, 0
	for _, raw := range answer.Events {
		var observed listenertest.Event
		if err := json.Unmarshal(raw, &observed); err != nil {
			return record, err
		}
		if observed.Kind == listenertest.EventAPINativeCallSettled && observed.Reason == call {
			completed = true
		}
		if observed.Barrier != listenertest.BarrierAPIOperationSettled || observed.Caller != "stream_subjects" || (observed.Kind != listenertest.EventPassed && observed.Kind != listenertest.EventReached) {
			continue
		}
		reports++
		if observed.API == nil {
			return record, errors.New("api_operation: the settled event has no API report")
		}
		settled = &APISettledOperation{Caller: observed.API.Caller, Kind: observed.API.Kind, Outcome: observed.API.Outcome, Code: observed.API.Code}
		settledRaw = raw
	}
	// The wider control span encloses both cuts. More than one operation of this caller makes
	// attribution ambiguous, even if a defective counter happened to move by one.
	if !completed || reports != 1 {
		return record, fmt.Errorf("api_operation: native completion %t, %d settled stream_subjects operations; need one isolated operation", completed, reports)
	}
	ref, err := actions.storeOperationEvidence(ctx, base+"settled.json", settledRaw)
	if err != nil {
		return record, err
	}
	ev := APIOperationEvidence{Event: call, Caller: "stream_subjects", Kind: "api", Native: native, Settled: settled, SettledReport: &ref,
		Coverage: APIOperationCoverage{Kind: APICoverageOneOperation}}
	operations = append(operations, ev)
	outcome, code := native.outcome()
	before, err := apiOperationCount(opening, openBody, ev.Caller, ev.Kind, outcome, code)
	if err != nil {
		return record, err
	}
	end, err := apiOperationCount(closing, closeBody, ev.Caller, ev.Kind, outcome, code)
	if err != nil {
		return record, err
	}
	if !opening.sameLifetime(closing) || *closing.CutTimestamp <= *opening.CutTimestamp || end < before {
		return record, errors.New("api_operation: the operation counter reset, changed lifetime or has unordered cuts")
	}
	operations[0].ProgramDelta = new(end-before)
	return record, nil
}

// A faulty request bank must not erase independently measured operation outcomes. Validate the
// operation samples and lifetime/time metadata, but leave A/R/F/B validity to the API comparison.
func apiOperationCount(c APICut, body []byte, caller, kind, outcome, code string) (int64, error) {
	if len(c.Parts) != 4 || len(c.DuplicateParts) != 0 || c.LifetimeStart == nil || c.CutTimestamp == nil || c.ResponseCompletedAt == nil ||
		*c.LifetimeStart <= 0 || *c.CutTimestamp < *c.LifetimeStart || *c.CutTimestamp < apiSeconds(c.HostBefore) || *c.CutTimestamp > apiSeconds(*c.ResponseCompletedAt) {
		return 0, errors.New("api_operation: incomplete lifetime or host-clock evidence")
	}
	exposition, err := parseExposition(body)
	if err != nil {
		return 0, err
	}
	seen := map[string]bool{}
	for _, sample := range exposition.samples {
		switch sample.name {
		case metrics.LifetimeIDMetric:
			part := sample.labels["part"]
			key := sample.name + ":" + part
			if len(sample.labels) != 1 || !slices.Contains(apiParts, part) || seen[key] {
				return 0, errors.New("api_operation: invalid or duplicate lifetime identity part")
			}
			seen[key] = true
		case metrics.LifetimeStartMetric, bus.JetStreamAPICutTimestampMetric:
			if seen[sample.name] || len(sample.labels) != 0 || math.IsNaN(sample.value) || math.IsInf(sample.value, 0) {
				return 0, errors.New("api_operation: duplicate or invalid lifetime/time metadata")
			}
			seen[sample.name] = true
		case bus.JetStreamOperationOutcomesMetric:
			key := seriesName(sample.name, sample.labels)
			if seen[key] || !apiDeclaredSample(sample.name, sample.labels) || math.IsNaN(sample.value) || math.IsInf(sample.value, 0) || sample.value < 0 || sample.value >= apiExactCount || sample.value != math.Trunc(sample.value) {
				return 0, errors.New("api_operation: an operation sample has duplicate, invalid or inexact evidence")
			}
			seen[key] = true
		}
	}
	return c.OperationCount(caller, kind, outcome, code), nil
}

func apiOperationsOf(events []EventRecord) ([]APIOperationEvidence, []string) {
	var operations []APIOperationEvidence
	var problems []string
	expected := false
	for _, event := range events {
		field, present := event.Fields["api_operations"]
		if event.Name != apiOperationEvent && !present {
			continue
		}
		expected = true
		bad := func(why string) { problems = append(problems, fmt.Sprintf("%s: %s", apiOperationEvent, why)) }
		if event.Outcome != "made" {
			bad("the expected event did not complete")
		}
		data, err := json.Marshal(field)
		var entries []json.RawMessage
		if err != nil || json.Unmarshal(data, &entries) != nil || len(entries) == 0 {
			bad("api_operations holds no readable operation evidence")
			continue
		}
		if event.Name == apiOperationEvent && len(entries) != 1 {
			bad("the scripted event must hold one operation")
		}
		for _, raw := range entries {
			var ev APIOperationEvidence
			var fields map[string]json.RawMessage
			if json.Unmarshal(raw, &ev) != nil || json.Unmarshal(raw, &fields) != nil || len(fields["native"]) == 0 || bytes.Equal(fields["native"], []byte("null")) ||
				ev.Event == "" || ev.Caller == "" || ev.Kind == "" || ev.Settled == nil || ev.SettledReport == nil || ev.ProgramDelta == nil || ev.Coverage.Kind != APICoverageOneOperation {
				bad("an operation lacks its script, native result, settled report, measured delta or one-operation coverage")
				continue
			}
			var nativeFields map[string]json.RawMessage
			if json.Unmarshal(fields["native"], &nativeFields) != nil || len(nativeFields["returned_error"]) == 0 || len(nativeFields["code"]) == 0 {
				bad("the native result does not state its returned error and code")
				continue
			}
			if ev.SettledReport.Object == "" || ev.SettledReport.Bytes == 0 || !sha256Pattern.MatchString(ev.SettledReport.SHA256) || ev.SettledReport.ObjectGeneration == "" {
				bad("the settled report has no complete immutable object reference")
				continue
			}
			operations = append(operations, ev)
		}
	}
	if !expected {
		problems = append(problems, "no scripted api_operation event holds native operation evidence")
	}
	return operations, problems
}
