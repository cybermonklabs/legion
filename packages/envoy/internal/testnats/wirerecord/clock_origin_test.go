//go:build unix

package wirerecord_test

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
)

const (
	wakeSubject    = "notifications.legion.wake"
	refusalSubject = "notifications.envoy.exceptions.notifications.role.wire-unheld"
	// headWakeTime is the head's wake time; otherWakeTime is another valid time of its length that
	// no operation holds.
	headWakeTime  = "1797193886004"
	otherWakeTime = "1797193886099"
)

var refusedSteps = []wirerecord.StepSelection{{Name: "step 10 role_lane_refused", Tokens: []string{"Wire capture unheld role message.", "wire-unheld"}}}

// The fixture is envoy-listener's seven step-10 operations on each side, the stream's stored copy
// of the wake (sequence 7) and the run's fixed values, as the B1 capture of run
// 20261213T200839Z-fd36692fdec9-9022 recorded them. The base listener minted the role wake and the
// refusal exception in one millisecond (1797192986918), the head in two (1797193886004 and
// 1797193886003).
func refusedRoleCaptures(t *testing.T) (base, head wirerecord.Capture) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "capture-20261213-fd36-b1", "step10-listener.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sides struct {
		Base wirerecord.Capture `json:"base"`
		Head wirerecord.Capture `json:"head"`
	}
	if err := json.Unmarshal(data, &sides); err != nil {
		t.Fatal(err)
	}
	return sides.Base, sides.Head
}

func wakeOperation(t *testing.T, capture wirerecord.Capture, verb string) *wirerecord.Operation {
	t.Helper()
	return operationAt(t, capture, "envoy-listener", func(operation wirerecord.Operation) bool {
		return operation.Subject == wakeSubject && operation.Verb == verb
	})
}

func refusalOperation(t *testing.T, capture wirerecord.Capture) *wirerecord.Operation {
	t.Helper()
	return operationAt(t, capture, "envoy-listener", publicationOf(refusalSubject))
}

// envelopeField is field of the JSON object payload as written, quotes and all.
func envelopeField(t *testing.T, payload, field string) string {
	t.Helper()
	var object map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &object); err != nil {
		t.Fatalf("decode %s: %v", payload, err)
	}
	value, ok := object[field]
	if !ok {
		t.Fatalf("%s holds no %s", payload, field)
	}
	return string(value)
}

// changeStoredWake rewrites the decoded data of capture's stored copy of the wake.
func changeStoredWake(t *testing.T, capture *wirerecord.Capture, change func(string) string) {
	t.Helper()
	read := &capture.StoredMessages.Reads[0]
	var response struct {
		Message struct {
			Data []byte `json:"data"`
		} `json:"message"`
	}
	if err := json.Unmarshal(read.Response, &response); err != nil {
		t.Fatal(err)
	}
	before := base64.StdEncoding.EncodeToString(response.Message.Data)
	after := base64.StdEncoding.EncodeToString([]byte(change(string(response.Message.Data))))
	if before == after || !strings.Contains(string(read.Response), before) {
		t.Fatal("the stored wake's data did not change")
	}
	read.Response = json.RawMessage(strings.Replace(string(read.Response), before, after, 1))
}

// changeWake rewrites every copy of capture's wake: its publication, its delivery and its stored
// copy.
func changeWake(t *testing.T, capture *wirerecord.Capture, change func(string) string) {
	t.Helper()
	for _, verb := range []string{"HPUB", "HMSG"} {
		operation := wakeOperation(t, *capture, verb)
		operation.Payload = change(operation.Payload)
	}
	changeStoredWake(t, capture, change)
}

// replaceOnce is s with its one old as new, which fails t where s holds old other than once.
func replaceOnce(t *testing.T, s, old, new string) string {
	t.Helper()
	if strings.Count(s, old) != 1 {
		t.Fatalf("%s holds %q %d times, want once", s, old, strings.Count(s, old))
	}
	return strings.Replace(s, old, new, 1)
}

var normalizedIssuedAt = regexp.MustCompile(`"issued_at":(<time#\d+>)`)

