package people

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

var (
	// ErrNoState is a login database that holds no row for Dispatch's access list.
	ErrNoState = errors.New("people: the login's database holds no state of Dispatch's access list")
	// ErrCutsPending says that cuts of an applied list are stored and that nothing has begun to look for
	// their connections.
	ErrCutsPending = errors.New("people: the cuts of the applied access list have not begun")
	// ErrOldRequest is an answer to a question that was sent ten minutes ago or longer.
	ErrOldRequest = errors.New("people: the answer is to a question that is ten minutes old")
	// ErrContact says that no applied list can be judged by now.
	ErrContact = errors.New("people: no applied access list can be used now")
)

// The kinds of the rows that Apply writes. None is the kind of a connection's label, so nothing finds
// their connections by a label.
const (
	KindHold        = "dispatch-hold"
	KindMember      = "dispatch-member"
	KindProject     = "dispatch-project"
	KindPreparation = "dispatch-preparation"
	KindReconcile   = "dispatch-reconcile"
	KindContact     = "dispatch-contact"
)

const (
	causeHold        = "person_held"
	causeMember      = "member_limited"
	causeProject     = "project_lost"
	causePreparation = "project_preparing"
	causeReconcile   = "list_reconciled"
	causeContact     = "contact_lost"
)

const inContact = `interval '600 seconds'`

// CutWriter writes the row of an end in the transaction that makes the end (ends.Store).
type CutWriter interface {
	Write(ctx context.Context, tx pgx.Tx, kind, record, cause string) (number int64, err error)
}

// Store holds Dispatch's applied access list in the login's database, in the tables of Schema. CutOn is
// whether something looks for the connections of the rows that Cuts writes, and StartCuts has it begin
// with the rows it is given: until it has answered without an error, no copy of the login uses the
// contact of the list that brought them.
type Store struct {
	Pool      *pgxpool.Pool
	Schema    string
	Cuts      CutWriter
	CutOn     bool
	StartCuts func(ctx context.Context, cuts []int64) error
}

// Pending is one question to Dispatch. SentAt is the database's time just before the question was made,
// so it is no later than the send.
type Pending struct {
	Question accesswire.Question
	SentAt   time.Time
}

// State is the applied list as one read found it. Usable is false where the list cannot be judged by:
// none is applied, the database was restored and Dispatch has not answered since, the last contact is
// ten minutes old, or cuts of the list have not begun. Generation is another one after each change of
// the row, and Epoch after each loss and each return of the contact.
type State struct {
	Source     Source
	Generation int64
	Epoch      int64
	ContactAt  time.Time
	Usable     bool
}

// Check judges authority that depends on Dispatch's list, and refuses all of it while the state is not
// Usable.
func (s State) Check(subject rights.Subject) error {
	if !s.Usable {
		return ErrContact
	}
	return s.Source.Rights.Check(subject)
}

type stored struct {
	generation, epoch int64
	signed            string
	body              []byte
	contact           *time.Time
	stale, fresh      bool
	pending           []int64
	inContact         bool
}

type queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (s Store) table() string { return pgx.Identifier{s.Schema, "dispatch_access_state"}.Sanitize() }

func (s Store) read(ctx context.Context, q queryer, lock string) (stored, error) {
	var r stored
	err := q.QueryRow(ctx, `select generation, epoch, coalesce(signed_record, ''), body, contact_at, stale, fresh_required, pending_cuts,
		coalesce(contact_at > clock_timestamp() - `+inContact+`, false) from `+s.table()+lock).
		Scan(&r.generation, &r.epoch, &r.signed, &r.body, &r.contact, &r.stale, &r.fresh, &r.pending, &r.inContact)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return stored{}, ErrNoState
	case err != nil:
		return stored{}, fmt.Errorf("people: read the state of Dispatch's access list: %w", err)
	}
	return r, nil
}

// record is the stored record where the stored bytes are its list's, and else the zero Record, so that
// Dispatch sends the whole list again.
func record(signed, bodyHash string) accesswire.Record {
	held, err := accesswire.ParseRecord(signed)
	if err != nil || held.Hash() != bodyHash {
		return accesswire.Record{}
	}
	return held
}

