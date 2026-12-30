package textversions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const RulesVersion = store.TextVersionsRules

const (
	bodyFromEvent   = "event"
	bodyFromRow     = "row"
	bodyFromHistory = "history"
	bodyFromBlocks  = "blocks"
	bodyFromCut     = "cut"
)

var BodySources = []string{bodyFromEvent, bodyFromRow, bodyFromHistory, bodyFromBlocks, bodyFromCut}

const (
	kindIssue   = "issue"
	kindComment = "comment"
	kindMessage = "message"
	kindAsk     = "ask"
)

var ItemKinds = []string{kindIssue, kindComment, kindMessage, kindAsk}

var versionRules = map[string]rule{
	"issue.created":    issueCreated,
	"issue.updated":    issueRetitled,
	"issue.closed":     issueRetitled,
	"artifact.version": primaryDocumentVersion,
	"comment.created":  postVersion(kindComment, false),
	"comment.answered": postVersion(kindComment, false),
	"comment.edited":   postVersion(kindComment, true),
	"comment.deleted":  deletedPostVersion(kindComment),
	"message.created":  postVersion(kindMessage, false),
	"message.answered": postVersion(kindMessage, false),
	"message.edited":   postVersion(kindMessage, true),
	"message.deleted":  deletedPostVersion(kindMessage),
	"ask.opened":       askVersion,
	"ask.edited":       askVersion,
	"ask.answered":     askVersion,
}

var errUnreadablePayload = errors.New("the keyword rules cannot read this event's payload")

type postPayload struct {
	ID            string
	IssueKey      *string
	Body          string
	NoBody        bool
	BodyTruncated bool
}

func decodePayload(e event, payload any) error {
	if err := json.Unmarshal(e.Payload, payload); err != nil {
		return fmt.Errorf("%w: %v", errUnreadablePayload, err)
	}
	return nil
}

func declaredPayload[T any](e event) (T, error) {
	var zero T
	stored, err := model.DecodeEventPayload(e.Type, e.Payload)
	if err != nil {
		return zero, fmt.Errorf("%w: %v", errUnreadablePayload, err)
	}
	payload, ok := model.DecodedEventPayload(model.Event{Payload: stored}).(T)
	if !ok {
		return zero, fmt.Errorf("%w: a %s holds no %T", errUnreadablePayload, e.Type, zero)
	}
	return payload, nil
}

func holds(object json.RawMessage, member string) bool {
	value := model.StoredPayloadMembers(object)[member]
	return value != nil && string(value) != "null"
}

func missing(field string) error {
	return fmt.Errorf("%w: it has no %s", errUnreadablePayload, field)
}

func notUUID(field string) error {
	return fmt.Errorf("%w: its %s is not a uuid", errUnreadablePayload, field)
}

func isUUID(id string) bool {
	return len(id) == 36 && uuid.Validate(id) == nil
}

func newVersion(e event, kind, id string, issueKey *string) (version, error) {
	if e.Project == "" {
		return version{}, fmt.Errorf("%w: the event names no project", errUnreadablePayload)
	}
	return version{
		Kind:       kind,
		ID:         id,
		IssueKey:   issueKey,
		ProjectKey: e.Project,
		EventID:    e.ID,
		EventSeq:   e.Seq,
		StartedAt:  e.CreatedAt,
		BodyFrom:   bodyFromEvent,
	}, nil
}

func issueKeyOf(e event, p model.IssueEventPayload) (string, error) {
	switch {
	case p.Key != "":
		return p.Key, nil
	case e.IssueKey != nil && *e.IssueKey != "":
		return *e.IssueKey, nil
	}
	return "", missing("key")
}

func primaryDocumentOf(p model.IssueEventPayload) (*string, error) {
	switch {
	case p.PrimaryArtifactID == "":
		return nil, nil
	case !isUUID(p.PrimaryArtifactID):
		return nil, notUUID("primary_artifact_id")
	}
	return &p.PrimaryArtifactID, nil
}

