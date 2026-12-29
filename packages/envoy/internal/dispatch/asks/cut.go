package asks

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// LeaveOut leaves out of an answer at a past time what no record gives of its asks then, each ask
// at its JSON pointer, and with trees the trees of what it leaves out. It returns the asks whose
// anchor names no block and that no record says it of (docs.PositionOf). At present it does nothing.
func (r *Reads) LeaveOut(ctx context.Context, asks []Ask, at func(index int) string, trees bool) (undatedBlocks map[string]bool, err error) {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut || len(asks) == 0 {
		return nil, nil
	}
	if err := r.leaveOutPeople(ctx, asks, at); err != nil {
		return nil, err
	}
	ids := make([]string, len(asks))
	var unpinned []string
	for index := range asks {
		ids[index] = asks[index].ID
		if asks[index].Anchor.NamesNoBlock() {
			unpinned = append(unpinned, asks[index].ID)
		}
	}
	unworded, err := asof.IDsAt(ctx, r.db, asof.AsksWordingUnknownStatement, ids, cut)
	if err != nil {
		return nil, fmt.Errorf("read which asks have no wording at the cut: %w", err)
	}
	if len(unpinned) > 0 {
		if undatedBlocks, err = asof.IDsAt(ctx, r.db, asof.AskAnchorBlocksNotGivenStatement, unpinned, cut); err != nil {
			return nil, fmt.Errorf("read which asks' anchor blocks no record gives at the cut: %w", err)
		}
	}
	for index, ask := range asks {
		place := at(index)
		asof.LeaveOut(ctx, place+"/"+model.ReferencedByCountKey, place+"/rewrite")
		LeaveOutParts(ctx, place, len(ask.Options), ask.Answer != nil)
		if unworded[ask.ID] {
			asof.LeaveOut(ctx, place+"/question", place+"/options", place+"/multiple", place+"/urgency")
			if trees {
				asof.LeaveOut(ctx, place+"/question_tree")
			}
		}
		if ask.WaitingOnPerson == "" {
			asof.LeaveOut(ctx, place+"/waiting_on_person")
		}
		if ask.Approval != nil && len(ask.Approval.Documents) == 0 {
			asof.LeaveOut(ctx, place+"/approval/documents")
		}
		if undatedBlocks[ask.ID] {
			asof.LeaveOut(ctx, place+"/anchor/block_id")
		}
	}
	return undatedBlocks, nil
}

// LeaveOutParts leaves out the ids of the parts of the ask at place, which are kept for the present.
func LeaveOutParts(ctx context.Context, place string, options int, answered bool) {
	asof.LeaveOut(ctx, place+"/revision")
	option := asof.ElementsOf(place + "/options")
	for index := range options {
		asof.LeaveOut(ctx, option(index)+"/id")
	}
	if answered {
		asof.LeaveOut(ctx, place+"/answer/id")
	}
}

func (r *Reads) leaveOutPeople(ctx context.Context, asks []Ask, at func(index int) string) error {
	var ids []string
	for _, ask := range asks {
		if ask.WaitingOnPerson != "" {
			ids = append(ids, ask.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if r.Named == nil {
		return nil
	}
	names := r.Named(ctx)
	if names == nil {
		return nil
	}
	found, err := r.db.Query(asof.WithoutCut(ctx), `
		select a.id::text, coalesce(a.project_key, '')
		from `+rows.Judged(rows.ID, rows.ProjectKey)+` a
		where a.id = any($1::uuid[])`, ids)
	if err != nil {
		return fmt.Errorf("read the current projects of past asks: %w", err)
	}
	projects := make(map[string]string, len(ids))
	var id, project string
	if _, err := pgx.ForEachRow(found, []any{&id, &project}, func() error {
		projects[id] = project
		return nil
	}); err != nil {
		return fmt.Errorf("read the current projects of past asks: %w", err)
	}
	for index, ask := range asks {
		if ask.WaitingOnPerson == "" {
			continue
		}
		seen, err := names(projects[ask.ID])
		if err != nil {
			return err
		}
		if _, visible := slices.BinarySearch(seen, ask.WaitingOnPerson); !visible {
			asof.LeaveOut(ctx, at(index)+"/waiting_on_person")
		}
	}
	return nil
}
