package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	// ErrLostPlacesGone is the end of the job of the lost places: its control row is not there.
	ErrLostPlacesGone = errors.New("the return of the lost places has no control row")
	// ErrLostPlacesLater says that the job has documents left for a later try, or waits until one build serves.
	ErrLostPlacesLater = errors.New("the return of the lost places goes on later")
)

const (
	lostPlacesQuiet = 10 * time.Minute
	lostPlacesRest  = 100 * time.Millisecond
	lostPlacesWait  = 2 * time.Second
	lostPlacesRun   = 24 * time.Hour
)

type lostPlacesStep struct {
	ended string
	done  string
	left  string
}

var lostPlacesSteps = map[string]lostPlacesStep{
	"count":     {ended: "counted", done: `returned_at is null`, left: `false`},
	"return":    {ended: "returned", done: `returned_at >= $1`, left: `returned_at is null and kind = any($2)`},
	"take back": {ended: "taken back", done: `taken_back_at >= $1`, left: `returned_at is not null and taken_back_at is null and kind = any($2)`},
}

type lostPlacesRow struct {
	step    string
	kinds   []int16
	started *time.Time
}

// LostPlacesSettled says whether the control row asks for nothing now.
func (s *Service) LostPlacesSettled(ctx context.Context) (bool, error) {
	control, err := s.readLostPlaces(ctx)
	_, asked := lostPlacesSteps[control.step]
	return !asked, err
}

func (s *Service) readLostPlaces(ctx context.Context) (lostPlacesRow, error) {
	var control lostPlacesRow
	if err := s.store.Pool.QueryRow(ctx, `select step, kinds from lost_places_control`).Scan(&control.step, &control.kinds); err != nil {
		return control, fmt.Errorf("read what the return of the lost places is asked for: %w", store.ProgressRowGone(ErrLostPlacesGone, err))
	}
	return control, nil
}

// SettleLostPlaces does what the control row asks for, and answers how many rows it changed.
//
// "count" lists in lost_places each comment and ask that has a place to get back (pmdoc.PlaceFinder.ReturnOf), and changes
// nothing else. A suggestion stays as it is, since its words can ask for another change where the sentence around them is
// another; the result only counts those without a place. "return" gives the listed rows of the asked kinds their places, and "take back" puts those back as they
// were. Both wait until every live process serves this build, and take one document at a time. They leave a document that
// somebody edits for a later try, which the caller makes after ErrLostPlacesLater, and end a day after their start.
// The control row is read before each document, so a change of its step stops the work.
func (s *Service) SettleLostPlaces(ctx context.Context) (int64, error) {
	control, err := s.readLostPlaces(ctx)
	if err != nil {
		return 0, err
	}
	if _, asked := lostPlacesSteps[control.step]; !asked {
		return 0, nil
	}
	if control.step != "count" {
		oneBuild, err := processes.EveryLiveServes(ctx, s.store.Pool, s.buildCommit)
		if err != nil {
			return 0, err
		}
		if !oneBuild {
			return 0, ErrLostPlacesLater
		}
	}
	if err := s.store.Pool.QueryRow(ctx, `
		update lost_places_control set started_at = case when ended_at is null then coalesce(started_at, now()) else now() end,
			ended_at = null, result = null
		where step = $1 returning kinds, started_at
	`, control.step).Scan(&control.kinds, &control.started); err != nil {
		return 0, fmt.Errorf("record the start of the step %q of the lost places: %w", control.step, err)
	}
	var changed int64
	switch control.step {
	case "count":
		err = s.listLostPlaces(ctx)
	case "return":
		changed, err = s.moveLostPlaces(ctx, control, s.returnPlacesIn)
	case "take back":
		changed, err = s.moveLostPlaces(ctx, control, s.takePlacesBackIn)
	}
	if err != nil {
		return changed, err
	}
	return changed, s.endLostPlaces(ctx, control)
}

