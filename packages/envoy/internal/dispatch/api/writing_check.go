package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/writingcheck"
	"github.com/sjawhar/envoy/internal/dispatch/writingcheck/rules"
)

// writing_check.go puts the writing check on the server's write path. A route whose request
// carries prose (writing_check_fields.go) calls writingCheck once the request is decoded and its
// writer resolved, and before it opens a transaction, takes a lock or writes anything: the check
// reads the record to decide the write's reader, and no database transaction waits on it. The
// check refuses no write: every write it reads goes on. Every decision the check makes for a write
// that took place is one row of writing_check_events. The check keeps the row on the request, and
// a keyed write's first writing transaction commits it in the statement that marks the write's key
// committed (markRequestKeyCommitted); the route's layer (recordTakenWrites) inserts the rows of an
// unkeyed write once its handler answered it 2xx. A write the route refused after the check
// records nothing, as it writes nothing else.

// generatedText reports whether r is a plugin's generated text: a write on a route whose policy
// accepts the mark (writingRoute.Generated, the two /api/v1 delivery replies alone) whose
// contracts.GeneratedTextHeader is "1". The header is ignored on every other route.
func generatedText(r *http.Request, policy writingRoute) bool {
	return policy.Generated && r.Header.Get(contracts.GeneratedTextHeader) == "1"
}

// personTypedWrite reports whether r is a write a person typed in a session: its
// contracts.PersonTypedHeader is "1", which the dispatch command sends on every write of a command
// pi-envoy's typed shell ran for a person. The server reads it on every write route: the write is
// recorded exempt_person_typed, and its events carry person_typed (markPersonTyped). It is the
// client's mark, not a credential: it grants no scope and changes no validation check, and each
// use is recorded with its session. The records job counts such a text as the session owner's
// and marks its word question person_typed (wordrecords.PersonTexts).
func personTypedWrite(r *http.Request) bool {
	return r.Method != http.MethodGet && r.Header.Get(contracts.PersonTypedHeader) == "1"
}

// markPersonTyped gives a write a person typed in a session the context mark
// (store.WithPersonTyped) that the broker copies to supported text-event payloads.
// Other event payloads remain unchanged.
func markPersonTyped(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if personTypedWrite(r) {
			r = r.WithContext(store.WithPersonTyped(r.Context()))
		}
		handler(w, r)
	}
}

// writingChecker is the writing check every server runs, over the bundle's structure rules
// (writingcheck.EnabledRules). No setting turns it off. The phrase detector's code ships, and this
// check does not run it.
var writingChecker = writingcheck.New(writingcheck.Config{Rules: writingcheck.EnabledRules})

// writingCheckExemption applies the actor rule (writingcheck.Exemption): the check reads a write
// when an agent session that is not a project's Legion daemon makes it, or when a person's
// credential makes it for such a session, and reads no other write, whose exemption this names; ""
// for a write the check reads.
func writingCheckExemption(actor model.Actor) string {
	actSession := ""
	if actor.Act != nil {
		actSession = actor.Act.Session
	}
	return writingcheck.Exemption(actor.Kind, actor.ID, actSession)
}

// wordsChecker is the checker the writing check runs over a write's fields: writingcheck.Checker's
// Check.
type wordsChecker interface {
	Check(ctx context.Context, fields []writingcheck.Field) writingcheck.Result
}

// unreadUploadCarrier is an upload whose file the check does not read: unreadUpload answers the
// file's media type, or "" for an upload the check reads.
type unreadUploadCarrier interface{ unreadUpload() string }

// previousVersionCarrier is a new version of a document uploaded whole, whose checked text is the
// blocks it adds to the newest saved version (previousDocumentMarkdown, addedMarkdownBlocks):
// previousUnread answers the failure of that version's read, nil where it answered. The check then
// reads the whole text and records the failure.
type previousVersionCarrier interface{ previousUnread() error }

