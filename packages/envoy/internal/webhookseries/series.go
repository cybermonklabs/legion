// Package webhookseries is the webhook deliveries series of every program that serves a public
// webhook route, the listener's webhook routes (internal/webhook) and the webhook intake receiver
// (internal/intake/receiver), as docs/architecture.md's "Webhook deliveries" names it:
// envoy_webhook_deliveries_total and envoy_webhook_body_bytes with its maximum gauge, their
// shared label table, the forms of their client-chosen labels, and the action list their action
// label reads. Each program gives its own result list.
package webhookseries

import (
	"encoding/json"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The series' names.
const (
	DeliveriesMetric = "envoy_webhook_deliveries_total"
	BodyBytesMetric  = "envoy_webhook_body_bytes"
)

// The `route` values: the route that took a delivery.
const (
	RouteGitHub = "github"
	RouteSlack  = "slack"
)

// None is the `action` of a delivery that carries no action, and the `action` and `hook` of a
// Slack delivery.
const None = "none"

// bodyBytesBuckets are the bounds of envoy_webhook_body_bytes, in bytes: from a Slack event's
// kilobyte to 16 MiB, every fourfold, under GitHub's 25 MB cap.
var bodyBytesBuckets = []float64{1 << 10, 4 << 10, 16 << 10, 64 << 10, 256 << 10, 1 << 20, 4 << 20, 16 << 20}

const tupleLimit = 64

// Deliveries is the series one program counts its verified webhook deliveries in.
type Deliveries struct {
	deliveries *metrics.WholeCounter
	bodyBytes  *metrics.WholeHistogram
	labels     *metrics.LabelBound
}

// NewDeliveries registers on met envoy_webhook_deliveries_total, whose route, event and hook are
// kept whole, event and hook within their forms and the table of 64 combinations, and whose
// action takes its values from the action list (deliveryLists) and its result from results, the
// program's own list; and the body-size histogram envoy_webhook_body_bytes by route, with its
// maximum gauge on the real clock.
func NewDeliveries(met *metrics.Registry, results ...string) *Deliveries {
	labels := met.LabelBound(tupleLimit,
		metrics.BoundLabel{Name: "route", Fixed: true},
		metrics.BoundLabel{Name: "event", Form: eventValue},
		metrics.BoundLabel{Name: "hook", Form: hookID})
	// GitHub headers cannot consume the slots needed by Slack's signed, code-selected kinds.
	labels.Admit(DeliveriesMetric, RouteSlack, "message", None)
	labels.Admit(DeliveriesMetric, RouteSlack, "mention", None)
	return &Deliveries{
		deliveries: met.NewWholeCounter(DeliveriesMetric,
			"Webhook deliveries whose signature verified, counted once each, by route, event, action, hook and what the program did with them",
			metrics.WholeLabels{
				Whole: []string{"route", "event", "hook"},
				Fixed: []metrics.Label{
					{Name: "action", Values: append(listedActions(), None)},
					{Name: "result", Values: slices.Clone(results)},
				},
				Lists: deliveryLists,
			}),
		bodyBytes: met.NewWholeHistogramWithMax(BodyBytesMetric,
			"The body size, in bytes, of each webhook delivery envoy_webhook_deliveries_total counts, by route",
			bodyBytesBuckets, nil, metrics.WholeLabels{Whole: []string{"route"}}),
		labels: labels,
	}
}

// Count counts one delivery of route, event and hook whose signature verified, with action and
// result, and observes its body's size.
func (d *Deliveries) Count(route, event, action, hook, result string, size int) {
	labels := d.labels.Admit(DeliveriesMetric, route, event, hook)
	d.deliveries.Inc(labels[0], labels[1], labels[2], action, result)
	d.bodyBytes.Observe(float64(size), route)
}

func eventValue(event string) bool {
	if len(event) > 64 {
		return false
	}
	for i := range len(event) {
		if event[i] != '_' && (event[i] < 'a' || event[i] > 'z') && (event[i] < '0' || event[i] > '9') {
			return false
		}
	}
	return event != ""
}

func hookID(hook string) bool {
	if hook == None {
		return true
	}
	if len(hook) > 20 {
		return false
	}
	for i := range len(hook) {
		if hook[i] < '0' || hook[i] > '9' {
			return false
		}
	}
	return true
}

// deliveryLists is the action and result values a tuple of envoy_webhook_deliveries_total's whole
// values serves: a GitHub event's own actions from the action list and none, and none alone for a
// Slack delivery or an event outside the list, each with every result (and other, which every list
// gains). So a tuple serves only the actions its event can take, not every event's. No listed event
// is named other, so a tuple whose event counts as other serves none and other alone, and an
// action that its delivery's own event names counts as other there.
func deliveryLists(whole []string) [][]string {
	route, event := whole[0], whole[1]
	if route != RouteGitHub {
		return [][]string{{None}, nil}
	}
	return [][]string{append(slices.Clone(eventActions[event]), None), nil}
}

// ActionOf is the `action` of a verified GitHub delivery of event whose payload is payload: none
// for a payload with no action, as an event whose schema names none (push, status, ping) carries
// none; the action itself when the action list holds it for event; and other for any other, an
// event outside the list included.
func ActionOf(event string, payload map[string]any) string {
	action, _ := payload["action"].(string)
	return actionLabel(event, action)
}

// actionLabel is the `action` of a delivery of event whose payload's action is action, empty for
// none (ActionOf).
func actionLabel(event, action string) string {
	switch {
	case action == "":
		return None
	case slices.Contains(eventActions[event], action):
		return action
	}
	return metrics.Other
}

// BodyAction is the `action` of a verified GitHub delivery of event whose body is body: the
// first top-level member named action when it is a string, through the action list as ActionOf
// reads it, and none for a body that has no such member or that the scan cannot read up to it.
// The scan reads body in place, skips each member before it without decoding it, and stops there,
// so it allocates the action's value alone and reads nothing of the body after it.
func BodyAction(event string, body []byte) string {
	action, _ := stringMember(body, "action")
	return actionLabel(event, action)
}

// SlackKind is the `event` of a verified Slack delivery whose body is body, by the rule the
// listener reads it with (contracts.SlackKind), from the one value that rule reads, the event's
// type, found by the scan BodyAction uses: the first top-level member named event when it is an
// object, and the first member named type within it when that is a string.
func SlackKind(body []byte) string {
	var kind string
	if event, ok := member(body, "event"); ok {
		kind, _ = stringMember(event, "type")
	}
	return contracts.SlackKind(map[string]any{"event": map[string]any{"type": kind}})
}

// member is the value, as written, of the first member named name of the JSON object that value
// holds, and false where value holds no object, the object has no such member, or the scan finds
// a member before it it cannot read.
func member(value []byte, name string) ([]byte, bool) {
	i := skipSpace(value, 0)
	if i >= len(value) || value[i] != '{' {
		return nil, false
	}
	for i = skipSpace(value, i+1); i < len(value) && value[i] == '"'; {
		keyEnd, ok := stringEnd(value, i)
		if !ok {
			return nil, false
		}
		colon := skipSpace(value, keyEnd)
		if colon >= len(value) || value[colon] != ':' {
			return nil, false
		}
		start := skipSpace(value, colon+1)
		end, ok := valueEnd(value, start)
		if !ok {
			return nil, false
		}
		if keyIs(value[i+1:keyEnd-1], name) {
			return value[start:end], true
		}
		if i = skipSpace(value, end); i >= len(value) || value[i] != ',' {
			return nil, false
		}
		i = skipSpace(value, i+1)
	}
	return nil, false
}

// stringMember is the first member named name of the JSON object value when it is a string,
// decoded, and false otherwise (member).
func stringMember(value []byte, name string) (string, bool) {
	raw, ok := member(value, name)
	if !ok || raw[0] != '"' {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

// keyIs reports whether key, a JSON string's text between its quotes, decodes to name, an ASCII
// name, decoding its escapes as it compares so it allocates nothing.
func keyIs(key []byte, name string) bool {
	n := 0
	for i := 0; i < len(key); n++ {
		c := key[i]
		switch {
		case c != '\\':
			i++
		case i+1 < len(key) && (key[i+1] == '"' || key[i+1] == '\\' || key[i+1] == '/'):
			c, i = key[i+1], i+2
		case i+5 < len(key) && key[i+1] == 'u':
			r, ok := hex4(key[i+2 : i+6])
			if !ok || r >= 0x80 {
				return false
			}
			c, i = byte(r), i+6
		default:
			return false
		}
		if n >= len(name) || name[n] != c {
			return false
		}
	}
	return n == len(name)
}

// hex4 is the value of four hexadecimal digits.
func hex4(digits []byte) (rune, bool) {
	var r rune
	for _, d := range digits {
		switch {
		case '0' <= d && d <= '9':
			r = r<<4 | rune(d-'0')
		case 'a' <= d && d <= 'f':
			r = r<<4 | rune(d-'a'+10)
		case 'A' <= d && d <= 'F':
			r = r<<4 | rune(d-'A'+10)
		default:
			return 0, false
		}
	}
	return r, true
}

// skipSpace is the index of the first byte of value at or after i that is no JSON white space.
func skipSpace(value []byte, i int) int {
	for i < len(value) && (value[i] == ' ' || value[i] == '\t' || value[i] == '\n' || value[i] == '\r') {
		i++
	}
	return i
}

// stringEnd is the index just past the JSON string that starts at value[i], a quote, and false
// where it does not end.
func stringEnd(value []byte, i int) (int, bool) {
	for i++; i < len(value); i++ {
		switch value[i] {
		case '\\':
			i++
		case '"':
			return i + 1, true
		}
	}
	return 0, false
}

// maxDepth is the deepest nesting the scan skips: far past any webhook payload, and held on the
// stack (valueEnd).
const maxDepth = 256

// valueEnd is the index just past the JSON value that starts at value[i], and false where the
// scan cannot skip it: a string that does not end, brackets that do not close in order or nest
// past maxDepth, or no value at all. It reads the value's strings and brackets, and decodes
// nothing.
func valueEnd(value []byte, i int) (int, bool) {
	if i >= len(value) {
		return 0, false
	}
	switch value[i] {
	case '"':
		return stringEnd(value, i)
	case '{', '[':
		// Each open object is a set bit and each open array a clear one.
		var open [maxDepth / 64]uint64
		depth := 0
		for i < len(value) {
			switch c := value[i]; c {
			case '"':
				end, ok := stringEnd(value, i)
				if !ok {
					return 0, false
				}
				i = end
				continue
			case '{', '[':
				if depth == maxDepth {
					return 0, false
				}
				word, bit := depth/64, uint(depth%64)
				open[word] &^= 1 << bit
				if c == '{' {
					open[word] |= 1 << bit
				}
				depth++
			case '}', ']':
				depth--
				if depth < 0 || (open[depth/64]&(1<<uint(depth%64)) != 0) != (c == '}') {
					return 0, false
				}
				if depth == 0 {
					return i + 1, true
				}
			}
			i++
		}
		return 0, false
	}
	start := i
	for i < len(value) {
		switch value[i] {
		case ',', '}', ']', ' ', '\t', '\n', '\r':
			return i, i > start
		}
		i++
	}
	return i, i > start
}