func (s *Service) endLostPlaces(ctx context.Context, control lostPlacesRow) error {
	step := lostPlacesSteps[control.step]
	var result json.RawMessage
	err := s.store.Pool.QueryRow(ctx, `
		update lost_places_control set step = $3, ended_at = now(), result = (
			select jsonb_build_object(
				'in_their_block', count(*) filter (where done and kind = 1), 'in_the_document', count(*) filter (where done and kind = 2),
				'whole_again', count(*) filter (where done and kind = 3), 'on_their_first_words', count(*) filter (where done and kind = 4),
				'asks', count(*) filter (where done and mark_type = 'dispatchAsk'), 'documents', count(distinct artifact_id) filter (where done),
				'left', count(*) filter (where waits), 'suggestions_that_stay', (
					select count(*) from comments c where c.suggestion is not null and c.suggestion->>'accepted' is null
						and (c.anchor->>'orphaned')::boolean and not c.resolved and c.deleted_at is null))
			from (select *, `+step.done+` as done, `+step.left+` as waits from lost_places
				where $1::timestamptz is not null and $2::smallint[] is not null) listed)
		where step = $4 returning result
	`, control.started, control.kinds, step.ended, control.step).Scan(&result)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("record the end of the step %q of the lost places: %w", control.step, err)
	}
	s.log().Info("dispatch: the lost places are "+step.ended, "result", string(result))
	return nil
}

func (s *Service) moveLostPlaces(ctx context.Context, control lostPlacesRow, move func(context.Context, string, []int16) (int64, error)) (int64, error) {
	documents, err := s.listedDocuments(ctx, `
		select distinct artifact_id::text from lost_places where `+lostPlacesSteps[control.step].left+` and $1::timestamptz is not null order by 1
	`, control.started, control.kinds)
	if err != nil {
		return 0, err
	}
	var changed int64
	later := 0
	for _, document := range documents {
		now, err := s.readLostPlaces(ctx)
		if err != nil {
			return changed, err
		}
		if now.step != control.step {
			return changed, nil
		}
		began := s.clock.Now()
		moved, err := move(ctx, document, control.kinds)
		changed += moved
		switch {
		case ctx.Err() != nil:
			return changed, ctx.Err()
		case err != nil:
			later++
			if !errors.Is(err, ErrLostPlacesLater) && !errors.Is(err, store.ErrStepWaited) {
				s.log().Warn("dispatch: the lost places of a document wait for a later try", "artifact", document, "error", err)
			}
		}
		if err := s.restFrom(ctx, began); err != nil {
			return changed, err
		}
	}
	if later > 0 && s.now().Sub(*control.started) < lostPlacesRun {
		return changed, ErrLostPlacesLater
	}
	return changed, nil
}

func (s *Service) restFrom(ctx context.Context, began time.Time) error {
	return s.clock.Sleep(ctx, max(s.clock.Now().Sub(began), lostPlacesRest))
}

func (s *Service) listedDocuments(ctx context.Context, sql string, args ...any) ([]string, error) {
	rows, err := s.store.Pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("list the documents with places to return: %w", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the documents with places to return: %w", err)
	}
	return documents, nil
}

type madePlace struct {
	id       string
	markType string
	author   model.Actor
	anchor   model.Anchor
	named    string
	first    string
	kind     pmdoc.PlaceReturn
}

func (p madePlace) markRef() pmdoc.MarkRef {
	return pmdoc.MarkRef{Type: p.markType, ID: p.anchor.MarkID}
}

func (p madePlace) row() pmdoc.MadeRow {
	return pmdoc.MadeRow{
		PlaceRow: pmdoc.PlaceRow{Mark: p.markRef(), Quote: p.anchor.Quote, BlockID: p.named}, First: p.first, Lost: p.anchor.Orphaned,
	}
}