// writingCheck runs the writing check over the prose input carries (proseFieldsOf), for the write
// actor makes, and keeps its decision for the record of the write once it took place
// (recordTakenWrites). It refuses no write, so the write goes on whatever it finds. The decision,
// in order: a write a person typed (personTypedWrite) is exempt_person_typed; a plugin's
// generated reply (generatedText) is exempt_generated; a write the actor rule exempts
// (writingCheckExemption) records that exemption; a write no person reads (writingCheckReader) is
// exempt_no_reader; any other write is read by the structure rules, and is check_fault where the
// checker fails on it. Every row names the person who reads the write. A write that carries no
// prose and no unread upload records nothing, and so does a request served outside the layer that
// records the rows (writingCheckRowsFrom answers nil: a handler a test calls directly), which has
// no route to name and nowhere to keep a decision. Call it once input is decoded and actor
// resolved, and before any transaction, lock or write.
func (s *server) writingCheck(r *http.Request, actor model.Actor, input any) {
	kept := writingCheckRowsFrom(r.Context())
	if kept == nil {
		return
	}
	fields := proseFieldsOf(input)
	unread := ""
	if carrier, ok := input.(unreadUploadCarrier); ok {
		unread = carrier.unreadUpload()
	}
	if len(fields) == 0 && unread == "" {
		// A write that carries no prose (a status change, an empty note) gives the check nothing
		// to read and nothing to record.
		return
	}
	route := kept.route.Method + " " + kept.route.Pattern
	var fault error
	if carrier, ok := input.(previousVersionCarrier); ok {
		fault = carrier.previousUnread()
	}
	if fault != nil {
		slog.Warn("dispatch: prepare a write for the writing check", "route", route, "error", fault)
	}
	policy := kept.route.Writing
	event := store.WritingCheckEvent{
		Route: kept.route.Pattern, Method: kept.route.Method, ActorKind: actor.Kind, ActorID: actor.ID,
		TokenID: writingCheckTokenID(r, actor),
	}
	if actor.Act != nil {
		event.ActSession = actor.Act.Session
	}
	if fault != nil {
		event.Detail = "the previous wording could not be read: " + fault.Error()
	}
	reader, err := s.writingCheckReader(r.Context(), r, policy.Reader, actor, input)
	if err != nil {
		// The write is let through unread: the check never fails closed.
		slog.Warn("dispatch: decide the reader of a write", "route", route, "error", err)
		event.Detail = strings.TrimSpace(event.Detail + " the reader could not be decided: " + err.Error())
	}
	event.Reader = reader
	switch exemption := writingCheckExemption(actor); {
	case personTypedWrite(r):
		event.Outcome = store.WritingCheckExemptPersonTyped
	case generatedText(r, policy):
		event.Outcome = store.WritingCheckExemptGenerated
	case exemption != "":
		event.Outcome = exemption
	case reader == "":
		event.Outcome = store.WritingCheckExemptNoReader
	default:
		checker := wordsChecker(writingChecker)
		if s.checker != nil {
			checker = s.checker
		}
		result, panicked := checkWords(r.Context(), checker, fields)
		if panicked == nil {
			checkFields(&event, result, unread)
			break
		}
		logged := []any{"route", kept.route.Pattern, "method", kept.route.Method, "panic", panicked.value, "stack", string(panicked.stack)}
		if key := r.Header.Get(contracts.IdempotencyKeyHeader); key != "" {
			logged = append(logged, "idempotency_key", key)
		}
		slog.Error("dispatch: the writing check's checker failed on a write, which goes on", logged...)
		event.Outcome = store.WritingCheckFault
		event.Detail = strings.TrimSpace(event.Detail + " the checker panicked: " + panicked.value)
	}
	event.At = s.clock().Now()
	kept.add(event)
}

// checkFault is a panic of the writing check's checker: its value, and the stack it was raised on.
type checkFault struct {
	value string
	stack []byte
}

// checkWords runs checker over fields. A panic of the checker is answered as its fault rather than
// let fail the write: the checker reads an agent's text, whatever that text holds.
func checkWords(ctx context.Context, checker wordsChecker, fields []writingcheck.Field) (result writingcheck.Result, fault *checkFault) {
	defer func() {
		if recovered := recover(); recovered != nil {
			fault = &checkFault{value: fmt.Sprint(recovered), stack: debug.Stack()}
		}
	}()
	return checker.Check(ctx, fields), nil
}

