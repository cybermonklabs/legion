package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type copyReader struct{ session, project string }

func copyReaderFor(subject string, forward *roleForward, project string) copyReader {
	if forward != nil {
		if forward.reachesHolder() {
			return copyReader{session: forward.holder}
		}
	} else if id, own := strings.CutPrefix(subject, contracts.AgentTopicPrefix); own {
		return copyReader{session: id}
	}
	return copyReader{project: project}
}

type copyReference struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Reader string `json:"reader"`
	Origin string `json:"origin"`
}

func (r copyReader) ref(kind, id string) copyReference {
	return copyReference{Kind: kind, ID: id, Reader: r.session, Origin: r.project}
}

type copyMask struct {
	item    contracts.Envelope
	reader  copyReader
	skip    bool
	changed bool
}

func maskChains(ctx context.Context, deps Deps, chains []*chain) error {
	type maskKey struct {
		event  *batchEvent
		reader copyReader
	}
	var masks map[maskKey]*copyMask
	var sends []*chainSend
	var copies []*copyMask
	var reads []*copyMask
	for _, chain := range chains {
		for _, send := range chain.sends {
			if !send.event.maskSubjects || send.dest.forward != nil &&
				(send.dest.forward.skip != "" || send.dest.forward.err != nil) {
				continue
			}
			reader := copyReaderFor(send.dest.subject, send.dest.forward, send.event.event.Project)
			key := maskKey{send.event, reader}
			if masks == nil {
				masks = make(map[maskKey]*copyMask)
			}
			mask := masks[key]
			if mask == nil {
				mask = &copyMask{item: send.event.item, reader: reader}
				masks[key] = mask
				reads = append(reads, mask)
			}
			sends, copies = append(sends, send), append(copies, mask)
		}
	}
	if err := maskCopies(ctx, deps, reads); err != nil {
		return err
	}
	for index, send := range sends {
		mask := copies[index]
		send.skip = mask.skip
		if mask.changed {
			send.masked = &mask.item
		}
	}
	return nil
}

func maskOneCopy(ctx context.Context, deps Deps, item contracts.Envelope, reader copyReader) (contracts.Envelope, bool, error) {
	copy := &copyMask{item: item, reader: reader}
	err := maskCopies(ctx, deps, []*copyMask{copy})
	return copy.item, copy.skip, err
}

type copyContents struct {
	Type    string          `json:"type"`
	Actor   json.RawMessage `json:"actor"`
	Payload json.RawMessage `json:"payload"`
}

type copyFields struct {
	contents copyContents
	payload  map[string]any
}

func readCopyFields(item contracts.Envelope) (copyFields, error) {
	var fields copyFields
	if err := json.Unmarshal([]byte(item.Payload), &fields.contents); err != nil {
		return fields, err
	}
	if len(fields.contents.Payload) > 0 && fields.contents.Payload[0] == '{' {
		decoder := json.NewDecoder(bytes.NewReader(fields.contents.Payload))
		decoder.UseNumber()
		if err := decoder.Decode(&fields.payload); err != nil {
			return fields, err
		}
	}
	return fields, nil
}

func maskCopies(ctx context.Context, deps Deps, copies []*copyMask) error {
	if len(copies) == 0 {
		return nil
	}
	fields := make([]copyFields, len(copies))
	var requests []copyReference
	seen := make(map[copyReference]struct{})
	for index, copy := range copies {
		read, err := readCopyFields(copy.item)
		if err != nil {
			return fmt.Errorf("read the contents of %s: %w", copy.item.EventID, err)
		}
		fields[index] = read
		read.visitReferences(func(kind, id string) {
			if id == "" || kind == "session" && id == copy.reader.session {
				return
			}
			ref := copy.reader.ref(kind, id)
			if _, found := seen[ref]; !found {
				seen[ref] = struct{}{}
				requests = append(requests, ref)
			}
		})
	}
	if len(requests) == 0 {
		return nil
	}
	encoded, err := json.Marshal(requests)
	if err != nil {
		return err
	}
	clear(seen)
	if err := deps.lanes.statement(func() error {
		rows, err := deps.Store.Pool.Query(ctx, copyReferenceSightSQL, encoded)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ref copyReference
			if err := rows.Scan(&ref.Kind, &ref.ID, &ref.Reader, &ref.Origin); err != nil {
				return err
			}
			seen[ref] = struct{}{}
		}
		return rows.Err()
	}); err != nil {
		return fmt.Errorf("read the references outbox copies can carry: %w", err)
	}
	var attempts map[messageCopyAttempt]struct{}
	for index, copy := range copies {
		fields[index].visitMessageAttempts(func(id string, attempt messageCopyAttempt) {
			if _, visible := seen[copy.reader.ref("session", id)]; visible || id == "" || id == copy.reader.session {
				return
			}
			if attempts == nil {
				attempts = make(map[messageCopyAttempt]struct{})
			}
			attempts[attempt] = struct{}{}
		})
	}
	facts, err := readMessageCopyFacts(ctx, deps, attempts)
	if err != nil {
		return err
	}
	for index, copy := range copies {
		sees := func(kind, id string) bool {
			_, visible := seen[copy.reader.ref(kind, id)]
			return id == "" || kind == "session" && id == copy.reader.session || visible
		}
		if err := fields[index].mask(copy, sees, facts); err != nil {
			return fmt.Errorf("mask the contents of %s: %w", copy.item.EventID, err)
		}
	}
	return nil
}