func issueCreated(e event, _ latestVersion) (version, bool, error) {
	p, err := declaredPayload[model.IssueEventPayload](e)
	if err != nil {
		return version{}, false, err
	}
	key, err := issueKeyOf(e, p)
	if err != nil {
		return version{}, false, err
	}
	if !holds(e.Payload, "title") {
		return version{}, false, missing("title")
	}
	primary, err := primaryDocumentOf(p)
	if err != nil {
		return version{}, false, err
	}
	v, err := newVersion(e, kindIssue, key, &key)
	if err != nil {
		return version{}, false, err
	}
	v.Body = p.Title
	if primary != nil {
		first := int32(1)
		v.SpecArtifactID, v.SpecVersion = primary, &first
	}
	return v, true, nil
}

func issueRetitled(e event, latest latestVersion) (version, bool, error) {
	p, err := declaredPayload[model.IssueEventPayload](e)
	if err != nil {
		return version{}, false, err
	}
	key, err := issueKeyOf(e, p)
	if err != nil {
		return version{}, false, err
	}
	if !holds(e.Payload, "title") {
		return version{}, false, missing("title")
	}
	primary, err := primaryDocumentOf(p)
	if err != nil {
		return version{}, false, err
	}
	prior := latest(kindIssue, key)
	if prior != nil && prior.Body == p.Title {
		return version{}, false, nil
	}
	v, err := newVersion(e, kindIssue, key, &key)
	if err != nil {
		return version{}, false, err
	}
	v.Body = p.Title
	v.SpecArtifactID = primary
	if prior != nil && prior.SpecArtifactID != nil {
		v.SpecArtifactID, v.SpecVersion = prior.SpecArtifactID, prior.SpecVersion
	}
	return v, true, nil
}

func primaryDocumentVersion(e event, latest latestVersion) (version, bool, error) {
	if e.IssueKey == nil {
		return version{}, false, nil
	}
	p, err := declaredPayload[model.ArtifactVersionEventPayload](e)
	if err != nil {
		return version{}, false, err
	}
	if !holds(e.Payload, "artifact_id") {
		return version{}, false, missing("artifact_id")
	}
	if !isUUID(p.ArtifactID) {
		return version{}, false, notUUID("artifact_id")
	}
	if !holds(model.StoredPayloadMembers(e.Payload)["version"], "number") {
		return version{}, false, missing("version.number")
	}
	key := *e.IssueKey
	prior := latest(kindIssue, key)
	if prior != nil && prior.SpecArtifactID != nil && *prior.SpecArtifactID != p.ArtifactID {
		return version{}, false, nil
	}
	v, err := newVersion(e, kindIssue, key, &key)
	if err != nil {
		return version{}, false, err
	}
	number := int32(p.Version.Number)
	v.SpecArtifactID, v.SpecVersion = &p.ArtifactID, &number
	if prior != nil {
		v.Body, v.BodyFrom = prior.Body, prior.BodyFrom
	}
	return v, true, nil
}

func postVersion(kind string, onlyWhenChanged bool) rule {
	return func(e event, latest latestVersion) (version, bool, error) {
		p, issueKey, ok, err := decodePost(e, kind)
		if err != nil || !ok {
			return version{}, false, err
		}
		if p.NoBody {
			return version{}, false, missing("body")
		}
		if p.BodyTruncated && !isUUID(p.ID) {
			return version{}, false, notUUID("id")
		}
		if onlyWhenChanged && !p.BodyTruncated {
			if prior := latest(kind, p.ID); prior != nil && prior.Body == p.Body {
				return version{}, false, nil
			}
		}
		v, err := newVersion(e, kind, p.ID, issueKey)
		if err != nil {
			return version{}, false, err
		}
		v.Body, v.BodyTruncated = p.Body, p.BodyTruncated
		return v, true, nil
	}
}

