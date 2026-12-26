package workflowstore

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ApprovalRequest is an open approval request as one document it names reads it
// (ScanOpenApprovalRequest): the ask, its author, whose turn it is, the documents it names where it
// names more than one, and whether a read at a cut found its documents unknown.
type ApprovalRequest struct {
	ID               string
	Author           model.Actor
	WaitingOn        string
	Documents        []model.AskApprovalDocument
	DocumentsUnknown bool
}

// ScanLatestReviews reads the newest review of each document into latestReviews, by document id.
func ScanLatestReviews(rows pgx.Rows, latestReviews map[string]model.ArtifactReview) error {
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load latest reviews: %w", err)
	}
	for rows.Next() {
		review, err := docs.ScanReview(rows)
		if err != nil {
			return err
		}
		latestReviews[review.ArtifactID] = review
	}
	return rows.Err()
}

// ScanOpenApprovalRequests reads the rows of inboxsql.OpenApprovalAsksFor or
// OpenApprovalAsksAtCutFor into requests, by document id.
func ScanOpenApprovalRequests(rows pgx.Rows, requests map[string]ApprovalRequest) error {
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load open approval asks: %w", err)
	}
	for rows.Next() {
		artifactID, request, err := ScanOpenApprovalRequest(rows)
		if err != nil {
			return err
		}
		requests[artifactID] = request
	}
	return rows.Err()
}

// ScanOpenApprovalRequest reads one such row: the document it is of, and the request.
func ScanOpenApprovalRequest(row pgx.Row) (string, ApprovalRequest, error) {
	var id, artifactID, waitingOn string
	var author, documents []byte
	if err := row.Scan(&id, &author, &artifactID, &documents, &waitingOn); err != nil {
		return "", ApprovalRequest{}, err
	}
	var actor model.Actor
	if err := json.Unmarshal(author, &actor); err != nil {
		return "", ApprovalRequest{}, fmt.Errorf("decode approval ask author: %w", err)
	}
	request := ApprovalRequest{ID: id, Author: actor, WaitingOn: waitingOn, DocumentsUnknown: documents == nil}
	var named []model.AskApprovalDocument
	if documents != nil {
		if err := json.Unmarshal(documents, &named); err != nil {
			return "", ApprovalRequest{}, fmt.Errorf("decode approval ask documents: %w", err)
		}
	}
	if len(named) > 1 {
		request.Documents = named
	}
	return artifactID, request, nil
}

// ApprovalFacts is what ApplyApprovals reads of documents beside their versions: by document id,
// the newest review of current authority and the open approval request.
type ApprovalFacts struct {
	Reviews  map[string]model.ArtifactReview
	Requests map[string]ApprovalRequest
}

// ApplyApprovals is the approval of document id at its latest version: draft with no review,
// changes_requested, approved at the latest version of a document that is not retired, stale
// otherwise, and awaiting while an approval request is open, unless an approval other than a
// parent owner's already stands.
func ApplyApprovals(id string, latest int, retired bool, facts ApprovalFacts) *model.ArtifactApproval {
	approval := &model.ArtifactApproval{State: "draft", LatestVersion: latest}
	if review, ok := facts.Reviews[id]; ok {
		version := review.Version
		at := review.CreatedAt.UTC().Format(time.RFC3339Nano)
		actor := review.Actor
		approval.Version = &version
		approval.By = &actor
		approval.At = &at
		approval.Seq = review.EventSeq
		approval.Reason = review.Reason
		approval.AskID = review.AskID
		approval.Kind = review.Kind
		approval.CarriesVersion = review.CarriesVersion
		approval.ContentSHA256 = review.ContentSHA256
		approval.ContentSHA256Source = review.ContentSHA256Source
		switch {
		case review.State == "changes_requested":
			approval.State = "changes_requested"
		case review.Version == latest && !retired:
			approval.State = "approved"
		default:
			approval.State = "stale"
		}
	}
	if request, ok := facts.Requests[id]; ok && (approval.State != "approved" || approval.Kind == docs.ReviewKindParentOwner) {
		author := request.Author
		askID := request.ID
		approval.State = "awaiting"
		approval.RequestedBy = &author
		approval.AskID = &askID
		approval.WaitingOn = request.WaitingOn
		approval.Documents = request.Documents
		approval.DocumentsUnknown = request.DocumentsUnknown
	}
	return approval
}