func TestCompareSeparatesOnlyTheTwoRefusedRoleClockOrigins(t *testing.T) {
	t.Parallel()
	base, head := refusedRoleCaptures(t)
	baseWake := wakeOperation(t, base, "HPUB").Payload
	if issued := envelopeField(t, baseWake, "issued_at"); issued != "1797192986918" || envelopeField(t, refusalOperation(t, base).Payload, "issued_at") != issued {
		t.Fatalf("the base fixture lost its one-millisecond wake and exception: %s", baseWake)
	}
	if differences := wirerecord.CompareSteps(base, head, refusedSteps, wirerecord.Deltas{}); len(differences) != 0 {
		t.Fatalf("the independently minted wake and exception compared as %v", differences)
	}
	normalized := wirerecord.Normalize(base)
	wake := wakeOperation(t, normalized, "HPUB").Payload
	clock := normalizedIssuedAt.FindStringSubmatch(wake)
	if clock == nil || strings.Count(wake, clock[1]) != 2 || wakeOperation(t, normalized, "HMSG").Payload != wake {
		t.Fatalf("the wake's issued_at, its payload's at and its delivery hold more than one clock: %s", wake)
	}
	exception := normalizedIssuedAt.FindStringSubmatch(refusalOperation(t, normalized).Payload)
	if exception == nil || exception[1] == clock[1] {
		t.Fatalf("the exception's issued_at normalized to %v beside the wake's %s, want a clock of its own", exception, clock[1])
	}
	if wakeOperation(t, base, "HPUB").Payload != baseWake {
		t.Fatal("Normalize changed the raw capture")
	}
}

func TestRefusedRoleClockOriginsHoldThroughTheirCopies(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(t *testing.T, capture *wirerecord.Capture)
	}{
		{"each origin is its own event id, not the exception's source event id", func(t *testing.T, capture *wirerecord.Capture) {
			exception := refusalOperation(t, *capture)
			source := envelopeField(t, exception.Payload, "source_event_id")
			exception.Payload = replaceOnce(t, exception.Payload, `"source_event_id":`+source, `"source_event_id":`+envelopeField(t, wakeOperation(t, *capture, "HPUB").Payload, "event_id"))
		}},
		{"a fixed time in the wake stays literal", func(t *testing.T, capture *wirerecord.Capture) {
			at := envelopeField(t, wakeOperation(t, *capture, "HPUB").Payload, "issued_at")
			changeWake(t, capture, func(s string) string { return replaceOnce(t, s, `\"at\":`+at, `\"at\":1797000000000`) })
		}},
		{"a program's leader read of the stored wake", func(t *testing.T, capture *wirerecord.Capture) {
			inbox := wakeOperation(t, *capture, "HPUB").Reply
			reply := inbox[:len(inbox)-2] + "Rd"
			capture.Programs["envoy-listener"] = append(capture.Programs["envoy-listener"],
				wirerecord.Operation{Step: "step 10 role_lane_refused", Connection: 1, Direction: "client", Verb: "PUB", Subject: "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS", Reply: reply, Payload: `{"seq":7}`},
				wirerecord.Operation{Step: "step 10 role_lane_refused", Connection: 1, Direction: "server", Verb: "MSG", Subject: reply, SID: "1", Payload: string(capture.StoredMessages.Reads[0].Response)})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			base, head := refusedRoleCaptures(t)
			row.change(t, &base)
			row.change(t, &head)
			if differences := wirerecord.CompareSteps(base, head, refusedSteps, wirerecord.Deltas{}); len(differences) != 0 {
				t.Fatalf("compared as %v", differences)
			}
		})
	}
}

