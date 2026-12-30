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
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

var (
	// ErrNoState is a login database without the row of Dispatch's access list.
	ErrNoState = errors.New("people: the login's database holds no state of Dispatch's access list")
	// ErrCutsPending says that nothing has begun with stored cuts of the applied list.
	ErrCutsPending = errors.New("people: the cuts of the applied access list have not begun")
	// ErrOldRequest is an answer to a question that was sent ten minutes ago or longer, or before the
	// login's database was restored.
	ErrOldRequest = errors.New("people: the answer is to a question from too long ago")
	// ErrContact refuses authority that ends with the contact to Dispatch.
	ErrContact = errors.New("people: Dispatch has not confirmed its access list for ten minutes")
	ErrMember  = errors.New("people: the person's member kind is unknown")
)

// The kinds of the rows that a change of Dispatch's list, or the loss of it, writes. None is the kind of a
// connection's label. The record of a hold and of a member is the person, that of a project its key, that
// of a preparation the project's key and its revision, that of a reconciliation the list's hash and that
// of a lost contact its epoch.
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

const contactLasts = `interval '600 seconds'`

// CutWriter writes the rows of ends in the transaction that makes the ends (ends.Store).
type CutWriter interface {
	WriteAll(ctx context.Context, tx pgx.Tx, rows []ends.End) (numbers []int64, err error)
}

// Store holds Dispatch's applied access list in the login's database, in the table of Schema. CutOn is
// whether something looks for the connections of the rows that Cuts writes, and StartCuts has it begin
// with the rows it is given. With the cut off, cuts wait in the database and hold nothing up.
type Store struct {
	Pool      *pgxpool.Pool
	Schema    string
	Cuts      CutWriter
	CutOn     bool
	StartCuts func(ctx context.Context, cuts []int64) error
}

// Pending is one question to Dispatch. SentAt is the database's time from before the question was made, so
// it is no later than the send. ContactAt is the stored State.ContactAt, and nil where there is none.
type Pending struct {
	Question  accesswire.Question
	SentAt    time.Time
	ContactAt *time.Time
}

// State is the applied list as one read found it. Source is empty where no list counts: none is applied,
// the database was restored and Dispatch has not answered since, or the list cannot be read, for which
// Unread is the reason. Hash is that of the list that counts, "" for none, and a sign-in that State has
// judged is stored only while it is still that (sessionlist.List).
//
// ContactAt is when the question was sent that the newest usable answer is to. With the cut on, that is
// no answer whose list brought cuts that nothing has begun with. Left is what is left of its ten minutes,
// by the database's clock, and Usable whether anything is. Epoch is another one after each loss and each
// return of the contact.
type State struct {
	Source    Source
	Hash      string
	Unread    error
	Epoch     int64
	ContactAt time.Time
	Left      time.Duration
	Usable    bool
}

// Check judges a session's authority by the applied list. Without a list it refuses every session but a
// service's that names no project and that nobody's hold reaches, and while the contact is lost it refuses
// what depends on it (rights.View.Dependent).
func (s State) Check(subject rights.Subject) error {
	err := s.Source.Rights.Check(subject)
	switch {
	case errors.Is(err, rights.ErrNoList) && subject.Person == "" && subject.HoldPerson == "" && len(subject.Granted) == 0:
		return nil
	case err != nil:
		return err
	case !s.Usable && s.Source.Rights.Dependent(subject):
		return ErrContact
	}
	return nil
}

func (s Store) table() string { return pgx.Identifier{s.Schema, "dispatch_access_state"}.Sanitize() }

func (s Store) contact() string {
	if s.CutOn {
		return "begun_contact_at"
	}
	return "contact_at"
}

// heldRecord is the stored record where the stored bytes are its list's, and else the zero Record, so that
// Dispatch sends the whole list again.
func heldRecord(signed, hash string) accesswire.Record {
	held, err := accesswire.ParseRecord(signed)
	if err != nil || held.Hash() != hash {
		return accesswire.Record{}
	}
	return held
}

func unread(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNoState
	}
	return fmt.Errorf("people: read the state of Dispatch's access list: %w", err)
}