// QueueApprovalFacts queues on b the reads of ApprovalFacts for keys: reviews and requests are
// statements that take keys as their one argument, and requestsAtCut replaces requests in a read
// at a cut.
func QueueApprovalFacts(ctx context.Context, b *pgx.Batch, keys []string, reviews, requests, requestsAtCut string) ApprovalFacts {
	facts := ApprovalFacts{Reviews: map[string]model.ArtifactReview{}, Requests: map[string]ApprovalRequest{}}
	b.Queue(reviews, keys).Query(func(rows pgx.Rows) error {
		return ScanLatestReviews(rows, facts.Reviews)
	})
	if _, atCut := asof.CutFrom(ctx); atCut {
		requests = requestsAtCut
	}
	b.Queue(requests, keys).Query(func(rows pgx.Rows) error {
		return ScanOpenApprovalRequests(rows, facts.Requests)
	})
	return facts
}

// ApprovalGateDocuments is the line of an issue's primary document and of its Verification
// document, from which ApprovalGate draws the gate.
type ApprovalGateDocuments struct {
	Primary, Verification displaymodel.ApprovalGateLine
}

// ApprovalGate is the approval gate of an issue whose stored gated steps are steps: one line for
// each step, of the document that step gates, or, where no step is gated, the primary document's
// line with no step.
func ApprovalGate(steps []string, documents ApprovalGateDocuments) []displaymodel.ApprovalGateLine {
	if len(steps) == 0 {
		return []displaymodel.ApprovalGateLine{documents.Primary}
	}
	lines := make([]displaymodel.ApprovalGateLine, len(steps))
	for index, step := range steps {
		switch step {
		case model.GatedStepCriteria:
			lines[index] = documents.Verification
		case model.GatedStepSpec:
			lines[index] = documents.Primary
		}
		lines[index].Step = step
	}
	return lines
}