func deletedPostVersion(kind string) rule {
	return func(e event, latest latestVersion) (version, bool, error) {
		p, issueKey, ok, err := decodePost(e, kind)
		if err != nil || !ok {
			return version{}, false, err
		}
		if prior := latest(kind, p.ID); prior != nil && prior.Body == "" {
			return version{}, false, nil
		}
		v, err := newVersion(e, kind, p.ID, issueKey)
		if err != nil {
			return version{}, false, err
		}
		return v, true, nil
	}
}

func decodePost(e event, kind string) (postPayload, *string, bool, error) {
	stored, err := model.DecodeEventPayload(e.Type, e.Payload)
	if err != nil {
		return postPayload{}, nil, false, fmt.Errorf("%w: %v", errUnreadablePayload, err)
	}
	var p postPayload
	switch post := model.DecodedEventPayload(model.Event{Payload: stored}).(type) {
	case model.CommentEventPayload:
		p = postPayload{ID: post.ID, IssueKey: post.IssueKey, Body: post.Body, NoBody: post.NoBody, BodyTruncated: post.BodyTruncated}
	case model.MessageEventPayload:
		p = postPayload{ID: post.ID, IssueKey: post.IssueKey, Body: post.Body, NoBody: post.NoBody, BodyTruncated: post.BodyTruncated}
	default:
		return postPayload{}, nil, false, fmt.Errorf("the keyword rules read no post from a %s event's %T", e.Type, post)
	}
	if p.ID == "" {
		return postPayload{}, nil, false, missing("id")
	}
	issueKey := p.IssueKey
	if issueKey == nil {
		issueKey = e.IssueKey
	}
	owned := issueKey != nil || kind == kindComment && (e.ArtifactID != nil || e.Project != "")
	return p, issueKey, owned, nil
}

func askVersion(e event, latest latestVersion) (version, bool, error) {
	stored, err := model.DecodeEventPayload(e.Type, e.Payload)
	if err != nil {
		return version{}, false, fmt.Errorf("%w: %v", errUnreadablePayload, err)
	}
	var ask model.Ask
	var noQuestion bool
	switch payload := model.DecodedEventPayload(model.Event{Payload: stored}).(type) {
	case model.AskEventPayload:
		ask, noQuestion = payload.Ask, payload.NoQuestion
	case model.AskAnsweredEventPayload:
		ask, noQuestion = payload.Ask, payload.NoQuestion
	case model.AskEditEventPayload:
		ask, noQuestion = payload.Ask, payload.NoQuestion
	default:
		return version{}, false, fmt.Errorf("the keyword rules read no ask from a %s event's %T", e.Type, payload)
	}
	if ask.ID == "" {
		return version{}, false, missing("id")
	}
	if noQuestion {
		return version{}, false, missing("question")
	}
	if e.AskBody == nil {
		return version{}, false, fmt.Errorf("the event of ask %s was read with no body, which readEventsQuery reads of every ask event (askBodySQL): a bug of the fill, not of the payload", ask.ID)
	}
	if prior := latest(kindAsk, ask.ID); prior != nil && prior.Body == *e.AskBody {
		return version{}, false, nil
	}
	issueKey := ask.IssueKey
	if issueKey == nil {
		issueKey = e.IssueKey
	}
	v, err := newVersion(e, kindAsk, ask.ID, issueKey)
	if err != nil {
		return version{}, false, err
	}
	v.Body = *e.AskBody
	return v, true, nil
}

type item struct{ kind, id string }

type decided struct {
	Versions []version
	Cut      int
	Bytes    int64
	Entries  int64
}

type batchBound struct {
	bytes, entries int64
}

func (d *decided) admit(bound batchBound, index int, bytes, entries int64) bool {
	if index > 0 && (d.Bytes+bytes > bound.bytes || d.Entries+entries > bound.entries) {
		return false
	}
	d.Bytes += bytes
	d.Entries += entries
	return true
}