var (
	openMadeRows = `
		select c.id, c.created_at, c.author, c.anchor, (c.anchor->>'artifact_id')::uuid as document, 'comment.created' as made_by, ` + commentMarkType("comments") + ` as mark_type
		from comments c
		where c.anchor is not null and not c.resolved and c.deleted_at is null and c.suggestion is null
		union all
		select a.id, a.created_at, a.author, a.anchor, ` + store.CanonicalUUID(`a.anchor->>'artifact_id'`) + `, 'ask.opened', ` + commentMarkType("asks") + `
		from ` + askrows.Unchecked(askrows.ID, askrows.CreatedAt, askrows.Author, askrows.Anchor, askrows.RowOpen) + ` a
		where a.anchor is not null and a.row_open`
	documentsWithOpenPlaces = `
		select distinct d.id::text from (` + openMadeRows + `) made join artifacts d on d.id = made.document
		where d.kind = 'doc' and not exists (select from artifact_retirements r where r.artifact_id = d.id)
			and not exists (select from artifact_deletions g where g.artifact_id = d.id and g.deleted_at is not null)
		order by 1`
	madePlacesOf = `
		select made.id::text, made.mark_type, made.author, made.anchor, coalesce(nullif(made.anchor->>'block_id', ''), made.anchor->>'cleared_block_id', ''),
			coalesce(case made.made_by
				when 'ask.opened' then (select e.payload->'anchor'->>'quote' from events e where e.type = 'ask.opened' and e.payload->>'id' = made.id::text order by e.id limit 1)
				else (select e.payload->'anchor'->>'quote' from events e where e.type = 'comment.created' and e.payload->>'id' = made.id::text order by e.id limit 1)
			end, '')
		from (` + openMadeRows + `) made
		where made.document = $1
		order by made.created_at, made.id`
)

func madePlaces(ctx context.Context, q store.Queryer, artifactID string) ([]madePlace, error) {
	rows, err := q.Query(ctx, madePlacesOf, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the places of %s: %w", artifactID, err)
	}
	places, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (place madePlace, err error) {
		var author, anchor []byte
		if err := row.Scan(&place.id, &place.markType, &author, &anchor, &place.named, &place.first); err != nil {
			return place, err
		}
		if err := json.Unmarshal(author, &place.author); err != nil {
			return place, err
		}
		return place, model.DecodeAnchor(anchor, &place.anchor)
	})
	if err != nil {
		return nil, fmt.Errorf("read the places of %s: %w", artifactID, err)
	}
	return slices.DeleteFunc(places, func(place madePlace) bool {
		return place.anchor.MarkID == "" || !place.anchor.Orphaned && (place.first == "" || place.first == place.anchor.Quote)
	}), nil
}

type returnedPlace struct {
	madePlace
	at      []pmdoc.Range
	attrs   pmdoc.MarkAttrs
	wanted  model.Anchor
	cleared string
	marked  []pmdoc.MarkedStretch
}

func returnedPlaces(tree *pmdoc.Node, places []madePlace) ([]returnedPlace, error) {
	rows := make([]pmdoc.PlaceRow, len(places))
	for index, place := range places {
		rows[index] = place.row().PlaceRow
	}
	finder := pmdoc.NewPlaceFinder(pmdoc.NewQuoteFinder(tree), rows)
	var returned []returnedPlace
	for _, place := range places {
		back, err := finder.ReturnOf(place.row())
		if err != nil {
			return nil, documentSchemaError(err)
		}
		if back.Kind == pmdoc.NoReturn {
			continue
		}
		place.kind = back.Kind
		found := returnedPlace{madePlace: place, at: []pmdoc.Range{back.Range}, wanted: place.anchor}
		found.attrs = MarkSpec{Kind: MarkKind(place.markType), ID: place.anchor.MarkID, By: place.author}.pmMark().Attrs
		if !place.anchor.Orphaned {
			var held bool
			if found.marked, held, err = finder.MarkedIn(place.markRef(), place.named); err != nil {
				return nil, documentSchemaError(err)
			}
			if !held {
				continue
			}
			found.attrs, _ = finder.Marked(place.markRef())
		}
		block, err := blockNamedFor(tree, back.Range)
		if err != nil {
			return nil, err
		}
		if block == "" {
			continue
		}
		found.wanted.Quote, found.wanted.Orphaned, found.wanted.BlockID, found.wanted.TornParts = back.Quote, false, &block, ""
		returned = append(returned, found)
	}
	return returned, nil
}

