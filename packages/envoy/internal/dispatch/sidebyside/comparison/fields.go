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

var leftOutHeaders = map[string]string{
	"Date":                 "the server's clock at the answer",
	"Sec-Websocket-Accept": "a digest of the random key the run sends to open each socket, which the run's own client checks as it opens one",
}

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

func (c *Context) sameComputed(left, right any, why string) bool {
	l, lok := timeOf(left)
	r, rok := timeOf(right)
	return lok && rok && c.sameForm(left, right) && c.behindRequest(l, r) && c.take(Rule{Name: "a time that the server or a test hook counts back", Why: why})
}

func (c *Context) sameForm(left, right any) bool {
	l, lok := left.(string)
	r, rok := right.(string)
	return lok == rok && (!lok || c.sameTimeForm(l, r))
}

func timeOf(value any) (time.Time, bool) {
	if text, ok := value.(string); ok {
		return parseTime(text)
	}
	return epochOf(value)
}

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

var leftOutRouteMembers = map[string]map[string]string{
	"GET /api/v1/artifacts/{id}/_test/yjs-state": encodedState,
	"GET /api/v2/_test/artifacts/{id}/yjs-state": encodedState,
}

const encodedWhy = "the Yjs state's bytes, which hold each server's own random client id: whether the live and the stored state are one is compared, and " +
	"what the document holds as its rows"

var encodedState = map[string]string{"/live": encodedWhy, "/stored": encodedWhy}

var leftOutEnvelopeMembers = map[string]string{
	"/*/issued_at": "the moment the outbox relay published the envelope, which it does on its own schedule after the write commits, so it " +
		"can fall at the end of one request on one side and at the start of the next on the other",
}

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
}

var raisedColumns = map[string]string{
	"search_upkeep_window_slots.touched": "how many writes took the slot before follows from the slot's number, which is random: by how much a write raises that count is " +
		"compared, from 0 where the write makes the row",
}

// firstUseTables are the tables where a write makes a row at the row's first use and updates it after
// that. The row a write takes is random there, so either operation stands for the other.
var firstUseTables = map[string]string{
	"search_upkeep_window_slots": "whether the write is the first to take the slot, which follows from the slot's number",
}

const indexQueue = "search_items_queue"

// batchedTables are the tables the search index's batches write. A batch takes what the queue holds when it
// starts, so the items that a request and the settlement after it queued go in one batch or in several, and
// an item, or a count over the items, is then written once or several times on its way to the same row. A
// batch is a transaction that takes rows off indexQueue: every other transaction's write of these tables is
// compared as a write of any table is.
var batchedTables = map[string]bool{"search_items": true, "search_word_counts": true, "search_word_projects": true}

var leftOutColumnMembers = map[string]map[string]string{
	"ask_rewrites.calls":   {"elapsed_ms": measured, "queued_ms": measured},
	"definitions.calls":    {"elapsed_ms": measured, "queued_ms": measured},
	"search_records.steps": {"us": "how long the search's step took, by the server's own clock"},
}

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

var unorderedTables = map[string]string{
	"backlink_pending": "backlink_mark_pending and backlink_mark_links insert the distinct keys of a write in no order, and the keys hold random block ids. No stored value or " +
		"event follows the order: the worker of the kept counts takes the rows by number in batches, each as a set, and a read takes them all as a set",
	"backlink_marks": "backlink_mark_links and the worker of the kept counts insert the distinct asks of a write in no order, and an ask's id is " +
		"random. No stored value or event follows the order: the worker takes the marks by the ask they name, and a read asks whether one exists",
}