func decideVersions(ctx context.Context, tx pgx.Tx, logger *slog.Logger, rules *ruleSet, reads *versionReads, events []event, bound batchBound) (decided, int, error) {
	var items []item
	named := map[item]bool{}
	var specs []specVersion
	measured := map[specVersion]bool{}
	measure := func(v *version) {
		if key, ok := v.spec(); ok && !measured[key] {
			measured[key] = true
			specs = append(specs, key)
		}
	}
	read := len(events)
	var unreadable error
	for index, e := range events {
		if index > 0 && e.ID <= events[index-1].ID {
			return decided{}, 0, fmt.Errorf("decide the keyword versions: event %d comes after event %d, out of id order", e.ID, events[index-1].ID)
		}
		apply, ok := rules.rules[e.Type]
		if !ok {
			continue
		}
		v, started, err := apply(e, noLatest)
		if err != nil {
			if !errors.Is(err, errUnreadablePayload) {
				return decided{}, 0, eventError(e, err)
			}
			read, unreadable = index, eventError(e, err)
			break
		}
		if !started {
			continue
		}
		if key := (item{v.Kind, v.ID}); !named[key] {
			named[key] = true
			items = append(items, key)
		}
		measure(&v)
	}
	events = events[:read]
	stored, err := latestVersions(ctx, tx, items)
	if err != nil {
		return decided{}, 0, err
	}
	for _, v := range stored {
		measure(v)
	}
	texts, err := readSpecVersions(ctx, tx, reads, specs)
	if err != nil {
		return decided{}, 0, err
	}
	d := &decider{tx: tx, logger: logger, rules: rules, reads: reads, stored: stored, batch: map[item]*version{}, specs: texts,
		tokens: map[uint64]struct{}{}}
	n := len(events)
	for index, e := range events {
		v, starts, err := d.start(ctx, e)
		if err != nil {
			return decided{}, 0, eventError(e, err)
		}
		size, err := d.size(e, v, starts)
		if err != nil {
			return decided{}, 0, eventError(e, err)
		}
		entries := d.entries(v, starts)
		if !d.out.admit(bound, index, size, entries) {
			n, unreadable = index, nil
			break
		}
		d.held = append(d.held, d.warnings...)
		d.warnings = d.warnings[:0]
		if starts {
			d.keep(v)
		}
		counted := countedEvent{bytes: size, entries: entries, versions: len(d.out.Versions), cut: d.out.Cut, warnings: len(d.held)}
		if key, ok := v.spec(); starts && ok {
			counted.spec, counted.hasSpec = key, true
		}
		d.counted = append(d.counted, counted)
	}
	kept, err := d.exactSpecs(ctx, bound)
	if err != nil {
		return decided{}, 0, err
	}
	if kept < n {
		n, unreadable = kept, nil
	}
	for _, w := range d.held {
		d.logger.Warn(w.message, w.args...)
	}
	return d.out, n, unreadable
}

func eventError(e event, err error) error {
	return fmt.Errorf("decide the keyword version of event %d (%s): %w", e.ID, e.Type, err)
}

type decider struct {
	tx       pgx.Tx
	logger   *slog.Logger
	rules    *ruleSet
	reads    *versionReads
	stored   map[item]*version
	before   map[int64]*version
	event    int64
	batch    map[item]*version
	firsts   map[item]int32
	specs    map[specVersion]specText
	out      decided
	warnings []warning
	held     []warning
	counted  []countedEvent
	tokens   map[uint64]struct{}
}

type warning struct {
	message string
	args    []any
}

func (d *decider) latest(kind, id string) *version {
	decidedHere, inBatch := d.batch[item{kind, id}]
	if d.before != nil {
		prior := d.before[d.event]
		if inBatch && (prior == nil || decidedHere.EventSeq > prior.EventSeq) {
			return decidedHere
		}
		return prior
	}
	if inBatch {
		return decidedHere
	}
	return d.stored[item{kind, id}]
}

func (d *decider) start(ctx context.Context, e event) (version, bool, error) {
	apply, ok := d.rules.rules[e.Type]
	if !ok {
		return version{}, false, nil
	}
	d.event = e.ID
	v, started, err := apply(e, d.latest)
	if err != nil || !started {
		return version{}, false, err
	}
	keep, err := d.complete(ctx, e, &v)
	if err != nil || !keep {
		return version{}, false, err
	}
	return v, true, nil
}

