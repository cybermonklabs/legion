package asking

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// List is a request for asks across the projects that its caller reads, or for those of one place.
type List struct {
	Filter asks.Filter
	// Source, where set, narrows the list to the questions in the blocks of the document that the
	// text of an item belongs to. Page then counts blocks, so its caller cuts the page.
	Source *Source
	Page   asks.Page
	// Snoozes is the login whose snoozes the asks carry, or "".
	Snoozes string
	Show    Showing
}

// Source is an item, of one of refs.QuestionSourceKinds.
type Source struct{ Kind, ID string }

// Listed are the asks of a List, as one snapshot holds them. AsOf is the time of the snapshot, or the
// past time that the request reads.
type Listed struct {
	Shown
	AsOf time.Time
	// Document holds the Questions of the Source, by their blocks.
	Document  string
	Questions []displaymodel.ReferenceQuestion
}

// List reads asks. caller is who asks, with the credential that says what they may see. A count of no place
// is one statement, which needs no snapshot.
func (a *Asks) List(ctx context.Context, caller model.Actor, list List) (Listed, error) {
	who := caller.Recorded()
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		return Listed{}, err
	}
	var listed Listed
	reader, source := asks.Reader{Who: who, Snoozes: list.Snoozes}, list.Source
	switch place := list.Filter.Place; {
	case source != nil:
	case list.Filter.IDs != nil && len(list.Filter.IDs) == 0:
		alone := &store.ReadBatch{}
		queueAsOf(ctx, alone, &listed.AsOf)
		return listed, a.Reads.Send(ctx, alone)
	case place == nil && list.Page.Limit == 0:
		first := &store.ReadBatch{}
		queueAsOf(ctx, first, &listed.AsOf)
		listed.Shown, err = a.show(ctx, a.Reads, first, reader, asks.Across(credential, list.Filter, &list.Page), Showing{})
		return listed, err
	case place != nil && place.Document != "":
		listed.Shown, err = a.showOver(ctx, asks.Case{}, list.Show, func(reads *asks.Reads, show Showing) (Shown, error) {
			first, filter := &store.ReadBatch{}, list.Filter
			queueAsOf(ctx, first, &listed.AsOf)
			var seen *model.Viewer
			if err := show.Held(first, func(viewer model.Viewer) { seen = &viewer }); err != nil {
				return Shown{}, err
			}
			document, err := reads.ReadDocument(ctx, first, *place)
			if err != nil {
				return Shown{}, err
			}
			filter.Place, show.Held = &document, func(_ *store.ReadBatch, give func(model.Viewer)) error {
				if seen != nil {
					give(*seen)
				}
				return nil
			}
			return a.show(ctx, reads, &store.ReadBatch{}, reader, asks.Across(credential, filter, &list.Page), show)
		})
		return listed, err
	default:
		listed.Shown, err = a.showOver(ctx, asks.Case{}, list.Show, func(reads *asks.Reads, show Showing) (Shown, error) {
			first := &store.ReadBatch{}
			queueAsOf(ctx, first, &listed.AsOf)
			return a.show(ctx, reads, first, reader, asks.Across(credential, list.Filter, &list.Page), show)
		})
		return listed, err
	}
	listed.Shown, err = a.Snapshot(ctx, func(tx store.Tx, withoutRoutes bool) (Shown, error) {
		first := &store.ReadBatch{}
		queueAsOf(ctx, first, &listed.AsOf)
		if err := a.Reads.InRead(tx).Send(ctx, first); err != nil {
			return Shown{}, err
		}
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
		show := list.Show
		show.WithoutRoutes = withoutRoutes
		return a.Show(ctx, tx, reader, asks.Across(credential, list.Filter, nil), show)
	})
	return listed, err
}

// SeenIssue refuses, in the snapshot of a read, the issue with the key where it is not there or the
// caller of the request may not see it. The context and the viewer that it returns hold what they may
// see in that snapshot.
type SeenIssue func(ctx context.Context, tx store.Tx, key string) (context.Context, *model.Viewer, error)

// ActivityList is a request for a page of the asks on an issue by the last activity in their threads.
type ActivityList struct {
	Issue   string
	Seen    SeenIssue
	State   string
	Page    threadpage.Page
	Threads bool
}

// ActivityListed are the asks of an ActivityList and the position of each, as one snapshot holds
// them. Its Total counts the threads that the page was cut from, and its Viewer is what the caller may
// see in that snapshot.
type ActivityListed struct {
	Shown
	Positions []threadpage.Position
}

// ListByActivity reads asks by the last activity in their threads. In one snapshot it judges the
// issue, chooses the page and reads the asks on it.
func (a *Asks) ListByActivity(ctx context.Context, reader asks.Reader, list ActivityList) (ActivityListed, error) {
	var selected threadpage.Selected
	shown, err := a.Snapshot(ctx, func(tx store.Tx, withoutRoutes bool) (Shown, error) {
		ctx, viewer, err := list.Seen(ctx, tx, list.Issue)
		if err != nil {
			return Shown{}, err
		}
		reads := a.Reads.InRead(tx)
		selected, err = reads.ThreadPageUnchecked(ctx, list.Issue, list.State, list.Page)
		if err != nil {
			return Shown{}, err
		}
		if err := list.Page.RequireReached(selected, func(first threadpage.Page) (threadpage.Selected, error) {
			return reads.ThreadPageUnchecked(ctx, list.Issue, asks.StateAll, first)
		}); err != nil || len(selected.Positions) == 0 {
			return Shown{}, err
		}
		shown, err := a.Show(ctx, tx, reader, asks.Picked(selected.IDs()).Resolved(),
			Showing{Threads: list.Threads, Answers: true, WithoutRoutes: withoutRoutes})
		shown.Viewer = viewer
		return shown, err
	})
	shown.Total = selected.Total
	return ActivityListed{Shown: shown, Positions: selected.Positions}, err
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