// BeginRead makes the next question to Dispatch, with the record of the applied list and the database's
// time. With the cut on it answers ErrCutsPending while cuts of the applied list have not begun.
func (s Store) BeginRead(ctx context.Context) (Pending, error) {
	var signed, bodyHash string
	var pending []int64
	var sent time.Time
	err := s.Pool.QueryRow(ctx, `select coalesce(signed_record, ''), coalesce('sha256:' || encode(sha256(body), 'hex'), ''), pending_cuts, clock_timestamp()
		from `+s.table()).Scan(&signed, &bodyHash, &pending, &sent)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Pending{}, ErrNoState
	case err != nil:
		return Pending{}, fmt.Errorf("people: read the record of Dispatch's access list: %w", err)
	case s.CutOn && len(pending) > 0:
		return Pending{}, ErrCutsPending
	}
	return Pending{Question: accesswire.NewQuestion(record(signed, bodyHash)), SentAt: sent}, nil
}

// Read answers the applied list. Its error is ErrNoState, or ErrSource where the stored list cannot be
// read or no configured key has signed its record, and the State then has no list.
func (s Store) Read(ctx context.Context, keys accesswire.Keys) (State, error) {
	r, err := s.read(ctx, s.Pool, "")
	if err != nil {
		return State{}, err
	}
	state := State{Generation: r.generation, Epoch: r.epoch}
	if r.contact != nil {
		state.ContactAt = *r.contact
	}
	if r.signed == "" {
		return state, nil
	}
	if state.Source, err = OpenSource(r.signed, r.body, keys); err != nil {
		return state, err
	}
	state.Usable = r.inContact && !r.stale && !r.fresh && (!s.CutOn || len(r.pending) == 0)
	return state, nil
}

// RequireFresh stores that the database was restored: the stored list counts again only once Dispatch
// has answered a question that was sent after this.
func (s Store) RequireFresh(ctx context.Context) error {
	tag, err := s.Pool.Exec(ctx, `update `+s.table()+` set fresh_required = true, generation = generation + 1`)
	switch {
	case err != nil:
		return fmt.Errorf("people: store that Dispatch has to answer again: %w", err)
	case tag.RowsAffected() == 0:
		return ErrNoState
	}
	return nil
}

// ResumeCuts has StartCuts begin with the stored cuts that nothing has begun with, and stores that it
// did. With the cut off it does nothing, and the cuts wait.
func (s Store) ResumeCuts(ctx context.Context) error {
	if !s.CutOn {
		return nil
	}
	var pending []int64
	err := s.Pool.QueryRow(ctx, `select pending_cuts from `+s.table()).Scan(&pending)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNoState
	case err != nil:
		return fmt.Errorf("people: read the cuts that have not begun: %w", err)
	case len(pending) == 0:
		return nil
	case s.StartCuts == nil:
		return ErrCutsPending
	}
	if err := s.StartCuts(ctx, pending); err != nil {
		return err
	}
	if _, err := s.Pool.Exec(ctx, `update `+s.table()+` set pending_cuts = array(select unnest(pending_cuts) except select unnest($1::bigint[]))`, pending); err != nil {
		return fmt.Errorf("people: store that the cuts have begun: %w", err)
	}
	return nil
}

// ExpireContact stores, once, that the last contact with Dispatch is ten minutes old, with the row that
// has the connections cut that depend on the list. It answers that row's number, and none where the
// contact is newer or its loss is stored already.
func (s Store) ExpireContact(ctx context.Context) ([]int64, error) {
	var cuts []int64
	err := logindb.InTx(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
		var epoch int64
		err := tx.QueryRow(ctx, `update `+s.table()+` set stale = true, epoch = epoch + 1, generation = generation + 1
			where not stale and signed_record is not null and contact_at <= clock_timestamp() - `+inContact+` returning epoch`).Scan(&epoch)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("people: store the loss of the contact with Dispatch: %w", err)
		}
		number, err := s.Cuts.Write(ctx, tx, KindContact, strconv.FormatInt(epoch, 10), causeContact)
		if err != nil {
			return false, err
		}
		cuts = []int64{number}
		if _, err := tx.Exec(ctx, `update `+s.table()+` set pending_cuts = pending_cuts || $1::bigint[]`, cuts); err != nil {
			return false, fmt.Errorf("people: store the cut of the lost contact: %w", err)
		}
		return true, nil
	})
	if err != nil || len(cuts) == 0 {
		return nil, err
	}
	return cuts, s.ResumeCuts(ctx)
}