func (d *decider) complete(ctx context.Context, e event, v *version) (bool, error) {
	prior := d.latest(v.Kind, v.ID)
	switch v.Kind {
	case kindIssue:
		switch {
		case e.Type == "issue.created":
			if key, ok := v.spec(); ok {
				if made := d.specs[key].made; made == nil || !made.Equal(v.StartedAt) {
					d.warn("dispatch: the keyword fill found that the issue's create did not write version 1 of its primary document, which the issue's first version holds all the same",
						"issue", v.ID, "event_id", v.EventID, "artifact_id", key.artifact, "version_created_at", made, "event_created_at", v.StartedAt)
				}
			}
			return true, nil
		case prior == nil:
			return d.seedIssue(ctx, e, v)
		case e.Type == "artifact.version" && prior.SpecArtifactID == nil:
			rows, found, err := readIssueRows(ctx, d.tx, d.reads, v.ID, e.CreatedAt)
			if err != nil {
				return false, err
			}
			return found && rows.primary != nil && *rows.primary == *v.SpecArtifactID, nil
		}
	case kindComment, kindMessage:
		if !v.BodyTruncated {
			return true, nil
		}
		if err := d.wholeBody(ctx, e, v); err != nil {
			return false, err
		}
		if prior != nil && prior.Body == v.Body {
			return false, nil
		}
		if v.BodyFrom == bodyFromCut {
			d.warn("dispatch: the keyword fill found no source that holds the whole body its event cut, so the version keeps the event's text",
				"kind", v.Kind, "id", v.ID, "event_id", e.ID, "event_type", e.Type)
		}
		return true, nil
	}
	return true, nil
}

func (d *decider) size(e event, v version, starts bool) (int64, error) {
	size := e.PayloadBytes + e.RowBodyBytes
	if !starts {
		return size, nil
	}
	if v.BodyTruncated {
		size += max(int64(len(v.Body))-e.RowBodyBytes, 0)
	}
	if key, ok := v.spec(); ok {
		text, measured := d.specs[key]
		if !measured {
			return 0, fmt.Errorf("the issue's version names version %d of document %s, which the batch did not measure before its rules decided (readSpecVersions): a bug of the fill",
				key.number, key.artifact)
		}
		size += text.bytes
	}
	return size, nil
}

func (d *decider) keep(v version) {
	if v.BodyFrom == bodyFromCut {
		d.out.Cut++
	}
	d.out.Versions = append(d.out.Versions, v)
	key := item{v.Kind, v.ID}
	d.batch[key] = &v
	if _, kept := d.firsts[key]; !kept {
		if d.firsts == nil {
			d.firsts = map[item]int32{}
		}
		d.firsts[key] = v.EventSeq
	}
}

func (d *decider) firstSeq(kind, id string, seq int32) int32 {
	if first, kept := d.firsts[item{kind, id}]; kept {
		return first
	}
	return seq
}

func (d *decider) warn(message string, args ...any) {
	d.warnings = append(d.warnings, warning{message: message, args: args})
}

func (d *decider) flush() {
	for _, w := range d.warnings {
		d.logger.Warn(w.message, w.args...)
	}
	d.warnings = d.warnings[:0]
}