// checkFields records on event what the check found in a write's fields: findings, with each
// rule broken and each field it stands in, or clean; and, for an upload whose file the check does
// not read, that file's type. The check runs no detector (writingChecker), so the checker answers
// a check with findings (writingcheck.OutcomeRefused), recorded as findings since nothing is
// refused, or a clean one.
func checkFields(event *store.WritingCheckEvent, result writingcheck.Result, unread string) {
	for _, finding := range result.Findings {
		if !slices.Contains(event.Rules, finding.Rule) {
			event.Rules = append(event.Rules, finding.Rule)
		}
		if !slices.Contains(event.Fields, finding.Field) {
			event.Fields = append(event.Fields, finding.Field)
		}
	}
	switch {
	case result.Outcome == writingcheck.OutcomeRefused:
		event.Outcome = store.WritingCheckFindings
		if unread != "" {
			event.Detail = "file of type " + unread + " not read"
		}
	case unread != "":
		event.Outcome = store.WritingCheckExemptUnreadUpload
		event.Detail = "file of type " + unread + " not read; the outcome of its summary: " + store.WritingCheckClean
	default:
		event.Outcome = store.WritingCheckClean
	}
}

// writingCheckTokenID is the personal token a write was made with, "" for any other credential:
// the token an actor's act names, else the one the actor's credential carries, else the one the
// request's caller presented where an earlier layer resolved it (keyedWrites). It resolves no
// credential of its own.
func writingCheckTokenID(r *http.Request, actor model.Actor) string {
	if actor.Act != nil && actor.Act.TokenID != "" {
		return actor.Act.TokenID
	}
	if actor.Credential != nil && actor.Credential.TokenID != "" {
		return actor.Credential.TokenID
	}
	if caller, ok := r.Context().Value(resolvedCallerKey{}).(resolvedCaller); ok && caller.actor.Credential != nil {
		return caller.actor.Credential.TokenID
	}
	return ""
}

// writingCheckRowsKey carries a write's writingCheckRows from the route's layer that records them
// (recordTakenWrites) to the check that decides them (writingCheck) and the keyed commit step that
// writes them (markRequestKeyCommitted).
type writingCheckRowsKey struct{}

// writingCheckRows are the rows the writing check decided for one write and has not yet written,
// and the route the write was mounted at, as its rows name it. The lock is for a commit step of
// the request's own background work, which may commit beside the handler.
type writingCheckRows struct {
	route  *apiRoute
	mu     sync.Mutex
	events []store.WritingCheckEvent
}

// add keeps event to be written.
func (kept *writingCheckRows) add(event store.WritingCheckEvent) {
	kept.mu.Lock()
	defer kept.mu.Unlock()
	kept.events = append(kept.events, event)
}

// take answers every row kept and keeps none: its caller writes them, or puts them back
// (giveBack) where its write did not take place.
func (kept *writingCheckRows) take() []store.WritingCheckEvent {
	if kept == nil {
		return nil
	}
	kept.mu.Lock()
	defer kept.mu.Unlock()
	events := kept.events
	kept.events = nil
	return events
}

// giveBack keeps again the rows a caller took and did not write, before any kept since.
func (kept *writingCheckRows) giveBack(events []store.WritingCheckEvent) {
	if kept == nil || len(events) == 0 {
		return
	}
	kept.mu.Lock()
	defer kept.mu.Unlock()
	kept.events = append(events, kept.events...)
}

// writingCheckRowsFrom is the rows ctx keeps for its write (recordTakenWrites), nil for a request
// served outside that layer.
func writingCheckRowsFrom(ctx context.Context) *writingCheckRows {
	kept, _ := ctx.Value(writingCheckRowsKey{}).(*writingCheckRows)
	return kept
}

