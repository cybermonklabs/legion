package asks

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// InboxProjectScope limits asks by project and question prefix.
type InboxProjectScope struct {
	Project               []string `query:"project"`
	ExcludeProject        []string `query:"exclude_project"`
	ExcludeQuestionPrefix string   `query:"exclude_question_prefix"`
}

// InboxProjectKeys trims project keys and drops empty query values.
func InboxProjectKeys(values []string) []string {
	keys := make([]string, 0, len(values))
	for _, value := range values {
		if key := strings.TrimSpace(value); key != "" {
			keys = append(keys, key)
		}
	}
	return keys
}

// InboxKind converts the public Inbox kind to the stored ask kind.
func InboxKind(kind string) (string, error) {
	switch kind {
	case "", "approval":
		return kind, nil
	case "ask":
		return "question", nil
	default:
		return "", apicode.Refuse(apicode.InvalidQuery, "kind must be approval or ask")
	}
}

// WaitingFilter narrows the asks in the Inbox.
type WaitingFilter struct {
	Projects, ExcludeProjects         []string
	Assignee                          *string
	Unassigned                        bool
	Kind, Turn, ExcludeQuestionPrefix string
}

// WaitingFiltered applies the Inbox filters to the waiting ask read.
func WaitingFiltered(credential []byte, filter WaitingFilter) Case {
	return Case{hangs: reworded, waits: filter.Assignee != nil || filter.Unassigned, write: func(s *statement) {
		sees := s.sees(credential)
		s.resolved = true
		columns := []rows.Column{rows.IssueKey, rows.ProjectKey, rows.Open, rows.IssueOpen}
		waiting := `a.open and a.issue_open`
		switch len(filter.Projects) {
		case 0:
			in := s.arg("")
			waiting += ` and (` + in + ` = '' or a.project_key = ` + in + `)`
		case 1:
			in := s.arg(filter.Projects[0])
			waiting += ` and (` + in + ` = '' or a.project_key = ` + in + `)`
		default:
			waiting += ` and a.project_key = any(` + s.arg(filter.Projects) + `::text[])`
		}
		if len(filter.ExcludeProjects) != 0 {
			waiting += ` and not (coalesce(a.project_key, '') = any(` + s.arg(filter.ExcludeProjects) + `::text[]))`
		}
		if filter.Kind != "" {
			waiting += ` and a.kind = ` + s.arg(filter.Kind)
			columns = append(columns, rows.Kind)
		}
		if filter.ExcludeQuestionPrefix != "" {
			waiting += ` and (a.kind <> 'question' or not starts_with(a.question, ` + s.arg(filter.ExcludeQuestionPrefix) + `))`
			columns = append(columns, rows.Kind, rows.Question)
		}
		columns = slices.Compact(columns)
		s.with = `with recursive ` + sees + `,
		subjects as (
			select distinct a.issue_key as key
			from ` + rows.Seen(s.viewer, columns...) + ` a
			where a.issue_key is not null and ` + waiting + `
		), ` + refs.IssuePriorityTerms + `
	`
		s.join(refs.IssuePriorityJoinOn(`a.issue_key`))
		s.where(waiting, columns...)
		if filter.Unassigned {
			s.where(`a.person is null`, rows.Person)
		} else if filter.Assignee != nil {
			s.where(rows.WaitsOn(s.arg(*filter.Assignee)), rows.AskedOf, rows.Person)
		}
		if filter.Turn != "" {
			s.where(`a.turn = `+s.arg(filter.Turn), rows.Turn)
		}
		s.orderBy(refs.IssuePriorityResolved+` asc nulls last, a.turn desc, `+active+` desc, a.id desc`,
			rows.Turn, rows.LastReplyAt, rows.CreatedAt, rows.ID)
	}}
}

// ApprovalRequestDescription describes the request event fields exposed by the ask reads.
const ApprovalRequestDescription = " When an approval request event matches the document versions, approval_requested_at gives its time and approval_request_seq gives its sequence in the issue or project document."

// ApprovalRequestKey names the event that requested the displayed document versions.
type ApprovalRequestKey struct {
	ApprovalRequestedAt *string `json:"approval_requested_at,omitempty" format:"date-time"`
	ApprovalRequestSeq  *int    `json:"approval_request_seq,omitempty"`
}

// ApprovalRequestOf exposes both parts of a request or leaves both out.
func ApprovalRequestOf(at *time.Time, seq *int) ApprovalRequestKey {
	if at == nil || seq == nil {
		return ApprovalRequestKey{}
	}
	return ApprovalRequestKey{ApprovalRequestedAt: timestamp(at), ApprovalRequestSeq: seq}
}

const approvalRequestColumns = `approval_request.created_at, approval_request.seq`

