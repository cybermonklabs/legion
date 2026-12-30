package people

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
)

// Applied is what Apply made of an answer: accesswire's outcome, how long to wait until the next
// question, and the numbers of the rows that it wrote for connections to cut. ContactAt is State.ContactAt
// as the answer was stored, before any cut began, and nil where nothing was stored or there is none.
type Applied struct {
	Outcome   accesswire.Outcome
	Wait      time.Duration
	Cuts      []int64
	ContactAt *time.Time
}

func preparation(project *accesswire.Project) ends.End {
	return ends.End{Kind: KindPreparation, Record: project.Key + " " + strconv.FormatInt(project.Revision, 10), Cause: causePreparation}
}

func eventsOf(before, after accesswire.List) []ends.End {
	var events []ends.End
	for _, person := range after.OnHold {
		if !slices.Contains(before.OnHold, person) {
			events = append(events, ends.End{Kind: KindHold, Record: person, Cause: causeHold})
		}
	}
	for _, person := range after.Limited {
		if !slices.Contains(before.Limited, person) {
			events = append(events, ends.End{Kind: KindMember, Record: person, Cause: causeMember})
		}
	}
	now := make(map[string]*accesswire.Project, len(after.Projects))
	for i := range after.Projects {
		now[after.Projects[i].Key] = &after.Projects[i]
	}
	prepared := map[string]int64{}
	for i := range before.Projects {
		old := &before.Projects[i]
		if old.State == accesswire.Preparing {
			prepared[old.Key] = old.Revision
		}
		project := now[old.Key]
		newPreparation := project != nil && project.State == accesswire.Preparing && (old.State != accesswire.Preparing || old.Revision != project.Revision)
		if !newPreparation && (project == nil || old.State == accesswire.Public && project.State != accesswire.Public ||
			slices.ContainsFunc(old.Named, func(person string) bool { return !slices.Contains(project.Named, person) })) {
			events = append(events, ends.End{Kind: KindProject, Record: old.Key, Cause: causeProject})
		}
	}
	for i := range after.Projects {
		project := &after.Projects[i]
		if revision, was := prepared[project.Key]; project.State == accesswire.Preparing && (!was || revision != project.Revision) {
			events = append(events, preparation(project))
		}
	}
	return events
}

func reconciling(hash string, list accesswire.List) []ends.End {
	events := []ends.End{{Kind: KindReconcile, Record: hash, Cause: causeReconcile}}
	for i := range list.Projects {
		if list.Projects[i].State == accesswire.Preparing {
			events = append(events, preparation(&list.Projects[i]))
		}
	}
	return events
}

type applied struct {
	generation   int64
	signed, hash string
	body         []byte
	restored     bool
}

func (a applied) events(verdict accesswire.Verdict, held accesswire.Record) ([]ends.End, error) {
	if verdict.Outcome != accesswire.NewList && !a.restored {
		return nil, nil
	}
	before, err := accesswire.Open(held, a.body)
	switch {
	case verdict.Outcome != accesswire.NewList && err != nil:
		return nil, fmt.Errorf("%w: %w", ErrSource, err)
	case verdict.Outcome != accesswire.NewList:
		return reconciling(verdict.Record.Hash(), before), nil
	case err != nil || a.restored:
		return reconciling(verdict.Record.Hash(), verdict.List), nil
	}
	return eventsOf(before, verdict.List), nil
}

// Apply stores what answer says to the question pending. A new list is stored with its record, the time of
// the question and a row for each thing that it takes away, all in one transaction. An answer that confirms
// the stored list moves its record and that time, and each other answer changes nothing. An answer that
// Judge refuses is its error.
//
// The rows name what was lost and no session, since a sign-in that was judged by the list before can
// commit after them. Over a list that is missing or that a restore brought back, one row says that every
// session has to be compared with the new one, beside a row for each project that turns private.
//
// The answer is judged outside the transaction, which stores only over the row that it was judged by:
// where another copy has applied an answer meanwhile, Apply judges again.
//
// With the cut on, Apply has the cuts begin before it returns (ResumeCuts), and an error then comes with
// what was applied.
func (s Store) Apply(ctx context.Context, pending Pending, answer accesswire.Answer, keys accesswire.Keys) (Applied, error) {
	for {
		var now applied
		if err := s.Pool.QueryRow(ctx, `select generation, coalesce(signed_record, ''), coalesce(hash, ''), body, fresh_after is not null from `+s.table()).
			Scan(&now.generation, &now.signed, &now.hash, &now.body, &now.restored); err != nil {
			return Applied{}, unread(err)
		}
		held := heldRecord(now.signed, now.hash)
		verdict, err := keys.Judge(pending.Question, answer, held)
		if err != nil {
			return Applied{}, err
		}
		if !verdict.Outcome.RenewsContact() {
			return Applied{Outcome: verdict.Outcome, Wait: verdict.Wait}, nil
		}
		events, err := now.events(verdict, held)
		if err != nil {
			return Applied{}, err
		}
		cuts, contact, stored, err := s.store(ctx, pending, verdict, now.generation, events)
		if err != nil {
			return Applied{}, err
		}
		if stored {
			return Applied{Outcome: verdict.Outcome, Wait: verdict.Wait, Cuts: cuts, ContactAt: contact}, s.ResumeCuts(ctx)
		}
	}
}

func (s Store) store(ctx context.Context, pending Pending, verdict accesswire.Verdict, judgedBy int64, events []ends.End) (cuts []int64, contact *time.Time, stored bool, err error) {
	cuts = []int64{}
	err = logindb.InTx(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
		var generation int64
		if err := tx.QueryRow(ctx, `select generation from `+s.table()+` for update`).Scan(&generation); err != nil {
			return false, unread(err)
		}
		if generation != judgedBy {
			return false, nil
		}
		if len(events) > 0 {
			written, err := s.Cuts.WriteAll(ctx, tx, events)
			if err != nil {
				return false, err
			}
			cuts = written
		}
		err := tx.QueryRow(ctx, `update `+s.table()+` set generation = generation + 1, signed_record = $1, body = coalesce($2, body),
				contact_at = greatest(contact_at, $3),
				begun_contact_at = case when cardinality(pending_cuts || $4::bigint[]) = 0 then greatest(contact_at, $3) else begun_contact_at end,
				epoch = epoch + (lost or coalesce(contact_at <= clock_timestamp() - `+contactLasts+`, false))::int, lost = false,
				fresh_after = null, pending_cuts = pending_cuts || $4::bigint[]
			where $3 > clock_timestamp() - `+contactLasts+` and (fresh_after is null or $3 > fresh_after)
			returning `+s.contact(),
			verdict.Record.String(), verdict.Body, pending.SentAt, cuts).Scan(&contact)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return false, ErrOldRequest
		case err != nil:
			return false, fmt.Errorf("people: store Dispatch's access list: %w", err)
		}
		stored = true
		return true, nil
	})
	if err != nil || !stored {
		return nil, nil, false, err
	}
	return cuts, contact, true, nil
}
