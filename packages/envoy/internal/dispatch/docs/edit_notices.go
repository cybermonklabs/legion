package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

const defaultEditNoticeQuiet = 30 * time.Second

const openEditNotice = `
	insert into document_edit_notices (artifact_id, from_version, to_version, editors, last_editor, due_at)
	values ($1, $2 - 1, $2, $3, $4, clock_timestamp() + $5::interval)
	on conflict (artifact_id) do update set
		to_version = excluded.to_version,
		editors = (select coalesce(jsonb_agg(distinct e), '[]'::jsonb)
			from jsonb_array_elements(document_edit_notices.editors || excluded.editors) e),
		last_editor = excluded.last_editor,
		due_at = excluded.due_at`

const holdEditNotice = `
	insert into document_edit_notices (artifact_id, from_version, to_version, editors, last_editor, due_at)
	values ($1, $2 - 1, $2, $3, null, null)
	on conflict (artifact_id) do update set
		to_version = excluded.to_version,
		editors = (select coalesce(jsonb_agg(distinct e), '[]'::jsonb)
			from jsonb_array_elements(document_edit_notices.editors || excluded.editors) e),
		due_at = case when document_edit_notices.last_editor is null then null
			else clock_timestamp() + $4::interval end`

func (s *Service) recordEditNotice(ctx context.Context, tx pgx.Tx, artifactID string, version int, authors []model.Actor, latest *model.Actor) error {
	var editors []string
	for index := range authors {
		if authors[index].Kind == "user" {
			editors = append(editors, authors[index].ID)
		}
	}
	if len(editors) == 0 {
		return nil
	}
	editorsJSON, err := json.Marshal(editors)
	if err != nil {
		return fmt.Errorf("encode edit notice editors: %w", err)
	}
	if latest == nil || latest.Kind != "user" || !slices.Contains(editors, latest.ID) {
		latestKind := ""
		if latest != nil {
			latestKind = latest.Kind
		}
		s.log().Info("dispatch: a version names no latest editor among the people it lists, so its edit notice names nobody new",
			"artifact", artifactID, "version", version, "editors", len(editors), "latest_kind", latestKind)
		return writeExec(ctx, tx, "hold edit notice", holdEditNotice, artifactID, version, editorsJSON, s.editNoticeQuiet)
	}
	lastJSON, err := json.Marshal(*latest)
	if err != nil {
		return fmt.Errorf("encode edit notice last editor: %w", err)
	}
	return writeExec(ctx, tx, "open edit notice", openEditNotice, artifactID, version, editorsJSON, lastJSON, s.editNoticeQuiet)
}

// EditNoticesChannel wakes the sender of the edit notices when a notice is opened or its due time moves.
// The sender wakes on each event too (events.EventsChannel; cmd/dispatch passes one wake for both), since
// a notice is written with the event of its version.
//
// kept for one release: event-woken-notices
const EditNoticesChannel = "dispatch_edit_notices"

const EditNoticesLease = "edit-notices"

const (
	editNoticeBatch     = 20
	editNoticeDiffBytes = 4096
)

type editNoticeSchedule struct {
	minGap time.Duration
}

var editNoticeSweepSchedule = editNoticeSchedule{minGap: 5 * time.Second}

const dueEditNotices = `
	select artifact_id::text from document_edit_notices
	where due_at <= now() order by due_at limit $1`

const scheduledEditNotice = `
	select from_version, to_version, editors, last_editor from document_edit_notices
	where artifact_id = $1 and due_at is not null`

const claimEditNotice = `
	delete from document_edit_notices where artifact_id = $1 and due_at <= now()
	returning from_version, to_version`

const dropEditNotice = `
	delete from document_edit_notices where artifact_id = $1`

const nextEditNoticeDue = `
	select ceil(extract(epoch from min(due_at) - now()) * 1000000)::bigint
	from document_edit_notices`

func (s *Service) RunEditNotices(ctx context.Context, leases duty.Leases, wake <-chan struct{}, interval time.Duration) {
	schedule := editNoticeSweepSchedule
	if interval != 0 {
		schedule.minGap = interval
	}
	s.runEditNotices(ctx, leases, wake, schedule)
}

func (s *Service) runEditNotices(ctx context.Context, leases duty.Leases, wake <-chan struct{}, schedule editNoticeSchedule) {
	ctx = poolguard.WithTransactionTracking(ctx)
	duty.RunWoken(ctx, duty.WokenLoop{
		Lease:  EditNoticesLease,
		Leases: leases,
		Logger: s.logger,
		Wake:   wake,
		MinGap: schedule.minGap,
		Retry:  schedule.minGap,
		Clock:  s.clock,
		Pass:   s.editNoticePass,
	})
}

