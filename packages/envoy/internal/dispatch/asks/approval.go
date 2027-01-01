package asks

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// ApprovalQuestion is the question of a request to approve the documents.
func ApprovalQuestion(documents []model.AskApprovalDocument, summary string) string {
	named := make([]string, 0, len(documents))
	for _, document := range documents {
		named = append(named, fmt.Sprintf("%s (version %d)", document.Name, document.Version))
	}
	question := "Approve " + joinWithAnd(named) + "?"
	if summary == "" {
		return question
	}
	return question + " " + summary
}

func joinWithAnd(parts []string) string {
	if len(parts) < 2 {
		return strings.Join(parts, "")
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

// ApprovalSummary is the summary in the question of an approval request.
func ApprovalSummary(ask Ask) (string, error) {
	candidates := [][]model.AskApprovalDocument{ask.Approval.Documents}
	if len(ask.Approval.Documents) > 1 {
		candidates = append(candidates, ask.Approval.Documents[:1])
	}
	for _, documents := range candidates {
		prefix := ApprovalQuestion(documents, "")
		if ask.Question == prefix {
			return "", nil
		}
		if summary, ok := strings.CutPrefix(ask.Question, prefix+" "); ok && summary != "" {
			return summary, nil
		}
	}
	return "", fmt.Errorf("approval ask %s has a question not written by the approval route", ask.ID)
}

// AwaitsHandBack reports whether a document of an approval request has a newer version than the
// one that the request asks about, so that the request waits on its asker.
func AwaitsHandBack(documents []model.AskApprovalDocument) bool {
	return slices.ContainsFunc(documents, func(document model.AskApprovalDocument) bool {
		return document.RequestedVersion < document.Version
	})
}

// AskedAgain returns the documents as a request names them that asks about their versions of now.
func AskedAgain(documents []model.AskApprovalDocument) []model.AskApprovalDocument {
	asked := slices.Clone(documents)
	for index := range asked {
		asked[index].RequestedVersion = asked[index].Version
	}
	return asked
}

func movesVersion(from, to []model.AskApprovalDocument) bool {
	for _, document := range to {
		for _, before := range from {
			if before.ArtifactID == document.ArtifactID && before.Version != document.Version {
				return true
			}
		}
	}
	return false
}

// Renewal is an approval request as a new version of a document, or its asker, renews it.
type Renewal struct {
	Documents []model.AskApprovalDocument
	Summary   string
	// KeepsTurn says that the new version leaves the request with the person asked. Its event
	// tells nobody, as when the request already waited on its asker.
	KeepsTurn bool
}

// RenewApproval sets the documents and the summary of an open approval request.
func RenewApproval(ctx context.Context, u *Unsent, lock store.OwnerLock, id string, renewal Renewal, who model.Actor) (Ask, *Event, error) {
	current, err := u.takeRequest(ctx, lock, id)
	if err != nil {
		return Ask{}, nil, err
	}
	var editedAt time.Time
	if err := u.writes.Tx().QueryRow(ctx, `select clock_timestamp()`).Scan(&editedAt); err != nil {
		return Ask{}, nil, fmt.Errorf("read the edit time of approval request %s: %w", id, err)
	}
	previous := current.ask.Previous()
	before := current.ask.Approval.Documents
	next := current
	next.followed = true
	next.ask.Question = ApprovalQuestion(renewal.Documents, renewal.Summary)
	next.ask.EditedAt = timestamp(&editedAt)
	approval, err := next.setDocuments(renewal.Documents)
	if err != nil {
		return Ask{}, nil, err
	}
	if err := u.queueOpen(ctx, "renew", id, `
		update asks set question = $2, approval = $3, edited_at = $4 where id = $1 and state = 'open'
	`, next.ask.Question, approval, editedAt); err != nil {
		return Ask{}, nil, err
	}
	changes, index, err := u.planText(ctx, next.ask, &previous.Question, false, editedAt)
	if err != nil {
		return Ask{}, nil, fmt.Errorf("index the renewed request %s: %w", id, err)
	}
	ask := next.bare()
	payload := model.NewAskEditEventPayload(ask.Wire(), previous, who, changes, current.scope)
	payload.Quiet = movesVersion(before, renewal.Documents) && (renewal.KeepsTurn || AwaitsHandBack(before))
	u.change(next)
	return ask, handOut(u, ask, model.AskEdited, who, payload, Event{stamps: true, index: index}), nil
}

// HandBack gives an open approval request back to the person asked, about the versions that its
// documents have now.
func HandBack(ctx context.Context, u *Unsent, lock store.OwnerLock, id string, who model.Actor) (Ask, *Event, error) {
	current, err := u.takeRequest(ctx, lock, id)
	if err != nil {
		return Ask{}, nil, err
	}
	next := current
	approval, err := next.setDocuments(AskedAgain(current.ask.Approval.Documents))
	if err != nil {
		return Ask{}, nil, err
	}
	if err := u.queueOpen(ctx, "hand back", id, `
		update asks a
		set approval = $2, handed_back_reply_id = (select lr.id from (`+rows.NewestReply+`) lr)
		where a.id = $1 and `+rows.RowOpenOf(`a`)+`
	`, approval); err != nil {
		return Ask{}, nil, err
	}
	u.change(next)
	ask := next.bare()
	return ask, handOut(u, ask, model.AskHandedBack, who, model.NewAskEventPayload(ask.Wire(), model.ReferenceChanges{}, current.scope), Event{}), nil
}

func (u *Unsent) takeRequest(ctx context.Context, lock store.OwnerLock, id string) (known, error) {
	current, err := u.take(ctx, lock, id, false)
	if err != nil {
		return known{}, err
	}
	if current.ask.Approval == nil {
		return known{}, fmt.Errorf("ask %s is no approval request", id)
	}
	return current, nil
}

func (a *known) setDocuments(documents []model.AskApprovalDocument) ([]byte, error) {
	approval := *a.ask.Approval
	approval.Documents = documents
	a.ask.Approval = &approval
	encoded, err := json.Marshal(a.ask.Approval)
	if err != nil {
		return nil, fmt.Errorf("encode approval request %s: %w", a.ask.ID, err)
	}
	return encoded, nil
}
