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

var unchangingTypes = map[string]string{
	"issue.claimed":                             "an issue's claim is its state, not its text",
	"issue.released":                            "an issue's claim is its state, not its text",
	"issue.deployed":                            "an issue's deploy is its state, not its text",
	"issue.pull_request_attribution_changed":    "an issue's pull request is its state, not its text",
	"issue.pull_request_closed":                 "an issue's pull request is its state, not its text",
	"issue.role_holders_changed":                "an issue's role holders are its state, not its text",
	"child.added":                               "a child issue is its parent's state, not its text",
	"child.removed":                             "a child issue is its parent's state, not its text",
	"child.status":                              "a child's status is its parent's state, not its text",
	"artifact.created":                          "no primary document is created by it: an issue's spec rides issue.created",
	"artifact.renamed":                          "an issue's primary document is refused a rename (ARTIFACT_PRIMARY), and a name is no text the search reads",
	"artifact.removed":                          "it changes no issue's title or primary document version",
	"artifact.restored":                         "it changes no issue's title or primary document version: a primary document is never deleted, so never restored",
	"artifact.human_edited":                     "it changes no issue's title or primary document version",
	"artifact.approved":                         "it changes no issue's title or primary document version",
	"artifact.changes_requested":                "it changes no issue's title or primary document version",
	"document.retired":                          "a retirement writes no version of the document, so it changes no issue's title or primary document version",
	"references.published":                      "a late index publishes mentions without changing searchable text",
	"ask.resolved":                              "it leaves the ask's question, options and answer alone",
	"ask.handed_back":                           "it leaves the ask's question, options and answer alone: a reword before a hand-back is its own ask.edited",
	"ask.asked_of":                              "it leaves the ask's question, options and answer alone",
	"ask.anchor_refreshed":                      "it leaves the ask's question, options and answer alone",
	"ask.follower_added":                        "it leaves the ask's question, options and answer alone",
	"ask.follower_removed":                      "it leaves the ask's question, options and answer alone",
	"ask.rewriting":                             "it leaves the ask's question, options and answer alone: an applied rewrite is its own ask.edited",
	"ask.rewrite_failed":                        "it leaves the ask's question, options and answer alone",
	"thread.follower_added":                     "it leaves the thread's comments alone",
	"thread.follower_removed":                   "it leaves the thread's comments alone",
	"comment.resolved":                          "the comment's body does not change",
	"comment.reopened":                          "the comment's body does not change",
	"comment.anchor_refreshed":                  "the comment's body does not change",
	"comment.delivery":                          "the comment's body does not change",
	"suggestion.accepted":                       "the comment's body does not change: the suggestion changes the document through its own artifact.version",
	"suggestion.rejected":                       "the comment's body does not change",
	"message.delivery":                          "a message's delivery carries no text",
	"message.accepted":                          "a message's acceptance carries no text",
	"message.withdrawn":                         "a message's withdrawal carries no text",
	"role.undelivered":                          "a role's delivery carries no text",
	"block.repaired":                            "the document's own version carries the change",
	"block.invalid":                             "the document's own version carries the change",
	"result.recorded":                           "a result is not an issue, comment, message or ask",
	"result.retracted":                          "a result is not an issue, comment, message or ask",
	"check.state_changed":                       "a check's state is not an issue, comment, message or ask",
	"deploy.recorded":                           "a deploy is not an issue, comment, message or ask",
	"deploy.written":                            "a deploy is not an issue, comment, message or ask",
	"merge_bot.group_recorded":                  "a merge bot group is not an issue, comment, message or ask",
	"merge_window.stack_lending_changed":        "the merge window's stack lending is not an issue, comment, message or ask",
	"plan.recorded":                             "a plan record is not an issue, comment, message or ask",
	"step.recorded":                             "a step record is not an issue, comment, message or ask",
	"project.created":                           "a project is not an issue, comment, message or ask",
	"project.updated":                           "a project is not an issue, comment, message or ask",
	"project.access_changed":                    "a project's access is not an issue, comment, message or ask",
	"access_group.changed":                      "an access group is not an issue, comment, message or ask",
	"project.controller_changed":                "a project's controller binding changes no searchable text",
	"settings.architecture_source.updated":      "a setting is not an issue, comment, message or ask",
	"settings.project_default_assignee.updated": "a setting is not an issue, comment, message or ask",
	"settings.repo_project.updated":             "a setting is not an issue, comment, message or ask",
	"settings.spec_source.updated":              "a setting is not an issue, comment, message or ask",
	"architecture.synced":                       "an architecture sync is not an issue, comment, message or ask",
	"architecture.sync_failed":                  "an architecture sync is not an issue, comment, message or ask",
	"user_state.updated":                        "a person's state is not an issue, comment, message or ask",
	"user_agent_state.updated":                  "a person's state is not an issue, comment, message or ask",
	"user_thread_state.updated":                 "a person's state is not an issue, comment, message or ask",
	"subscription.remove_requested":             "a subscription is not an issue, comment, message or ask",
	"subscription.removed":                      "a subscription is not an issue, comment, message or ask",
	"handoff.recorded":                          "a handoff is not an issue, comment, message or ask",
	"decision.kept":                             "a kept decision is not an issue, comment, message or ask",
	"priority.updated":                          "a priority is not an issue, comment, message or ask",
	"github_repository.invalidated":             "repository authority changes no searchable text",
	"defect.recorded":                           "a defect is not searched as issue text",
	"defect.withdrawn":                          "a defect's disposition changes no searchable text",
	"evidence.standing_changed":                 "evidence standing changes no searchable text",
	"issue.approval_changed":                    "approval changes no issue title or document version",
	"issue.close_basis":                         "a close decision changes no searchable text",
	"issue.eligibility_changed":                 "eligibility changes no issue title or document version",
	"issue.goal_closed":                         "a goal's state changes no issue title or document version",
	"issue.goal_opened":                         "a goal's state changes no issue title or document version",
	"issue.labels_changed":                      "labels change no issue title or document version",
	"issue.mode_changed":                        "mode changes no issue title or document version",
	"issue.parent_changed":                      "an issue's parent is its state, not its text",
	"issue.status_changed":                      "status changes no issue title or document version",
	"merge_queue.entry_changed":                 "queue membership changes no searchable text",
	"pull_request.finalized":                    "a pull request outcome changes no searchable text",
	"pull_request.independent_pass_changed":     "review evidence changes no searchable text",
	"rank.committed":                            "rank changes no searchable text",
	"request.answered":                          "a request answer is not an answer to an ask",
	"review.ready_changed":                      "review readiness changes no searchable text",
	"session.fact_recorded":                     "a session fact changes no searchable text",
	"work.ci_failure":                           "a work check changes no searchable text",
	"work.obligation_cancelled":                 "a work obligation changes no searchable text",
	"work.obligation_decided":                   "a work obligation changes no searchable text",
	"work.obligation_opened":                    "a work obligation changes no searchable text",
	"work.plan_selected":                        "plan selection does not revise a primary document",
	"work.report_recorded":                      "a work report is not a comment, message or ask",
	"work.round_outcome":                        "a round outcome changes no searchable text",
	"work.session_cancelled":                    "a work session changes no searchable text",
	"work.session_cancel_delivered":             "a session delivery changes no searchable text",
	"work.session_requested":                    "a work session changes no searchable text",
	"work.task_terminal":                        "a task's disposition changes no searchable text",
}

