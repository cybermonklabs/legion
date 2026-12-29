package main

// Reports name events and addressees but never print row text.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	parityWriteP95LimitMs = 500
	parityWriteP99LimitMs = 2000
)

type parityStep struct {
	Dir            string
	SeedMaxEventID int64
	WindowStart    time.Time
	IDs            []replayIDRow
	OutboxWait     string
	Refused        []replayRefusedWrite
}

// Without a seed boundary, replay events cannot be distinguished from seed events.
func readParityStep(dir string) (parityStep, error) {
	b, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		return parityStep{}, fmt.Errorf("step %s: %w", dir, err)
	}
	var meta struct {
		WindowStart time.Time `json:"window_start"`
		Replay      *struct {
			SeedMaxEventID *int64            `json:"replay_seed_max_event_id"`
			OutboxWait     *replayOutboxWait `json:"outbox_wait"`
		} `json:"replay"`
	}
	if err := json.Unmarshal(b, &meta); err != nil {
		return parityStep{}, fmt.Errorf("step %s: meta.json: %w", dir, err)
	}
	if meta.Replay == nil || meta.Replay.SeedMaxEventID == nil {
		return parityStep{}, fmt.Errorf("step %s: meta.json names no replay.replay_seed_max_event_id, so its replayed events cannot be told from the seed's; run the step again with a loadgen that records it", dir)
	}
	f, err := os.Open(filepath.Join(dir, replayIDsFile))
	if err != nil {
		return parityStep{}, fmt.Errorf("step %s: %w", dir, err)
	}
	defer f.Close()
	ids, err := decodeReplayIDs(f)
	if err != nil {
		return parityStep{}, fmt.Errorf("step %s: %s: %w", dir, replayIDsFile, err)
	}
	step := parityStep{Dir: dir, SeedMaxEventID: *meta.Replay.SeedMaxEventID, WindowStart: meta.WindowStart, IDs: ids}
	if meta.Replay.OutboxWait != nil {
		step.OutboxWait = meta.Replay.OutboxWait.Ended
	}
	return step, nil
}

// A role's ID is the canonical project.name form that every spelling of the role reads as
// (contracts.CanonicalRole).
type parityAddressee struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

func (a parityAddressee) String() string { return a.Kind + ":" + a.ID }

func paritySessionOf(id string) parityAddressee {
	return parityAddressee{Kind: model.RecipientKindSession, ID: id}
}

func parityRoleOf(role string) parityAddressee {
	project, name, _ := contracts.CanonicalRole(role)
	return parityAddressee{Kind: model.RecipientKindRole, ID: project + "." + name}
}

type parityRow struct {
	Kind, Addressee, Reason string
	AtCommit                bool
}

func (r parityRow) addressee() parityAddressee {
	if r.Kind == model.RecipientKindRole {
		return parityRoleOf(r.Addressee)
	}
	return paritySessionOf(r.Addressee)
}

// Taken holds the session of each taken mention attempt, or "" for an unpinned role target.
type parityEvent struct {
	ID                               int64
	IssueKey, ArtifactID, ProjectKey string
	Issue, Document, Ask             string
	Seq                              int64
	Type, PayloadID                  string
	Notify                           bool
	ActorKind, ActorID               string
	Payload                          recipients.Payload
	CreatedAt, PublishedAt           time.Time
	Published, Refused               []string
	Marked                           bool
	Rows                             []parityRow
	Taken                            []string
}

func (ev parityEvent) routes() map[string]bool {
	event := recipients.Event{Type: ev.Type, Notify: ev.Notify, ActorKind: ev.ActorKind, ActorID: ev.ActorID, Payload: ev.Payload}
	if ev.IssueKey != "" {
		event.IssueKey = &ev.IssueKey
	}
	if ev.ArtifactID != "" {
		event.ArtifactID = &ev.ArtifactID
	}
	arms, err := recipients.Arms(event, events.StaticRecipientsRules, func(any) string { return "$1" })
	if err != nil {
		panic("recipients parity: the production rules are incomplete: " + err.Error())
	}
	routes := map[string]bool{}
	for _, arm := range arms {
		routes[arm.Route] = true
	}
	return routes
}

