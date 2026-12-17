package telemetrytest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

// Publish is one recorded owner event, as a case file holds it: the route its producer publishes
// it through and what that route takes.
type Publish struct {
	// Route is dispatch-outbox, listener-publish, github-webhook or stored.
	Route string `json:"route"`

	// dispatch-outbox: Event is the row of Dispatch's event log (model.Event's JSON) and Slug the
	// document's slug for a document's event. github-webhook: Event is GitHub's event name, a
	// JSON string.
	Event json.RawMessage `json:"event"`
	Slug  string          `json:"slug"`

	// listener-publish: the topic, the summary text, the payload (any JSON value, which the route
	// carries as the envelope's payload string), the dedupe key and the source, as a caller of the
	// listener's /v1/messages/publish sends them without dispatch_post.
	Topic     string          `json:"topic"`
	Message   string          `json:"message"`
	Payload   json.RawMessage `json:"payload"`
	DedupeKey string          `json:"dedupe_key"`
	Source    string          `json:"source"`

	// github-webhook: the delivery's GUID, GitHub's body and the mention trigger the listener
	// reads comments for.
	Delivery string          `json:"delivery"`
	Body     json.RawMessage `json:"body"`
	Trigger  string          `json:"trigger"`

	// stored: the subject and, in Body, the bytes as the stream stores them.
	Subject string `json:"subject"`

	// Path is the case file the publish was read from (LoadCase).
	Path string `json:"-"`
}

// Messages is what one publish through p's route puts on the bus, built anew at each call, as
// its producer builds it at each publish:
//   - dispatch-outbox: the outbox's envelope (outbox.Envelope) on each owner subject
//     (outbox.OwnerSubjects), one encoding for every subject;
//   - listener-publish: contracts.MessageEnvelope, a new event_id, source_event_id and issued_at
//     at each call, on the topic;
//   - github-webhook: each envelope of contracts.GithubEnvelopes on its own topic, with the new
//     event_id and trace id the listener mints for each request GitHub sends;
//   - stored: the body on the subject, as is.
func (p Publish) Messages() ([]Message, error) {
	switch p.Route {
	case "dispatch-outbox":
		var event model.Event
		if err := json.Unmarshal(p.Event, &event); err != nil {
			return nil, fmt.Errorf("dispatch-outbox: read the event: %w", err)
		}
		item, err := outbox.Envelope(event, p.Slug)
		if err != nil {
			return nil, fmt.Errorf("dispatch-outbox: %w", err)
		}
		data, err := json.Marshal(item)
		if err != nil {
			return nil, err
		}
		var messages []Message
		for _, subject := range outbox.OwnerSubjects(event, item) {
			messages = append(messages, Message{Subject: subject, Data: data})
		}
		return messages, nil
	case "listener-publish":
		payload, err := compact(p.Payload)
		if err != nil {
			return nil, fmt.Errorf("listener-publish: the payload: %w", err)
		}
		item := contracts.MessageEnvelope(contracts.Message{Source: p.Source, Text: p.Message, Payload: &payload}, p.Topic, p.DedupeKey)
		data, err := json.Marshal(item)
		if err != nil {
			return nil, err
		}
		return []Message{{Subject: item.Topic, Data: data}}, nil
	case "github-webhook":
		var event string
		if err := json.Unmarshal(p.Event, &event); err != nil {
			return nil, fmt.Errorf("github-webhook: read the event name: %w", err)
		}
		var body map[string]any
		if err := json.Unmarshal(p.Body, &body); err != nil {
			return nil, fmt.Errorf("github-webhook: read the body: %w", err)
		}
		items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: event, Delivery: p.Delivery, Body: body, EventID: uuid.NewString(), TraceID: uuid.NewString()}, p.Trigger)
		if len(items) == 0 {
			return nil, errors.New("github-webhook: the listener publishes this delivery nowhere")
		}
		var messages []Message
		for _, item := range items {
			data, err := json.Marshal(item)
			if err != nil {
				return nil, err
			}
			messages = append(messages, Message{Subject: item.Topic, Data: data})
		}
		return messages, nil
	case "stored":
		if p.Subject == "" || len(p.Body) == 0 {
			return nil, errors.New("stored: a subject and a body are required")
		}
		body, err := compact(p.Body)
		if err != nil {
			return nil, fmt.Errorf("stored: the body: %w", err)
		}
		return []Message{{Subject: p.Subject, Data: []byte(body)}}, nil
	}
	return nil, fmt.Errorf("no route %q: want dispatch-outbox, listener-publish, github-webhook or stored", p.Route)
}