func (s *Service) listLostPlaces(ctx context.Context) error {
	documents, err := s.listedDocuments(ctx, documentsWithOpenPlaces)
	if err != nil {
		return err
	}
	var ids, artifacts, types []string
	var kinds []int16
	for _, document := range documents {
		places, err := madePlaces(ctx, s.store.Pool, document)
		if err != nil {
			return err
		}
		if len(places) == 0 {
			continue
		}
		began := s.clock.Now()
		tree, err := s.storedTree(ctx, document)
		var returned []returnedPlace
		if err == nil {
			returned, err = returnedPlaces(tree, places)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			s.log().Warn("dispatch: the count of the lost places leaves out a document it cannot read", "artifact", document, "error", err)
		}
		for _, place := range returned {
			ids, artifacts = append(ids, place.id), append(artifacts, document)
			types, kinds = append(types, place.markType), append(kinds, int16(place.kind))
		}
		if err := s.restFrom(ctx, began); err != nil {
			return err
		}
	}
	return pgx.BeginFunc(ctx, s.store.Pool, func(tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			b.Queue("forget the last count of the lost places", `delete from lost_places where returned_at is null`)
			b.Queue("list the lost places", `
				insert into lost_places (id, artifact_id, mark_type, kind)
				select * from unnest($1::uuid[], $2::uuid[], $3::text[], $4::smallint[])
				on conflict (id) do update set kind = excluded.kind, before = null, after = null, marked_before = null, returned_at = null, taken_back_at = null
			`, ids, artifacts, types, kinds)
			return nil
		})
	})
}

type lockedPlaces struct {
	tx     pgx.Tx
	owner  artifactOwner
	gone   bool
	ledger *Ledger
}

func (s *Service) inQuietDocument(ctx context.Context, artifactID string, work func(ctx context.Context, at lockedPlaces) (int64, error)) (int64, error) {
	return UnderTransactionSchema(ctx, func(ctx context.Context) (changed int64, err error) {
		var at lockedPlaces
		err = s.store.Pool.InBackground(ctx, store.BackgroundStep{
			Name: "lost-places", Subject: artifactID, Wait: lostPlacesWait,
			Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
				at = lockedPlaces{tx: FenceTransactionSchema(ctx, tx)}
				at.owner, _, err = lockArtifactOwner(ctx, at.tx, artifactID)
				if at.gone = errors.Is(err, pgx.ErrNoRows); at.gone {
					return nil
				}
				if err != nil {
					return err
				}
				return store.ClaimDocument(at.tx, *store.OwnerOf(at.owner.IssueKey, &artifactID), artifactID)
			},
			Work: func(ctx context.Context, _ pgx.Tx) (err error) {
				defer at.tx.Rollback(ctx)
				at.gone = at.gone || at.owner.Removed || at.owner.Retired
				if !at.gone {
					var edited bool
					if err := at.tx.QueryRow(ctx, `
						select v.created_at > now() - $2 * interval '1 second' or exists (
							select from doc_updates u where u.artifact_id = $1 and u.content_changed and u.version > v.doc_update_version)
						from artifact_versions v where v.artifact_id = $1 order by v.number desc limit 1
					`, artifactID, lostPlacesQuiet.Seconds()).Scan(&edited); err != nil && !errors.Is(err, pgx.ErrNoRows) {
						return fmt.Errorf("read when %s was last edited: %w", artifactID, err)
					}
					if edited {
						return ErrLostPlacesLater
					}
				}
				joined, ledger := s.Join(WithCommentMarks(ctx), at.tx)
				defer ledger.Discard()
				at.ledger = ledger
				if changed, err = work(commentMarkOperation(joined), at); err != nil {
					return err
				}
				return ledger.Commit(joined)
			},
		})
		if err != nil {
			changed = 0
		}
		return changed, err
	})
}

func (s *Service) markPlaces(ctx context.Context, artifactID string, places func(tree *pmdoc.Node) ([]returnedPlace, error)) ([]returnedPlace, error) {
	var placed []returnedPlace
	err := s.applyLiveOperation(ctx, artifactID, SettlementActor, liveWriteOptions{marksAlone: new(true)}, withoutPrevious(func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error {
		valid, err := startTree(current, doc)
		if err != nil {
			return err
		}
		if placed, err = places(valid.Node()); err != nil || len(placed) == 0 {
			return err
		}
		for _, place := range placed {
			ledgerFrom(ctx).RegisterPendingAnchor(PendingAnchor{
				ID: place.id, Kind: MarkKind(place.markType), Anchor: place.wanted, Open: true, Writes: RefreshWritesNothing,
			})
		}
		fragment := doc.GetXmlFragment(fragmentName)
		var markErr error
		transact(func(txn *crdt.Transaction) { markErr = writePlaces(txn, fragment, placed) })
		return documentSchemaError(markErr)
	}))
	if errors.Is(err, websocket.ErrNoChanges) {
		err = nil
	}
	return placed, err
}

