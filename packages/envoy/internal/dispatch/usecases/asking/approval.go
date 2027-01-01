package asking

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// ApprovalOptions are the options of every approval request.
var ApprovalOptions = []model.AskOption{
	{Label: docs.ApprovalOptionApprove, Description: "Approve this version of the document."},
	{Label: docs.ApprovalOptionRequestChanges, Description: "Say what must change before it can be approved."},
}

// ApprovalRequest is a request for a person's approval of documents.
type ApprovalRequest struct {
	Summary string
	// Hold takes the lock of the owner of the document that leads the request, and reads which
	// documents the request names. It is a Server.BeginInTurn's hold.
	Hold func(ctx context.Context, tx store.Tx) (Requested, error)
	// Judge refuses a request for documents that a person may not be asked to approve. open is
	// the open request that the new one renews, or nil. For an open one Judge returns whom it
	// waits on: "human" or "agent". ctx is the write's own, for a judgment that depends on the
	// block schema (docs.UnderWriteSchema).
	Judge func(ctx context.Context, tx store.Tx, open *asks.Ask, documents []model.AskApprovalDocument) (string, error)
	// Changed hears, before the write commits, which documents the open request named, none where no
	// request was open, and which it names now. An error of it undoes the request.
	Changed func(ctx context.Context, tx store.Tx, previous, current []model.AskApprovalDocument) error
}

// Requested are the documents that a request names, read under their owner's lock.
type Requested struct {
	Lock  store.OwnerLock
	Owner Owner
	// Approved says that a person approved each of them already, so that nobody is asked.
	Approved bool
	// Documents starts with the one that leads the request.
	Documents []model.AskApprovalDocument
	At        time.Time
	Spec      string
	// Project is whose people may see the request in the graph. Without one, its owner says who.
	Project string
}

// Requesting is what a request for approval came to: the request that is open now, or none
// where the documents are approved already.
type Requesting struct {
	Ask    *asks.Ask
	Events []model.Event
}

var errApprovedAlready = errors.New("usecases: a person approved the requested documents already")

// RequestApproval asks a person to approve documents. Where a request that names one of them is
// open, it hands that request back with the documents and the summary of the new one.
func (a *Asks) RequestApproval(ctx context.Context, request ApprovalRequest, who model.Actor, read ReadBack) (Requesting, error) {
	var ask asks.Ask
	var appended []*model.Event
	var opened bool
	var requested Requested
	err := a.withDocuments(ctx, func(ctx context.Context, tx store.Tx) (err error) {
		requested, err = request.Hold(ctx, tx)
		return err
	}, a.readingBack(read, &ask.ID), func(joined context.Context, tx store.Tx, ledger *docs.Ledger) error {
		if requested.Approved {
			return errApprovedAlready
		}
		open, err := asks.OpenRequest(joined, ledger.Asks, requested.Lock, artifactIDs(requested.Documents)...)
		if err != nil {
			return err
		}
		documents := RequestedOver(open, requested.Documents)
		waitsOn, err := request.Judge(joined, tx, open, documents)
		if err != nil {
			return err
		}
		if open == nil {
			opened = true
			var event *model.Event
			if ask, event, err = a.openRequest(joined, tx, ledger, requested, request.Summary, who); err != nil {
				return err
			}
			appended = []*model.Event{event}
			return request.Changed(ctx, tx, nil, ask.Approval.Documents)
		}
		previous := slices.Clone(open.Approval.Documents)
		renewed, err := renewalOf(*open, documents, request.Summary, waitsOn)
		if err != nil {
			return err
		}
		if ask, appended, err = a.renewRequest(joined, ledger, requested, *open, renewed, who); err != nil {
			return err
		}
		openings, err := events.OpenedEventIDs(ctx, tx, []string{ask.ID})
		if err != nil {
			return err
		}
		opening, found := openings[ask.ID]
		if !found {
			return fmt.Errorf("ask %q has no event", ask.ID)
		}
		ask.OpenedEventID = &opening
		return request.Changed(ctx, tx, previous, ask.Approval.Documents)
	})
	if errors.Is(err, errApprovedAlready) {
		return Requesting{}, nil
	}
	if err != nil {
		return Requesting{}, err
	}
	requesting := Requesting{Ask: &ask, Events: stored(appended)}
	if opened {
		ask.OpenedEventID = &requesting.Events[0].ID
	}
	return requesting, nil
}