var errUnreadablePayload = errors.New("the keyword rules cannot read this event's payload")

type issuePayload struct {
	Key               *string `json:"key"`
	Title             *string `json:"title"`
	PrimaryArtifactID *string `json:"primary_artifact_id"`
}

type artifactVersionPayload struct {
	ArtifactID *string `json:"artifact_id"`
	Version    *struct {
		Number *int32 `json:"number"`
		Size   int64  `json:"size"`
	} `json:"version"`
}

type postPayload struct {
	ID            *string `json:"id"`
	IssueKey      *string `json:"issue_key"`
	Body          *string `json:"body"`
	BodyTruncated bool    `json:"body_truncated"`
}

type askPayload struct {
	ID       *string `json:"id"`
	IssueKey *string `json:"issue_key"`
	Question *string `json:"question"`
}

func decodePayload(e event, payload any) error {
	if err := json.Unmarshal(e.Payload, payload); err != nil {
		return fmt.Errorf("%w: %v", errUnreadablePayload, err)
	}
	return nil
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

func issueKeyOf(e event, p issuePayload) (string, error) {
	switch {
	case p.Key != nil && *p.Key != "":
		return *p.Key, nil
	case e.IssueKey != nil && *e.IssueKey != "":
		return *e.IssueKey, nil
	}
	return "", missing("key")
}

func primaryDocumentOf(p issuePayload) (*string, error) {
	switch {
	case p.PrimaryArtifactID == nil || *p.PrimaryArtifactID == "":
		return nil, nil
	case !isUUID(*p.PrimaryArtifactID):
		return nil, notUUID("primary_artifact_id")
	}
	return p.PrimaryArtifactID, nil
}

func issueCreated(e event, _ latestVersion) (version, bool, error) {
	var p issuePayload
	if err := decodePayload(e, &p); err != nil {
		return version{}, false, err
	}
	key, err := issueKeyOf(e, p)
	if err != nil {
		return version{}, false, err
	}
	if p.Title == nil {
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
	v.Body = *p.Title
	if primary != nil {
		first := int32(1)
		v.SpecArtifactID, v.SpecVersion = primary, &first
	}
	return v, true, nil
}

func issueRetitled(e event, latest latestVersion) (version, bool, error) {
	var p issuePayload
	if err := decodePayload(e, &p); err != nil {
		return version{}, false, err
	}
	key, err := issueKeyOf(e, p)
	if err != nil {
		return version{}, false, err
	}
	if p.Title == nil {
		return version{}, false, missing("title")
	}
	primary, err := primaryDocumentOf(p)
	if err != nil {
		return version{}, false, err
	}
	prior := latest(kindIssue, key)
	if prior != nil && prior.Body == *p.Title {
		return version{}, false, nil
	}
	v, err := newVersion(e, kindIssue, key, &key)
	if err != nil {
		return version{}, false, err
	}
	v.Body = *p.Title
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
	var p artifactVersionPayload
	if err := decodePayload(e, &p); err != nil {
		return version{}, false, err
	}
	if p.ArtifactID == nil {
		return version{}, false, missing("artifact_id")
	}
	if !isUUID(*p.ArtifactID) {
		return version{}, false, notUUID("artifact_id")
	}
	if p.Version == nil || p.Version.Number == nil {
		return version{}, false, missing("version.number")
	}
	key := *e.IssueKey
	prior := latest(kindIssue, key)
	if prior != nil && prior.SpecArtifactID != nil && *prior.SpecArtifactID != *p.ArtifactID {
		return version{}, false, nil
	}
	v, err := newVersion(e, kindIssue, key, &key)
	if err != nil {
		return version{}, false, err
	}
	v.SpecArtifactID, v.SpecVersion = p.ArtifactID, p.Version.Number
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
		if p.Body == nil {
			return version{}, false, missing("body")
		}
		if p.BodyTruncated && !isUUID(*p.ID) {
			return version{}, false, notUUID("id")
		}
		if onlyWhenChanged && !p.BodyTruncated {
			if prior := latest(kind, *p.ID); prior != nil && prior.Body == *p.Body {
				return version{}, false, nil
			}
		}
		v, err := newVersion(e, kind, *p.ID, issueKey)
		if err != nil {
			return version{}, false, err
		}
		v.Body, v.BodyTruncated = *p.Body, p.BodyTruncated
		return v, true, nil
	}
}

func deletedPostVersion(kind string) rule {
	return func(e event, latest latestVersion) (version, bool, error) {
		p, issueKey, ok, err := decodePost(e, kind)
		if err != nil || !ok {
			return version{}, false, err
		}
		if prior := latest(kind, *p.ID); prior != nil && prior.Body == "" {
			return version{}, false, nil
		}
		v, err := newVersion(e, kind, *p.ID, issueKey)
		if err != nil {
			return version{}, false, err
		}
		return v, true, nil
	}
}

func decodePost(e event, kind string) (postPayload, *string, bool, error) {
	var p postPayload
	if err := decodePayload(e, &p); err != nil {
		return postPayload{}, nil, false, err
	}
	if p.ID == nil || *p.ID == "" {
		return postPayload{}, nil, false, missing("id")
	}
	issueKey := p.IssueKey
	if issueKey == nil {
		issueKey = e.IssueKey
	}
	return p, issueKey, kind != kindMessage || issueKey != nil, nil
}

func askVersion(e event, latest latestVersion) (version, bool, error) {
	var p askPayload
	if err := decodePayload(e, &p); err != nil {
		return version{}, false, err
	}
	if p.ID == nil || *p.ID == "" {
		return version{}, false, missing("id")
	}
	if p.Question == nil {
		return version{}, false, missing("question")
	}
	if e.AskBody == nil {
		return version{}, false, fmt.Errorf("the event of ask %s was read with no body, which readEventsQuery reads of every ask event (askBodySQL): a bug of the fill, not of the payload", *p.ID)
	}
	if prior := latest(kindAsk, *p.ID); prior != nil && prior.Body == *e.AskBody {
		return version{}, false, nil
	}
	issueKey := p.IssueKey
	if issueKey == nil {
		issueKey = e.IssueKey
	}
	v, err := newVersion(e, kindAsk, *p.ID, issueKey)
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
}

func decideVersions(ctx context.Context, tx pgx.Tx, logger *slog.Logger, rules *ruleSet, reads *versionReads, events []event, maxBytes int64) (decided, int, error) {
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
	d := &decider{tx: tx, logger: logger, rules: rules, reads: reads, stored: stored, batch: map[item]*version{}, specs: texts}
	for index, e := range events {
		v, starts, err := d.start(ctx, e)
		if err != nil {
			return decided{}, 0, eventError(e, err)
		}
		size, err := d.size(e, v, starts)
		if err != nil {
			return decided{}, 0, eventError(e, err)
		}
		if index > 0 && d.out.Bytes+size > maxBytes {
			return d.out, index, nil
		}
		d.out.Bytes += size
		d.flush()
		if starts {
			d.keep(v)
		}
	}
	return d.out, read, unreadable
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
					d.specs[key] = specText{bytes: rows.specBytes}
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
}

func issueRowsQuery(form versions.Form) string {
	return `
	select i.title, a.id::text, s.number, coalesce(s.bytes, 0)
	  from public.issues i
	  left join public.artifacts a on a.issue_key = i.key and a.is_primary
	  left join lateral (
	        select av.number, ` + form.DocumentSizeOf("av") + ` as bytes from public.artifact_versions av
	         where av.artifact_id = a.id and av.created_at <= $2
	         order by av.number desc
	         limit 1) s on true
	 where i.key = $1`
}

func readIssueRows(ctx context.Context, tx pgx.Tx, reads *versionReads, key string, at time.Time) (issueRows, bool, error) {
	var rows issueRows
	err := tx.QueryRow(ctx, reads.issueRows, key, at).Scan(&rows.title, &rows.primary, &rows.specVersion, &rows.specBytes)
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

type specText struct {
	bytes int64
	made  *time.Time
}

func specVersionsQuery(form versions.Form) string {
	return `
	select s.artifact_id, s.number, ` + form.DocumentSizeOf("v") + `, v.created_at
	  from unnest($1::text[], $2::integer[]) as s (artifact_id, number)
	  left join public.artifact_versions v on v.artifact_id = s.artifact_id::uuid and v.number = s.number`
}

func readSpecVersions(ctx context.Context, tx pgx.Tx, reads *versionReads, specs []specVersion) (map[specVersion]specText, error) {
	texts := make(map[specVersion]specText, len(specs))
	if len(specs) == 0 {
		return texts, nil
	}
	artifacts := make([]string, len(specs))
	numbers := make([]int32, len(specs))
	for index, key := range specs {
		artifacts[index], numbers[index] = key.artifact, key.number
	}
	rows, err := tx.Query(ctx, reads.specVersions, artifacts, numbers)
	if err != nil {
		return nil, fmt.Errorf("measure %d versions of the issues' primary documents: %w", len(specs), err)
	}
	defer rows.Close()
	for rows.Next() {
		var key specVersion
		var bytes *int64
		var text specText
		if err := rows.Scan(&key.artifact, &key.number, &bytes, &text.made); err != nil {
			return nil, fmt.Errorf("measure %d versions of the issues' primary documents: %w", len(specs), err)
		}
		if bytes != nil {
			text.bytes = *bytes
		}
		texts[key] = text
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("measure %d versions of the issues' primary documents: %w", len(specs), err)
	}
	return texts, nil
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
