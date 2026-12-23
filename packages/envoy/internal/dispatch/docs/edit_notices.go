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

// EditNoticesChannel is the Postgres notification channel a document's edit notice announces itself
// on at commit each time a writer gives it a due time (document_edit_notices_notify, migration
// 0157): the channel whose pglisten.Hub wake the server passes to RunEditNotices.
const EditNoticesChannel = "dispatch_edit_notices"

const (
	editNoticeLease     = "edit-notices"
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

const dueEditNotice = `
	select from_version, to_version, editors, last_editor from document_edit_notices
	where artifact_id = $1 and due_at <= now()`

const claimEditNotice = `
	delete from document_edit_notices where artifact_id = $1 and due_at <= now()
	returning from_version, to_version`

const dropEditNotice = `
	delete from document_edit_notices where artifact_id = $1`

const nextEditNoticeDue = `
	select ceil(extract(epoch from min(due_at) - now()) * 1000000)::bigint
	from document_edit_notices`

// RunEditNotices sends each document's edit notice once its quiet window ends: one
// artifact.human_edited event, which reaches the sessions the document credits and its issue's
// route (outbox.addAuthorRoutes). The document_edit_notices trigger wakes the sweep on
// EditNoticesChannel when a person's settled version opens or moves a quiet window, whichever
// build wrote it. A held window names no editor, has no due time and neither wakes the loop nor
// keeps its timer armed. The sweep takes editNoticeLease and sends up to editNoticeBatch due
// notices before reading the earliest due time left (nextEditNoticeDue, using the
// document_edit_notices_due index). A notice left due, whether beyond the batch or after a
// failed send, is retried as soon as editNoticeSweepSchedule.minGap allows. The gap is not a
// delivery deadline. A nil wake leaves the startup sweep and its own due times.
//
// The window is a row, not a timer, so a notice pending when a process stops can be sent by
// another process: each startup sweep also reads the earliest due time.
func (s *Service) RunEditNotices(ctx context.Context, leases duty.Leases, wake <-chan struct{}) {
	s.runEditNotices(ctx, leases, wake, editNoticeSweepSchedule)
}

func (s *Service) runEditNotices(ctx context.Context, leases duty.Leases, wake <-chan struct{}, schedule editNoticeSchedule) {
	ctx = poolguard.WithTransactionTracking(ctx)
	duty.RunWoken(ctx, duty.WokenLoop{
		Lease:  editNoticeLease,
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
	ctx = poolguard.WithTransactionTracking(ctx)
	rows, err := s.store.Pool.Query(ctx, dueEditNotices, editNoticeBatch)
	if err != nil {
		return 0, fmt.Errorf("list due edit notices: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("list due edit notices: %w", err)
	}
	if s.afterEditNoticeIDs != nil {
		s.afterEditNoticeIDs(ids)
	}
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

func ignoreUnclaimed(err error) error {
	if errors.Is(err, errEditNoticeUnclaimed) {
		return nil
	}
	return err
}

func (s *Service) sendEditNotice(ctx context.Context, artifactID string) (bool, error) {
	return s.sendEditNoticeOnce(ctx, artifactID)
}

// sendEditNoticeOnce is sendEditNotice's transaction, which it rolls back before it returns unless
// it committed.
func (s *Service) sendEditNoticeOnce(ctx context.Context, artifactID string) (bool, error) {
	// The owner is held before BEGIN, so the notice waits inside for no writer of the document.
	held, _, err := s.artifactOwnerHold(ctx, artifactID)
	if err != nil {
		return false, err
	}
	tx, err := s.store.Pool.BeginHolding(ctx, pgx.TxOptions{}, held)
	if err != nil {
		return false, fmt.Errorf("begin edit notice transaction: %w", err)
	}
	defer tx.Rollback(ctx)
	owner, open, err := lockArtifactOwner(ctx, tx, artifactID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var payload model.ArtifactHumanEditedEventPayload
	var editors, lastEditor []byte
	err = tx.QueryRow(ctx, dueEditNotice, artifactID).Scan(&payload.FromVersion, &payload.ToVersion, &editors, &lastEditor)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read due edit notice: %w", err)
	}
	if s.afterEditNoticeRead != nil {
		s.afterEditNoticeRead(artifactID)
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
		if from != payload.FromVersion || to != payload.ToVersion {
			return errEditNoticeUnclaimed
		}
		return nil
	}
	drop := func() (bool, error) {
		if err := claimed(tx.QueryRow(ctx, claimEditNotice, artifactID)); err != nil {
			return false, ignoreUnclaimed(err)
		}
		return false, tx.Commit(ctx)
	}
	if !open {
		return drop()
	}
	if err := json.Unmarshal(editors, &payload.Editors); err != nil {
		return false, fmt.Errorf("decode edit notice editors: %w", err)
	}
	var actor model.Actor
	if err := json.Unmarshal(lastEditor, &actor); err != nil {
		return false, fmt.Errorf("decode edit notice last editor: %w", err)
	}
	before, beforeFound, err := editNoticeVersion(ctx, tx, artifactID, payload.FromVersion)
	if err != nil {
		return false, err
	}
	after, afterFound, err := editNoticeVersion(ctx, tx, artifactID, payload.ToVersion)
	if err != nil {
		return false, err
	}
	if beforeFound && afterFound {
		if serverStateOnly(before, after) {
			return drop()
		}
		payload.Diff, payload.DiffTruncated = text.UnifiedDiffCut(before.Text, after.Text, editNoticeDiffBytes)
	}
	payload.ArtifactID = artifactID
	payload.Name = owner.Name
	event := model.Event{IssueKey: owner.IssueKey, Type: "artifact.human_edited", Actor: actor, Payload: payload}
	if owner.IssueKey == nil {
		event.ArtifactID = &artifactID
	}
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

func editNoticeVersion(ctx context.Context, tx pgx.Tx, artifactID string, number int) (versions.Stored, bool, error) {
	stored, err := versions.Text(ctx, tx, artifactID, number)
	if errors.Is(err, pgx.ErrNoRows) {
		return versions.Stored{}, false, nil
	}
	if err != nil {
		return versions.Stored{}, false, fmt.Errorf("read document version %d: %w", number, err)
	}
	return stored, true, nil
}
