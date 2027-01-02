// Package recipients builds the Recipients line of a write's text output from the write_recipients
// member of each answer that the command received, as the TypeScript dispatch built it.
package recipients

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/runnerlog"
)

const wholeNumberLimit = 1<<53 - 1

// Line is the Recipients line for the answers of one command's writes, in the order the command
// received them, each as the bytes the server sent. It is false when no answer held a
// write_recipients member, and the command then prints no such line.
func Line(answers ...[]byte) (string, bool) {
	known, held := true, false
	var rows []*recipient
	index := map[string]*recipient{}
	for _, answer := range answers {
		members, ok := object(answer)
		if !ok {
			known = false
			continue
		}
		raw, names := members["write_recipients"]
		if !names {
			known = false
			continue
		}
		held = true
		read, ok := audienceOf(raw)
		if !ok {
			known = false
			continue
		}
		known = known && read.known
		for _, item := range read.items {
			if item.kind == "role" {
				for _, attempt := range item.attempts {
					if !attempt.hasSession && !attempt.kept {
						known = false
						break
					}
				}
			}
			key := item.kind + ":" + item.id
			previous := index[key]
			if previous != nil && item.kind == "role" && item.state != "skipped" && item.hasSession &&
				(!previous.hasSession || previous.sessionID != item.sessionID) {
				sessionKey := "session:" + item.sessionID
				if index[sessionKey] == nil {
					added := &recipient{kind: "session", id: item.sessionID, state: item.state}
					index[sessionKey] = added
					rows = append(rows, added)
				}
			}
			if previous == nil {
				added := item
				index[key] = &added
				rows = append(rows, &added)
				continue
			}
			previous.attempts = merge(previous.attempts, item.attempts)
		}
	}
	if !held {
		return "", false
	}
	holders := map[string]*recipient{}
	for _, item := range rows {
		if item.kind != "role" || item.state == "skipped" {
			continue
		}
		if item.hasSession {
			holders[item.sessionID] = item
		}
		for _, attempt := range item.attempts {
			if attempt.hasSession {
				holders[attempt.sessionID] = item
			}
		}
	}
	for _, item := range rows {
		if item.kind != "session" {
			continue
		}
		role := holders[item.id]
		if role == nil {
			continue
		}
		role.attempts = merge(role.attempts, item.attempts)
		if role.state == "attempted" && (item.state == "routed" || item.state == "subscribed") {
			role.state = item.state
		}
	}
	var names []string
	for _, item := range rows {
		if _, folded := holders[item.id]; item.kind == "session" && folded {
			continue
		}
		names = append(names, nameOf(item))
	}
	return runnerlog.Printable(lineOf(known, names)), true
}

// Append is text with the Recipients line of the answers below it, and text alone when no answer
// held a write_recipients member. A command that prints JSON appends no line.
func Append(text string, answers ...[]byte) string {
	line, held := Line(answers...)
	if !held {
		return text
	}
	return text + "\n" + line
}

func lineOf(known bool, names []string) string {
	switch {
	case !known && len(names) == 0:
		return "Recipients: unknown."
	case !known:
		return "Recipients: unknown; known recipients: " + strings.Join(names, "; ") + "."
	case len(names) == 0:
		return "Recipients: nobody."
	default:
		return "Recipients: " + strings.Join(names, "; ") + "."
	}
}

func nameOf(item *recipient) string {
	facts := make([]string, 0, len(item.attempts)+2)
	if item.kind == "role" && item.hasSession {
		facts = append(facts, "holder session:"+item.sessionID)
	}
	if item.state == "will_keep" {
		facts = append(facts, "no holder; Envoy keeps for the next holder")
	} else {
		facts = append(facts, item.state)
	}
	for _, attempt := range item.attempts {
		fact := attempt.target + " attempt " + strconv.FormatInt(attempt.attempt, 10) + ": " + attempt.state + ", " + attempt.delivery
		if attempt.hasSession {
			fact += ", session:" + attempt.sessionID
		}
		if attempt.kept {
			fact += ", kept"
		}
		facts = append(facts, fact)
	}
	return item.kind + ":" + item.id + " (" + strings.Join(facts, ", ") + ")"
}

func merge(held, incoming []delivery) []delivery {
	merged := held
	for _, next := range incoming {
		at := -1
		for index, prior := range merged {
			if prior.hasItem == next.hasItem && prior.itemID == next.itemID &&
				prior.target == next.target && prior.attempt == next.attempt {
				at = index
				break
			}
		}
		if at < 0 {
			merged = append(merged, next)
			continue
		}
		merged[at] = next
	}
	if merged == nil {
		return []delivery{}
	}
	return merged
}