var approvalRequestJoin = `
	left join lateral (
		select e.created_at, e.seq
		from events e
		cross join lateral (
			select coalesce(e.payload->'approval'->'documents', jsonb_build_array(e.payload->'approval')) as event_documents,
			       coalesce(a.approval->'documents', jsonb_build_array(a.approval)) as current_documents
		) versions
		where a.kind = 'approval'
		  and e.payload->>'id' = a.id::text
		  and e.payload->>'kind' = 'approval'
		  and e.issue_key is not distinct from a.issue_key
		  and e.artifact_id is not distinct from a.artifact_id
		  and e.type in ('` + strings.Join(asof.AskStateTypes(), `', '`) + `')
		  and e.created_at is not null
		  and e.created_at > '-infinity'
		  and e.type in ('ask.opened', 'ask.handed_back', 'ask.edited', 'ask.asked_of')
		  and case jsonb_typeof(versions.event_documents)
			when 'array' then
				jsonb_array_length(versions.event_documents) = jsonb_array_length(versions.current_documents)
				and not exists (
					select from jsonb_array_elements(versions.current_documents) as current_document(doc)
					where not exists (
						select from jsonb_array_elements(versions.event_documents) as event_document(doc)
						where event_document.doc->'artifact_id' = current_document.doc->'artifact_id'
						  and event_document.doc->'version' = current_document.doc->'version'
						  and (event_document.doc->'requested_version' = current_document.doc->'version'
						       or (e.payload->'approval'->'documents' is null and not (event_document.doc ? 'requested_version')))
					)
				)
			else false end
		order by e.id desc
		limit 1
	) approval_request on true`

// WaitingKey holds an Inbox ask's identity, arrival, and approval document keys.
type WaitingKey struct {
	ID, ArtifactSlug, Project, Kind string
	IssueKey, ArtifactID            *string
	CreatedAt                       time.Time
	EditedAt                        *time.Time
	AskedOfAt                       *time.Time
	Revision                        int
	Approval                        json.RawMessage
	ApprovalRequestKey
}

var waitingApprovalKeys = `case when a.approval is not null then jsonb_build_object(
	'artifact_id', a.approval->'artifact_id',
	'version', a.approval->'version',
	'documents', ` + ApprovalDocumentSlugsSQL("a.approval", "a.project_key", `jsonb_build_object(
		'artifact_id', requested.document->'artifact_id', 'version', requested.document->'version')`) + `
) end`

// ApprovalDocumentSlugsSQL adds each approval document's project-local slug in request order.
func ApprovalDocumentSlugsSQL(approval, project, document string) string {
	return `(select coalesce(jsonb_agg(` + document + ` || jsonb_strip_nulls(jsonb_build_object('slug', d.slug))
			order by requested.position), '[]'::jsonb)
		from jsonb_array_elements(coalesce(` + approval + `->'documents', jsonb_build_array(` + approval + `)))
			with ordinality as requested(document, position)
		left join artifacts d on d.id = ` + store.CastableUUID(`requested.document->>'artifact_id'`) + `
			and d.project_key = ` + project + `)`
}

// ReadWaitingKeys reads the same Inbox list without reading questions or replies for display.
func (r *Reads) ReadWaitingKeys(ctx context.Context, credential []byte, filter WaitingFilter) ([]WaitingKey, error) {
	waiting := WaitingFiltered(credential, filter)
	var s statement
	waiting.write(&s)
	revision := "0"
	if _, atCut := asof.CutFrom(ctx); atCut {
		if waiting.waits {
			s.where(`a.person is not null`, rows.Person)
		}
	} else {
		revision = "coalesce(parts.revision, 0)"
		s.join(`left join ask_block_state parts on parts.ask_id = a.id`)
	}
	s.join(approvalRequestJoin)
	columns := append(s.reads, rows.ArtifactID, rows.DocumentSlug, rows.BlockDocumentSlug,
		rows.AnchorDocumentSlug, rows.Kind, rows.EditedAt, rows.AskedOfAt, rows.Approval)
	query := s.with + `select a.id::text, a.issue_key, a.artifact_id::text,
		case when a.kind = 'question' then coalesce(a.document_slug, a.block_document_slug, a.anchor_document_slug, '') else '' end,
		coalesce(a.project_key, ''), a.kind, a.created_at, a.edited_at,
		case when a.kind = 'question' then a.asked_of_at end, ` + revision + `, ` + waitingApprovalKeys + `, ` + approvalRequestColumns +
		s.from(columns) + s.joins + s.filter() + `
	order by ` + s.order
	found, err := r.db.Query(ctx, query, s.args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(found, func(row pgx.CollectableRow) (WaitingKey, error) {
		var key WaitingKey
		var requestedAt *time.Time
		var requestSeq *int
		err := row.Scan(&key.ID, &key.IssueKey, &key.ArtifactID, &key.ArtifactSlug, &key.Project,
			&key.Kind, &key.CreatedAt, &key.EditedAt, &key.AskedOfAt, &key.Revision, &key.Approval, &requestedAt, &requestSeq)
		key.ApprovalRequestKey = ApprovalRequestOf(requestedAt, requestSeq)
		return key, err
	})
}