func (s *Service) editNoticePass(ctx context.Context) time.Time {
	sent, err := s.sendDueEditNotices(ctx)
	if sent > 0 {
		s.log().Info("dispatch: sent edit notices", "notices", sent)
	}
	switch {
	case ctx.Err() != nil:
		return time.Time{}
	case err != nil:
		s.log().Error("dispatch: send edit notices", "error", err)
		return s.clock.Now()
	}
	var wait *int64
	if err := s.store.Pool.QueryRow(ctx, nextEditNoticeDue).Scan(&wait); err != nil {
		if ctx.Err() != nil {
			return time.Time{}
		}
		s.log().Error("dispatch: read the next edit notice's due time", "error", err)
		return s.clock.Now()
	}
	if wait == nil {
		return time.Time{}
	}
	return s.clock.Now().Add(time.Duration(*wait) * time.Microsecond)
}

func (s *Service) sendDueEditNotices(ctx context.Context) (int, error) {
	ctx = store.WithBackgroundPass(poolguard.WithTransactionTracking(ctx))
	rows, err := s.store.Pool.Query(ctx, dueEditNotices, editNoticeBatch)
	if err != nil {
		return 0, fmt.Errorf("list due edit notices: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("list due edit notices: %w", err)
	}
	s.serviceSeams.runAfterEditNoticeIDs(ids)
	sent := 0
	for _, id := range ids {
		if ctx.Err() != nil {
			return sent, nil
		}
		ok, err := s.sendEditNotice(ctx, id)
		if err != nil {
			s.log().Error("dispatch: send an edit notice", "artifact", id, "error", err)
			continue
		}
		if ok {
			sent++
		}
	}
	return sent, nil
}

var errEditNoticeUnclaimed = errors.New("the due edit notice is no longer the one read")

// An install can land while the step waits for its turn.
var errEditNoticeReadOutdated = errors.New("the edit notice was read under an earlier block schema")

func ignoreUnclaimed(err error) error {
	if errors.Is(err, errEditNoticeUnclaimed) {
		return nil
	}
	return err
}

type editNotice struct {
	payload         model.ArtifactHumanEditedEventPayload
	actor           model.Actor
	serverStateOnly bool
}

// readEditNotice runs before the owner's lock is taken, because comparing two large versions is slow
// and each write of that owner waits for the lock. Its answer stays true while the notice's row holds
// the same two version numbers and the served block schema is the same: the text of a stored version
// never changes, each write of the row names a newer version, and the schema decides what a text's
// typed blocks are. It leaves to the claim whether the notice is due, because a notice can fall due
// while the step waits for the lock.
func (s *Service) readEditNotice(ctx context.Context, q store.Queryer, artifactID string) (notice editNotice, scheduled bool, err error) {
	var editors, lastEditor []byte
	err = q.QueryRow(ctx, scheduledEditNotice, artifactID).Scan(&notice.payload.FromVersion, &notice.payload.ToVersion, &editors, &lastEditor)
	if errors.Is(err, pgx.ErrNoRows) {
		return editNotice{}, false, nil
	}
	if err != nil {
		return editNotice{}, false, fmt.Errorf("read edit notice: %w", err)
	}
	notice.payload.ArtifactID = artifactID
	if err := json.Unmarshal(editors, &notice.payload.Editors); err != nil {
		return editNotice{}, false, fmt.Errorf("decode edit notice editors: %w", err)
	}
	if err := json.Unmarshal(lastEditor, &notice.actor); err != nil {
		return editNotice{}, false, fmt.Errorf("decode edit notice last editor: %w", err)
	}
	before, beforeFound, err := editNoticeVersion(ctx, q, artifactID, notice.payload.FromVersion)
	if err != nil {
		return editNotice{}, false, err
	}
	after, afterFound, err := editNoticeVersion(ctx, q, artifactID, notice.payload.ToVersion)
	if err != nil {
		return editNotice{}, false, err
	}
	if beforeFound && afterFound {
		notice.serverStateOnly = serverStateOnly(before, after)
		if !notice.serverStateOnly {
			notice.payload.Diff, notice.payload.DiffTruncated = text.UnifiedDiffCut(before.Text, after.Text, editNoticeDiffBytes)
		}
	}
	return notice, true, nil
}

func (s *Service) sendEditNotice(ctx context.Context, artifactID string) (bool, error) {
	for {
		schema := pmdoc.ServedSchema()
		notice, scheduled, err := s.readEditNotice(ctx, s.store.Pool, artifactID)
		if err != nil || !scheduled {
			return false, err
		}
		s.serviceSeams.runAfterEditNoticeRead(artifactID)
		sent, err := s.sendEditNoticeAsRead(ctx, artifactID, schema, notice)
		if !errors.Is(err, errEditNoticeReadOutdated) {
			return sent, err
		}
	}
}

func (s *Service) sendEditNoticeAsRead(ctx context.Context, artifactID string, schema pmdoc.Schema, notice editNotice) (bool, error) {
	var owner artifactOwner
	var open, gone, sent bool
	err := s.store.Pool.InBackground(ctx, store.BackgroundStep{
		Name: "edit-notices", Subject: artifactID,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
			owner, open, err = lockArtifactOwner(ctx, tx, artifactID)
			if gone = errors.Is(err, pgx.ErrNoRows); gone {
				return nil
			}
			return err
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			defer tx.Rollback(ctx)
			if !gone {
				sent, err = s.sendEditNoticeTx(ctx, tx, artifactID, schema, notice, owner, open)
			}
			return err
		},
	})
	return sent, err
}

