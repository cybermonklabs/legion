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
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	asks.Answer
	AsOf time.Time
	// Threads is nil where the list asked for none.
	Threads map[string]Thread
	// Document holds the Questions of the Source, by their blocks.
	Document  string
	Questions []displaymodel.ReferenceQuestion
}

// List reads asks. caller is who asks, with the credential that says what they may see.
func (a *Asks) List(ctx context.Context, caller model.Actor, list List) (Listed, error) {
	who := caller.Recorded()
	var listed Listed
	err := a.Reads.Snapshot(ctx, func(tx store.Tx, reads *asks.Reads, at time.Time) error {
		listed.AsOf = at
		viewer, err := access.Resolve(ctx, tx, caller)
		if err != nil {
			return err
		}
		page := &list.Page
		if source := list.Source; source != nil {
			page = nil
			if listed.Document, listed.Questions, err = a.questionsOf(ctx, tx, viewer, who, *source); err != nil {
				return err
			}
			list.Filter.IDs = make([]string, 0, len(listed.Questions))
			for _, question := range listed.Questions {
				if !slices.Contains(list.Filter.IDs, question.Ask) {
					list.Filter.IDs = append(list.Filter.IDs, question.Ask)
				}
			}
		}
		if listed.Answer, err = reads.Read(ctx, asks.Reader{Who: who, Snoozes: list.Snoozes}, asks.Across(viewer, list.Filter, page)); err != nil || !list.Threads {
			return err
		}
		ids := make([]string, len(listed.Asks))
		for index := range listed.Asks {
			ids[index] = listed.Asks[index].ID
		}
		listed.Threads, err = a.Threads(ctx, tx, who, ThreadsOf{IDs: ids, Answers: true})
		return err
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
