package telemetrytest

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// Publish is one recorded owner event, as a case file holds it: the route its producer publishes
// it through and what that route takes.
type Publish struct {
	// Route is dispatch-outbox, listener-publish, github-webhook, github-ci, github-rate or stored.
	Route string `json:"route"`

	// dispatch-outbox: Event is the row of Dispatch's event log (model.Event's JSON) and Slug the
	// document's slug for a document's event. github-webhook and github-ci: Event is GitHub's
	// event name, a JSON string; for github-ci, an event the CI lane carries (workflow_job or
	// workflow_run, contracts.IsCILaneEvent).
	Event json.RawMessage `json:"event"`
	Slug  string          `json:"slug"`

	// listener-publish: the topic, the summary text, the payload (any JSON value, which the route
	// carries as the envelope's payload string), the dedupe key and the source, as a caller of the
	// listener's /v1/messages/publish sends them without dispatch_post. github-rate: Payload is the
	// message's payload, I3 of INFRA-3663's intake plan (section W1-I), and Source, where set, the
	// envelope's source in place of the payload's program.
	Topic     string          `json:"topic"`
	Message   string          `json:"message"`
	Payload   json.RawMessage `json:"payload"`
	DedupeKey string          `json:"dedupe_key"`
	Source    string          `json:"source"`

	// github-webhook: the delivery's GUID, GitHub's body and the mention trigger the listener
	// reads comments for. github-ci: the delivery's GUID and GitHub's workflow_job or workflow_run
	// body, which the CI lane's route stores whole (BodyBytes and Marker say otherwise).
	Delivery string          `json:"delivery"`
	Body     json.RawMessage `json:"body"`
	Trigger  string          `json:"trigger"`

	// github-ci: BodyBytes, where set, is the size GitHub's body takes as sent: the body with a key
	// no reader of the lane reads, "padding", filled to that many bytes, as a job of many steps
	// sends (CIBody). Marker, where set, is the reason the route gives for leaving the body out of
	// a delivery past the hub's max payload, as the route words it: the route then stores a marker
	// naming the delivery in place of the envelope.
	BodyBytes int    `json:"body_bytes"`
	Marker    string `json:"marker"`

	// stored: the subject and, in Body, the bytes as the stream stores them. github-rate: where
	// set, the subject the message goes on in place of the one its scope gives it
	// (notifications.envoy.github_rate.<scope>.<id>).
	Subject string `json:"subject"`

	// github-rate: where set, the message id in place of the one I3 builds from the payload.
	ID string `json:"id"`

	// Path is the case file the publish was read from (LoadCase).
	Path string `json:"-"`
}

