package telemetrytest

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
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

type Publish struct {
	Route string `json:"route"`

	Event json.RawMessage `json:"event"`
	Slug  string          `json:"slug"`

	Topic     string          `json:"topic"`
	Message   string          `json:"message"`
	Payload   json.RawMessage `json:"payload"`
	DedupeKey string          `json:"dedupe_key"`
	Source    string          `json:"source"`

	Delivery string          `json:"delivery"`
	Body     json.RawMessage `json:"body"`
	Trigger  string          `json:"trigger"`

	BodyBytes int    `json:"body_bytes"`
	Marker    string `json:"marker"`

	Subject string `json:"subject"`

	ID string `json:"id"`

	Path string `json:"-"`
}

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

func compact(raw json.RawMessage) (string, error) {
	var out bytes.Buffer
	if err := json.Compact(&out, raw); err != nil {
		return "", err
	}
	return out.String(), nil
}

type Check struct {
	Name, SQL, Want string
}

type Case struct {
	Dir       string
	Publishes []Publish
	Checks    []Check
}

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

type Sender func(t testing.TB, s *Store, p Publish) Sent

type Sent struct {
	Messages  []Message
	Stored    int
	Duplicate bool
}

func (c Case) PublishOnce(t testing.TB, s *Store, send Sender) []Sent {
	t.Helper()
	sent := make([]Sent, 0, len(c.Publishes))
	for _, publish := range c.Publishes {
		sent = append(sent, send(t, s, publish))
	}
	return sent
}

func (c Case) Check(t testing.TB, s *Store) {
	t.Helper()
	c.check(t, s, "")
}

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

type TypedTable struct {
	Owner, Content, Lane string
}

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

type TableCounts struct {
	Owners, Final, NoKeyMin, Envelope, Content int
}

type CaseCounts map[string]TableCounts

const (
	redeliveryDeadline = 3 * time.Minute
	ackWait            = 250 * time.Millisecond
	ackHold            = time.Second
)