// dropWritingCheck drops the rows the writing check kept for r, for a route that answers 2xx for a
// call that writes none of the words the check read. Call it before the transaction that would
// commit them (markRequestKeyCommitted).
func dropWritingCheck(r *http.Request) {
	writingCheckRowsFrom(r.Context()).take()
}

// recordTakenWrites is a write route's layer for the writing check's rows. Inside it, the first
// transaction of a keyed write that writes commits the rows the check kept for the write
// (writingCheck), in the statement that marks the write's key committed (markRequestKeyCommitted):
// the record commits with the write and costs it no statement or round trip. The layer writes the
// rows no such transaction took, an unkeyed write's, each in a transaction of its own
// (store.InsertWritingCheckEvent) once handler answered 2xx, and drops them on any other answer: a
// write the handler refused leaves no row, as it leaves no other. routeHandler puts it inside the
// keyed-write layer, so a replay of a keyed write, which runs no handler, records no row a second
// time. The insert runs on a context the client's
// going away does not cancel (outlivingTheClient), since the write it records has committed
// whatever the client does next: on a keyed write that is the keyed run's own context, which this
// layer runs inside and which is still live here, so the insert keeps the run's bound.
func (s *server) recordTakenWrites(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		route, _ := mountedRoute(r.Context())
		kept := &writingCheckRows{route: route}
		answer := &statusWriter{ResponseWriter: w}
		handler(answer, r.WithContext(context.WithValue(r.Context(), writingCheckRowsKey{}, kept)))
		events := kept.take()
		if status := answer.answered(); len(events) == 0 || status < 200 || status >= 300 {
			return
		}
		ctx := outlivingTheClient(r)
		for _, event := range events {
			s.recordWritingCheck(ctx, event)
		}
	}
}

// writingCheckState is the body of GET /api/v1/writing-check and /api/v2/writing-check: the check
// as this process runs it.
type writingCheckState struct {
	// Rules is the structure rules the check applies: the bundle's.
	Rules []string `json:"rules"`
	// RulesLeftOut is every rule the check does not apply, with why.
	RulesLeftOut []writingCheckRuleLeftOut `json:"rules_left_out"`
	Detector     writingCheckDetector      `json:"detector"`
	// BundleModelID is the model id the bundle was measured with, "" while it pins none.
	BundleModelID string `json:"bundle_model_id"`
	// Refuses is whether the check refuses a write: always false. The check records what it
	// finds and lets every write through.
	Refuses bool `json:"refuses"`
}

// writingCheckRuleLeftOut is one rule the check does not apply.
type writingCheckRuleLeftOut struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// writingCheckDetector is why the check runs no phrase detector.
type writingCheckDetector struct {
	Reason string `json:"reason"`
}

// writingCheckDetectorOff is why the check runs no detector.
const writingCheckDetectorOff = "the phrase detector's code ships with this server, and this check does not run it"

// writingCheckStateNow is what GET /writing-check answers: the check as this process runs it.
func writingCheckStateNow() writingCheckState {
	state := writingCheckState{
		Rules: []string{}, RulesLeftOut: []writingCheckRuleLeftOut{},
		Detector: writingCheckDetector{Reason: writingCheckDetectorOff}, BundleModelID: writingcheck.BundleModelID,
	}
	for _, rule := range rules.All() {
		measured := slices.IndexFunc(writingcheck.MeasuredOff, func(m writingcheck.RuleMeasurement) bool { return m.ID == rule.ID })
		switch {
		case measured >= 0:
			state.RulesLeftOut = append(state.RulesLeftOut, writingCheckRuleLeftOut{rule.ID, writingcheck.MeasuredOff[measured].Reason})
		case !slices.Contains(writingcheck.EnabledRules, rule.ID):
			state.RulesLeftOut = append(state.RulesLeftOut, writingCheckRuleLeftOut{rule.ID, "the bundle does not enable it"})
		default:
			state.Rules = append(state.Rules, rule.ID)
		}
	}
	for _, omission := range rules.LeftOut {
		state.RulesLeftOut = append(state.RulesLeftOut, writingCheckRuleLeftOut{omission.ID, omission.Reason})
	}
	return state
}