func (d *decider) seedIssue(ctx context.Context, e event, v *version) (bool, error) {
	rows, found, err := readIssueRows(ctx, d.tx, d.reads, v.ID, e.CreatedAt)
	if err != nil {
		return false, err
	}
	if !found {
		d.warn("dispatch: the keyword fill met an issue event that names an issue the log never created and the database does not hold; it starts no version",
			"issue", v.ID, "event_id", e.ID, "event_type", e.Type)
		return false, nil
	}
	if e.Type == "artifact.version" {
		if rows.primary == nil || *rows.primary != *v.SpecArtifactID {
			return false, nil
		}
		v.Body, v.BodyFrom = rows.title, bodyFromRow
	} else {
		if v.SpecArtifactID == nil {
			v.SpecArtifactID = rows.primary
		}
		if v.SpecArtifactID != nil && rows.primary != nil && *v.SpecArtifactID == *rows.primary {
			v.SpecVersion = rows.specVersion
			if key, ok := v.spec(); ok {
				if _, measured := d.specs[key]; !measured {
					d.specs[key] = specText{bytes: rows.specBytes, entries: rows.specEntries}
				}
			}
		}
	}
	d.warn("dispatch: the keyword fill found no earlier version of the issue in the log, so its version reads the issue's rows",
		"issue", v.ID, "event_id", e.ID, "event_type", e.Type, "body_from", v.BodyFrom)
	return true, nil
}

type issueRows struct {
	title       string
	primary     *string
	specVersion *int32
	specBytes   int64
	specEntries int64
}

func issueRowsQuery(form versions.Form) string {
	return `
	select i.title, a.id::text, s.number, coalesce(s.bytes, 0), coalesce(s.entries, 0)
	  from public.issues i
	  left join public.artifacts a on a.issue_key = i.key and a.is_primary
	  left join lateral (
	        select v.number, ` + form.DocumentSizeOf("v") + ` as bytes, ` + specStoredEntriesOf(form) + ` as entries
	          from public.artifact_versions v
	         where v.artifact_id = a.id and v.created_at <= $2
	         order by v.number desc
	         limit 1) s on true
	 where i.key = $1`
}

func readIssueRows(ctx context.Context, tx pgx.Tx, reads *versionReads, key string, at time.Time) (issueRows, bool, error) {
	var rows issueRows
	err := tx.QueryRow(ctx, reads.issueRows, key, at).Scan(&rows.title, &rows.primary, &rows.specVersion, &rows.specBytes, &rows.specEntries)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return issueRows{}, false, nil
	case err != nil:
		return issueRows{}, false, fmt.Errorf("read issue %s: %w", key, err)
	}
	return rows, true, nil
}

type specVersion struct {
	artifact string
	number   int32
}

func (v *version) spec() (specVersion, bool) {
	if v.SpecArtifactID == nil || v.SpecVersion == nil {
		return specVersion{}, false
	}
	return specVersion{artifact: *v.SpecArtifactID, number: *v.SpecVersion}, true
}

const latestVersionsQuery = `
	select l.kind, l.id, l.body, l.body_from, l.spec_artifact_id::text, l.spec_version
	  from unnest($1::text[], $2::text[]) as k (kind, id)
	  cross join lateral (
	        select v.kind, v.id, v.body, v.body_from, v.spec_artifact_id, v.spec_version
	          from public.search_text_versions v
	         where v.kind = k.kind and v.id = k.id
	         order by v.event_seq desc
	         limit 1) l`

func latestVersions(ctx context.Context, tx pgx.Tx, items []item) (map[item]*version, error) {
	latest := make(map[item]*version, len(items))
	if len(items) == 0 {
		return latest, nil
	}
	kinds := make([]string, len(items))
	ids := make([]string, len(items))
	for index, key := range items {
		kinds[index], ids[index] = key.kind, key.id
	}
	rows, err := tx.Query(ctx, latestVersionsQuery, kinds, ids)
	if err != nil {
		return nil, fmt.Errorf("read the latest keyword versions of %d items: %w", len(items), err)
	}
	defer rows.Close()
	for rows.Next() {
		var v version
		if err := rows.Scan(&v.Kind, &v.ID, &v.Body, &v.BodyFrom, &v.SpecArtifactID, &v.SpecVersion); err != nil {
			return nil, fmt.Errorf("read the latest keyword versions of %d items: %w", len(items), err)
		}
		latest[item{v.Kind, v.ID}] = &v
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the latest keyword versions of %d items: %w", len(items), err)
	}
	return latest, nil
}