// compact is raw with the space a case file's indentation adds taken out, as a producer encodes
// its JSON.
func compact(raw json.RawMessage) (string, error) {
	var out bytes.Buffer
	if err := json.Compact(&out, raw); err != nil {
		return "", err
	}
	return out.String(), nil
}

// Check is one assertion of a case: a SELECT the reader role runs once every publish is in, and
// its TabSeparated answer.
type Check struct {
	Name, SQL, Want string
}

// Case is a directory of recorded owner events: NN-<name>.json, one Publish each, applied in file
// name order, and <name>.sql beside <name>.want, one Check each.
type Case struct {
	Dir       string
	Publishes []Publish
	Checks    []Check
}

// LoadCase reads the case at dir. A .sql without its .want, or a .want without its .sql, refuses
// the case, as does a case with no publish or no check: such a case would pass on nothing.
func LoadCase(dir string) (Case, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return Case{}, err
	}
	loaded := Case{Dir: dir}
	var paths []string
	for _, entry := range entries {
		name := entry.Name()
		switch filepath.Ext(name) {
		case ".json":
			paths = append(paths, filepath.Join(dir, name))
		case ".sql":
			stem := strings.TrimSuffix(name, ".sql")
			query, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return Case{}, err
			}
			want, err := os.ReadFile(filepath.Join(dir, stem+".want"))
			if err != nil {
				return Case{}, fmt.Errorf("check %s has no %s.want: %w", name, stem, err)
			}
			loaded.Checks = append(loaded.Checks, Check{Name: stem, SQL: strings.TrimRight(strings.TrimSpace(string(query)), ";"), Want: strings.TrimSuffix(string(want), "\n")})
		case ".want":
			if _, err := os.Stat(filepath.Join(dir, strings.TrimSuffix(name, ".want")+".sql")); err != nil {
				return Case{}, fmt.Errorf("%s has no query beside it: %w", name, err)
			}
		}
	}
	if len(paths) == 0 || len(loaded.Checks) == 0 {
		return Case{}, fmt.Errorf("case %s holds %d publishes and %d checks; a case needs at least one of each", dir, len(paths), len(loaded.Checks))
	}
	slices.Sort(paths)
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return Case{}, err
		}
		var publish Publish
		if err := json.Unmarshal(data, &publish); err != nil {
			return Case{}, fmt.Errorf("read %s: %w", path, err)
		}
		publish.Path = path
		loaded.Publishes = append(loaded.Publishes, publish)
	}
	return loaded, nil
}

// Routes is each publish's route, in the publishes' order.
func (c Case) Routes() []string {
	routes := make([]string, 0, len(c.Publishes))
	for _, publish := range c.Publishes {
		routes = append(routes, publish.Route)
	}
	return routes
}

// Publish stores each recorded event of c three times: twice through its route, so a producer
// that builds a new envelope at each publish does, and the first publish's bytes once more as a
// message of its own, a second stored copy of one envelope. None of the three is the stream
// delivering a message again; TestOneRecord's redelivery step is (Store.HoldAcks).
func (c Case) Publish(t testing.TB, store *Store) {
	t.Helper()
	for _, publish := range c.Publishes {
		first, err := publish.Messages()
		if err != nil {
			t.Fatalf("%s: %v", publish.Path, err)
		}
		second, err := publish.Messages()
		if err != nil {
			t.Fatalf("%s: %v", publish.Path, err)
		}
		store.Publish(t, first...)
		store.Publish(t, second...)
		store.Publish(t, first...)
	}
}

// Run publishes c (Publish), waits until ClickHouse has taken every message (Store.Settle), and
// runs c's checks (Check).
func (c Case) Run(t testing.TB, store *Store) {
	t.Helper()
	c.Publish(t, store)
	store.Settle(t)
	c.Check(t, store)
}

// Check runs each check of c as the reader role, failing t on each answer that is not its want.
func (c Case) Check(t testing.TB, store *Store) {
	t.Helper()
	for _, check := range c.Checks {
		if got := store.Query(t, Reader, check.SQL); got != check.Want {
			t.Errorf("%s/%s answered:\n%s\nwant:\n%s", filepath.Base(c.Dir), check.Name, got, check.Want)
		}
	}
}