func (ev parityEvent) reasons() []string {
	var out []string
	for _, r := range ev.Rows {
		if r.AtCommit && !slices.Contains(out, r.Reason) {
			out = append(out, r.Reason)
		}
	}
	slices.Sort(out)
	return out
}

type parityRun struct {
	Step   parityStep
	Seed   map[[2]string]string
	Events []parityEvent
}

// Replay membership comes from the seed boundary, never from recipient marks.
func (r parityRun) replayed() []parityEvent {
	var out []parityEvent
	for _, ev := range r.Events {
		if ev.ID > r.Step.SeedMaxEventID {
			out = append(out, ev)
		}
	}
	slices.SortFunc(out, func(a, b parityEvent) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

var parityIDKinds = []string{idIssue, idArtifact, idComment, idAsk, idMessage}

func (r parityRun) logged() map[string]string {
	out := map[string]string{}
	put := func(kind, logged, local string) {
		if !slices.Contains(parityIDKinds, kind) {
			return
		}
		if old, ok := out[local]; !ok || logged < old {
			out[local] = logged
		}
	}
	for k, local := range r.Seed {
		put(k[0], k[1], local)
	}
	for _, row := range r.Step.IDs {
		put(row.Kind, row.LoggedID, row.LocalID)
	}
	return out
}

type parityKey struct {
	Owner, Type, PayloadID string
	Ordinal                int
}

func (k parityKey) String() string {
	return fmt.Sprintf("%s %s %s #%d", k.Owner, k.Type, cmp.Or(k.PayloadID, "-"), k.Ordinal)
}

func (r parityRun) keys() map[int64]parityKey {
	logged := r.logged()
	canonical := func(id string) string {
		if l, ok := logged[id]; ok && id != "" {
			return l
		}
		return id
	}
	type group struct{ owner, typ, payload string }
	groups := map[group][]parityEvent{}
	for _, ev := range r.replayed() {
		var owner string
		switch {
		case ev.IssueKey != "":
			owner = "issue:" + canonical(ev.IssueKey)
		case ev.ArtifactID != "":
			owner = "artifact:" + canonical(ev.ArtifactID)
		default:
			owner = "project:" + ev.ProjectKey
		}
		g := group{owner, ev.Type, canonical(ev.PayloadID)}
		groups[g] = append(groups[g], ev)
	}
	keys := make(map[int64]parityKey, len(r.Events))
	for g, evs := range groups {
		slices.SortFunc(evs, func(a, b parityEvent) int { return cmp.Or(cmp.Compare(a.Seq, b.Seq), cmp.Compare(a.ID, b.ID)) })
		for i, ev := range evs {
			keys[ev.ID] = parityKey{Owner: g.owner, Type: g.typ, PayloadID: g.payload, Ordinal: i}
		}
	}
	return keys
}

// Owner subjects, relay intent subjects and wildcards name no literal addressee.
func subjectAddressee(subject string) (parityAddressee, bool) {
	if session, ok := store.SessionOfSubject(subject); ok {
		return paritySessionOf(session), true
	}
	for _, form := range contracts.TopicForms(subject) {
		role, ok := strings.CutPrefix(form, contracts.RoleTopicPrefix)
		if !ok {
			continue
		}
		if project, name, legacy := contracts.CanonicalRole(role); !legacy && name != "*" && name != ">" {
			return parityAddressee{Kind: model.RecipientKindRole, ID: project + "." + name}, true
		}
	}
	return parityAddressee{}, false
}

func baseRecipients(ev parityEvent) map[parityAddressee]bool {
	set := map[parityAddressee]bool{}
	for _, subjects := range [][]string{ev.Published, ev.Refused} {
		for _, s := range subjects {
			if a, ok := subjectAddressee(s); ok {
				set[a] = true
			}
		}
	}
	return set
}

func headRecipients(ev parityEvent) map[parityAddressee]bool {
	set := map[parityAddressee]bool{}
	for _, r := range ev.Rows {
		if r.AtCommit {
			set[r.addressee()] = true
		}
	}
	return set
}

// The batch skips the copy to a mentioned session, to the role that session holds and to a role
// whose own mention was taken.
func takeOut(recorded, named map[parityAddressee]bool, taken []string) (sessions, roles int) {
	seen := map[string]bool{}
	for _, id := range taken {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		a := paritySessionOf(id)
		if recorded[a] || named[a] {
			delete(recorded, a)
			delete(named, a)
			sessions++
		}
	}
	for a := range named {
		if a.Kind == model.RecipientKindRole && !recorded[a] {
			delete(named, a)
			roles++
		}
	}
	return sessions, roles
}

const (
	parityChangeClaim   = "claim"
	parityChangeRoute   = "route"
	parityChangeFollow  = "follow"
	parityChangeLeave   = "leave"
	parityChangeCredit  = "credit"
	parityChangeComment = "comment"
	parityChangeMention = "mention"
)

// GainedOrLost is false for a claim or route that moved from one holder to another.
type parityChange struct {
	At                                    time.Time
	Kind                                  string
	Issue, Thread, Comment, Ask, Document string
	Names                                 []parityAddressee
	GainedOrLost                          bool
}

func (c parityChange) String() string {
	where := "on " + c.Issue
	switch {
	case c.Kind == parityChangeComment && c.Ask != "":
		where = "in the thread of ask " + c.Ask + " on " + c.Issue
	case c.Kind == parityChangeComment:
		where = "in thread " + c.Thread + " of " + c.Issue
	case c.Kind == parityChangeMention:
		where = "of comment " + c.Comment + " failed"
	case c.Ask != "":
		where = "of ask " + c.Ask + " on " + c.Issue
	case c.Thread != "":
		where = "of thread " + c.Thread + " on " + c.Issue
	case c.Document != "":
		where = "of document " + c.Document
	}
	return fmt.Sprintf("%s %s at %s", c.Kind, where, c.At.UTC().Format(time.RFC3339Nano))
}

type parityInput struct {
	Base, Head      parityRun
	Changes         []parityChange
	PrimaryDocument map[string]string
	DocumentCredits map[string][]string
}

func (in parityInput) concerns(c parityChange, ev parityEvent, routes map[string]bool) bool {
	admits := func(arms ...string) bool {
		return slices.ContainsFunc(arms, func(arm string) bool { return routes[arm] })
	}
	switch c.Kind {
	case parityChangeMention:
		return c.Comment != "" && c.Comment == ev.PayloadID && strings.HasPrefix(ev.Type, "comment.")
	case parityChangeClaim:
		return admits("2") && c.Issue != "" && c.Issue == ev.Issue
	case parityChangeRoute:
		return admits("1") && c.Issue != "" && c.Issue == ev.Issue
	case parityChangeFollow, parityChangeLeave, parityChangeComment:
		if c.Ask != "" {
			return admits("5") && c.Ask == ev.Ask
		}
		return admits("3", "4a", "4b", "4c") && c.Thread != "" && c.Thread == recipients.EventThread(ev.Type, ev.Payload)
	case parityChangeCredit:
		return c.Document != "" && (admits("3") && c.Document == in.PrimaryDocument[ev.Issue] ||
			admits("4a", "4b", "4f") && c.Document == ev.Document)
	}
	return false
}

// Arm 3 reads primary-document credits only when the issue has no route and no session claimant.
// Arms 4a and 4b omit the event document's credits while a session claims the issue and hears the
// event (recipients.TellsClaimant).
func (in parityInput) apart(b, h parityEvent, a parityAddressee) (string, bool) {
	within := func(at time.Time) bool { return at.After(b.CreatedAt) && !at.After(b.PublishedAt) }
	routes := b.routes()
	for _, c := range in.Changes {
		if within(c.At) && in.concerns(c, b, routes) && slices.Contains(c.Names, a) {
			return c.String(), true
		}
	}
	if a.Kind != model.RecipientKindSession {
		return "", false
	}
	headCredit := slices.ContainsFunc(h.Rows, func(r parityRow) bool {
		return r.AtCommit && r.Reason == model.RecipientReasonCredit && r.addressee() == a
	})
	credits := func(document string) bool {
		return document != "" && (headCredit || slices.Contains(in.DocumentCredits[document], a.ID))
	}
	spec := routes["3"] && credits(in.PrimaryDocument[b.Issue])
	claimed := (routes["4a"] || routes["4b"]) && recipients.TellsClaimant(b.Type, b.ActorKind, b.IssueKey != "") && credits(b.Document)
	for _, c := range in.Changes {
		if within(c.At) && c.GainedOrLost && c.Issue != "" && c.Issue == b.Issue && (spec || claimed && c.Kind == parityChangeClaim) {
			return c.String() + ", and the addressee is a credit", true
		}
	}
	return "", false
}

const (
	paritySideBase         = "base only"
	paritySideHead         = "head only"
	paritySidePublishedRow = "published row"
	paritySideSentNoRow    = "sent, no row"
	paritySideRowNotSent   = "row, not sent"
)

type parityDifference struct {
	Addressee parityAddressee `json:"addressee"`
	Side      string          `json:"side"`
	Change    string          `json:"change,omitempty"`
}

func (d parityDifference) String() string {
	s := d.Addressee.String() + " " + d.Side
	if d.Change != "" {
		s += ", change: " + d.Change
	}
	return s
}

type parityEventDiff struct {
	Event       string             `json:"event"`
	Differences []parityDifference `json:"differences"`
}

type parityPercentiles struct {
	Count int   `json:"count"`
	P95   int64 `json:"p95_ms"`
	P99   int64 `json:"p99_ms"`
}

const (
	parityLatencyWithin   = "within"
	parityLatencyOver     = "OVER"
	parityLatencyUnjudged = "unjudged"
)

// Verdict is the one judgment of a write family, which the text prints and recipients-parity.sh
// reads from the JSON: unjudged where the head has no sample of it.
type parityLatency struct {
	Family  string             `json:"family"`
	Base    *parityPercentiles `json:"base"`
	Head    *parityPercentiles `json:"head"`
	Verdict string             `json:"verdict"`
}

type parityReport struct {
	Compared         int               `json:"compared"`
	ByType           map[string]int    `json:"compared_by_type"`
	ByReason         map[string]int    `json:"compared_by_reason"`
	SessionsTakenOut int               `json:"sessions_taken_out"`
	RolesTakenOut    int               `json:"roles_taken_out"`
	SetAsideBase     int               `json:"set_aside_base"`
	SetAsideHead     int               `json:"set_aside_head"`
	Refused          int               `json:"refused"`
	RefusedDiffer    []string          `json:"refused_differ"`
	BaseOutboxWait   string            `json:"base_outbox_wait"`
	HeadOutboxWait   string            `json:"head_outbox_wait"`
	Differing        []parityEventDiff `json:"differing"`
	Moved            []parityEventDiff `json:"moved"`
	UnmatchedBase    []string          `json:"unmatched_base"`
	UnmatchedHead    []string          `json:"unmatched_head"`
	SendsDiffer      []parityEventDiff `json:"sends_differ"`
	HeadUnpublished  []string          `json:"head_unpublished"`
	NoMark           []string          `json:"no_mark"`
	RowsPerEvent     map[int]int       `json:"rows_per_event"`
	Latency          []parityLatency   `json:"latency"`
	Failed           bool              `json:"failed"`
}

// An empty comparison proves nothing; a non-quiet wait can omit events the outbox still owes.
// Commit-time moves are reported separately and do not fail parity.
func (r *parityReport) failed() bool {
	return r.Compared == 0 || r.BaseOutboxWait != replayOutboxQuiet || r.HeadOutboxWait != replayOutboxQuiet ||
		len(r.Differing)+len(r.UnmatchedBase)+len(r.UnmatchedHead)+len(r.SendsDiffer)+len(r.HeadUnpublished)+len(r.NoMark)+len(r.RefusedDiffer) > 0
}

func compareParity(in parityInput) *parityReport {
	r := &parityReport{
		ByType: map[string]int{}, ByReason: map[string]int{}, RowsPerEvent: map[int]int{},
		BaseOutboxWait: in.Base.Step.OutboxWait, HeadOutboxWait: in.Head.Step.OutboxWait,
		Refused: len(in.Head.Step.Refused), RefusedDiffer: refusedDiffer(in.Base.Step.Refused, in.Head.Step.Refused),
		Differing: []parityEventDiff{}, Moved: []parityEventDiff{}, UnmatchedBase: []string{}, UnmatchedHead: []string{},
		SendsDiffer: []parityEventDiff{}, HeadUnpublished: []string{}, NoMark: []string{}, Latency: []parityLatency{},
	}
	baseKeys, headKeys := in.Base.keys(), in.Head.keys()
	heads := in.Head.replayed()
	headOf := make(map[parityKey]parityEvent, len(heads))
	for _, h := range heads {
		headOf[headKeys[h.ID]] = h
	}
	matched := map[int64]bool{}
	for _, b := range in.Base.replayed() {
		key := baseKeys[b.ID]
		h, ok := headOf[key]
		if !ok {
			r.UnmatchedBase = append(r.UnmatchedBase, fmt.Sprintf("%s (base %d)", key, b.ID))
			continue
		}
		matched[h.ID] = true
		name := fmt.Sprintf("%s (base %d, head %d)", key, b.ID, h.ID)
		if b.PublishedAt.IsZero() {
			r.SetAsideBase++
			if h.PublishedAt.IsZero() {
				r.SetAsideHead++
			}
			continue
		}
		if h.PublishedAt.IsZero() {
			r.HeadUnpublished = append(r.HeadUnpublished, name)
		}
		r.Compared++
		r.ByType[b.Type]++
		for _, reason := range h.reasons() {
			r.ByReason[reason]++
		}
		recorded, named := baseRecipients(b), headRecipients(h)
		if len(b.Taken)+len(h.Taken) > 0 {
			sessions, roles := takeOut(recorded, named, append(slices.Clone(b.Taken), h.Taken...))
			r.SessionsTakenOut += sessions
			r.RolesTakenOut += roles
		}
		var counted, moved []parityDifference
		for _, a := range sortedUnion(recorded, named) {
			if recorded[a] == named[a] {
				continue
			}
			d := parityDifference{Addressee: a, Side: paritySideHead}
			if recorded[a] {
				d.Side = paritySideBase
			}
			if change, ok := in.apart(b, h, a); ok {
				d.Change = change
				moved = append(moved, d)
			} else {
				counted = append(counted, d)
			}
		}
		counted = append(counted, publishedRows(h)...)
		if len(counted) > 0 {
			r.Differing = append(r.Differing, parityEventDiff{Event: name, Differences: counted})
		}
		if len(moved) > 0 {
			r.Moved = append(r.Moved, parityEventDiff{Event: name, Differences: moved})
		}
	}
	for _, h := range heads {
		name := fmt.Sprintf("%s (head %d)", headKeys[h.ID], h.ID)
		if !matched[h.ID] {
			r.UnmatchedHead = append(r.UnmatchedHead, name)
		}
		if !h.Marked {
			r.NoMark = append(r.NoMark, name)
		}
		r.RowsPerEvent[len(headRecipients(h))]++
		if h.PublishedAt.IsZero() {
			continue
		}
		if diffs := sendsAgainstRows(h); len(diffs) > 0 {
			r.SendsDiffer = append(r.SendsDiffer, parityEventDiff{Event: name, Differences: diffs})
		}
	}
	r.Failed = r.failed()
	return r
}

// The isolated replay expects the catch-up pass to write published rows only for events that no head
// build marked, though the pass also writes them for a marked event that an older build published.
func publishedRows(h parityEvent) []parityDifference {
	var out []parityDifference
	if !h.Marked {
		return nil
	}
	for _, row := range h.Rows {
		if row.Reason == model.RecipientReasonPublished {
			out = append(out, parityDifference{Addressee: row.addressee(), Side: paritySidePublishedRow})
		}
	}
	return out
}

func sendsAgainstRows(h parityEvent) []parityDifference {
	sent, rows := baseRecipients(h), headRecipients(h)
	if len(h.Taken) > 0 {
		takeOut(sent, rows, h.Taken)
	}
	var out []parityDifference
	for _, a := range sortedUnion(sent, rows) {
		switch {
		case sent[a] && !rows[a]:
			out = append(out, parityDifference{Addressee: a, Side: paritySideSentNoRow})
		case rows[a] && !sent[a]:
			out = append(out, parityDifference{Addressee: a, Side: paritySideRowNotSent})
		}
	}
	return append(out, publishedRows(h)...)
}

func sortedUnion(a, b map[parityAddressee]bool) []parityAddressee {
	set := maps.Clone(a)
	maps.Copy(set, b)
	return slices.SortedFunc(maps.Keys(set), func(x, y parityAddressee) int { return strings.Compare(x.String(), y.String()) })
}

var parityWriteMethods = []string{"POST", "PUT", "PATCH", "DELETE"}

func parityLatencies(base, head latencyLog) []parityLatency {
	families := map[routeKey]bool{}
	for _, l := range []latencyLog{base, head} {
		for k := range l.routes {
			if slices.Contains(parityWriteMethods, k.method) {
				families[k] = true
			}
		}
	}
	percentiles := func(l latencyLog, k routeKey) *parityPercentiles {
		rl := l.routes[k]
		if rl == nil || len(rl.elapsed) == 0 {
			return nil
		}
		return &parityPercentiles{Count: len(rl.elapsed), P95: nearestRank(rl.elapsed, 95), P99: nearestRank(rl.elapsed, 99)}
	}
	out := []parityLatency{}
	for _, k := range slices.SortedFunc(maps.Keys(families), func(a, b routeKey) int { return strings.Compare(a.String(), b.String()) }) {
		row := parityLatency{Family: k.String(), Base: percentiles(base, k), Head: percentiles(head, k), Verdict: parityLatencyWithin}
		switch {
		case row.Head == nil:
			row.Verdict = parityLatencyUnjudged
		case row.Head.P95 > parityWriteP95LimitMs || row.Head.P99 > parityWriteP99LimitMs:
			row.Verdict = parityLatencyOver
		}
		out = append(out, row)
	}
	return out
}

func (r *parityReport) write(w io.Writer) {
	p := func(format string, args ...any) { fmt.Fprintf(w, format+"\n", args...) }
	list := func(title string, events []string) {
		p("%s: %d", title, len(events))
		for _, e := range events {
			p("  %s", e)
		}
	}
	diffs := func(title string, events []parityEventDiff) {
		p("%s: %d", title, len(events))
		for _, e := range events {
			parts := make([]string, len(e.Differences))
			for i, d := range e.Differences {
				parts[i] = d.String()
			}
			p("  %s: %s", e.Event, strings.Join(parts, "; "))
		}
	}
	p("compared events: %d", r.Compared)
	for _, t := range slices.Sorted(maps.Keys(r.ByType)) {
		p("  %s: %d", t, r.ByType[t])
	}
	reasons := []string{}
	for _, reason := range slices.Sorted(maps.Keys(r.ByReason)) {
		reasons = append(reasons, fmt.Sprintf("%s %d", reason, r.ByReason[reason]))
	}
	p("by reason: %s", cmp.Or(strings.Join(reasons, ", "), "none"))
	p("taken out for a taken mention attempt: %d sessions, %d roles", r.SessionsTakenOut, r.RolesTakenOut)
	p("set aside: %d base events left unpublished, %d head events whose base event was also left unpublished", r.SetAsideBase, r.SetAsideHead)
	baseWait, headWait := cmp.Or(r.BaseOutboxWait, "none"), cmp.Or(r.HeadOutboxWait, "none")
	p("outbox wait ended: base %s, head %s", baseWait, headWait)
	p("writes refused as the product now refuses them, in no family's times: %d at the head", r.Refused)
	list("refused writes that one side alone lists, by the recording's event", r.RefusedDiffer)
	diffs("differing events", r.Differing)
	diffs("moved to commit time", r.Moved)
	list("unmatched base events", r.UnmatchedBase)
	list("unmatched head events", r.UnmatchedHead)
	diffs("head events whose sends and rows differ", r.SendsDiffer)
	list("head events left unpublished whose base event was published", r.HeadUnpublished)
	list("replayed head events with no mark", r.NoMark)
	p("head rows per event:")
	for _, n := range slices.Sorted(maps.Keys(r.RowsPerEvent)) {
		p("  %d rows: %d events", n, r.RowsPerEvent[n])
	}
	p("write families' server time in ms, held to p95 %d ms and p99 %d ms at the head:", parityWriteP95LimitMs, parityWriteP99LimitMs)
	cell := func(pc *parityPercentiles) string {
		if pc == nil {
			return "no request"
		}
		return fmt.Sprintf("p95 %d p99 %d (%d requests)", pc.P95, pc.P99, pc.Count)
	}
	for _, l := range r.Latency {
		p("  %s: base %s; head %s; %s", l.Family, cell(l.Base), cell(l.Head), l.Verdict)
	}
	if r.failed() {
		p("FAIL: %d compared, %d differing, %d unmatched, %d whose sends and rows differ, %d left unpublished, %d with no mark, %d refused on one side alone; outbox wait ended %s at the base and %s at the head",
			r.Compared, len(r.Differing), len(r.UnmatchedBase)+len(r.UnmatchedHead), len(r.SendsDiffer), len(r.HeadUnpublished), len(r.NoMark), len(r.RefusedDiffer), baseWait, headWait)
	} else {
		p("PASS")
	}
}

func runRecipientsParity(args []string) error { return recipientsParityTo(os.Stdout, args) }

func recipientsParityTo(stdout io.Writer, args []string) error {
	fs := flag.NewFlagSet("recipients-parity", flag.ContinueOnError)
	var ef endpointFlags
	ef.register(fs)
	baseDB := fs.String("base-db", "", "the database the base's replay step left (required)")
	headDB := fs.String("head-db", "", "the database the head's replay step left (required)")
	baseStep := fs.String("base-step", "", "the base's replay step directory: its meta.json, replay-ids.jsonl, summary.json and dispatch.log (required)")
	headStep := fs.String("head-step", "", "the head's replay step directory (required)")
	out := fs.String("out", "", "write the report as JSON to this file too")
	remeasure := fs.String("remeasure", "", "make the raw comparative report for writes or answers over -remeasure-base and -remeasure-head; every step needs a readable summary with no set_aside")
	remeasureBase := fs.String("remeasure-base", "", "the base's step directories of the figure measured again, comma-separated")
	remeasureHead := fs.String("remeasure-head", "", "the head's step directories of the figure measured again, comma-separated")
	var judgment parityLatencyJudgeOptions
	fs.StringVar(&judgment.figure, "judge-latency", "", "classify writes or answers from saved evidence without measuring")
	fs.StringVar(&judgment.base, "latency-base", "", "the measured base's full revision")
	fs.StringVar(&judgment.head, "latency-head", "", "the measured head's full revision")
	fs.StringVar(&judgment.rate, "latency-rate", "", "the measured replay rate F, as recorded")
	fs.StringVar(&judgment.window, "latency-window", "", "the measured window, as recorded; empty for the default")
	fs.StringVar(&judgment.source, "latency-source-revision", "", "the full revision containing this judgment code")
	fs.StringVar(&judgment.initial, "latency-initial", "", "a saved typed classification or judgment of this identity")
	fs.StringVar(&judgment.parity, "latency-parity", "", "the original parity.json containing initial write samples")
	fs.StringVar(&judgment.answers, "latency-answers-report", "", "the original head polls server-latency report")
	fs.StringVar(&judgment.report, "latency-report", "", "the preserved raw six-run comparative report")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if judgment.figure != "" {
		if *remeasure != "" {
			return errors.New("-judge-latency and -remeasure are separate modes")
		}
		judgment.out = *out
		return runParityLatencyJudgment(stdout, judgment)
	}
	if *remeasure != "" {
		if *remeasure != parityFigureWrites && *remeasure != parityFigureAnswers {
			return fmt.Errorf("-remeasure takes %s or %s, not %q", parityFigureWrites, parityFigureAnswers, *remeasure)
		}
		if *remeasureBase == "" || *remeasureHead == "" {
			return errors.New("-remeasure needs -remeasure-base and -remeasure-head")
		}
		base, err := readStepLatencies(strings.Split(*remeasureBase, ","))
		if err != nil {
			return err
		}
		head, err := readStepLatencies(strings.Split(*remeasureHead, ","))
		if err != nil {
			return err
		}
		if err := sameRefusedWrites(os.Stderr, strings.Split(*remeasureBase+","+*remeasureHead, ",")); err != nil {
			return err
		}
		return writeRemeasure(stdout, *remeasure, parityRemeasure(*remeasure, base, head))
	}
	for _, f := range []struct{ name, value string }{{"-base-db", *baseDB}, {"-head-db", *headDB}, {"-base-step", *baseStep}, {"-head-step", *headStep}} {
		if f.value == "" {
			return fmt.Errorf("%s is required", f.name)
		}
	}
	ep, err := ef.resolve()
	if err != nil {
		return err
	}
	var in parityInput
	ctx := context.Background()
	for _, side := range []struct {
		db, dir string
		head    bool
	}{{*baseDB, *baseStep, false}, {*headDB, *headStep, true}} {
		step, err := readParityStep(side.dir)
		if err != nil {
			return err
		}
		if step.Refused, err = readRefusedWrites(side.dir); err != nil {
			return err
		}
		u, err := withDatabase(ep.pg, side.db)
		if err != nil {
			return err
		}
		conn, err := connectWithoutStatementTimeout(ctx, u)
		if err != nil {
			return fmt.Errorf("database %s: %w", side.db, err)
		}
		run, err := readParityRun(ctx, conn, step, side.head)
		if err == nil && !side.head {
			if in.Changes, err = readParityChanges(ctx, conn, step.SeedMaxEventID); err == nil {
				in.PrimaryDocument, in.DocumentCredits, err = readParityCredits(ctx, conn, run.replayed())
			}
		}
		conn.Close(context.Background())
		if err != nil {
			return fmt.Errorf("database %s: %w", side.db, err)
		}
		if side.head {
			in.Head = run
		} else {
			in.Base = run
		}
	}
	report := compareParity(in)
	baseLog, err := readParityLatency(in.Base.Step)
	if err != nil {
		return err
	}
	headLog, err := readParityLatency(in.Head.Step)
	if err != nil {
		return err
	}
	report.Latency = parityLatencies(baseLog, headLog)
	report.write(stdout)
	if *out != "" {
		b, err := json.MarshalIndent(report, "", "  ")
		if err == nil {
			err = os.WriteFile(*out, append(b, '\n'), 0o644)
		}
		if err != nil {
			return fmt.Errorf("-out %s: %w", *out, err)
		}
	}
	if report.failed() {
		return errors.New("the comparison fails (above)")
	}
	return nil
}