// QueueApprovalGates queues on b the read of the approval gate of each issue of keys. The map it
// returns holds them, by issue key, once b's results are read.
func QueueApprovalGates(ctx context.Context, b *pgx.Batch, keys []string) map[string][]displaymodel.ApprovalGateLine {
	if len(keys) == 0 {
		return nil
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	gates := make(map[string][]displaymodel.ApprovalGateLine, len(keys))
	facts := QueueApprovalFacts(ctx, b, keys, inboxsql.GateReviews, inboxsql.GateOpenAsks, inboxsql.GateOpenAsksAtCut)
	collect := func(rows pgx.Rows) error {
		inputs := make(ApprovalGateInputs, len(keys))
		for rows.Next() {
			if err := inputs.Add(rows, facts); err != nil {
				return err
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		inputs.fill(gates)
		return nil
	}
	b.Queue(inboxsql.GateVersions, keys).Query(collect)
	return gates
}

type approvalGateInput struct {
	steps     []string
	documents ApprovalGateDocuments
}

// ApprovalGateInputs gathers, by issue key, the rows of inboxsql.GateVersions with the approval
// of each document they name.
type ApprovalGateInputs map[string]*approvalGateInput

// Add reads one row of inboxsql.GateVersions, applying facts to the document it names.
func (inputs ApprovalGateInputs) Add(row pgx.Row, facts ApprovalFacts) error {
	var key string
	var steps []string
	var id *string
	var primary, verification, retired bool
	var latest *int
	if err := row.Scan(&key, &steps, &id, &primary, &verification, &latest, &retired); err != nil {
		return err
	}
	input := inputs[key]
	if input == nil {
		input = &approvalGateInput{steps: steps}
		inputs[key] = input
	}
	line := displaymodel.ApprovalGateLine{ArtifactID: id}
	if latest != nil {
		line.Approval = &displaymodel.ArtifactApprovalWithTree{ArtifactApproval: *ApplyApprovals(*id, *latest, retired, facts)}
	}
	if primary {
		input.documents.Primary = line
	}
	if verification {
		input.documents.Verification = line
	}
	return nil
}

// Gates is the approval gate of each issue whose rows Add read.
func (inputs ApprovalGateInputs) Gates() map[string][]displaymodel.ApprovalGateLine {
	gates := make(map[string][]displaymodel.ApprovalGateLine, len(inputs))
	inputs.fill(gates)
	return gates
}

func (inputs ApprovalGateInputs) fill(gates map[string][]displaymodel.ApprovalGateLine) {
	for key, input := range inputs {
		gates[key] = ApprovalGate(input.steps, input.documents)
	}
}

// WorkflowApprovalBasis is whether an issue's work waits for an approval, and whether it has it:
// Required where its approval gate names a step, Approved where no approval is required or each
// document a step gates is live, seen by the reader and approved at its latest version, and the
// documents it cites and the revision it was read at.
type WorkflowApprovalBasis struct {
	Required bool                    `json:"required" required:"true"`
	Approved bool                    `json:"approved" required:"true"`
	Cited    []WorkflowApprovalInput `json:"cited" nullable:"false" required:"true"`
	Revision int64                   `json:"revision" required:"true"`
}

// WorkflowApprovalInput is one document a WorkflowApprovalBasis cites, at its latest version.
type WorkflowApprovalInput struct {
	ArtifactID string `json:"artifact_id" required:"true"`
	Name       string `json:"name" required:"true"`
	Version    int    `json:"version" required:"true"`
	Approved   bool   `json:"approved" required:"true"`
}

// ReadWorkflowApproval reads issue's WorkflowApprovalBasis in tx. viewer, where it is not nil,
// sees only the documents its projects show; a nil viewer sees every document.
func ReadWorkflowApproval(ctx context.Context, tx pgx.Tx, issue string, viewer *model.Viewer) (WorkflowApprovalBasis, error) {
	var revision int64
	batch := &pgx.Batch{}
	gates := QueueApprovalGates(ctx, batch, []string{issue})
	batch.Queue(`select i.last_seq::bigint + p.last_seq from issues i join projects p on p.key = i.project_key where i.key = $1`, issue).
		QueryRow(func(row pgx.Row) error { return row.Scan(&revision) })
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return WorkflowApprovalBasis{}, err
	}
	bases, err := approvalBases(ctx, tx, []string{issue}, gates, viewer)
	if err != nil {
		return WorkflowApprovalBasis{}, err
	}
	basis := bases[issue]
	basis.Revision = revision
	return basis, nil
}

// ReadWorkflowApprovals reads in tx, by issue key, the WorkflowApprovalBasis of each issue of
// issues as a reader who sees every document reads it, without its Revision. An issue Dispatch
// holds no row of is left out.
func ReadWorkflowApprovals(ctx context.Context, tx pgx.Tx, issues []string) (map[string]WorkflowApprovalBasis, error) {
	batch := &pgx.Batch{}
	gates := QueueApprovalGates(ctx, batch, slices.Clone(issues))
	if batch.Len() != 0 {
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return nil, err
		}
	}
	return approvalBases(ctx, tx, slices.Sorted(maps.Keys(gates)), gates, nil)
}

// approvalBases is the basis of each issue of issues, a list without repeats, from its gate.
func approvalBases(ctx context.Context, tx pgx.Tx, issues []string, gates map[string][]displaymodel.ApprovalGateLine, viewer *model.Viewer) (map[string]WorkflowApprovalBasis, error) {
	bases := make(map[string]WorkflowApprovalBasis, len(issues))
	var ids []string
	for _, issue := range issues {
		basis := WorkflowApprovalBasis{Approved: true, Cited: []WorkflowApprovalInput{}}
		for _, line := range gates[issue] {
			if line.Step == "" {
				continue
			}
			basis.Required = true
			if line.ArtifactID != nil && line.Approval != nil && line.Approval.LatestVersion > 0 {
				ids = append(ids, *line.ArtifactID)
			}
		}
		bases[issue] = basis
	}
	live, err := readWorkflowApprovalDocuments(ctx, tx, ids, viewer)
	if err != nil {
		return nil, err
	}
	for _, issue := range issues {
		basis := bases[issue]
		if !basis.Required {
			continue
		}
		for _, line := range gates[issue] {
			if line.Step == "" {
				continue
			}
			var id string
			if line.ArtifactID != nil {
				id = *line.ArtifactID
			}
			name, found := live[id]
			if !found {
				basis.Approved = false
				continue
			}
			approved := line.Approval.State == "approved"
			basis.Approved = basis.Approved && approved
			basis.Cited = append(basis.Cited, WorkflowApprovalInput{
				ArtifactID: id, Name: name, Version: line.Approval.LatestVersion, Approved: approved,
			})
		}
		bases[issue] = basis
	}
	return bases, nil
}

func readWorkflowApprovalDocuments(ctx context.Context, tx pgx.Tx, ids []string, viewer *model.Viewer) (map[string]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	query := `select artifacts.id::text, artifacts.name from artifacts` + docs.ArtifactDeletionJoin + `
		where artifacts.id = any(($1::text[])::uuid[]) and artifact_deletions.deleted_at is null
		and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id)`
	args := []any{ids}
	if viewer != nil {
		query += ` and ` + access.DocumentClause("artifacts", "$2")
		args = append(args, access.VisibilityArgument(*viewer))
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	documents := make(map[string]string, len(ids))
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		documents[id] = name
	}
	return documents, rows.Err()
}