func (c Case) DeliverTwice(t testing.TB, s *Store, send Sender) CaseCounts {
	t.Helper()
	send = c.planted(send)
	views := s.typedViews(t)
	if s.caseMessages == nil {
		s.caseMessages = make(map[heldMessageKey]bool)
	}
	first := c.redeliver(t, s, views, send)
	afterFirst := s.caseCounts(t, views, first)
	c.check(t, s, "after the stream delivered each message again")
	envelopes := map[string]bool{}
	for _, message := range first {
		envelopes[envelopeID(message)] = true
	}
	all, newEnvelope := slices.Clone(first), false
	for _, message := range c.publishAgain(t, s, views, send, first, afterFirst) {
		s.caseMessages[heldMessageKey{message.Subject, string(message.Data)}] = true
		newEnvelope = newEnvelope || !envelopes[envelopeID(message)]
		all = append(all, message)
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

func (c Case) redeliver(t testing.TB, s *Store, views map[string]string, send Sender) []Message {
	t.Helper()
	name := filepath.Base(c.Dir)
	subjects := c.allHeldSubjects(t, s)
	for _, table := range slices.Sorted(maps.Keys(TypedTables)) {
		s.exec(t, "SYSTEM STOP MERGES events."+table)
	}
	defer func() {
		for _, table := range slices.Sorted(maps.Keys(TypedTables)) {
			s.exec(t, "SYSTEM START MERGES events."+table)
		}
	}()
	began := s.Query(t, Admin, "SELECT now64(3, 'UTC')")
	baseline := s.deliveryBaseline(t, subjects)
	release := func() {}
	if len(subjects) > 0 {
		release = s.HoldAcks(t, subjects, ackWait, ackHold)
	}
	defer release()
	var held, unread []Message
	publishOf := map[string]int{}
	for index, publish := range c.Publishes {
		again, sent := c.deliveredAgain(t, s, publish, send, subjects)
		held = append(held, again...)
		for _, message := range again {
			publishOf[bodyHash(message.Data)] = index
		}
		for _, message := range sent {
			if _, _, ok := testnatsstream.DurableOf(s.Carried, message.Subject); !ok {
				unread = append(unread, message)
			}
		}
	}
	release()
	received := s.awaitEveryDelivery(t, name, subjects, baseline)
	s.Settle(t)
	for _, d := range slices.SortedFunc(maps.Keys(received), func(a, b durable) int { return strings.Compare(a.name, b.name) }) {
		heldOn := uint64(0)
		for _, message := range held {
			if durableOf(s, message.Subject) == d {
				heldOn++
			}
		}
		made := received[d] - baseline[d].received
		t.Logf("%s: first way: the reader received %d messages from %s for %d held messages", name, made, d.name, heldOn)
		if made < 2*heldOn {
			t.Errorf("%s: first way: the reader received %d messages from %s for %d held messages, want each at least twice", name, made, d.name, heldOn)
		}
	}
	if len(held) > 0 {
		for line := range strings.Lines(s.Query(t, Admin, "SELECT hex(MD5(body)) AS hash, subject, count(), arrayStringConcat(arraySort(groupArray(toString(written_at))), ', '), dateDiff('millisecond', fromUnixTimestamp64Milli(any(JSONExtractInt(body, 'issued_at')), 'UTC'), min(written_at)) FROM events.bus WHERE hash IN ("+bodyHashes(held)+") GROUP BY hash, subject ORDER BY min(written_at), subject")) {
			row := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
			if len(row) != 5 {
				t.Fatalf("%s: read the copies of the case's messages: %q", name, row)
			}
			t.Logf("%s: first way: the message on %s is %s copies in events.bus, inserted at %s; the first was inserted %s ms after its envelope's issued_at", c.publishName(c.Publishes[publishOf[row[0]]]), row[1], row[2], row[3], row[4])
		}
	}
	s.insertTimes(t, views, name, began, held, publishOf)
	for _, message := range unread {
		if copies := s.count(t, "SELECT count() FROM events.bus WHERE "+copiesOf(message)); copies != 0 {
			t.Errorf("%s: the message on %s, which no durable reads, is %d rows of events.bus", name, message.Subject, copies)
		}
	}
	return held
}

func (c Case) deliveredAgain(t testing.TB, s *Store, publish Publish, send Sender, subjects []string) (held, messages []Message) {
	t.Helper()
	name := c.publishName(publish)
	own := c.heldSubjects(t, s, publish)
	storedBefore := s.storedOn(t, own)
	sent := send(t, s, publish)
	if sent.Duplicate || sent.Stored != len(sent.Messages) {
		t.Fatalf("%s: first way: the route stored %d of the %d messages it holds for the publish (duplicate %t), want each stored anew", name, sent.Stored, len(sent.Messages), sent.Duplicate)
	}
	held = s.read(sent.Messages)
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
	s.Settle(t)
	storedAfter := s.storedOn(t, own)
	for _, subject := range own {
		want := uint64(onSubject(held, subject))
		if got := storedAfter[subject] - storedBefore[subject]; got != want {
			t.Errorf("%s: first way: the stream stored %d messages on %s, want the %d the publish stored: the copies in events.bus are not one message delivered again", name, got, subject, want)
		}
	}
	t.Logf("%s: first way: the stream stored %d messages on %v, the %d the publish stored", name, len(held), own, sent.Stored)
	return held, sent.Messages
}

func (s *Store) insertTimes(t testing.TB, views map[string]string, name, began string, held []Message, publishOf map[string]int) {
	t.Helper()
	if len(held) == 0 {
		return
	}
	hashes := bodyHashes(held)
	var bodies, publishes []string
	for _, hash := range slices.Sorted(maps.Keys(publishOf)) {
		bodies, publishes = append(bodies, quote(hash)), append(publishes, strconv.Itoa(publishOf[hash]))
	}
	publish := "transform(c.body_md5, [" + strings.Join(bodies, ", ") + "], [" + strings.Join(publishes, ", ") + "], -1)"
	for _, table := range slices.Sorted(maps.Keys(TypedTables)) {
		owner := TypedTables[table].Owner
		answer := s.Query(t, Admin, "SELECT owner_id, arrayStringConcat(arraySort(groupUniqArrayArray(times)), ', '), min(length(times)) FROM ("+
			"SELECT c.owner_id AS owner_id, "+publish+" AS publish, groupUniqArray(toString(b.written_at)) AS times FROM "+
			"(SELECT DISTINCT toString(tuple("+owner+")) AS owner_id, bus_subject, body_md5 FROM ("+views[table]+") WHERE body_md5 IN ("+hashes+")) AS c "+
			"INNER JOIN (SELECT subject AS bus_subject, hex(MD5(body)) AS body_md5, written_at FROM events.bus WHERE body_md5 IN ("+hashes+")) AS b "+
			"ON c.bus_subject = b.bus_subject AND c.body_md5 = b.body_md5 GROUP BY owner_id, publish) GROUP BY owner_id ORDER BY owner_id")
		if answer == "" {
			continue
		}
		var lines []string
		fewest := math.MaxInt
		for line := range strings.Lines(answer) {
			line = strings.TrimSuffix(line, "\n")
			at := strings.LastIndexByte(line, '\t')
			n, err := strconv.Atoi(line[at+1:])
			if err != nil {
				t.Fatalf("%s: read the insert times of %s's owner ids: %q", name, table, line)
			}
			lines, fewest = append(lines, line[:at]), min(fewest, n)
		}
		want := strings.Join(lines, "\n")
		got := s.Query(t, Admin, "SELECT toString(tuple("+owner+")) AS owner_id, arrayStringConcat(arraySort(groupUniqArray(toString(written_at))), ', ') FROM events."+table+
			" WHERE written_at >= toDateTime64('"+began+"', 3, 'UTC') AND ("+owner+") IN (SELECT "+owner+" FROM ("+views[table]+") WHERE body_md5 IN ("+hashes+"))"+
			" GROUP BY owner_id ORDER BY owner_id")
		if got != want {
			t.Errorf("%s: first way: events.%s's rows written since the case began do not carry exactly the insert times of its copies in events.bus, so a copy the stream delivered again did not reach it.\nwant (owner id, insert times):\n%s\ngot:\n%s", name, table, want, got)
			continue
		}
		if fewest < 2 {
			t.Errorf("%s: first way: an owner id of events.%s carries %d insert time of one publish; a message delivered again carries at least 2:\n%s", name, table, fewest, want)
			continue
		}
		t.Logf("%s: first way: events.%s: %d owner ids, each carrying exactly the insert times of its copies, at least %d of each publish", name, table, len(lines), fewest)
	}
}

func (c Case) publishAgain(t testing.TB, s *Store, views map[string]string, send Sender, first []Message, afterFirst CaseCounts) []Message {
	t.Helper()
	name := filepath.Base(c.Dir)
	subjects := c.allHeldSubjects(t, s)
	storedBefore := s.storedOn(t, subjects)
	wantOn := map[string]uint64{}
	var held []Message
	for _, publish := range c.Publishes {
		sent := send(t, s, publish)
		want := len(sent.Messages)
		if sent.Duplicate {
			want = 0
		}
		if sent.Stored != want {
			t.Errorf("%s: second way: the route answered %d stored of the %d messages it holds for the publish, duplicate %t: a duplicate stores none, and a new publish each", c.publishName(publish), sent.Stored, len(sent.Messages), sent.Duplicate)
		}
		t.Logf("%s: second way: the route stored %d of %d messages (duplicate %t)", c.publishName(publish), sent.Stored, len(sent.Messages), sent.Duplicate)
		for _, message := range s.read(sent.Messages) {
			held = append(held, message)
			if !sent.Duplicate {
				wantOn[message.Subject]++
			}
		}
	}
	s.Settle(t)
	storedAfter := s.storedOn(t, subjects)
	for _, subject := range subjects {
		if got := storedAfter[subject] - storedBefore[subject]; got != wantOn[subject] {
			t.Errorf("%s: second way: the stream stored %d messages on %s, want the %d the routes answered", name, got, subject, wantOn[subject])
		}
	}
	hashes := bodyHashes(first)
	for _, table := range slices.Sorted(maps.Keys(afterFirst)) {
		final := s.final(t, views, table, hashes)
		t.Logf("%s: second way: events.%s holds %d of the case's rows FINAL, %d after the first way", name, table, final, afterFirst[table].Final)
		if final != afterFirst[table].Final {
			t.Errorf("%s: second way: events.%s holds %d of the case's rows FINAL, %d after the first way: a publish made a row of its own", name, table, final, afterFirst[table].Final)
		}
	}
	return held
}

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

func (s *Store) final(t testing.TB, views map[string]string, table, hashes string) int {
	t.Helper()
	owner := TypedTables[table].Owner
	return s.count(t, "SELECT count() FROM events."+table+" FINAL WHERE ("+owner+") IN (SELECT "+owner+" FROM ("+views[table]+") WHERE body_md5 IN ("+hashes+"))")
}

const harnessColumns = " JSONExtractString(body, 'event_id') AS envelope_event_id, hex(MD5(body)) AS body_md5, subject AS bus_subject,"

var viewTarget = regexp.MustCompile("^CREATE MATERIALIZED VIEW \\S+ TO `?events`?\\.`?(\\w+)`?")

func (s *Store) TypedView(t testing.TB, table string) string {
	t.Helper()
	if _, typed := TypedTables[table]; !typed {
		t.Fatalf("events.%s is no typed table", table)
	}
	return s.typedViews(t)[table]
}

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

type durable struct{ stream, name string }

func durableOf(s *Store, subject string) durable {
	stream, name, _ := testnatsstream.DurableOf(s.Carried, subject)
	return durable{stream, name}
}

func (c Case) heldSubjects(t testing.TB, s *Store, publish Publish) []string {
	t.Helper()
	planned, err := publish.Messages()
	if err != nil {
		t.Fatalf("%s: %v", c.publishName(publish), err)
	}
	var subjects []string
	for _, message := range planned {
		if _, _, ok := testnatsstream.DurableOf(s.Carried, message.Subject); !ok {
			t.Logf("%s: no durable of the event store reads %s, so the publish there is not held", c.publishName(publish), message.Subject)
			continue
		}
		if !slices.Contains(subjects, message.Subject) {
			subjects = append(subjects, message.Subject)
		}
	}
	return subjects
}

func (c Case) allHeldSubjects(t testing.TB, s *Store) []string {
	t.Helper()
	var subjects []string
	for _, publish := range c.Publishes {
		for _, subject := range c.heldSubjects(t, s, publish) {
			if !slices.Contains(subjects, subject) {
				subjects = append(subjects, subject)
			}
		}
	}
	return subjects
}

func (s *Store) read(messages []Message) []Message {
	var read []Message
	for _, message := range messages {
		if _, _, ok := testnatsstream.DurableOf(s.Carried, message.Subject); ok {
			read = append(read, message)
		}
	}
	return read
}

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

type deliveryCount struct {
	received, stored uint64
}

func (s *Store) receivedBy(t testing.TB, subjects []string) map[durable]uint64 {
	t.Helper()
	deliveries := make(map[durable]uint64)
	if len(subjects) == 0 {
		return deliveries
	}
	counts := s.inputCounts(t)
	for _, subject := range subjects {
		d := durableOf(s, subject)
		label := "clickhouse_notifications"
		if d.stream == testnatsstream.CIStream {
			label = "clickhouse_ci"
		}
		count, ok := counts[label]
		if !ok {
			t.Fatalf("the reader exported no input_received counter for %s: %v", label, counts)
		}
		deliveries[d] = count
	}
	return deliveries
}

func (s *Store) streamCopies(t testing.TB, d durable) uint64 {
	t.Helper()
	return uint64(s.count(t, "SELECT count() FROM events.bus WHERE stream = "+quote(d.stream)))
}

func (s *Store) deliveryBaseline(t testing.TB, subjects []string) map[durable]deliveryCount {
	t.Helper()
	return testwait.Until(t, "the reader and bus to have a settled baseline between deliveries", func() (map[durable]deliveryCount, bool) {
		received := s.receivedBy(t, subjects)
		s.Settle(t)
		counts := make(map[durable]deliveryCount, len(received))
		for d, count := range received {
			counts[d] = deliveryCount{received: count, stored: s.streamCopies(t, d)}
		}
		return counts, maps.Equal(received, s.receivedBy(t, subjects))
	})
}

func (s *Store) awaitEveryDelivery(t testing.TB, name string, subjects []string, before map[durable]deliveryCount) map[durable]uint64 {
	t.Helper()
	deadline := time.Now().Add(redeliveryDeadline)
	var delivered map[durable]uint64
	testwait.Until(t, name+": first way: a copy in events.bus of each delivery, and no insert the reader still runs", func() (string, bool) {
		delivered = s.receivedBy(t, subjects)
		short := ""
		for d, after := range delivered {
			total := s.streamCopies(t, d)
			base := before[d]
			if after < base.received || total < base.stored {
				t.Fatalf("%s: delivery counters or bus rows went backwards for %s", name, d.name)
			}
			if copies, received := total-base.stored, after-base.received; copies < received {
				short = fmt.Sprintf("the reader received %d messages from %s and events.bus holds %d copies", received, d.name, copies)
			}
		}
		if short == "" {
			if running := s.count(t, "SELECT count() FROM system.processes WHERE user = "+quote(Connect.User)); running > 0 {
				short = fmt.Sprintf("the reader still runs %d inserts", running)
			} else if !maps.Equal(delivered, s.receivedBy(t, subjects)) {
				short = "the reader received another delivery during the check"
			}
		}
		if short != "" && time.Now().After(deadline) {
			t.Fatalf("%s: first way: %s %s after the hold ended, so the copies the reader took are not all in the store\n%s", name, short, redeliveryDeadline, s.readerState(t, subjects))
		}
		return short, short == ""
	})
	return delivered
}

func (s *Store) readerState(t testing.TB, subjects []string) string {
	t.Helper()
	var state strings.Builder
	durables := make(map[durable]bool)
	for _, subject := range subjects {
		durables[durableOf(s, subject)] = true
	}
	for d := range durables {
		info, err := s.JS.ConsumerInfo(d.stream, d.name)
		if err != nil {
			t.Fatalf("read durable %s of %s: %v", d.name, d.stream, err)
		}
		fmt.Fprintf(&state, "durable %s: ack wait %s, delivered %d (stream %d), acknowledged to %d (stream %d), %d unacknowledged, %d delivered again, %d pending, %d waiting pulls\n",
			d.name, info.Config.AckWait, info.Delivered.Consumer, info.Delivered.Stream, info.AckFloor.Consumer, info.AckFloor.Stream, info.NumAckPending, info.NumRedelivered, info.NumPending, info.NumWaiting)
	}
	s.exec(t, "SYSTEM FLUSH LOGS")
	fmt.Fprintf(&state, "the reader's last inserts (start, ms, rows, blocks ClickHouse dropped as duplicates, outcome):\n%s\n", s.Query(t, Admin, "SELECT query_start_time_microseconds, query_duration_ms, written_rows, ProfileEvents['DuplicatedInsertedBlocks'], if(exception = '', 'ok', exception) FROM system.query_log WHERE user = "+quote(Connect.User)+" AND query_kind = 'Insert' AND type != 'QueryStart' ORDER BY query_start_time_microseconds DESC LIMIT 12"))
	state.WriteString(s.readerLogSummary(t))
	return state.String()
}

func (c Case) publishName(publish Publish) string {
	return filepath.Base(c.Dir) + "/" + filepath.Base(publish.Path)
}

func onSubject(messages []Message, subject string) int {
	n := 0
	for _, message := range messages {
		if message.Subject == subject {
			n++
		}
	}
	return n
}

func copiesOf(message Message) string {
	return "subject = " + quote(message.Subject) + " AND hex(MD5(body)) = '" + bodyHash(message.Data) + "'"
}

func bodyHash(data []byte) string {
	sum := md5.Sum(data)
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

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

func envelopeID(message Message) string {
	var envelope struct {
		EventID string `json:"event_id"`
	}
	_ = json.Unmarshal(message.Data, &envelope)
	return envelope.EventID
}

func quote(text string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(text) + "'"
}

func (s *Store) count(t testing.TB, query string) int {
	t.Helper()
	answer := s.Query(t, Admin, query)
	n, err := strconv.Atoi(answer)
	if err != nil {
		t.Fatalf("%s answered %q, not a count", query, answer)
	}
	return n
}

func (s *Store) exec(t testing.TB, statement string) {
	t.Helper()
	if err := s.Client(Admin).Exec(t.Context(), statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func (c Case) planted(send Sender) Sender {
	sends := 0
	return func(t testing.TB, s *Store, p Publish) Sent {
		t.Helper()
		sends++
		switch fmt.Sprintf("%s %d", filepath.Base(c.Dir), sends) {
		case "ci-run 1":
			subject := c.plantedSubject(t, s, p)
			plantBackOff(t, s, subject, time.Minute, time.Minute)
			sent := send(t, s, p)
			for _, message := range s.read(sent.Messages) {
				testwait.Until(t, "PLANTED: the one delivered copy", func() (int, bool) {
					copies := s.count(t, "SELECT count() FROM events.bus WHERE "+copiesOf(message))
					return copies, copies == 1
				})
				s.exec(t, "INSERT INTO events.bus_in (stream, subject, body) SELECT stream, subject, body FROM events.bus WHERE "+copiesOf(message)+" LIMIT 1")
			}
			t.Logf("PLANTED %s: delivered once, inserted twice", c.publishName(p))
			return sent
		case "ci-run 2":
			plantBackOff(t, s, c.plantedSubject(t, s, p), ackWait, ackWait, time.Minute)
			t.Logf("PLANTED %s: delivered three times", c.publishName(p))
			return send(t, s, p)
		case "ci-run 3":
			plantBackOff(t, s, c.plantedSubject(t, s, p), ackWait, time.Minute)
		case "dispatch-record 5":
			sent := send(t, s, p)
			for _, message := range s.read(sent.Messages) {
				if _, err := s.JS.Publish(message.Subject, message.Data); err != nil {
					t.Fatalf("PLANTED: store the message again: %v", err)
				}
			}
			t.Logf("PLANTED %s: stored twice", c.publishName(p))
			return sent
		case "dispatch-record 6":
			messages, err := p.Messages()
			if err != nil {
				t.Fatalf("PLANTED: %v", err)
			}
			t.Logf("PLANTED %s: answered as stored, and not stored", c.publishName(p))
			return Sent{Messages: messages, Stored: len(messages)}
		}
		return send(t, s, p)
	}
}

func (c Case) plantedSubject(t testing.TB, s *Store, p Publish) string {
	t.Helper()
	messages, err := p.Messages()
	if err != nil {
		t.Fatalf("PLANTED: %v", err)
	}
	return s.read(messages)[0].Subject
}

func plantBackOff(t testing.TB, s *Store, subject string, waits ...time.Duration) {
	t.Helper()
	d := durableOf(s, subject)
	info, err := s.JS.ConsumerInfo(d.stream, d.name)
	if err != nil {
		t.Fatalf("PLANTED: read %s: %v", d.name, err)
	}
	info.Config.BackOff = waits
	if _, err := s.JS.UpdateConsumer(d.stream, &info.Config); err != nil {
		t.Fatalf("PLANTED: change %s: %v", d.name, err)
	}
}