type audience struct {
	known bool
	items []recipient
}

type recipient struct {
	kind       string
	id         string
	state      string
	sessionID  string
	hasSession bool
	attempts   []delivery
}

type delivery struct {
	itemID     string
	hasItem    bool
	target     string
	sessionID  string
	hasSession bool
	state      string
	delivery   string
	kept       bool
	attempt    int64
}

func audienceOf(raw json.RawMessage) (audience, bool) {
	members, ok := object(raw)
	if !ok {
		return audience{}, false
	}
	known, ok := boolean(members["known"])
	if !ok {
		return audience{}, false
	}
	events, ok := array(members["event_ids"])
	if !ok {
		return audience{}, false
	}
	for _, event := range events {
		if _, ok := wholeNumber(event); !ok {
			return audience{}, false
		}
	}
	rows, ok := array(members["items"])
	if !ok {
		return audience{}, false
	}
	read := audience{known: known, items: make([]recipient, 0, len(rows))}
	for _, row := range rows {
		item, ok := recipientOf(row)
		if !ok {
			return audience{}, false
		}
		read.items = append(read.items, item)
	}
	return read, true
}

func recipientOf(raw json.RawMessage) (recipient, bool) {
	members, ok := object(raw)
	if !ok {
		return recipient{}, false
	}
	item := recipient{}
	for _, field := range []struct {
		name  string
		value *string
	}{{"kind", &item.kind}, {"id", &item.id}, {"state", &item.state}} {
		if *field.value, ok = text(members[field.name]); !ok {
			return recipient{}, false
		}
	}
	if item.sessionID, item.hasSession, ok = optionalText(members, "session_id"); !ok {
		return recipient{}, false
	}
	raws, held, ok := optionalArray(members, "attempts")
	if !ok {
		return recipient{}, false
	}
	if !held {
		return item, true
	}
	item.attempts = make([]delivery, 0, len(raws))
	for _, row := range raws {
		attempt, ok := deliveryOf(row)
		if !ok {
			return recipient{}, false
		}
		item.attempts = append(item.attempts, attempt)
	}
	return item, true
}

func deliveryOf(raw json.RawMessage) (delivery, bool) {
	members, ok := object(raw)
	if !ok {
		return delivery{}, false
	}
	attempt := delivery{}
	for _, field := range []struct {
		name  string
		value *string
	}{{"target", &attempt.target}, {"state", &attempt.state}, {"delivery", &attempt.delivery}} {
		if *field.value, ok = text(members[field.name]); !ok {
			return delivery{}, false
		}
	}
	if attempt.kept, ok = boolean(members["kept"]); !ok {
		return delivery{}, false
	}
	if attempt.attempt, ok = wholeNumber(members["attempt"]); !ok {
		return delivery{}, false
	}
	if attempt.itemID, attempt.hasItem, ok = optionalText(members, "item_id"); !ok {
		return delivery{}, false
	}
	if attempt.sessionID, attempt.hasSession, ok = optionalText(members, "session_id"); !ok {
		return delivery{}, false
	}
	return attempt, true
}

func object(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil || members == nil {
		return nil, false
	}
	return members, true
}

func array(raw json.RawMessage) ([]json.RawMessage, bool) {
	var rows []json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil || rows == nil {
		return nil, false
	}
	return rows, true
}

func optionalArray(members map[string]json.RawMessage, name string) ([]json.RawMessage, bool, bool) {
	raw, held := members[name]
	if !held {
		return nil, false, true
	}
	rows, ok := array(raw)
	if !ok {
		return nil, false, false
	}
	return rows, true, true
}

func text(raw json.RawMessage) (string, bool) {
	var value *string
	if err := json.Unmarshal(raw, &value); err != nil || value == nil {
		return "", false
	}
	return *value, true
}

func optionalText(members map[string]json.RawMessage, name string) (string, bool, bool) {
	raw, held := members[name]
	if !held {
		return "", false, true
	}
	value, ok := text(raw)
	if !ok {
		return "", false, false
	}
	return value, true, true
}

func boolean(raw json.RawMessage) (bool, bool) {
	var value *bool
	if err := json.Unmarshal(raw, &value); err != nil || value == nil {
		return false, false
	}
	return *value, true
}

func wholeNumber(raw json.RawMessage) (int64, bool) {
	value, err := strconv.ParseFloat(strings.TrimSpace(string(raw)), 64)
	if err != nil || math.Trunc(value) != value || math.Abs(value) > wholeNumberLimit {
		return 0, false
	}
	return int64(value), true
}
