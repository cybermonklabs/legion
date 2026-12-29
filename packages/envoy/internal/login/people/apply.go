package people

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
)

// Applied is what Apply made of an answer: accesswire's outcome, how long to wait until the next
// question, and the numbers of the rows that have connections cut.
type Applied struct {
	Outcome accesswire.Outcome
	Wait    time.Duration
	Cuts    []int64
}

type event struct{ kind, record, cause string }

func eventsOf(before, after accesswire.List) []event {
	var events []event
	for _, person := range after.OnHold {
		if !slices.Contains(before.OnHold, person) {
			events = append(events, event{KindHold, person, causeHold})
		}
	}
	for _, person := range after.Limited {
		if !slices.Contains(before.Limited, person) {
			events = append(events, event{KindMember, person, causeMember})
		}
	}
	was := make(map[string]int, len(before.Projects))
	for i := range before.Projects {
		was[before.Projects[i].Key] = i
	}
	prepared := make(map[string]bool)
	now := make(map[string]int, len(after.Projects))
	for i := range after.Projects {
		project := &after.Projects[i]
		now[project.Key] = i
		old, found := was[project.Key]
		if project.State == accesswire.Preparing && (!found || before.Projects[old].State != accesswire.Preparing || before.Projects[old].Revision != project.Revision) {
			prepared[project.Key] = true
			events = append(events, event{KindPreparation, project.Key + " " + strconv.FormatInt(project.Revision, 10), causePreparation})
		}
	}
	for i := range before.Projects {
		old := &before.Projects[i]
		index, found := now[old.Key]
		lost := !found
		if found {
			project := &after.Projects[index]
			lost = old.State == accesswire.Public && project.State != accesswire.Public ||
				slices.ContainsFunc(old.Named, func(person string) bool { return !slices.Contains(project.Named, person) })
		}
		if lost && !prepared[old.Key] {
			events = append(events, event{KindProject, old.Key, causeProject})
		}
	}
	return events
}

// Apply stores what answer says to the question pending, and answers what that was. A new list is
// stored with its record, the time of the question and the rows that cut what the list takes away, in
// one transaction, and an answer that only confirms the stored list moves its record and that time.
// Every other answer changes nothing. An error of accesswire's Judge is returned as it is.
//
// The answer is judged against the row as one read found it, outside any transaction. The transaction
// then stores only over that same row: where another copy has written it meanwhile, Apply judges again.
//
// With the cut on, Apply has StartCuts begin before it returns, and returns its error with what was
// applied: the list is stored then, and its contact is not used.
func (s Store) Apply(ctx context.Context, pending Pending, answer accesswire.Answer, keys accesswire.Keys) (Applied, error) {
	for {
		before, err := s.read(ctx, s.Pool, "")
		if err != nil {
			return Applied{}, err
		}
		held := record(before.signed, accesswire.Hash(before.body))
		verdict, err := keys.Judge(pending.Question, answer, held)
		if err != nil {
			return Applied{}, err
		}
		applied := Applied{Outcome: verdict.Outcome, Wait: verdict.Wait}
		if !verdict.Outcome.RenewsContact() {
			return applied, nil
		}
		var events []event
		list, unread := accesswire.Open(held, before.body)
		switch {
		case before.fresh, verdict.Outcome == accesswire.NewList && unread != nil:
			events = []event{{KindReconcile, verdict.Record.Hash(), causeReconcile}}
		case verdict.Outcome == accesswire.NewList:
			events = eventsOf(list, verdict.List)
		}
		stored := false
		err = logindb.InTx(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
			now, err := s.read(ctx, tx, " for update")
			if err != nil || now.generation != before.generation {
				return false, err
			}
			cuts := make([]int64, 0, len(events))
			for _, e := range events {
				number, err := s.Cuts.Write(ctx, tx, e.kind, e.record, e.cause)
				if err != nil {
					return false, err
				}
				cuts = append(cuts, number)
			}
			tag, err := tx.Exec(ctx, `update `+s.table()+` set generation = generation + 1, signed_record = $1, body = coalesce($2, body),
					contact_at = greatest(contact_at, $3), epoch = epoch + stale::int, stale = false, fresh_required = false,
					pending_cuts = pending_cuts || $4::bigint[]
				where $3 > clock_timestamp() - `+inContact, verdict.Record.String(), verdict.Body, pending.SentAt, cuts)
			switch {
			case err != nil:
				return false, fmt.Errorf("people: store Dispatch's access list: %w", err)
			case tag.RowsAffected() == 0:
				return false, ErrOldRequest
			}
			applied.Cuts, stored = cuts, true
			return true, nil
		})
		if err != nil {
			return Applied{}, err
		}
		if stored {
			return applied, s.ResumeCuts(ctx)
		}
	}
}
