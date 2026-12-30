package comparison

import (
	"encoding/json"
	"time"
)

const traceHeader = "a trace header: whether a side sends one is its tracing's choice and no part of its answer, so its presence is not compared either"

var traceHeaders = map[string]string{
	"Traceparent":           traceHeader,
	"Tracestate":            traceHeader,
	"Server-Timing":         traceHeader,
	"X-Request-Id":          traceHeader,
	"X-Cloud-Trace-Context": traceHeader,
}

// leftOutHeaders are the headers whose value is not compared, each with its reason.
var leftOutHeaders = map[string]string{
	"Date":                 "the server's clock at the answer",
	"Sec-Websocket-Accept": "a digest of the random key the run sends to open each socket, which the run's own client checks as it opens one",
}

// tagsPastTheBody are the routes whose ETag digests what their body does not show, each with what that is.
var tagsPastTheBody = map[string]string{
	"GET /api/v1/issues/{key}/events": eventListTag,
	"GET /api/v2/issues/{key}/events": eventListTag,

	"GET /api/v1/issues/{key}/comments":   commentListTag,
	"GET /api/v2/issues/{key}/comments":   commentListTag,
	"GET /api/v1/artifacts/{id}/comments": commentListTag,
	"GET /api/v2/artifacts/{id}/comments": commentListTag,
}

const (
	eventListTag   = "the tag digests the issue's created_at, which a page of its events need not show, so over equal bodies it is matched as a generated id"
	commentListTag = "the tag digests the owner's created_at and the list's watermarks, which its comments need not show, so over equal bodies it is matched as a generated id"
)

// computedTimes are the members of an answer, and computedColumns the columns, that hold a time a request
// counts back from its own, which can lie before the run.
var computedTimes = map[string]string{
	"/telemetry/window/from": "the start of the Legion board's telemetry window, a fixed span before the request",
	"/since":                 answersFrom,
	"/from":                  answersFrom,
	"/validated_at_ms":       agedByHook,
}

var computedColumns = map[string]string{
	"github_repository_visibility.validated_at": agedByHook,
	"github_reader_proofs.validated_at":         agedByHook,
	"github_pending_links.created_at":           agedByHook,
}

const (
	answersFrom = "the start of the span whose answers to a session are listed, by default a fixed span before the request"
	agedByHook  = "the test hook POST /github/_test/age counts it back from its request"
)

func (c *Context) sameComputed(left, right any) bool {
	l, lok := timeOf(left)
	r, rok := timeOf(right)
	return lok && rok && sameForm(left, right) && c.behindRequest(l, r)
}

func sameForm(left, right any) bool {
	l, lok := left.(string)
	r, rok := right.(string)
	return lok == rok && (!lok || sameTimeForm(l, r))
}

func timeOf(value any) (time.Time, bool) {
	if text, ok := value.(string); ok {
		return parseTime(text)
	}
	return epochOf(value)
}

// microsecondColumns are the columns that hold a time as a whole number of Unix microseconds.
var microsecondColumns = map[string]string{
	"project_privacy_preparations.revision": privacyRevision,
	"project_privacy_acks.revision":         privacyRevision,
}

const privacyRevision = "when the project's privacy was prepared, a part of the row's key"

func (c *Context) sameMicroseconds(left, right any) bool {
	micros := func(value any) (time.Time, bool) {
		number, _ := value.(json.Number)
		n, err := number.Int64()
		return time.UnixMicro(n), err == nil
	}
	l, lok := micros(left)
	r, rok := micros(right)
	return lok && rok && c.sameTime(l, r)
}

const checkTimes = "read from the related checks' times, which the server measured on its own clock"

const measured = "a duration the server measured on its own clock"

// leftOutMembers are the members of an answer whose value is not compared, by their JSON pointer with each
// array index written *, each with its reason.
var leftOutMembers = map[string]string{
	"/calls/*/elapsed_ms":         measured,
	"/calls/*/queued_ms":          measured,
	"/items/*/calls/*/elapsed_ms": measured,
	"/items/*/calls/*/queued_ms":  measured,
	"/took_ms":                    "how long the server took to answer the search, by its own clock",
	"/read_ms":                    "how long the near-copy check's read took, by the server's own clock",
	"/items/*/read_ms":            "how long the near-copy check's read took, by the server's own clock",
	"/items/*/total_us":           "how long the listed search took, by the server's own clock",
	"/items/*/less_embed_us":      "how long the listed search took but for its embedding, by the server's own clock",
	"/items/*/steps/*/us":         "how long the listed search's step took, by the server's own clock",
	"/keyword_ms/p50":             checkTimes,
	"/keyword_ms/p95":             checkTimes,
	"/keyword_ms/max":             checkTimes,
	"/keyword_ms/over_300ms":      checkTimes,
	"/total_ms/p50":               checkTimes,
	"/total_ms/p95":               checkTimes,
	"/total_ms/max":               checkTimes,
	"/total_ms/over_300ms":        checkTimes,
}