func (f copyFields) visitReferences(visit func(kind, id string)) {
	var actor model.Actor
	if json.Unmarshal(f.contents.Actor, &actor) == nil && actor.Kind == "session" {
		visit("session", actor.ID)
	}
	if id := f.receiptSession(); id != "" {
		visit("session", id)
	}
	if key := dependentIssueMember(f.contents.Type); key != "" {
		visit("issue", copyString(f.payload, key))
	}
	visit("session", copyString(f.payload, "suppressed_route_session_id"))
	for _, field := range [...]string{"mentions", "deliveries"} {
		list, _ := f.payload[field].([]any)
		for _, item := range list {
			values, _ := item.(map[string]any)
			visit("session", copyString(values, "session_id"))
		}
	}
	appendIssueReferences(f.payload, visit)
}

func (f copyFields) receiptSession() string {
	switch f.contents.Type {
	case "comment.delivery", "message.delivery", "message.accepted", "message.withdrawn":
		return copyString(f.payload, "session_id")
	default:
		return ""
	}
}

type messageCopyAttempt struct {
	ID      string `json:"id"`
	Attempt int64  `json:"attempt"`
}

func messageCopyKey(id string, delivery map[string]any) (messageCopyAttempt, bool) {
	message, err := uuid.Parse(id)
	if err != nil {
		return messageCopyAttempt{}, false
	}
	raw, _ := delivery["attempt"].(json.Number)
	attempt, err := raw.Int64()
	return messageCopyAttempt{message.String(), attempt}, err == nil && attempt > 0
}

func (f copyFields) visitMessageAttempts(visit func(session string, attempt messageCopyAttempt)) {
	if !strings.HasPrefix(f.contents.Type, "message.") {
		return
	}
	if f.contents.Type == "message.delivery" {
		if attempt, ok := messageCopyKey(copyString(f.payload, "message_id"), f.payload); ok {
			visit(f.receiptSession(), attempt)
		}
	}
	list, _ := f.payload["deliveries"].([]any)
	for _, item := range list {
		fields, _ := item.(map[string]any)
		if attempt, ok := messageCopyKey(copyString(f.payload, "id"), fields); ok {
			visit(copyString(fields, "session_id"), attempt)
		}
	}
}

type messageCopyFact struct {
	project       string
	private       bool
	connectedOnly bool
}

// Use the delivery's own message and attempt, not the issue topic on which its
// receipt was seen, to decide whether a send to an unknown session could queue.
const messageCopyFactsSQL = `
	select a.id, a.attempt, coalesce(p.key, ''), coalesce(p.visibility = 'private', false),
	       d.connected_only is not null or m.issue_key is null
	from jsonb_to_recordset($1::jsonb) a(id text, attempt bigint)
	join messages m on m.id = a.id::uuid
	left join message_deliveries d on d.message_id = m.id and d.attempt = a.attempt
	left join issues i on i.key = m.issue_key
	left join projects p on p.key = i.project_key`

func readMessageCopyFacts(ctx context.Context, deps Deps, attempts map[messageCopyAttempt]struct{}) (map[messageCopyAttempt]messageCopyFact, error) {
	if len(attempts) == 0 {
		return nil, nil
	}
	asked := make([]messageCopyAttempt, 0, len(attempts))
	for attempt := range attempts {
		asked = append(asked, attempt)
	}
	encoded, err := json.Marshal(asked)
	if err != nil {
		return nil, err
	}
	facts := make(map[messageCopyAttempt]messageCopyFact, len(attempts))
	err = deps.lanes.statement(func() error {
		rows, err := deps.Store.Pool.Query(ctx, messageCopyFactsSQL, encoded)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var attempt messageCopyAttempt
			var fact messageCopyFact
			if err := rows.Scan(&attempt.ID, &attempt.Attempt, &fact.project, &fact.private, &fact.connectedOnly); err != nil {
				return err
			}
			facts[attempt] = fact
		}
		return rows.Err()
	})
	return facts, err
}