// Messages is what one publish through p's route puts on the bus, built anew at each call, as
// its producer builds it at each publish:
//   - dispatch-outbox: the outbox's envelope on each owner subject (outbox.Envelope answers
//     both), one encoding for every subject;
//   - listener-publish: contracts.MessageEnvelope, a new event_id, source_event_id and issued_at
//     at each call, on the topic;
//   - github-webhook: each envelope of contracts.GithubEnvelopes on its own topic, with the new
//     event_id and trace id the listener mints for each request GitHub sends;
//   - github-ci: the CI lane's envelope of the delivery on its subject, contracts.GithubCIEnvelope
//     over GitHub's body as sent (CIBody), or, with Marker, contracts.GithubCIMarkerEnvelope
//     naming that body's size and the reason, as the webhook route stores a delivery past the
//     hub's max payload;
//   - github-rate: a program's GitHub API use message of one scope, as INFRA-3663's intake plan
//     (section W1-I) defines it, on the notification stream (githubRateMessage);
//   - stored: the body on the subject, as is.
func (p Publish) Messages() ([]Message, error) {
	switch p.Route {
	case "dispatch-outbox":
		var event model.Event
		if err := json.Unmarshal(p.Event, &event); err != nil {
			return nil, fmt.Errorf("dispatch-outbox: read the event: %w", err)
		}
		item, subjects, err := outbox.Envelope(event, p.Slug)
		if err != nil {
			return nil, fmt.Errorf("dispatch-outbox: %w", err)
		}
		data, err := json.Marshal(item)
		if err != nil {
			return nil, err
		}
		var messages []Message
		for _, subject := range subjects {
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
	case "github-ci":
		event, err := p.CIEvent()
		if err != nil {
			return nil, err
		}
		raw, err := p.CIBody()
		if err != nil {
			return nil, err
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			return nil, fmt.Errorf("github-ci: read the body: %w", err)
		}
		input := contracts.GithubEnvelopeInput{Event: event, Delivery: p.Delivery, Body: body, EventID: uuid.NewString(), TraceID: uuid.NewString()}
		item := contracts.GithubCIEnvelope(input, raw)
		if p.Marker != "" {
			item = contracts.GithubCIMarkerEnvelope(input, len(raw), p.Marker)
		}
		data, err := json.Marshal(item)
		if err != nil {
			return nil, err
		}
		return []Message{{Subject: item.Topic, Data: data}}, nil
	case "github-rate":
		message, err := p.githubRateMessage()
		if err != nil {
			return nil, err
		}
		return []Message{message}, nil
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
	return nil, fmt.Errorf("no route %q: want dispatch-outbox, listener-publish, github-webhook, github-ci, github-rate or stored", p.Route)
}

// CIEvent is a github-ci publish's GitHub event, one the CI lane carries.
func (p Publish) CIEvent() (string, error) {
	var event string
	if err := json.Unmarshal(p.Event, &event); err != nil {
		return "", fmt.Errorf("github-ci: read the event name: %w", err)
	}
	if !contracts.IsCILaneEvent(event) {
		return "", fmt.Errorf("github-ci: the event %q is none the CI lane carries", event)
	}
	return event, nil
}

// CIBody is a github-ci publish's body as GitHub sends it: Body compact, and, with BodyBytes, a
// last key "padding" holding a string that makes the body that many bytes.
func (p Publish) CIBody() ([]byte, error) {
	body, err := compact(p.Body)
	if err != nil {
		return nil, fmt.Errorf("github-ci: the body: %w", err)
	}
	if p.BodyBytes == 0 {
		return []byte(body), nil
	}
	const open, closing = `,"padding":"`, `"}`
	fill := p.BodyBytes - (len(body) - 1) - len(open) - len(closing)
	if !strings.HasSuffix(body, "}") || fill < 0 {
		return nil, fmt.Errorf("github-ci: a body of %d bytes is no JSON object %d bytes can hold padded", len(body), p.BodyBytes)
	}
	return []byte(body[:len(body)-1] + open + strings.Repeat("x", fill) + closing), nil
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

// Check is one assertion of a case: a SELECT legion_dispatch_reader runs once every publish is in,
// and its TabSeparated answer.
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

// SameCase reports whether the case directories a and b hold the same files: the same names, and
// each pair one file once symlinks are followed (os.SameFile). A Bazel test reads its cases from
// its runfiles, directories of symlinks to the checkout's files, so the case a person names by its
// checkout path (TELEMETRY_RIG_EVENTS) is the same case as its runfiles copy though the two paths
// differ, and a test that delivered both would deliver one case's events twice.
func SameCase(a, b string) bool {
	left, err := os.ReadDir(a)
	if err != nil || len(left) == 0 {
		return false
	}
	right, err := os.ReadDir(b)
	if err != nil || len(right) != len(left) {
		return false
	}
	for i, entry := range left {
		if right[i].Name() != entry.Name() {
			return false
		}
		l, err := os.Stat(filepath.Join(a, entry.Name()))
		if err != nil {
			return false
		}
		r, err := os.Stat(filepath.Join(b, entry.Name()))
		if err != nil || !os.SameFile(l, r) {
			return false
		}
	}
	return true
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

// Sender sends one publish of a case through a route, as that route's producer does, and answers
// what the stream holds for it. Direct builds each message with the route's own function; a test
// of a real route sends through the route itself.
type Sender func(t testing.TB, s *Store, p Publish) Sent

// Sent is what one send put on the stream: Messages, what the stream holds for the publish, read
// back from it; Stored, how many of them the send stored anew; and Duplicate, whether the route
// answered that the stream already held every one of them, so it stored none.
type Sent struct {
	Messages  []Message
	Stored    int
	Duplicate bool
}

// PublishOnce sends each publish of c once through send, in file name order, and answers what each
// send stored.
func (c Case) PublishOnce(t testing.TB, s *Store, send Sender) []Sent {
	t.Helper()
	sent := make([]Sent, 0, len(c.Publishes))
	for _, publish := range c.Publishes {
		sent = append(sent, send(t, s, publish))
	}
	return sent
}

// Check runs each check of c as legion_dispatch_reader, failing t on each answer that is not its
// want. legion_reader reads Dispatch's typed tables only through their public views, so a check of
// one of those tables needs the role that reads every table.
func (c Case) Check(t testing.TB, s *Store) {
	t.Helper()
	c.check(t, s, "")
}

// check is Check, with when naming the point of the run in each failure.
func (c Case) check(t testing.TB, s *Store, when string) {
	t.Helper()
	if when != "" {
		when = " " + when
	}
	for _, check := range c.Checks {
		if got := s.Query(t, DispatchReader, check.SQL); got != check.Want {
			t.Errorf("%s/%s answered%s:\n%s\nwant:\n%s", filepath.Base(c.Dir), check.Name, when, got, check.Want)
		}
	}
}

// TypedTable is a table of the migrations that keeps one row for each event under its owner's id:
// Owner, the id's columns; Content, where a control reads it, the columns of an event's content
// without its ids, under which two events of one content are one key; and Lane, the NATS filter
// its events arrive on.
type TypedTable struct {
	Owner, Content, Lane string
}

// TypedTables are the store's typed tables, by name.
var TypedTables = map[string]TypedTable{
	"dispatch_events":      {Owner: "event_id", Content: "type, issue_key, payload", Lane: "notifications.dispatch.>"},
	"dispatch_records":     {Owner: "event_id", Lane: "notifications.dispatch.>"},
	"legion_state_events":  {Owner: "deployment, project, state_id, run, seq", Content: "kind, issue_key, JSONExtractRaw(event, 'changes'), JSONExtractRaw(event, 'admission')", Lane: "notifications.legion.*.state"},
	"legion_worker_events": {Owner: "deployment, project, run, outbox_key, event_index", Lane: "notifications.legion.*.worker"},
	"github_deliveries":    {Owner: "fact_key", Lane: "notifications.github.>"},
	"ci_jobs":              {Owner: "repository, run_id, run_attempt, job_id", Lane: "notifications.ci.>"},
	"ci_runs":              {Owner: "repository, run_id, run_attempt", Lane: "notifications.ci.>"},
	"ci_markers":           {Owner: "repository, delivery_id", Lane: "notifications.ci.>"},
	"github_rate":          {Owner: "message_id", Lane: "notifications.envoy.github_rate.>"},
	"envoy_delivery_ends":  {Owner: "session_id, stream_id, stream_seq", Lane: "notifications.envoy.refused_message_end.>"},
}

// TableCounts are a case's counts in one typed table, over the owner ids its own messages give
// there: Owners, those ids; Final, the table's rows with them, read with FINAL; NoKeyMin, the fewest
// rows one of them is in the table's view with no key; Envelope, the rows a table keyed on the
// owner's id and the envelope's event_id would keep; and Content, the keys of TypedTable.Content,
// where the table has one.
type TableCounts struct {
	Owners, Final, NoKeyMin, Envelope, Content int
}

// CaseCounts are a case's TableCounts, for each typed table its messages reach.
type CaseCounts map[string]TableCounts

// redeliveryDeadline bounds the wait for the stream to deliver a held message again: a durable
// that waits 1 s for an acknowledgement delivers it again within seconds, so three minutes is a
// durable that does not.
const redeliveryDeadline = 3 * time.Minute

// The first delivery on a held subject delays the reader's acknowledgement
// by 2.5 s, past the durable's wait of 1 s. The redelivery is not held again.
const (
	ackWait = time.Second
	ackHold = 2500 * time.Millisecond
)

// DeliverTwice runs both second deliveries of each message of c through send, fails t on each
// assertion below, and answers the case's counts.
//
// The first way, the stream delivers again a message its reader took and did not acknowledge: one
// publish at a time, with every typed table's merges stopped and each durable that reads a subject
// of the publish held (Store.HoldAcks). Each message must reach events.bus at least twice within
// three minutes, the stream must hold exactly what the send stored, and each durable must deliver
// more than the messages it holds. Each owner id the publish gives a typed table must carry, in
// that table's rows written since the publish began, exactly the insert times of its messages'
// copies in events.bus, and at least two: a copy delivered again that reached events.bus and not
// the typed table fails here. A message the event store keeps no row of (Store.keeps), a
// recipient's copy or a copy on a per-session form, is not held and must reach events.bus not at
// all.
//
// The second way, each publish is sent again through send with no hold: the stream must store
// what the route answered, a new message or none for a duplicate, and the case's rows read with
// FINAL must not change.
//
// After each way every check of c must hold. Then, of each table the case reaches: the rows read
// with FINAL are one for each owner id; with no key, each owner id is at least two rows; and where
// the second way stored a new envelope, some table keeps more rows keyed on the envelope's
// event_id than on the owner's id.
func (c Case) DeliverTwice(t testing.TB, s *Store, send Sender) CaseCounts {
	t.Helper()
	views := s.typedViews(t)
	if s.caseMessages == nil {
		s.caseMessages = make(map[heldMessageKey]bool)
	}
	var first []Message
	for _, publish := range c.Publishes {
		first = append(first, c.redeliver(t, s, views, publish, send)...)
	}
	afterFirst := s.caseCounts(t, views, first)
	c.check(t, s, "after the stream delivered each message again")
	envelopes := map[string]bool{}
	for _, message := range first {
		envelopes[envelopeID(message)] = true
	}
	all, newEnvelope := slices.Clone(first), false
	for _, publish := range c.Publishes {
		for _, message := range c.publishAgain(t, s, views, publish, send, first, afterFirst) {
			s.caseMessages[heldMessageKey{message.Subject, string(message.Data)}] = true
			newEnvelope = newEnvelope || !envelopes[envelopeID(message)]
			all = append(all, message)
		}
	}
	c.check(t, s, "after each message was published again through its route")
	counts := s.caseCounts(t, views, all)
	name, envelopeShows := filepath.Base(c.Dir), false
	for _, table := range slices.Sorted(maps.Keys(counts)) {
		n := counts[table]
		t.Logf("%s: events.%s: %d owner ids, %d rows FINAL; with no key each owner id is at least %d rows; %d keyed on the envelope's event_id, %d on the content", name, table, n.Owners, n.Final, n.NoKeyMin, n.Envelope, n.Content)
		if n.Final != n.Owners {
			t.Errorf("%s: events.%s holds %d rows FINAL for the case's %d owner ids: a row is not one owner id", name, table, n.Final, n.Owners)
		}
		if n.NoKeyMin < 2 {
			t.Errorf("control: %s: an owner id of events.%s is %d rows of its view with no key: the case delivered it once, so its check cannot fail", name, table, n.NoKeyMin)
		}
		envelopeShows = envelopeShows || n.Envelope > n.Owners
	}
	if len(counts) == 0 {
		t.Errorf("%s: the case reaches no typed table, so its checks read nothing", name)
	}
	if newEnvelope && !envelopeShows {
		t.Errorf("control: %s: the second way stored a new envelope, and no table the case reaches keeps more rows keyed on the envelope's event_id than on the owner's id, so its check cannot tell the two apart", name)
	}
	return counts
}

// redeliver is the first way for one publish (DeliverTwice), and answers the messages of it a
// durable reads.
func (c Case) redeliver(t testing.TB, s *Store, views map[string]string, publish Publish, send Sender) []Message {
	t.Helper()
	name := c.publishName(publish)
	subjects := c.heldSubjects(t, s, publish)
	for _, table := range slices.Sorted(maps.Keys(TypedTables)) {
		s.exec(t, "SYSTEM STOP MERGES events."+table)
	}
	defer func() {
		for _, table := range slices.Sorted(maps.Keys(TypedTables)) {
			s.exec(t, "SYSTEM START MERGES events."+table)
		}
	}()
	began := s.Query(t, Admin, "SELECT now64(3, 'UTC')")
	storedBefore := s.storedOn(t, subjects)
	deliveredBefore := s.deliveredBy(t, subjects)
	release := func() {}
	if len(subjects) > 0 {
		release = s.HoldAcks(t, subjects, ackWait, ackHold)
	}
	defer release()
	sent := send(t, s, publish)
	if sent.Duplicate || sent.Stored != len(sent.Messages) {
		t.Fatalf("%s: first way: the route stored %d of the %d messages it holds for the publish (duplicate %t), want each stored anew", name, sent.Stored, len(sent.Messages), sent.Duplicate)
	}
	held := s.read(sent.Messages)
	for _, message := range held {
		requireUniqueHeld(t, s.caseMessages, message)
	}
	deadline := time.Now().Add(redeliveryDeadline)
	for _, message := range held {
		testwait.Until(t, fmt.Sprintf("%s: first way: a second copy in events.bus of the message on %s", name, message.Subject), func() (int, bool) {
			copies := s.count(t, "SELECT count() FROM events.bus WHERE "+copiesOf(message))
			if copies < 2 && time.Now().After(deadline) {
				t.Fatalf("%s: first way: events.bus holds %d copies of the message on %s %s after its publish, want 2: the stream did not deliver it again, or ClickHouse did not keep a copy it was given (the durable's deliveries and the reader's inserts below say which)\n%s", name, copies, message.Subject, redeliveryDeadline, s.readerState(t, subjects))
			}
			return copies, copies >= 2
		})
	}
	release()
	deliveredAfter := s.awaitEveryDelivery(t, name, held, subjects, deliveredBefore)
	s.Settle(t)

	storedAfter := s.storedOn(t, subjects)
	for _, subject := range subjects {
		want := uint64(onSubject(held, subject))
		if got := storedAfter[subject] - storedBefore[subject]; got != want {
			t.Errorf("%s: first way: the stream stored %d messages on %s, want the %d the publish stored: the copies in events.bus are not one message delivered again", name, got, subject, want)
		}
	}
	t.Logf("%s: first way: the stream stored %d messages on %v, the %d the publish stored", name, len(held), subjects, sent.Stored)
	for _, d := range slices.SortedFunc(maps.Keys(deliveredAfter), func(a, b durable) int { return strings.Compare(a.name, b.name) }) {
		heldOn := uint64(0)
		for _, message := range held {
			if durableOf(s, message.Subject) == d {
				heldOn++
			}
		}
		made := deliveredAfter[d] - deliveredBefore[d]
		t.Logf("%s: first way: durable %s made %d deliveries of the %d messages held on it", name, d.name, made, heldOn)
		if made <= heldOn {
			t.Errorf("%s: first way: durable %s made %d deliveries of the %d messages held on it: the stream delivered nothing again", name, d.name, made, heldOn)
		}
	}
	for _, message := range held {
		row := strings.Split(s.Query(t, Admin, "SELECT count(), arrayStringConcat(arraySort(groupArray(toString(written_at))), ', '), dateDiff('millisecond', fromUnixTimestamp64Milli(any(JSONExtractInt(body, 'issued_at')), 'UTC'), min(written_at)) FROM events.bus WHERE "+copiesOf(message)), "\t")
		if len(row) != 3 {
			t.Fatalf("%s: read the copies of the message on %s: %q", name, message.Subject, row)
		}
		t.Logf("%s: first way: the message on %s is %s copies in events.bus, inserted at %s; the first was inserted %s ms after its envelope's issued_at", name, message.Subject, row[0], row[1], row[2])
	}
	s.insertTimes(t, views, name, began, held)
	for _, message := range sent.Messages {
		if !s.keeps(message.Subject) {
			if copies := s.count(t, "SELECT count() FROM events.bus WHERE "+copiesOf(message)); copies != 0 {
				t.Errorf("%s: the message on %s, of which the event store keeps no row, is %d rows of events.bus", name, message.Subject, copies)
			}
		}
	}
	return held
}

// insertTimes fails t where an owner id the held messages give a typed table does not carry, in
// that table's rows written since began, exactly the insert times of those messages' copies in
// events.bus, or carries fewer than two.
func (s *Store) insertTimes(t testing.TB, views map[string]string, name, began string, held []Message) {
	t.Helper()
	if len(held) == 0 {
		return
	}
	hashes := bodyHashes(held)
	for _, table := range slices.Sorted(maps.Keys(TypedTables)) {
		owner := TypedTables[table].Owner
		want := s.Query(t, Admin, "SELECT owner_id, arrayStringConcat(arraySort(groupUniqArray(toString(written_at))), ', ') FROM ("+
			"SELECT c.owner_id AS owner_id, b.written_at AS written_at FROM "+
			"(SELECT DISTINCT toString(tuple("+owner+")) AS owner_id, bus_subject, body_md5 FROM ("+views[table]+") WHERE body_md5 IN ("+hashes+")) AS c "+
			"INNER JOIN (SELECT subject AS bus_subject, hex(MD5(body)) AS body_md5, written_at FROM events.bus WHERE body_md5 IN ("+hashes+")) AS b "+
			"ON c.bus_subject = b.bus_subject AND c.body_md5 = b.body_md5) GROUP BY owner_id ORDER BY owner_id")
		if want == "" {
			continue
		}
		got := s.Query(t, Admin, "SELECT toString(tuple("+owner+")) AS owner_id, arrayStringConcat(arraySort(groupUniqArray(toString(written_at))), ', ') FROM events."+table+
			" WHERE written_at >= toDateTime64('"+began+"', 3, 'UTC') AND ("+owner+") IN (SELECT "+owner+" FROM ("+views[table]+") WHERE body_md5 IN ("+hashes+"))"+
			" GROUP BY owner_id ORDER BY owner_id")
		if got != want {
			t.Errorf("%s: first way: events.%s's rows written since the publish began do not carry exactly the insert times of its copies in events.bus, so a copy the stream delivered again did not reach it.\nwant (owner id, insert times):\n%s\ngot:\n%s", name, table, want, got)
			continue
		}
		owners, fewest := 0, 0
		for line := range strings.Lines(want) {
			_, times, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
			n := len(strings.Split(times, ", "))
			if owners == 0 || n < fewest {
				fewest = n
			}
			owners++
		}
		if fewest < 2 {
			t.Errorf("%s: first way: an owner id of events.%s carries %d insert time; a message delivered again carries at least 2:\n%s", name, table, fewest, want)
			continue
		}
		t.Logf("%s: first way: events.%s: %d owner ids, each carrying exactly the insert times of its copies, at least %d", name, table, owners, fewest)
	}
}

// publishAgain is the second way for one publish (DeliverTwice), and answers the messages of it a
// durable reads.
func (c Case) publishAgain(t testing.TB, s *Store, views map[string]string, publish Publish, send Sender, first []Message, afterFirst CaseCounts) []Message {
	t.Helper()
	name := c.publishName(publish)
	subjects := c.heldSubjects(t, s, publish)
	storedBefore := s.storedOn(t, subjects)
	sent := send(t, s, publish)
	s.Settle(t)
	storedAfter := s.storedOn(t, subjects)
	want := len(sent.Messages)
	if sent.Duplicate {
		want = 0
	}
	if sent.Stored != want {
		t.Errorf("%s: second way: the route answered %d stored of the %d messages it holds for the publish, duplicate %t: a duplicate stores none, and a new publish each", name, sent.Stored, len(sent.Messages), sent.Duplicate)
	}
	held := s.read(sent.Messages)
	for _, subject := range subjects {
		wantOn := uint64(0)
		if !sent.Duplicate {
			wantOn = uint64(onSubject(held, subject))
		}
		if got := storedAfter[subject] - storedBefore[subject]; got != wantOn {
			t.Errorf("%s: second way: the stream stored %d messages on %s, want the %d the route answered", name, got, subject, wantOn)
		}
	}
	t.Logf("%s: second way: the route stored %d of %d messages (duplicate %t) on %v", name, sent.Stored, len(sent.Messages), sent.Duplicate, subjects)
	hashes := bodyHashes(first)
	for _, table := range slices.Sorted(maps.Keys(afterFirst)) {
		final := s.final(t, views, table, hashes)
		t.Logf("%s: second way: events.%s holds %d of the case's rows FINAL, %d after the first way", name, table, final, afterFirst[table].Final)
		if final != afterFirst[table].Final {
			t.Errorf("%s: second way: events.%s holds %d of the case's rows FINAL, %d after the first way: the publish made a row of its own", name, table, final, afterFirst[table].Final)
		}
	}
	return held
}

// caseCounts are the TableCounts of messages, the case's messages a durable reads.
func (s *Store) caseCounts(t testing.TB, views map[string]string, messages []Message) CaseCounts {
	t.Helper()
	counts := CaseCounts{}
	if len(messages) == 0 {
		return counts
	}
	hashes := bodyHashes(messages)
	for _, table := range slices.Sorted(maps.Keys(TypedTables)) {
		typed := TypedTables[table]
		rows := " FROM (" + views[table] + ") WHERE body_md5 IN (" + hashes + ")"
		n := TableCounts{Owners: s.count(t, "SELECT uniqExact("+typed.Owner+")"+rows)}
		if n.Owners == 0 {
			continue
		}
		n.Final = s.final(t, views, table, hashes)
		n.NoKeyMin = s.count(t, "SELECT min(c) FROM (SELECT count() AS c"+rows+" GROUP BY "+typed.Owner+")")
		n.Envelope = s.count(t, "SELECT uniqExact("+typed.Owner+", envelope_event_id)"+rows)
		if typed.Content != "" {
			n.Content = s.count(t, "SELECT uniqExact("+typed.Content+")"+rows)
		}
		counts[table] = n
	}
	return counts
}

// final is how many rows of table, read with FINAL, hold an owner id the messages of hashes give it.
func (s *Store) final(t testing.TB, views map[string]string, table, hashes string) int {
	t.Helper()
	owner := TypedTables[table].Owner
	return s.count(t, "SELECT count() FROM events."+table+" FINAL WHERE ("+owner+") IN (SELECT "+owner+" FROM ("+views[table]+") WHERE body_md5 IN ("+hashes+"))")
}

// harnessColumns are what a typed view's row holds beside the view's own columns (TypedView): the
// envelope's event_id, which no typed table keeps, and the subject and the body's MD5 of the row of
// events.bus it came from, which name one message's copies.
const harnessColumns = " JSONExtractString(body, 'event_id') AS envelope_event_id, hex(MD5(body)) AS body_md5, subject AS bus_subject,"

// viewTarget matches the table of events a materialized view inserts into, in its CREATE as
// system.tables writes it.
var viewTarget = regexp.MustCompile("^CREATE MATERIALIZED VIEW \\S+ TO `?events`?\\.`?(\\w+)`?")

// TypedView is the SELECT of typed table's view as the store runs it, with harnessColumns after
// its own SELECT keyword: the rows the view makes of events.bus, keyed on nothing, each with its
// envelope's event_id (envelope_event_id) and the subject (bus_subject) and the body's MD5 in
// ClickHouse's hex (body_md5) of the row of events.bus it came from.
func (s *Store) TypedView(t testing.TB, table string) string {
	t.Helper()
	if _, typed := TypedTables[table]; !typed {
		t.Fatalf("events.%s is no typed table", table)
	}
	return s.typedViews(t)[table]
}

// typedViews reads each typed table's view from the store, as its server runs it, and answers
// the view's SELECT with harnessColumns after its own SELECT keyword: the rows the view makes of
// events.bus, keyed on nothing. A case's counts are read from these.
func (s *Store) typedViews(t testing.TB) map[string]string {
	t.Helper()
	answer, err := s.Client(Admin).Query(t.Context(), "SELECT create_table_query, as_select FROM system.tables WHERE database = 'events' AND engine = 'MaterializedView' FORMAT JSONEachRow")
	if err != nil {
		t.Fatalf("read the store's views: %v", err)
	}
	views := map[string]string{}
	for line := range strings.Lines(answer) {
		var view struct {
			Create string `json:"create_table_query"`
			Select string `json:"as_select"`
		}
		if err := json.Unmarshal([]byte(line), &view); err != nil {
			t.Fatalf("read the store's views: %v: %s", err, line)
		}
		match := viewTarget.FindStringSubmatch(view.Create)
		if match == nil {
			continue
		}
		if _, typed := TypedTables[match[1]]; !typed {
			continue
		}
		at := topLevelSelect(view.Select)
		if at < 0 {
			t.Fatalf("the view into events.%s has no SELECT outside parentheses, strings and comments:\n%s", match[1], view.Select)
		}
		end := at + len("SELECT")
		views[match[1]] = view.Select[:end] + harnessColumns + view.Select[end:]
	}
	for table := range TypedTables {
		if views[table] == "" {
			t.Fatalf("the store holds no view into events.%s", table)
		}
	}
	return views
}

// topLevelSelect is the index of the first SELECT keyword of query at parenthesis depth 0, outside
// quotes and comments, or -1: the query's own SELECT, past a WITH clause and not one of a
// subquery.
func topLevelSelect(query string) int {
	word := func(c byte) bool {
		return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
	}
	depth := 0
	for i := 0; i < len(query); i++ {
		switch c := query[i]; {
		case strings.HasPrefix(query[i:], "--"):
			if end := strings.IndexByte(query[i:], '\n'); end >= 0 {
				i += end
			} else {
				return -1
			}
		case strings.HasPrefix(query[i:], "/*"):
			end := strings.Index(query[i+2:], "*/")
			if end < 0 {
				return -1
			}
			i += end + 3
		case c == '\'' || c == '"' || c == '`':
			for i++; i < len(query) && query[i] != c; i++ {
				if query[i] == '\\' {
					i++
				}
			}
		case c == '(':
			depth++
		case c == ')':
			depth--
		case depth == 0 && len(query) >= i+6 && strings.EqualFold(query[i:i+6], "SELECT") &&
			(i == 0 || !word(query[i-1])) && (i+6 == len(query) || !word(query[i+6])):
			return i
		}
	}
	return -1
}

// durable is a durable of the store's NATS: its stream and its name.
type durable struct{ stream, name string }

// durableOf is the durable that reads subject (testnatsstream.DurableOf), or none.
func durableOf(s *Store, subject string) durable {
	stream, name, _ := testnatsstream.DurableOf(s.Carried, subject)
	return durable{stream, name}
}

// heldSubjects are the subjects publish's route puts it on (Publish.Messages) that the event store
// keeps (Store.keeps), each once. It logs each other subject: no row comes of a message there.
func (c Case) heldSubjects(t testing.TB, s *Store, publish Publish) []string {
	t.Helper()
	planned, err := publish.Messages()
	if err != nil {
		t.Fatalf("%s: %v", c.publishName(publish), err)
	}
	var subjects []string
	for _, message := range planned {
		if !s.keeps(message.Subject) {
			t.Logf("%s: the event store keeps no row of a message on %s, so the publish there is not held", c.publishName(publish), message.Subject)
			continue
		}
		if !slices.Contains(subjects, message.Subject) {
			subjects = append(subjects, message.Subject)
		}
	}
	return subjects
}

// read are the messages the event store keeps (Store.keeps).
func (s *Store) read(messages []Message) []Message {
	var read []Message
	for _, message := range messages {
		if s.keeps(message.Subject) {
			read = append(read, message)
		}
	}
	return read
}

// keeps reports whether the event store makes a row of a message on subject: a durable reads it
// (testnatsstream.DurableOf), and it is no copy for one session, which the reader drops though
// clickhouse-notifications delivers it (contracts.UnderPerSessionFormPrefix).
func (s *Store) keeps(subject string) bool {
	_, _, read := testnatsstream.DurableOf(s.Carried, subject)
	return read && !contracts.UnderPerSessionFormPrefix(subject)
}

// storedOn is how many messages the stream that holds each subject holds on it.
func (s *Store) storedOn(t testing.TB, subjects []string) map[string]uint64 {
	t.Helper()
	stored := map[string]uint64{}
	for _, subject := range subjects {
		stream := durableOf(s, subject).stream
		info, err := s.JS.StreamInfo(stream, &nats.StreamInfoRequest{SubjectsFilter: subject})
		if err != nil {
			t.Fatalf("read %s's messages on %s: %v", stream, subject, err)
		}
		stored[subject] = info.State.Subjects[subject]
	}
	return stored
}

// deliveredBy is each durable that reads one of subjects, with its consumer sequence: every
// delivery it made, a message delivered again included.
func (s *Store) deliveredBy(t testing.TB, subjects []string) map[durable]uint64 {
	t.Helper()
	delivered := map[durable]uint64{}
	for _, subject := range subjects {
		d := durableOf(s, subject)
		if _, ok := delivered[d]; ok {
			continue
		}
		info, err := s.JS.ConsumerInfo(d.stream, d.name)
		if err != nil {
			t.Fatalf("read durable %s of %s: %v", d.name, d.stream, err)
		}
		delivered[d] = info.Delivered.Consumer
	}
	return delivered
}

// awaitEveryDelivery waits until events.bus holds a copy of held for each delivery each durable of
// subjects made since before, and the reader runs no insert, and answers the durables' consumer
// sequences then. The reader acknowledges a message once its first copy is in, so a delivery made
// again before that acknowledgement can still be in the reader when the durable holds nothing
// unacknowledged (Settle); and an insert writes events.bus before the typed views under it, so a
// copy in events.bus can still lack its typed rows while its insert runs. Either would land rows
// under a check that has begun.
func (s *Store) awaitEveryDelivery(t testing.TB, name string, held []Message, subjects []string, before map[durable]uint64) map[durable]uint64 {
	t.Helper()
	deadline := time.Now().Add(redeliveryDeadline)
	var delivered map[durable]uint64
	testwait.Until(t, name+": first way: a copy in events.bus of each delivery, and no insert the reader still runs", func() (string, bool) {
		delivered = s.deliveredBy(t, subjects)
		short := ""
		for d, after := range delivered {
			copies := uint64(0)
			for _, message := range held {
				if durableOf(s, message.Subject) == d {
					copies += uint64(s.count(t, "SELECT count() FROM events.bus WHERE "+copiesOf(message)))
				}
			}
			if copies < after-before[d] {
				short = fmt.Sprintf("durable %s made %d deliveries and events.bus holds %d copies of them", d.name, after-before[d], copies)
			}
		}
		if short == "" {
			if running := s.count(t, "SELECT count() FROM system.processes WHERE user = "+quote(Connect.User)); running > 0 {
				short = fmt.Sprintf("the reader still runs %d inserts", running)
			}
		}
		if short != "" && time.Now().After(deadline) {
			t.Fatalf("%s: first way: %s %s after the hold ended, so the copies the reader took are not all in the store\n%s", name, short, redeliveryDeadline, s.readerState(t, subjects))
		}
		return short, short == ""
	})
	return delivered
}

// readerLogTail is how many of the reader's last log lines readerState shows.
const readerLogTail = 40

// readerState says what a failed redelivery leaves to read: each durable that reads one of
// subjects, as the server holds it; the reader's last inserts, with how long each took and how it
// ended (system.query_log); and the reader's last log lines.
func (s *Store) readerState(t testing.TB, subjects []string) string {
	t.Helper()
	var state strings.Builder
	for d := range s.deliveredBy(t, subjects) {
		info, err := s.JS.ConsumerInfo(d.stream, d.name)
		if err != nil {
			t.Fatalf("read durable %s of %s: %v", d.name, d.stream, err)
		}
		fmt.Fprintf(&state, "durable %s: ack wait %s, delivered %d (stream %d), acknowledged to %d (stream %d), %d unacknowledged, %d delivered again, %d pending, %d waiting pulls\n",
			d.name, info.Config.AckWait, info.Delivered.Consumer, info.Delivered.Stream, info.AckFloor.Consumer, info.AckFloor.Stream, info.NumAckPending, info.NumRedelivered, info.NumPending, info.NumWaiting)
	}
	s.exec(t, "SYSTEM FLUSH LOGS")
	fmt.Fprintf(&state, "the reader's last inserts (start, ms, rows, blocks ClickHouse dropped as duplicates, outcome):\n%s\n", s.Query(t, Admin, "SELECT query_start_time_microseconds, query_duration_ms, written_rows, ProfileEvents['DuplicatedInsertedBlocks'], if(exception = '', 'ok', exception) FROM system.query_log WHERE user = "+quote(Connect.User)+" AND query_kind = 'Insert' AND type != 'QueryStart' ORDER BY query_start_time_microseconds DESC LIMIT 12"))
	lines := strings.Split(strings.TrimRight(s.ReaderLog(t), "\n"), "\n")
	fmt.Fprintf(&state, "the reader's last %d log lines:\n%s", min(len(lines), readerLogTail), strings.Join(lines[max(0, len(lines)-readerLogTail):], "\n"))
	return state.String()
}

// publishName names publish in a log line: its case and its file.
func (c Case) publishName(publish Publish) string {
	return filepath.Base(c.Dir) + "/" + filepath.Base(publish.Path)
}

// onSubject is how many of messages are on subject.
func onSubject(messages []Message, subject string) int {
	n := 0
	for _, message := range messages {
		if message.Subject == subject {
			n++
		}
	}
	return n
}

// copiesOf is the condition on events.bus of message's copies: the rows of its subject whose body
// is its bytes.
func copiesOf(message Message) string {
	return "subject = " + quote(message.Subject) + " AND hex(MD5(body)) = '" + bodyHash(message.Data) + "'"
}

// bodyHash is the MD5 of data as ClickHouse's hex(MD5(body)) writes it.
func bodyHash(data []byte) string {
	sum := md5.Sum(data)
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

// bodyHashes is the list of the bodies' hashes of messages, each once, for an IN clause.
func bodyHashes(messages []Message) string {
	var hashes []string
	for _, message := range messages {
		hash := "'" + bodyHash(message.Data) + "'"
		if !slices.Contains(hashes, hash) {
			hashes = append(hashes, hash)
		}
	}
	return strings.Join(hashes, ", ")
}

// envelopeID is the event_id of the envelope message holds, or "" for a message that is no
// envelope.
func envelopeID(message Message) string {
	var envelope struct {
		EventID string `json:"event_id"`
	}
	_ = json.Unmarshal(message.Data, &envelope)
	return envelope.EventID
}

// quote is text as a ClickHouse string literal.
func quote(text string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(text) + "'"
}

// count answers query, a single count, as the administrator.
func (s *Store) count(t testing.TB, query string) int {
	t.Helper()
	answer := s.Query(t, Admin, query)
	n, err := strconv.Atoi(answer)
	if err != nil {
		t.Fatalf("%s answered %q, not a count", query, answer)
	}
	return n
}

// exec runs statement as the administrator.
func (s *Store) exec(t testing.TB, statement string) {
	t.Helper()
	if err := s.Client(Admin).Exec(t.Context(), statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}