func writePlaces(txn *crdt.Transaction, fragment *crdt.YXmlFragment, placed []returnedPlace) error {
	for _, place := range placed {
		if place.anchor.Orphaned {
			continue
		}
		if err := pmdoc.Unmark(txn, fragment, place.markType, place.anchor.MarkID); err != nil {
			return err
		}
	}
	writer := pmdoc.NewMarkWriter(fragment)
	for _, place := range placed {
		for _, at := range place.at {
			if err := writer.Mark(txn, at, pmdoc.Mark{Type: place.markType, Attrs: place.attrs}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) writePlacedAnchors(ctx context.Context, at lockedPlaces, artifactID string, placed []returnedPlace) error {
	changed := make([]changedAnchor, len(placed))
	for index, place := range placed {
		refresh, _ := model.AnchorRefreshOf(place.anchor, place.wanted)
		refresh.ClearedBlockID = place.cleared
		changed[index] = changedAnchor{
			mark: anchoredMark{id: place.id, markType: place.markType, anchor: place.anchor}, refresh: refresh, comment: anchorTable(place.markType) == "comments",
		}
	}
	return s.writeRefreshedAnchors(ctx, at.ledger.tx, artifactID, changed, SettlementActor)
}

const anchorsNow = `(select id, anchor from comments where id = any($1::uuid[]) union all select id, anchor from asks where id = any($1::uuid[]))`

func (s *Service) returnPlacesIn(ctx context.Context, artifactID string, kinds []int16) (int64, error) {
	return s.inQuietDocument(ctx, artifactID, func(ctx context.Context, at lockedPlaces) (int64, error) {
		forgetOthers := func(returned []string) error {
			return writeExec(ctx, at.ledger.tx, "forget the listed places that are none any more", `
				delete from lost_places where artifact_id = $1 and returned_at is null and kind = any($2) and not id = any($3::uuid[])
			`, artifactID, kinds, returned)
		}
		if at.gone {
			return 0, forgetOthers([]string{})
		}
		places, err := s.listedPlaces(ctx, at, artifactID, kinds)
		if err != nil {
			return 0, err
		}
		placed, err := s.markPlaces(ctx, artifactID, func(tree *pmdoc.Node) ([]returnedPlace, error) {
			returned, err := returnedPlaces(tree, places)
			return slices.DeleteFunc(returned, func(place returnedPlace) bool { return !slices.Contains(kinds, int16(place.kind)) }), err
		})
		if err != nil {
			return 0, err
		}
		ids, marked, now := []string{}, make([]*string, len(placed)), make([]int16, len(placed))
		for index, place := range placed {
			if left, _ := at.ledger.RefreshedAnchor(artifactID, place.id); !sameAnchor(left, place.wanted) {
				return 0, fmt.Errorf("the document puts %s on %q and not on its own words", place.id, left.Quote)
			}
			ids, now[index] = append(ids, place.id), int16(place.kind)
			if len(place.marked) > 0 {
				encoded, err := json.Marshal(place.marked)
				if err != nil {
					return 0, err
				}
				marked[index] = new(string(encoded))
			}
		}
		if err := writeExec(ctx, at.ledger.tx, "keep what the returned places were", `
			update lost_places l set kind = p.kind, before = held.anchor, marked_before = p.marked::jsonb, returned_at = now()
			from unnest($1::uuid[], $2::smallint[], $3::text[]) as p(id, kind, marked) join `+anchorsNow+` held on held.id = p.id
			where l.id = p.id
		`, ids, now, marked); err != nil {
			return 0, err
		}
		if err := s.writePlacedAnchors(ctx, at, artifactID, placed); err != nil {
			return 0, err
		}
		if err := writeExec(ctx, at.ledger.tx, "keep what the returned places are", `
			update lost_places l set after = held.anchor from `+anchorsNow+` held where l.id = held.id
		`, ids); err != nil {
			return 0, err
		}
		return int64(len(placed)), forgetOthers(ids)
	})
}

func sameAnchor(one, other model.Anchor) bool {
	_, moved := model.AnchorRefreshOf(one, other)
	return !moved && one.TornParts == other.TornParts
}

func (s *Service) listedPlaces(ctx context.Context, at lockedPlaces, artifactID string, kinds []int16) ([]madePlace, error) {
	places, err := madePlaces(ctx, at.tx, artifactID)
	if err != nil {
		return nil, err
	}
	rows, err := at.tx.Query(ctx, `select id::text from lost_places where artifact_id = $1 and returned_at is null and kind = any($2)`, artifactID, kinds)
	if err != nil {
		return nil, fmt.Errorf("read the listed places of %s: %w", artifactID, err)
	}
	listed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the listed places of %s: %w", artifactID, err)
	}
	return slices.DeleteFunc(places, func(place madePlace) bool { return !slices.Contains(listed, place.id) }), nil
}

func (s *Service) takePlacesBackIn(ctx context.Context, artifactID string, kinds []int16) (int64, error) {
	return s.inQuietDocument(ctx, artifactID, func(ctx context.Context, at lockedPlaces) (int64, error) {
		if at.gone {
			return 0, nil
		}
		placed, err := s.markPlaces(ctx, artifactID, func(tree *pmdoc.Node) ([]returnedPlace, error) {
			returned, err := placesToTakeBack(ctx, at.tx, artifactID, kinds)
			if err != nil {
				return nil, err
			}
			return formerPlaces(tree, returned)
		})
		if err != nil {
			return 0, err
		}
		if err := s.writePlacedAnchors(ctx, at, artifactID, placed); err != nil {
			return 0, err
		}
		ids := []string{}
		for _, place := range placed {
			ids = append(ids, place.id)
		}
		return int64(len(placed)), writeExec(ctx, at.ledger.tx, "keep that the places were taken back",
			`update lost_places set taken_back_at = now() where id = any($1::uuid[])`, ids)
	})
}

func placesToTakeBack(ctx context.Context, q store.Queryer, artifactID string, kinds []int16) ([]returnedPlace, error) {
	rows, err := q.Query(ctx, `
		select made.id::text, made.mark_type, made.anchor, l.before, coalesce(l.before->>'cleared_block_id', ''), coalesce(l.marked_before, '[]')
		from lost_places l join (`+openMadeRows+`) made on made.id = l.id and made.anchor = l.after
		where l.artifact_id = $1 and made.document = $1 and l.returned_at is not null and l.taken_back_at is null and l.kind = any($2)
		order by made.created_at, made.id
	`, artifactID, kinds)
	if err != nil {
		return nil, fmt.Errorf("read the returned places of %s: %w", artifactID, err)
	}
	places, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (place returnedPlace, err error) {
		var now, before, marked []byte
		if err := row.Scan(&place.id, &place.markType, &now, &before, &place.cleared, &marked); err != nil {
			return place, err
		}
		return place, errors.Join(model.DecodeAnchor(now, &place.anchor), model.DecodeAnchor(before, &place.wanted), json.Unmarshal(marked, &place.marked))
	})
	if err != nil {
		return nil, fmt.Errorf("read the returned places of %s: %w", artifactID, err)
	}
	return places, nil
}

func formerPlaces(tree *pmdoc.Node, returned []returnedPlace) ([]returnedPlace, error) {
	rows := make([]pmdoc.PlaceRow, len(returned))
	for index, place := range returned {
		rows[index] = pmdoc.PlaceRow{Mark: place.markRef()}
		if block := place.wanted.BlockID; block != nil {
			rows[index].BlockID = *block
		}
	}
	finder := pmdoc.NewPlaceFinder(pmdoc.NewQuoteFinder(tree), rows)
	var former []returnedPlace
	for index, place := range returned {
		attrs, marked := finder.Marked(place.markRef())
		if !marked {
			continue
		}
		if !place.wanted.Orphaned {
			at, stand, err := finder.StretchesIn(place.marked, rows[index].BlockID)
			if err != nil {
				return nil, documentSchemaError(err)
			}
			if !stand {
				continue
			}
			place.at, place.attrs = at, attrs
		}
		former = append(former, place)
	}
	return former, nil
}