func (f copyFields) mask(copy *copyMask, sees func(kind, id string) bool, facts map[messageCopyAttempt]messageCopyFact) error {
	if key := dependentIssueMember(f.contents.Type); key != "" && !sees("issue", copyString(f.payload, key)) {
		copy.skip = true
		return nil
	}
	changed := false
	if id := copyString(f.payload, "suppressed_route_session_id"); !sees("session", id) {
		delete(f.payload, "suppressed_route_session_id")
		changed = true
	}
	if id := f.receiptSession(); !sees("session", id) {
		switch f.contents.Type {
		case "message.accepted", "message.withdrawn":
			copy.skip = true
			return nil
		case "comment.delivery":
			maskCommentDelivery(f.payload, false)
		case "message.delivery":
			maskMessageDelivery(f.payload, copyString(f.payload, "target"), copyString(f.payload, "message_id"), facts)
		}
		changed = true
	}
	for _, field := range [...]string{"mentions", "deliveries"} {
		list, _ := f.payload[field].([]any)
		for _, item := range list {
			values, _ := item.(map[string]any)
			if sees("session", copyString(values, "session_id")) {
				continue
			}
			switch {
			case field == "mentions":
				values["session_id"] = nil
			case strings.HasPrefix(f.contents.Type, "message."):
				maskMessageDelivery(values, copyString(f.payload, "target"), copyString(f.payload, "id"), facts)
			default:
				maskCommentDelivery(values, true)
			}
			changed = true
		}
	}
	issue := issueCopyFields{values: f.payload, sees: sees}
	issue.maskIssueReferences()
	if len(issue.withheld) > 0 {
		if copy.reader.session == "" {
			if old, _ := f.payload["withheld"].([]any); len(old) > 0 {
				for _, field := range old {
					if name, ok := field.(string); ok {
						issue.withheld = append(issue.withheld, name)
					}
				}
			}
			slices.Sort(issue.withheld)
			f.payload["withheld"] = slices.Compact(issue.withheld)
		}
		changed = true
	}
	if changed {
		body, err := json.Marshal(f.payload)
		if err != nil {
			return err
		}
		if err := copy.replaceMember("payload", body); err != nil {
			return err
		}
	}
	var actor model.Actor
	if json.Unmarshal(f.contents.Actor, &actor) == nil && actor.Kind == "session" && !sees("session", actor.ID) {
		return copy.replaceMember("actor", []byte(`{"kind":"session","id":""}`))
	}
	return nil
}

func copyString(fields map[string]any, key string) string {
	value, _ := fields[key].(string)
	return value
}

func missingCopyTarget(target string) string {
	if route, err := model.ParseRoute(target); err == nil {
		if route.Kind == "role" {
			return "no holder for role " + route.ID
		}
		return contracts.NoLiveSession + " " + route.ID
	}
	return contracts.NoLiveSession
}

func maskCommentDelivery(fields map[string]any, embedded bool) {
	failure := missingCopyTarget(copyString(fields, "target"))
	fields["session_id"], fields["reply_id"] = nil, nil
	delete(fields, "duplicate")
	if embedded {
		fields["envelope_id"], fields["resolve_error"] = nil, failure
		if fields["state"] == "pending" {
			fields["error"] = nil
			return
		}
	}
	fields["state"], fields["error"] = "failed", failure
}

func maskMessageDelivery(fields map[string]any, target, messageID string, facts map[messageCopyAttempt]messageCopyFact) {
	route, err := model.ParseRoute(target)
	sessionTarget := err == nil && route.Kind == "session"
	fields["session_id"] = ""
	if sessionTarget {
		fields["session_id"] = route.ID
	}
	if _, exists := fields["title"]; exists {
		fields["title"] = ""
	}
	for _, key := range [...]string{"accepted_at", "accepted_as", "reply_id", "withdrawn_at"} {
		if _, exists := fields[key]; exists {
			fields[key] = nil
		}
	}
	if state := copyString(fields, "state"); state == "" || state == "pending" {
		return
	}
	attempt, _ := messageCopyKey(messageID, fields)
	fact, found := facts[attempt]
	if sessionTarget && found && !fact.connectedOnly && !fact.private {
		fields["state"] = "queued"
		delete(fields, "error")
		return
	}
	failure := missingCopyTarget(target)
	if sessionTarget && found && !fact.connectedOnly && fact.private {
		failure = fmt.Sprintf("withheld: session %s does not see project %s, so nothing was sent", route.ID, fact.project)
	}
	fields["state"], fields["error"] = "failed", failure
	delete(fields, "duplicate")
	if _, exists := fields["envelope_id"]; exists {
		fields["envelope_id"] = nil
	}
}

func (c *copyMask) replaceMember(member string, encoded []byte) error {
	decoder := json.NewDecoder(strings.NewReader(c.item.Payload))
	if _, err := decoder.Token(); err != nil {
		return err
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return err
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return err
		}
		if key == member {
			end := int(decoder.InputOffset())
			c.item.Payload = c.item.Payload[:end-len(raw)] + string(encoded) + c.item.Payload[end:]
			c.changed = true
			return nil
		}
	}
	return fmt.Errorf("event envelope contains no %s", member)
}