// getWritingCheck is GET /api/v1/writing-check and /api/v2/writing-check.
func (s *server) getWritingCheck(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	WriteJSON(w, http.StatusOK, writingCheckStateNow())
}

// addedMarkdownBlocks is the Markdown of the blocks of next that previous does not hold, compared
// as sets: what a new version uploaded whole adds to the document, which is all the check reads of
// it. The blocks are split by blank lines, with each list item, heading and table row a block of
// its own and a fenced code block kept whole (markdownBlocks). A table row is given as its cells,
// one paragraph each, so a lone row reads as the cells' text.
func addedMarkdownBlocks(previous, next string) string {
	held := map[string]bool{}
	for _, block := range markdownBlocks(previous) {
		held[block] = true
	}
	var added []string
	for _, block := range markdownBlocks(next) {
		if held[block] {
			continue
		}
		held[block] = true
		if strings.HasPrefix(block, "|") {
			added = append(added, tableRowCells(block)...)
			continue
		}
		added = append(added, block)
	}
	return strings.Join(added, "\n\n")
}

// markdownBlocks splits markdown into its blocks (addedMarkdownBlocks), each with the indentation
// of its first line taken off its every line.
func markdownBlocks(markdown string) []string {
	var blocks, current []string
	fence := ""
	flush := func() {
		if len(current) == 0 {
			return
		}
		indent := len(current[0]) - len(strings.TrimLeft(current[0], " \t"))
		for index, line := range current {
			trim := min(indent, len(line)-len(strings.TrimLeft(line, " \t")))
			current[index] = strings.TrimRight(line[trim:], " \t")
		}
		blocks = append(blocks, strings.Join(current, "\n"))
		current = nil
	}
	for _, line := range strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if fence != "" {
			current = append(current, line)
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
				flush()
			}
			continue
		}
		if opener := codeFence(trimmed); opener != "" {
			flush()
			fence = opener
			current = append(current, line)
			continue
		}
		if trimmed == "" {
			flush()
			continue
		}
		single := strings.HasPrefix(trimmed, "|") || strings.HasPrefix(trimmed, "#")
		if single || opensListItem(trimmed) {
			flush()
		}
		current = append(current, line)
		if single {
			flush()
		}
	}
	flush()
	return blocks
}

// opensListItem reports whether a line, its indentation taken off, opens a list item: a bullet
// (-, *, +) or a number followed by . or ), then a space.
func opensListItem(trimmed string) bool {
	if len(trimmed) >= 2 && strings.ContainsRune("-*+", rune(trimmed[0])) && trimmed[1] == ' ' {
		return true
	}
	digits := len(trimmed) - len(strings.TrimLeft(trimmed, "0123456789"))
	return digits > 0 && digits < 10 && len(trimmed) > digits+1 &&
		(trimmed[digits] == '.' || trimmed[digits] == ')') && trimmed[digits+1] == ' '
}

// tableRowCells is a table row's cells, each trimmed, the delimiter row's none.
func tableRowCells(row string) []string {
	var cells []string
	for _, cell := range strings.Split(strings.Trim(row, "|"), "|") {
		cell = strings.TrimSpace(cell)
		if strings.Trim(cell, "-: ") == "" {
			continue
		}
		cells = append(cells, cell)
	}
	return cells
}

// previousDocumentMarkdown is the Markdown of the newest version a document has saved, "" where
// it has none: what a new version uploaded whole is compared with (addedMarkdownBlocks). It reads
// on pool, the one the write took through readyPool, before the write's transaction opens.
func previousDocumentMarkdown(ctx context.Context, pool *store.Pool, artifactID string) (string, error) {
	var markdown string
	err := pool.QueryRow(ctx, `
		select coalesce((select markdown from artifact_versions
			where artifact_id = $1 and markdown is not null order by number desc limit 1), '')
	`, artifactID).Scan(&markdown)
	if err != nil {
		return "", fmt.Errorf("read the document's newest version for the writing check: %w", err)
	}
	return markdown, nil
}