// BeginRead makes the next question to Dispatch, with the record of the applied list and the database's
// time. With the cut on it answers ErrCutsPending, with ContactAt alone, while cuts have not begun
// (ResumeCuts).
func (s Store) BeginRead(ctx context.Context) (Pending, error) {
	var signed, hash string
	var waiting bool
	var sent time.Time
	var contact *time.Time
	if err := s.Pool.QueryRow(ctx, `select coalesce(signed_record, ''), coalesce(hash, ''), cardinality(pending_cuts) > 0, clock_timestamp(), `+s.contact()+` from `+s.table()).
		Scan(&signed, &hash, &waiting, &sent, &contact); err != nil {
		return Pending{}, unread(err)
	}
	if s.CutOn && waiting {
		return Pending{ContactAt: contact}, ErrCutsPending
	}
	return Pending{Question: accesswire.NewQuestion(heldRecord(signed, hash)), SentAt: sent, ContactAt: contact}, nil
}

// RequireFresh stores that the login's database was restored, unless its state is from seen or later. The
// list of a restored database can be older than the one that was applied last, so no list counts until
// Dispatch has answered a question that is sent after this. A nil seen is a state that nobody has seen
// before, which counts as a restored one.
//
// It answers the time that the state is from now, which is the seen of the next call: that of the newest
// answer or of this mark. Only a restore moves that time back, to nothing where no answer was applied yet.
// One statement compares and marks, so an answer that another process stores meanwhile stays.
func (s Store) RequireFresh(ctx context.Context, seen *time.Time) (from *time.Time, marked bool, err error) {
	if err := s.Pool.QueryRow(ctx, `with marked as (
			update `+s.table()+` set fresh_after = clock_timestamp(), generation = generation + 1
			where $1::timestamptz is null or coalesce(greatest(contact_at, fresh_after), '-infinity') < $1
			returning fresh_after)
		select coalesce(marked.fresh_after, greatest(state.contact_at, state.fresh_after, $1)), marked.fresh_after is not null
		from `+s.table()+` state left join marked on true`, seen).Scan(&from, &marked); err != nil {
		return seen, false, unread(err)
	}
	return from, marked, nil
}

// ResumeCuts has StartCuts begin with the stored cuts that nothing has begun with, and stores that they
// have. A copy that ends between the two leaves them to the next one, which begins with them again. Where
// StartCuts fails, the error is ErrCutsPending. With the cut off it does nothing.
func (s Store) ResumeCuts(ctx context.Context) error {
	if !s.CutOn {
		return nil
	}
	var waiting []int64
	if err := s.Pool.QueryRow(ctx, `select pending_cuts from `+s.table()).Scan(&waiting); err != nil {
		return unread(err)
	}
	if len(waiting) == 0 {
		return nil
	}
	if s.StartCuts == nil {
		return ErrCutsPending
	}
	if err := s.StartCuts(ctx, waiting); err != nil {
		return fmt.Errorf("%w: %w", ErrCutsPending, err)
	}
	if _, err := s.Pool.Exec(ctx, `update `+s.table()+` set
			begun_contact_at = case when pending_cuts <@ $1::bigint[] then contact_at else begun_contact_at end,
			pending_cuts = array(select number from unnest(pending_cuts) number where number <> all($1::bigint[]) order by number)`, waiting); err != nil {
		return fmt.Errorf("people: store that the cuts have begun: %w", err)
	}
	return nil
}

// ExpireContact stores that the contact is lost once the last applied answer is to a question of ten
// minutes ago, with the row that cuts the connections that depend on it. It answers that row's number, and
// nil at every other call, also where the loss is stored already.
func (s Store) ExpireContact(ctx context.Context) ([]int64, error) {
	var cuts []int64
	err := logindb.InTx(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
		var epoch int64
		err := tx.QueryRow(ctx, `select epoch + 1 from `+s.table()+`
			where not lost and signed_record is not null and `+s.contact()+` <= clock_timestamp() - `+contactLasts+` for update`).Scan(&epoch)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, unread(err)
		}
		if cuts, err = s.Cuts.WriteAll(ctx, tx, []ends.End{{Kind: KindContact, Record: strconv.FormatInt(epoch, 10), Cause: causeContact}}); err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `update `+s.table()+` set lost = true, epoch = $1, pending_cuts = pending_cuts || $2::bigint[]`, epoch, cuts); err != nil {
			return false, fmt.Errorf("people: store that the contact with Dispatch is lost: %w", err)
		}
		return true, nil
	})
	if err != nil || cuts == nil {
		return nil, err
	}
	return cuts, s.ResumeCuts(ctx)
}
