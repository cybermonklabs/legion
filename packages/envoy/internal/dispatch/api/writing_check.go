package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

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
// that took place is one row of writing_check_events. The check keeps the row on the request
// (keepWritingCheck), and the route's layer (recordTakenWrites) inserts it once the handler
// answered the write 2xx, outside the write's transaction, which has ended by then, and before the
// request ends. A write the route refused after the check - a closed issue, an unknown check, a
// delivery never made - records nothing, as it writes nothing else. A call that a route answers
// 2xx with none of the words the check read written records none either, since the route drops
// its rows first (dropWritingCheck): a delivery reply on an attempt already answered that posts
// nothing, an error report repeated on an attempt already failed, a document edit batch that
// leaves the document as it was, an approval request that stores no summary, a comment body PUT
// of the stored body, and a result retraction of a result already retracted.

// routeOf is the method and the pattern of the route r was served on: the route as it is
// mounted, at the version the request reached, never one rewritten to another version.
func routeOf(r *http.Request) (method, route string) {
	method, route, found := strings.Cut(r.Pattern, " ")
	if !found {
		method, route = r.Method, r.URL.Path
	}
	return method, route
}

// writingRouteOf is the prose policy of the route r was mounted at (routeRow.Writing), and the
// zero policy for a request no mount served: a handler a test calls directly.
func writingRouteOf(r *http.Request) writingRoute {
	if route, ok := mountedRoute(r.Context()); ok {
		return route.Writing
	}
	return writingRoute{}
}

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
// client's mark, not a credential: it changes no scope, owner or validation check, and each use
// is recorded with its session.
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

// unreadUploadCarrier is an upload whose file the check does not read: unreadUpload answers the
// file's media type, or "" for an upload the check reads.
type unreadUploadCarrier interface{ unreadUpload() string }

// writingCheck runs the writing check over the prose input carries (proseFieldsOf), for the write
// actor makes, and keeps its decision for the record of the write once it took place
// (keepWritingCheck). It refuses no write, so the write goes on whatever it finds. The decision,
// in order: a write a person typed (personTypedWrite) is exempt_person_typed; a plugin's
// generated reply (generatedText) is exempt_generated; a write the actor rule exempts
// (writingCheckExemption) records that exemption; a write no person reads (writingCheckReader) is
// exempt_no_reader; any other write is read by the structure rules. Every row names the person
// who reads the write. A write that carries no prose and no unread upload records nothing. Call it
// once input is decoded and actor resolved, and before any transaction, lock or write.
func (s *server) writingCheck(r *http.Request, actor model.Actor, input any, preparationFault ...error) {
	var fault error
	if len(preparationFault) > 0 {
		fault = preparationFault[0]
	}
	if fault != nil {
		method, route := routeOf(r)
		slog.Warn("dispatch: prepare a write for the writing check", "route", method+" "+route, "error", fault)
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
	policy := writingRouteOf(r)
	method, route := routeOf(r)
	event := store.WritingCheckEvent{
		Route: route, Method: method, ActorKind: actor.Kind, ActorID: actor.ID,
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
		slog.Warn("dispatch: decide the reader of a write", "route", method+" "+route, "error", err)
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
		checkFields(&event, writingChecker.Check(r.Context(), fields), unread)
	}
	s.keepWritingCheck(r, event)
}

// checkFields records on event what the check found in a write's fields: findings, with each
// rule broken and each field it stands in, or clean; and, for an upload whose file the check does
// not read, that file's type. The checker's own word for a check with findings
// (writingcheck.OutcomeRefused) is recorded as findings: nothing is refused.
func checkFields(event *store.WritingCheckEvent, result writingcheck.Result, unread string) {
	event.Outcome = result.Outcome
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
		event.Detail = "file of type " + unread + " not read; the outcome of its summary: " + result.Outcome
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
// (recordTakenWrites) to the check that decides them (keepWritingCheck).
type writingCheckRowsKey struct{}

// writingCheckRows are the rows the writing check decided for one write, kept until its handler
// has answered it.
type writingCheckRows struct {
	events []store.WritingCheckEvent
}

// writingCheckRowsFrom is the rows ctx keeps for its write (recordTakenWrites), nil for a request
// served outside that layer.
func writingCheckRowsFrom(ctx context.Context) *writingCheckRows {
	kept, _ := ctx.Value(writingCheckRowsKey{}).(*writingCheckRows)
	return kept
}

// keepWritingCheck keeps event, the check's decision about r's write, for the route's layer to
// record once the write took place (recordTakenWrites). A write served outside that layer, which
// no write route of the table is, has it recorded at once, as no answer of its own is read.
func (s *server) keepWritingCheck(r *http.Request, event store.WritingCheckEvent) {
	if kept := writingCheckRowsFrom(r.Context()); kept != nil {
		kept.events = append(kept.events, event)
		return
	}
	s.recordWritingCheck(r.Context(), event)
}

// dropWritingCheck drops the rows the writing check kept for r (keepWritingCheck), for a route that
// answers 2xx for a call that writes none of the words the check read: the calls the file's
// header names.
func dropWritingCheck(r *http.Request) {
	if kept := writingCheckRowsFrom(r.Context()); kept != nil {
		kept.events = nil
	}
}

// recordTakenWrites is a write route's layer for the writing check's rows: it records the rows
// the check kept for the write (keepWritingCheck) once handler answered it 2xx. routeHandler puts
// it inside the keyed-write layer, so a replay of a keyed write, which runs no handler, records no
// row a second time. A write the handler refused leaves no row, as it leaves no other: a refusal
// leaves every table as it found it. Every transaction of the handler has ended when it returns,
// so the insert takes a connection of its own. It runs on a context the client's going away does
// not cancel (outlivingTheClient), since the write it records has committed whatever the client
// does next: on a keyed write that is the keyed run's own context, which this layer runs inside
// and which is still live here, so the insert keeps the run's bound.
func (s *server) recordTakenWrites(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		kept := &writingCheckRows{}
		answer := &answerStatus{ResponseWriter: w}
		handler(answer, r.WithContext(context.WithValue(r.Context(), writingCheckRowsKey{}, kept)))
		if len(kept.events) == 0 || !answer.taken() {
			return
		}
		ctx := outlivingTheClient(r)
		for _, event := range kept.events {
			s.recordWritingCheck(ctx, event)
		}
	}
}

// answerStatus is a handler's writer that keeps the status the handler answered with.
type answerStatus struct {
	http.ResponseWriter
	// status is the first status the handler gave, 0 until it gives one.
	status int
}

func (w *answerStatus) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

// Unwrap is the writer this one wraps, for http.ResponseController.
func (w *answerStatus) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// taken reports whether the handler answered 2xx. A handler that gave no status, having written
// a body or nothing, is answered 200 by net/http, so it is taken too.
func (w *answerStatus) taken() bool {
	return w.status == 0 || (w.status >= 200 && w.status < 300)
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
// on the pool, before the write's transaction opens.
func (s *server) previousDocumentMarkdown(ctx context.Context, artifactID string) (string, error) {
	var markdown string
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select coalesce((select markdown from artifact_versions
			where artifact_id = $1 and markdown is not null order by number desc limit 1), '')
	`, artifactID).Scan(&markdown)
	if err != nil {
		return "", fmt.Errorf("read the document's newest version for the writing check: %w", err)
	}
	return markdown, nil
}