func TestRefusedRoleClockOriginsKeepEveryOtherRelationship(t *testing.T) {
	t.Parallel()
	stored, listener := "stored sequence 7", "envoy-listener "
	for _, row := range []struct {
		name, where string
		steps       []wirerecord.StepSelection
		change      func(t *testing.T, base, head *wirerecord.Capture)
	}{
		{"only the delivery's issued_at", listener, refusedSteps, func(t *testing.T, _, head *wirerecord.Capture) {
			delivery := wakeOperation(t, *head, "HMSG")
			delivery.Payload = replaceOnce(t, delivery.Payload, `"issued_at":`+headWakeTime, `"issued_at":`+otherWakeTime)
		}},
		{"only the delivery's clock, issued_at and at", listener, refusedSteps, func(t *testing.T, _, head *wirerecord.Capture) {
			delivery := wakeOperation(t, *head, "HMSG")
			delivery.Payload = strings.ReplaceAll(delivery.Payload, headWakeTime, otherWakeTime)
		}},
		{"only the stored copy's issued_at", stored, refusedSteps, func(t *testing.T, _, head *wirerecord.Capture) {
			changeStoredWake(t, head, func(s string) string {
				return replaceOnce(t, s, `"issued_at":`+headWakeTime, `"issued_at":`+otherWakeTime)
			})
		}},
		{"only the stored copy's payload at", stored, refusedSteps, func(t *testing.T, _, head *wirerecord.Capture) {
			changeStoredWake(t, head, func(s string) string { return replaceOnce(t, s, `\"at\":`+headWakeTime, `\"at\":`+otherWakeTime) })
		}},
		{"only the wake publication's payload at", listener, refusedSteps, func(t *testing.T, _, head *wirerecord.Capture) {
			wake := wakeOperation(t, *head, "HPUB")
			wake.Payload = replaceOnce(t, wake.Payload, `\"at\":`+headWakeTime, `\"at\":`+otherWakeTime)
		}},
		{"an id the wake shares with its delivery", listener, refusedSteps, func(t *testing.T, _, head *wirerecord.Capture) {
			delivery := wakeOperation(t, *head, "HMSG")
			delivery.Payload = replaceOnce(t, delivery.Payload, envelopeField(t, delivery.Payload, "trace_id"), `"0123456789abcdef0123456789abcdef"`)
		}},
		{"the reply the wake shares with its PubAck", listener, refusedSteps, func(t *testing.T, _, head *wirerecord.Capture) {
			inbox := wakeOperation(t, *head, "HPUB").Reply
			ack := operationAt(t, *head, "envoy-listener", func(operation wirerecord.Operation) bool { return operation.Subject == inbox })
			ack.Subject = inbox[:len(inbox)-2] + "Zz"
		}},
		{"a fixed time in the wake changed", listener, refusedSteps, func(t *testing.T, base, head *wirerecord.Capture) {
			for _, capture := range []*wirerecord.Capture{base, head} {
				at := envelopeField(t, wakeOperation(t, *capture, "HPUB").Payload, "issued_at")
				changeWake(t, capture, func(s string) string { return replaceOnce(t, s, `\"at\":`+at, `\"at\":1797000000000`) })
			}
			changeWake(t, head, func(s string) string { return replaceOnce(t, s, `\"at\":1797000000000`, `\"at\":1797000002000`) })
		}},
		{"a time field dropped", listener, refusedSteps, func(t *testing.T, _, head *wirerecord.Capture) {
			exception := refusalOperation(t, *head)
			exception.Payload = replaceOnce(t, exception.Payload, `"issued_at":1797193886003,`, "")
		}},
		{"a time field holding no time", listener, refusedSteps, func(t *testing.T, _, head *wirerecord.Capture) {
			delivery := wakeOperation(t, *head, "HMSG")
			delivery.Payload = replaceOnce(t, delivery.Payload, `"issued_at":`+headWakeTime, `"issued_at":"soon"`)
		}},
		{"another message holds the shared millisecond", listener, refusedSteps, func(t *testing.T, base, head *wirerecord.Capture) {
			for _, side := range []struct {
				capture *wirerecord.Capture
				at      string
			}{{base, "1797192986918"}, {head, otherWakeTime}} {
				side.capture.Programs["envoy-listener"] = append(side.capture.Programs["envoy-listener"], wirerecord.Operation{
					Step: "step 10 role_lane_refused", Connection: 1, Direction: "client", Verb: "PUB", Subject: "notifications.team.wire-unheld", Payload: `{"note":"wire-unheld","at":` + side.at + `}`,
				})
			}
		}},
		{"an exception without its own event id", listener, refusedSteps, func(t *testing.T, base, head *wirerecord.Capture) {
			for _, capture := range []*wirerecord.Capture{base, head} {
				exception := refusalOperation(t, *capture)
				exception.Payload = replaceOnce(t, exception.Payload, `"event_id":`+envelopeField(t, exception.Payload, "event_id")+`,`, "")
			}
		}},
		{"an exception on another subject", listener, refusedSteps, func(t *testing.T, base, head *wirerecord.Capture) {
			for _, capture := range []*wirerecord.Capture{base, head} {
				exception := refusalOperation(t, *capture)
				exception.Subject += "-other"
				exception.Payload = strings.ReplaceAll(exception.Payload, refusalSubject+`"`, refusalSubject+`-other"`)
			}
		}},
		{"the envelopes outside role_lane_refused", listener, []wirerecord.StepSelection{{Name: "step 10 role_lane_kept", Tokens: refusedSteps[0].Tokens}}, func(*testing.T, *wirerecord.Capture, *wirerecord.Capture) {}},
		{"the envelopes from another program", "other ", refusedSteps, func(t *testing.T, base, head *wirerecord.Capture) {
			for _, capture := range []*wirerecord.Capture{base, head} {
				capture.Programs["other"] = capture.Programs["envoy-listener"]
				delete(capture.Programs, "envoy-listener")
			}
		}},
		{"a duplicated wake publication", listener, refusedSteps, func(t *testing.T, _, head *wirerecord.Capture) {
			head.Programs["envoy-listener"] = append(head.Programs["envoy-listener"], *wakeOperation(t, *head, "HPUB"))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			base, head := refusedRoleCaptures(t)
			row.change(t, &base, &head)
			differences := wirerecord.CompareSteps(base, head, row.steps, wirerecord.Deltas{})
			if !slices.ContainsFunc(differences, func(d wirerecord.Difference) bool { return strings.Contains(d.Where, row.where) }) {
				t.Fatalf("compared as %v, want a difference in %q", differences, row.where)
			}
		})
	}
}