func (a *Asks) openRequest(ctx context.Context, tx store.Tx, ledger *docs.Ledger, requested Requested, summary string, who model.Actor) (asks.Ask, *model.Event, error) {
	approval := &model.AskApproval{Documents: requested.Documents}
	approved, err := docs.LatestApprovedReview(ctx, tx, requested.Documents[0].ArtifactID)
	if err != nil {
		return asks.Ask{}, nil, err
	}
	if approved != nil {
		approval.Approved = &model.AskApprovalApproved{
			Version: approved.Version, CarriesVersion: approved.CarriesVersion,
			At: approved.CreatedAt.UTC().Format(time.RFC3339Nano), By: approved.Actor,
		}
	}
	ask, event, err := asks.Open(ctx, ledger.Asks, requested.Lock, asks.New{
		ID: uuid.NewString(), At: requested.At,
		IssueKey: requested.Owner.IssueKey, ArtifactID: requested.Owner.ArtifactID, Spec: requested.Spec,
		Author: who, Kind: "approval", Question: asks.ApprovalQuestion(requested.Documents, summary),
		Options: ApprovalOptions, Urgency: "high", Approval: approval,
		Project: requested.Project,
	})
	if err != nil {
		return asks.Ask{}, nil, err
	}
	appended, err := a.appendAskEvent(ledger, event)
	return ask, appended, err
}

type renewal struct {
	documents        []model.AskApprovalDocument
	summary, waitsOn string
	changed          bool
}

// RefuseRenewing refuses a request for approval that would rewrite the open one while the person asked
// reads it: one with another summary, or with a document that the open one does not name. documents are
// RequestedOver's, an empty summary keeps the one that stands, and waitsOn is "human" or "agent".
func RefuseRenewing(open asks.Ask, documents []model.AskApprovalDocument, summary, waitsOn string) error {
	_, err := renewalOf(open, documents, summary, waitsOn)
	return err
}

func renewalOf(open asks.Ask, documents []model.AskApprovalDocument, summary, waitsOn string) (renewal, error) {
	stands, err := asks.ApprovalSummary(open)
	if err != nil {
		return renewal{}, err
	}
	stands = pmdoc.LineFeeds(stands)
	if summary == "" {
		summary = stands
	}
	changed := summary != stands || len(documents) != len(open.Approval.Documents)
	if waitsOn == "human" && changed {
		return renewal{}, apicode.Refuse(apicode.ApprovalWaitsOnHuman,
			"the approval request already waits on the human, asking %q, and a different summary or another document would rewrite the card they are reading, so nothing was changed; raise what changed with the human first, in the request's thread or as an ask block in the document, and once they have agreed to every point in it and a reply or a new version leaves the request waiting on you, hand it back with the new summary",
			open.Question)
	}
	return renewal{documents: documents, summary: summary, waitsOn: waitsOn, changed: changed}, nil
}

func (a *Asks) renewRequest(ctx context.Context, ledger *docs.Ledger, requested Requested, open asks.Ask, renewal renewal, who model.Actor) (asks.Ask, []*model.Event, error) {
	ask, lock := open, requested.Lock
	var appended []*model.Event
	if renewal.waitsOn == "agent" {
		if renewal.changed {
			// Readers of the event see the versions that the hand-back below asks about.
			documents := asks.AskedAgain(renewal.documents)
			_, renewed, err := asks.RenewApproval(ctx, ledger.Asks, lock, open.ID, asks.Renewal{Documents: documents, Summary: renewal.summary}, who)
			if err != nil {
				return asks.Ask{}, nil, err
			}
			event, err := a.appendAskEvent(ledger, renewed)
			if err != nil {
				return asks.Ask{}, nil, err
			}
			appended = append(appended, event)
		}
		var handedBack *asks.Event
		var err error
		if ask, handedBack, err = asks.HandBack(ctx, ledger.Asks, lock, open.ID, who); err != nil {
			return asks.Ask{}, nil, err
		}
		event, err := a.appendAskEvent(ledger, handedBack)
		if err != nil {
			return asks.Ask{}, nil, err
		}
		appended = append(appended, event)
	}
	following, err := asks.FollowAuthor(ctx, ledger.Asks, lock, open.ID, who, requested.At)
	if err != nil {
		return asks.Ask{}, nil, err
	}
	if len(appended) == 0 && following.Changed {
		event, err := a.appendAskEvent(ledger, following.Event())
		return ask, []*model.Event{event}, err
	}
	cause := graphstore.NoEvent
	if len(appended) > 0 {
		cause = graphstore.LatestEvent
	}
	return ask, appended, ledger.Queue(func(b *store.WriteBatch) error {
		following.QueueCaused(b, cause)
		return nil
	})
}

// RequestedOver are the documents that a request for approval asks about: those of the open request that it
// renews, and then those of documents that the open one does not name. open is nil for a new request.
func RequestedOver(open *asks.Ask, documents []model.AskApprovalDocument) []model.AskApprovalDocument {
	if open == nil {
		return documents
	}
	all := slices.Clone(open.Approval.Documents)
	for _, document := range documents {
		if !slices.ContainsFunc(all, func(held model.AskApprovalDocument) bool { return held.ArtifactID == document.ArtifactID }) {
			all = append(all, document)
		}
	}
	return all
}

func artifactIDs(documents []model.AskApprovalDocument) []string {
	ids := make([]string, len(documents))
	for index, document := range documents {
		ids[index] = document.ArtifactID
	}
	return ids
}
