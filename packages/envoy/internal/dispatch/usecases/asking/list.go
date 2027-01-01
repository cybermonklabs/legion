package asking

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/threadpage"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// List is a request for asks across the projects that its caller reads.
type List struct {
	Filter asks.Filter
	// Source, where set, narrows the list to the questions in the blocks of the document that the
	// text of an item belongs to. Page then counts blocks, so its caller cuts the page.
	Source *Source
	Page   asks.Page
	// Snoozes is the login whose snoozes the asks carry, or "".
	Snoozes string
	Threads bool
}

// Source is an item, of one of refs.QuestionSourceKinds.
type Source struct{ Kind, ID string }

// Listed are the asks of a List, as one snapshot holds them.
type Listed struct {
	Shown
	AsOf time.Time
	// Document holds the Questions of the Source, by their blocks.
	Document  string
	Questions []displaymodel.ReferenceQuestion
}

// List reads asks. caller is who asks, with the credential that says what they may see.
func (a *Asks) List(ctx context.Context, caller model.Actor, list List) (Listed, error) {
	who := caller.Recorded()
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		return Listed{}, err
	}
	var listed Listed
	listed.Shown, err = a.Snapshot(ctx, func(tx store.Tx, withoutRoutes bool) (Shown, error) {
		first := &store.ReadBatch{}
		asks.QueueSnapshotTime(first, &listed.AsOf)
		page := &list.Page
		if source := list.Source; source != nil {
			page = nil
			if err := a.Reads.InRead(tx).Send(ctx, first); err != nil {
				return Shown{}, err
			}
			first = nil
			viewer, err := access.Resolve(ctx, tx, caller)
			if err != nil {
				return Shown{}, err
			}
			access.KeepReader(ctx, viewer)
			if listed.Document, listed.Questions, err = a.questionsOf(ctx, tx, viewer, who, *source); err != nil {
				return Shown{}, err
			}
			list.Filter.IDs = make([]string, 0, len(listed.Questions))
			for _, question := range listed.Questions {
				if !slices.Contains(list.Filter.IDs, question.Ask) {
					list.Filter.IDs = append(list.Filter.IDs, question.Ask)
				}
			}
		}
		return a.Show(ctx, tx, asks.Reader{Who: who, Snoozes: list.Snoozes}, asks.Across(credential, list.Filter, page),
			Showing{first: first, Threads: list.Threads, Answers: true, WithoutRoutes: withoutRoutes})
	})
	return listed, err
}

// SeenIssue refuses, in the snapshot of a read, the issue that a request names where it is not there
// or its caller may not see it. The context that it returns holds what they may see in that snapshot.
type SeenIssue func(ctx context.Context, tx store.Tx) (context.Context, error)

// ActivityList is a request for a page of the asks on an issue by the last activity in their threads.
type ActivityList struct {
	Issue   string
	Seen    SeenIssue
	State   string
	Page    threadpage.Page
	Threads bool
}

// ActivityListed are the asks of an ActivityList, as one snapshot holds them. Selected holds the
// position of each.
type ActivityListed struct {
	Shown
	Selected threadpage.Selected
}

// ListByActivity reads asks by the last activity in their threads. In one snapshot it judges the
// issue, chooses the page and reads the asks on it.
func (a *Asks) ListByActivity(ctx context.Context, reader asks.Reader, list ActivityList) (ActivityListed, error) {
	var listed ActivityListed
	var err error
	listed.Shown, err = a.Snapshot(ctx, func(tx store.Tx, withoutRoutes bool) (Shown, error) {
		ctx, err := list.Seen(ctx, tx)
		if err != nil {
			return Shown{}, err
		}
		reads := a.Reads.InRead(tx)
		listed.Selected, err = reads.ThreadPageUnchecked(ctx, list.Issue, list.State, list.Page)
		if err != nil {
			return Shown{}, err
		}
		if err := list.Page.RequireReached(listed.Selected, func(first threadpage.Page) (threadpage.Selected, error) {
			return reads.ThreadPageUnchecked(ctx, list.Issue, asks.StateAll, first)
		}); err != nil || len(listed.Selected.Positions) == 0 {
			return Shown{}, err
		}
		return a.Show(ctx, tx, reader, asks.Picked(listed.Selected.IDs()),
			Showing{Threads: list.Threads, Answers: true, WithoutRoutes: withoutRoutes})
	})
	return listed, err
}

func (a *Asks) questionsOf(ctx context.Context, tx store.Tx, viewer model.Viewer, who model.Actor, source Source) (string, []displaymodel.ReferenceQuestion, error) {
	scope, found, err := a.Questions.Of(ctx, tx, viewer, who, source.Kind, source.ID)
	if err != nil {
		return "", nil, err
	}
	if err := a.RefuseQuestions(source, scope, found); err != nil {
		return "", nil, err
	}
	return scope.Document, found.Sorted(), nil
}

// RefuseQuestions refuses the questions of an item that belongs to no document that its reader may
// see, and those of a deleted document.
func (a *Asks) RefuseQuestions(source Source, scope refs.ScopeMeta, found refs.QuestionMapMeta) error {
	if scope.Document == "" {
		return apicode.Refuse(apicode.NotFound, "the text of %s %s belongs to no document", source.Kind, source.ID)
	}
	if !found.Visible {
		return nil
	}
	document := asks.Document{Found: true, Slug: &found.Slug, Name: &found.Name, DeletedAt: found.DeletedAt}
	if found.DeletedBy != nil {
		by, err := json.Marshal(found.DeletedBy)
		if err != nil {
			return fmt.Errorf("encode the actor that deleted the document: %w", err)
		}
		document.DeletedBy = by
	}
	return a.Server.RefuseDeleted(&document)
}