func (s *Service) sendEditNoticeTx(ctx context.Context, tx pgx.Tx, artifactID string, schema pmdoc.Schema, notice editNotice, owner artifactOwner, open bool) (bool, error) {
	if schemaMovedFrom(schema) != nil {
		return false, errEditNoticeReadOutdated
	}
	claimed := func(row pgx.Row) error {
		var from, to int
		err := row.Scan(&from, &to)
		if errors.Is(err, pgx.ErrNoRows) {
			return errEditNoticeUnclaimed
		}
		if err != nil {
			return fmt.Errorf("claim edit notice: %w", err)
		}
		if from != notice.payload.FromVersion || to != notice.payload.ToVersion {
			return errEditNoticeUnclaimed
		}
		return nil
	}
	if !open || notice.serverStateOnly {
		if err := claimed(tx.QueryRow(ctx, claimEditNotice, artifactID)); err != nil {
			return false, ignoreUnclaimed(err)
		}
		if schemaMovedFrom(schema) != nil {
			return false, nil
		}
		return false, tx.Commit(ctx)
	}
	notice.payload.Name = owner.Name
	for _, editor := range notice.payload.Editors {
		notice.actor = notice.actor.After(model.Actor{Kind: "user", ID: editor})
	}
	event := documentOwnerEvent(model.ArtifactHumanEdited, owner, artifactID, notice.actor, notice.payload)
	var appended model.Event
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("", claimEditNotice, artifactID).QueryRow(claimed)
		if err := s.events.QueueAppend(b, event, func(written model.Event) { appended = written }); err != nil {
			return fmt.Errorf("append edit notice: %w", err)
		}
		return nil
	}); err != nil {
		return false, ignoreUnclaimed(err)
	}
	if schemaMovedFrom(schema) != nil {
		return false, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit edit notice: %w", err)
	}
	s.events.Publish(appended)
	return true, nil
}

func serverStateOnly(before, after versions.Stored) bool {
	beforeTree, err := before.Tree()
	if err != nil {
		return false
	}
	afterTree, err := after.Tree()
	if err != nil {
		return false
	}
	pmdoc.StripServerOwnedAttrs(beforeTree)
	pmdoc.StripServerOwnedAttrs(afterTree)
	stripListSpread(beforeTree)
	stripListSpread(afterTree)
	return beforeTree.Equal(afterTree)
}

func stripListSpread(node *pmdoc.Node) {
	switch node.Type {
	case "bullet_list", "ordered_list":
		if listItemHoldsTypedBlock(node) {
			node.ClearListSpread()
			for _, item := range node.Children {
				item.ClearListSpread()
			}
		}
	}
	for _, child := range node.Children {
		stripListSpread(child)
	}
}

func listItemHoldsTypedBlock(list *pmdoc.Node) bool {
	for _, item := range list.Children {
		for _, block := range item.Children {
			if pmdoc.IsTypedBlock(block.Type) {
				return true
			}
			if block.Type == "footnote_definition" {
				for _, held := range block.Children {
					if pmdoc.IsTypedBlock(held.Type) {
						return true
					}
				}
			}
		}
	}
	return false
}

func editNoticeVersion(ctx context.Context, q store.Queryer, artifactID string, number int) (versions.Stored, bool, error) {
	stored, err := versions.Text(ctx, q, artifactID, number)
	if errors.Is(err, pgx.ErrNoRows) {
		return versions.Stored{}, false, nil
	}
	if err != nil {
		return versions.Stored{}, false, fmt.Errorf("read document version %d: %w", number, err)
	}
	return stored, true, nil
}
