//go:build unix

package wirerecord

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

// The outbox reads the listeners' expiry notices on its own timer and after each fallback scan
// (internal/dispatch/outbox, readKeptExpiries). While no notice exists, every such read is the same
// request answered with no message, so only that read may be summarized as timer traffic. A read
// that finds a message, or a run whose reads differ in a request byte, stays in the strict
// comparison.
const (
	keptExpiryProgram = "envoy-dispatch"
	keptExpirySubject = "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS"
	keptExpiryFilter  = "notifications.envoy.kept.expired.>"
)

// keptExpiry is one run's expiry-notice reads by one program: marks covers each empty read, its one
// answer, and the SUB and UNSUB of its own inbox; reads counts the empty reads; requests holds the
// distinct request bytes among every read of the notices, empty or not.
type keptExpiry struct {
	marks    []bool
	reads    int
	requests []string
}

func keptExpiryReads(program string, operations []Operation) keptExpiry {
	expiry := keptExpiry{marks: make([]bool, len(operations))}
	if program != keptExpiryProgram {
		return expiry
	}
	var candidates []int
	distinct := map[string]bool{}
	for i, operation := range operations {
		if operation.Direction != "client" || operation.Verb != "PUB" && operation.Verb != "HPUB" || operation.Subject != keptExpirySubject || operation.Reply == "" {
			continue
		}
		var request struct {
			NextBySubject string `json:"next_by_subj"`
		}
		if json.Unmarshal(operation.payload(), &request) != nil || request.NextBySubject != keptExpiryFilter {
			continue
		}
		candidates = append(candidates, i)
		distinct[requestBytes(operation)] = true
	}
	expiry.requests = slices.Sorted(maps.Keys(distinct))
	if len(expiry.requests) != 1 {
		return expiry
	}
	for _, i := range candidates {
		request := operations[i]
		answers, subscriptions := []int{}, []int{}
		for j, operation := range operations {
			if operation.Connection != request.Connection || operation.Subject != request.Reply {
				continue
			}
			switch {
			case operation.Direction == "server" && (operation.Verb == "MSG" || operation.Verb == "HMSG"):
				answers = append(answers, j)
			case operation.Direction == "client" && operation.Verb == "SUB":
				subscriptions = append(subscriptions, j)
			}
		}
		if len(answers) != 1 || !emptyRead(operations[answers[0]]) || len(subscriptions) > 1 {
			continue
		}
		expiry.marks[i], expiry.marks[answers[0]] = true, true
		expiry.reads++
		for _, j := range subscriptions {
			expiry.marks[j] = true
			for k, operation := range operations {
				if operation.Direction == "client" && operation.Verb == "UNSUB" && operation.Connection == request.Connection && operation.SID == operations[j].SID {
					expiry.marks[k] = true
				}
			}
		}
	}
	return expiry
}

// emptyRead says whether answer is the stream leader's answer that no message matched.
func emptyRead(answer Operation) bool {
	var response struct {
		Type    string          `json:"type"`
		Message json.RawMessage `json:"message"`
		Error   *struct {
			Code    int `json:"code"`
			ErrCode int `json:"err_code"`
		} `json:"error"`
	}
	return answer.Header == nil && json.Unmarshal(answer.payload(), &response) == nil &&
		response.Type == "io.nats.jetstream.api.v1.stream_msg_get_response" && response.Message == nil &&
		response.Error != nil && response.Error.Code == 404 && response.Error.ErrCode == 10037
}

// requestBytes is a request's header block and payload as they crossed the wire.
func requestBytes(operation Operation) string {
	return string(operation.headerBlock()) + string(operation.payload())
}

// compareKeptExpiry holds the summarized expiry-notice reads to their limits: each run holds at
// least one, every read in both runs carries the same request bytes, and where both runs carry an
// expiry pass count read from the programs, each run holds one empty read for each pass.
func compareKeptExpiry(base, head Capture) []Difference {
	baseOperations, inBase := base.Programs[keptExpiryProgram]
	headOperations, inHead := head.Programs[keptExpiryProgram]
	if !inBase || !inHead {
		return nil
	}
	where := keptExpiryProgram + " (kept-expiry reads)"
	var differences []Difference
	differ := func(format string, args ...any) {
		differences = append(differences, Difference{Where: where, What: fmt.Sprintf(format, args...)})
	}
	sides := []struct {
		name   string
		expiry keptExpiry
		cursor *CursorObservation
	}{
		{"base", keptExpiryReads(keptExpiryProgram, baseOperations), base.KeptExpiryCursor},
		{"head", keptExpiryReads(keptExpiryProgram, headOperations), head.KeptExpiryCursor},
	}
	for _, side := range sides {
		switch {
		case len(side.expiry.requests) > 1:
			differ("the %s run's expiry-notice reads do not share one request bytes: %q", side.name, side.expiry.requests)
		case side.expiry.reads == 0:
			differ("the %s run holds no empty expiry-notice read; at least one is required", side.name)
		}
		if side.cursor == nil {
			differ("the %s run carries no cursor statistics, so its kept-expiry class is refused", side.name)
			continue
		}
		scans, err := side.cursor.Scans()
		switch {
		case err != nil:
			differ("the %s run's kept-expiry class is refused: %v", side.name, err)
		case scans != int64(side.expiry.reads):
			differ("the %s run holds %d empty expiry-notice reads for %d cursor scans", side.name, side.expiry.reads, scans)
		}
	}
	if len(sides[0].expiry.requests) == 1 && len(sides[1].expiry.requests) == 1 && sides[0].expiry.requests[0] != sides[1].expiry.requests[0] {
		differ("the runs' expiry-notice request bytes differ: base %q, head %q", sides[0].expiry.requests[0], sides[1].expiry.requests[0])
	}
	if sides[0].cursor != nil && sides[1].cursor != nil && sides[0].cursor.Creation != nil && sides[1].cursor.Creation != nil && sides[0].cursor.Creation.Migration != sides[1].cursor.Creation.Migration {
		differ("the compared commits' migration statements for outbox_kept_expiry_cursor differ, so the kept-expiry class is refused")
	}
	return differences
}