// leftOutRouteMembers are the members one route's answers alone leave out, by route and pointer.
var leftOutRouteMembers = map[string]map[string]string{
	"GET /api/v1/artifacts/{id}/_test/yjs-state": encodedState,
	"GET /api/v2/_test/artifacts/{id}/yjs-state": encodedState,
}

const encodedWhy = "the Yjs state's bytes, which hold each server's own random client id: whether the live and the stored state are one is compared, and " +
	"what the document holds as its rows"

var encodedState = map[string]string{"/live": encodedWhy, "/stored": encodedWhy}

// leftOutEnvelopeMembers are the members of a published envelope whose value is not compared, by their JSON
// pointer in the lane (the envelope's place in it written *), each with its reason.
var leftOutEnvelopeMembers = map[string]string{
	"/*/issued_at": "the moment the outbox relay published the envelope, which it does on its own schedule after the write commits, so it " +
		"can fall at the end of one request on one side and at the start of the next on the other",
}

// leftOutColumns are the columns whose value is not compared, by table.column, each with its reason.
var leftOutColumns = map[string]string{
	"doc_updates.update": "a Yjs update, whose bytes hold each server's own random client id; the blocks and texts the update makes are compared " +
		"as the rows of document_blocks and document_block_texts",
	"artifact_versions.doc_update_row": "the id of the transaction that wrote the version's doc_updates row, drawn from the one database " +
		"server both sides share",
	"search_term_totals.snapshot": "a snapshot of transaction ids (the oldest running, the next to come, those running), drawn from the one " +
		"database server both sides share",
	"related_checks.keyword_ms": measured,
	"related_checks.total_ms":   measured,
	"near_copy_checks.read_ms":  measured,
	"search_records.total_us":   measured,
	"search_upkeep_window_slots.slot": "a hash of the id of what the write is about, which is random where the server made it; how many slots " +
		"a request takes is compared",
	"search_upkeep_window_slots.touched": "how many writes took the slot, which follows from the slot's number",
}

// leftOutColumnMembers are members of the JSON a column holds whose value is not compared, by table.column
// and member, each with its reason.
var leftOutColumnMembers = map[string]map[string]string{
	"ask_rewrites.calls":   {"elapsed_ms": measured, "queued_ms": measured},
	"definitions.calls":    {"elapsed_ms": measured, "queued_ms": measured},
	"search_records.steps": {"us": "how long the search's step took, by the server's own clock"},
}

// segmented is a column that joins several values with colons: parts of them, of which times are seconds
// since the epoch and transactions are transaction ids.
type segmented struct {
	parts        int
	times        []int
	transactions []int
	why          string
}

var segmentedColumns = map[string]segmented{
	"search_coverage_issues.inputs": {parts: 7, times: []int{0}, transactions: []int{2, 4},
		why: "the transaction ids of the issue's row and of its embedding (the third and fifth values), drawn from the one database server both " +
			"sides share; the issue's created_at, the key, the embedding's id, the digest and the title in it are compared"},
}

// unorderedTables are the tables whose rows one statement of the server's inserts in no order, so that each
// side numbers them by its own random ids, each with that statement and what reads the number: their rows
// are compared and not their order.
var unorderedTables = map[string]string{
	"backlink_pending": "backlink_mark_pending and backlink_mark_links insert the distinct keys of a write in no order, and the keys hold random block ids. No stored value or " +
		"event follows the order: the worker of the kept counts takes the rows by number in batches, each as a set, and a read takes them all as a set",
	"backlink_marks": "backlink_mark_links and the worker of the kept counts insert the distinct asks of a write in no order, and an ask's id is " +
		"random. No stored value or event follows the order: the worker takes the marks by the ask they name, and a read asks whether one exists",
}
