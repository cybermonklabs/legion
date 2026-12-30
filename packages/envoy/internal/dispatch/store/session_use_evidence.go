package store

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/listenerwire"
)

// ErrBrokerUseConflict refuses changed immutable evidence under an existing original number.
var ErrBrokerUseConflict = errors.New("session-use number already holds different evidence")

// ErrSessionUseOutstandingFull refuses an allocation that would evict an unretained own record.
var ErrSessionUseOutstandingFull = errors.New("session-use outstanding evidence list is full")

// MaxSessionUseOutstanding bounds the exact identities published to the hub.
const MaxSessionUseOutstanding = 10000

// SessionUseOutstanding identifies an own row without publishing its session name to listeners.
type SessionUseOutstanding struct {
	Number        int64  `json:"number"`
	SessionSHA256 string `json:"session_sha256"`
}

// SessionUseState contains database proof, never a process's hub-read-since-reconnect proof.
type SessionUseState struct {
	Broker          int64
	OwnAny          int64
	BrokerOwn       int64
	RestoreRevision int64
	RestoredAt      *time.Time
	RestoreProjects []string
	TakeoverEnd     *time.Time
	RowRulesSince   *string
	ObservedBroker  int64
	MissingOwn      []SessionUseOutstanding
	CensusComplete  bool
}

// SessionUseSession is authoritative immutable evidence including all known transcript sources.
type SessionUseSession struct {
	Session           string
	Projects          []string
	ProjectTimes      map[string]*time.Time
	PersonTimes       map[string]*time.Time
	ProjectsUnknown   bool
	Sources           []string
	SourcesComplete   bool
	Registered        bool
	Registration      *string
	RegisteredAt      *int64
	TranscriptSources json.RawMessage
	Sealed            bool
	Closed            bool
	CloseEntries      bool
	BrokerHistory     string
	BrokerPrincipals  []string
}

// SessionUseRestoreStep is one caller-committed operator step, with no network under its transaction.
type SessionUseRestoreStep struct {
	Sessions         []string
	Done             bool
	WaitingForBroker bool
}

const evidenceActivationSQL = `(select to_char(turned_on_at at time zone 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"') from public.row_security_switch)`

func readEvidenceActivation(ctx context.Context, q Queryer) (*string, error) {
	var at *time.Time
	if err := q.QueryRow(ctx, `select turned_on_at from public.row_security_switch where singleton`).Scan(&at); err != nil {
		return nil, err
	}
	if at == nil {
		return nil, nil
	}
	return new(at.UTC().Format(time.RFC3339Nano)), nil
}

// ReadSessionUseState recognizes completion only for the current activation and completed source census.
func ReadSessionUseState(ctx context.Context, q Queryer) (SessionUseState, error) {
	var state SessionUseState
	var activation *string
	var at *time.Time
	if err := q.QueryRow(ctx, `select s.broker,s.own_any,s.broker_own,s.restore_revision,s.restored_at,s.restore_projects,
		s.takeover_end,s.takeover_activation,s.observed_broker,r.turned_on_at,
		coalesce((select jsonb_agg(jsonb_build_object('number',number,'session_sha256',session_sha256) order by number)
			from public.session_use_floor_losses where resolution is null),'[]'::jsonb),
		c.completed_at is not null and c.completed_activation is not distinct from `+evidenceActivationSQL+`
		from public.session_use_state s cross join public.row_security_switch r cross join public.session_use_census c where s.singleton and c.singleton`).Scan(
		&state.Broker, &state.OwnAny, &state.BrokerOwn, &state.RestoreRevision, &state.RestoredAt, &state.RestoreProjects,
		&state.TakeoverEnd, &activation, &state.ObservedBroker, &at, &state.MissingOwn, &state.CensusComplete); err != nil {
		return state, err
	}
	if at != nil {
		state.RowRulesSince = new(at.UTC().Format(time.RFC3339Nano))
	}
	if state.RowRulesSince == nil || activation == nil || *state.RowRulesSince != *activation || !state.CensusComplete {
		state.TakeoverEnd = nil
	}
	return state, nil
}

func lockSessionUseState(ctx context.Context, tx pgx.Tx) error {
	locks := &pgx.Batch{}
	queueSessionUseLimits(locks)
	QueueLockWait(locks, "", `select from public.session_use_state where singleton for update`)
	return tx.SendBatch(ctx, locks).Close()
}

func lockEvidenceSessions(ctx context.Context, tx pgx.Tx, sessions []string) error {
	locks := &pgx.Batch{}
	queueSessionUseLimits(locks)
	sessions = slices.DeleteFunc(canonicalEvidenceStrings(sessions), func(session string) bool { return session == "" })
	for _, session := range sessions {
		QueueLockWait(locks, "", firstUseLock, SessionLockNamespace, session)
	}
	for _, session := range sessions {
		QueueLockWait(locks, "", sessionRowLock, session)
	}
	return tx.SendBatch(ctx, locks).Close()
}

func announceSessionUseEvidence(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `select pg_notify('dispatch_session_access_changed','')`)
	return err
}

func validEvidenceText(value string) bool {
	return utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}
func validEvidenceSession(session string) bool {
	return session != "" && len(session) <= MaxSessionIDBytes && validEvidenceText(session)
}
func evidenceSessionSHA256(session string) string {
	sum := sha256.Sum256([]byte(session))
	return hex.EncodeToString(sum[:])
}
func validEvidenceHash(value string) bool {
	raw, err := hex.DecodeString(value)
	return err == nil && len(raw) == sha256.Size && strings.ToLower(value) == value
}

func canonicalEvidenceStrings(values []string) []string {
	values = append([]string{}, values...)
	slices.Sort(values)
	return slices.Compact(values)
}

func validateEvidenceProjects(projects *[]string) error {
	if projects == nil {
		return nil
	}
	if *projects == nil {
		return errors.New("session-use projects must be null or a non-null array")
	}
	for _, project := range *projects {
		if project == "" || !validEvidenceText(project) {
			return errors.New("session-use projects require nonempty UTF-8 without NUL")
		}
	}
	return nil
}

func validateEvidenceNumbers(numbers []int64) error {
	if len(numbers) > oauthwire.MaxNumberedUses {
		return errors.New("exact own identity page exceeds 500 rows")
	}
	var previous int64
	for _, number := range numbers {
		if number <= previous {
			return errors.New("exact own identities must be positive, sorted and unique")
		}
		previous = number
	}
	return nil
}

func validateOwnSessionUse(own oauthwire.OwnSessionUse, allocate bool) error {
	if own.Number < 0 || !allocate && own.Number == 0 {
		return errors.New("own use requires an original positive number, or zero for allocation")
	}
	if err := validateEvidenceProjects(own.Projects); err != nil {
		return err
	}
	if own.Person != nil && !validEvidenceText(*own.Person) {
		return errors.New("own person must be UTF-8 without NUL")
	}
	origin := len(own.TranscriptSources) != 0 && string(own.TranscriptSources) != "null" || own.Registration != nil || own.RegisteredAt != nil || own.TranscriptSourcesAt != nil
	if own.Kind == oauthwire.OwnRestoreClosed {
		if own.Person != nil || own.Projects == nil || own.Unresolved || origin {
			return errors.New("closure requires projects, no person and no origin evidence")
		}
		if own.SessionSHA256 != nil {
			if own.Session != "" || !validEvidenceHash(*own.SessionSHA256) {
				return errors.New("closure requires exactly one session identity")
			}
		} else if !validEvidenceSession(own.Session) {
			return errors.New("closure requires a valid session identity")
		}
		return nil
	}
	if !validEvidenceSession(own.Session) || own.SessionSHA256 != nil {
		return errors.New("own use requires a session name and no closure hash")
	}
	switch own.Kind {
	case oauthwire.OwnUseRecord:
		if origin {
			return errors.New("credential use cannot carry origin evidence")
		}
	case oauthwire.OwnTranscriptSources:
		if own.Registration != nil && !validEvidenceText(*own.Registration) {
			return errors.New("registration must be UTF-8 without NUL")
		}
		if own.RegisteredAt != nil && *own.RegisteredAt < 0 || own.TranscriptSourcesAt != nil && *own.TranscriptSourcesAt < 0 {
			return errors.New("origin times must be nonnegative Unix milliseconds")
		}
		var source listenerwire.TranscriptSources
		if json.Unmarshal(own.TranscriptSources, &source) != nil || source.Kind != "none" && source.Kind != "sessions" && source.Kind != "incomplete" || source.Kind == "none" && len(source.Sessions) != 0 || source.Kind == "sessions" && len(source.Sessions) == 0 {
			return errors.New("origin requires canonical transcript sources")
		}
		for _, session := range source.Sessions {
			if !validEvidenceSession(session) {
				return errors.New("origin names an invalid session")
			}
		}
	default:
		return errors.New("unknown own session-use kind")
	}
	return nil
}

func validateBrokerUseBatch(batch oauthwire.NumberedUses) error {
	if batch.After < 0 || batch.OwnNewest < 0 || batch.BrokerNewest < batch.After || len(batch.Uses) > oauthwire.MaxNumberedUses || len(batch.OwnUses) > oauthwire.MaxNumberedUses {
		return errors.New("broker page requires ordered nonnegative prefixes and at most 500 rows per stream")
	}
	if len(batch.HistoricalAccounts) > oauthwire.MaxNumberedUses {
		return errors.New("historical account page exceeds 500 rows")
	}
	for _, account := range batch.HistoricalAccounts {
		if account.Principal == "" || !validEvidenceText(account.Principal) {
			return errors.New("historical account requires a nonempty UTF-8 principal without NUL")
		}
		if err := validateEvidenceProjects(account.Projects); err != nil {
			return err
		}
	}
	for _, numbers := range [][]int64{batch.HeldOwn, batch.NotHeldOwn} {
		if err := validateEvidenceNumbers(numbers); err != nil {
			return err
		}
	}
	var priorOwn int64
	for _, own := range batch.OwnUses {
		if err := validateOwnSessionUse(own, false); err != nil {
			return err
		}
		if own.Number <= priorOwn {
			return errors.New("exact own replay must be ordered")
		}
		priorOwn = own.Number
	}
	previous := batch.After
	for _, use := range batch.Uses {
		if use.Number <= previous || use.Number > batch.BrokerNewest {
			return errors.New("broker row is outside its ordered prefix")
		}
		previous = use.Number
		if use.Principals == nil || use.CoveredBy == nil {
			return errors.New("broker principals and covered_by must be non-null arrays")
		}
		if !validEvidenceSession(use.Session) && !(use.Kind == oauthwire.DispatchOwnRecord && use.Session == "" && use.Own != nil && use.Own.SessionSHA256 != nil) {
			return errors.New("broker row names an invalid session")
		}
		if err := validateEvidenceProjects(use.Projects); err != nil {
			return err
		}
		for _, value := range []*string{use.Principal, use.Person, use.Service, use.HeldFor, use.ProjectScope} {
			if value != nil && !validEvidenceText(*value) {
				return errors.New("broker identity must be UTF-8 without NUL")
			}
		}
		for _, principal := range use.Principals {
			if !validEvidenceText(principal) {
				return errors.New("broker principal must be UTF-8 without NUL")
			}
		}
		if use.FirstTokenAt != nil && (use.FirstTokenAt.Year() < 1 || use.FirstTokenAt.Year() > 9999) {
			return errors.New("first-token evidence is outside RFC3339")
		}
		if use.Kind != oauthwire.IssuedWithCoverage && len(use.CoveredBy) != 0 {
			return errors.New("only coverage attestation may name covered_by")
		}
		switch use.Kind {
		case oauthwire.UseRecord, oauthwire.BeforeRecords, oauthwire.SealedRecord, oauthwire.IssuedWithoutYes, oauthwire.RestoreClosedRecord:
			if use.UseNumber != nil || use.Own != nil {
				return errors.New("unexpected broker evidence reference")
			}
		case oauthwire.IssuedWithYes, oauthwire.IssuedWithCoverage:
			if use.UseNumber == nil || *use.UseNumber <= 0 || *use.UseNumber >= use.Number || use.Own != nil {
				return errors.New("issuance requires an exact earlier use")
			}
			if use.Kind == oauthwire.IssuedWithCoverage {
				if len(use.CoveredBy) == 0 {
					return errors.New("coverage requires prior issued authority")
				}
				if err := validateEvidenceNumbers(use.CoveredBy); err != nil {
					return err
				}
				for _, number := range use.CoveredBy {
					if number >= use.Number || number == *use.UseNumber {
						return errors.New("coverage reference is future or circular")
					}
				}
			}
		case oauthwire.DispatchOwnRecord:
			if use.Own == nil || use.Own.Session != use.Session || use.UseNumber != nil {
				return errors.New("dispatch_own requires its exact own row")
			}
			if err := validateOwnSessionUse(*use.Own, false); err != nil {
				return err
			}
		default:
			return errors.New("unknown broker evidence kind")
		}
	}
	return nil
}

func ownSessionHash(own oauthwire.OwnSessionUse) string {
	if own.SessionSHA256 != nil {
		return *own.SessionSHA256
	}
	return evidenceSessionSHA256(own.Session)
}

// onlyEdgeReportedSQL is whether the row alias of agent_sessions holds nothing but reports of edge listeners. Whoever
// breaks into one can name any session, so such a row is no use from before the records.
func onlyEdgeReportedSQL(alias string) string {
	return "(" + alias + ".placed_by_edge and not " + alias + ".seen_before)"
}

func usedBeforeRecordsSQL(alias string) string {
	return "(" + alias + ".session_use_times is null and not " + onlyEdgeReportedSQL(alias) + ")"
}

var historicalSessionEvidenceSQL = `exists(select from public.agent_sessions s where s.id=$1 and ` + usedBeforeRecordsSQL("s") + `)
	or not exists(select from public.agent_sessions s where s.id=$1) and (
		exists(select from public.events where actor->>'kind'='session' and actor->>'id'=$1)
		or exists(select from public.events where actor->'act'->>'session'=$1)
		or exists(select from public.session_owners where session_id=$1))`

var touchEvidenceSessionSQL = `insert into public.session_use_sessions(session_id,session_sha256,historical_projects_unknown,historical_person_unknown,historical_project_keys)
		select $1,$2,legacy,legacy,case when legacy then array(
			select project from public.agent_sessions s cross join lateral unnest(coalesce(s.target_project_keys,'{}')||array[s.project_key]) project where s.id=$1 and project<>''
			union select actor->>'project' from public.events where actor->>'kind'='session' and actor->>'id'=$1 and actor->>'project'<>''
			order by 1) else '{}'::text[] end
		from (select ` + historicalSessionEvidenceSQL + ` as legacy) evidence
		where not exists(select from public.session_use_sessions where session_id=$1) on conflict do nothing`

func touchEvidenceSession(ctx context.Context, tx pgx.Tx, session string) error {
	if session == "" {
		return nil
	}
	_, err := tx.Exec(ctx, touchEvidenceSessionSQL, session, evidenceSessionSHA256(session))
	return err
}

func enterEvidenceSessions(ctx context.Context, tx pgx.Tx, sessions []string) error {
	entries := &pgx.Batch{}
	for _, session := range sessions {
		if session != "" {
			entries.Queue(touchEvidenceSessionSQL, session, evidenceSessionSHA256(session))
		}
	}
	entries.Queue(`update public.session_use_sessions held set historical_projects_unknown=true,historical_person_unknown=true,
		historical_project_keys=array(select distinct p from unnest(held.historical_project_keys||coalesce(s.target_project_keys,'{}')||array[s.project_key]) p where p<>'' order by p)
		from public.agent_sessions s where held.session_id=any($1::text[]) and s.id=held.session_id and `+usedBeforeRecordsSQL("s")+`
		and (not (held.historical_projects_unknown and held.historical_person_unknown)
			or not held.historical_project_keys @> array(select p from unnest(coalesce(s.target_project_keys,'{}')||array[s.project_key]) p where p<>''))`, sessions)
	return tx.SendBatch(ctx, entries).Close()
}

func ownIdentity(own oauthwire.OwnSessionUse) ([]byte, string, error) {
	own.Number = 0
	body, err := json.Marshal(own)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(body)
	return body, hex.EncodeToString(sum[:]), nil
}

const outstandingEvidenceSQL = `select own.number,own.session_sha256 from public.session_use_own_records own
	where own.broker_required and not own.broker_retained and not exists(select from public.session_use_closures c
		where c.session_sha256=own.session_sha256 and c.broker_retained)
	union select loss.number,loss.session_sha256 from public.session_use_floor_losses loss where loss.resolution is null`

func allocateOwnSessionUseIn(ctx context.Context, tx pgx.Tx, own oauthwire.OwnSessionUse, brokerConfigured bool, replacing int64) (int64, bool, error) {
	body, identity, err := ownIdentity(own)
	if err != nil {
		return 0, false, err
	}
	var existing, next *int64
	if err := tx.QueryRow(ctx, `select (select min(number) from public.session_use_own_records where identity_sha256=$1 and use-'number'=$2::jsonb-'number'),
		(select case when own_any<9223372036854775807 then greatest(own_any+1,ceil(extract(epoch from clock_timestamp())*1000000)::bigint) end from public.session_use_state where singleton)`,
		identity, body).Scan(&existing, &next); err != nil {
		return 0, false, err
	}
	if existing != nil {
		return *existing, false, nil
	}
	if brokerConfigured {
		var count int
		if err := tx.QueryRow(ctx, `select count(*) from (`+outstandingEvidenceSQL+`) pending where number<>$1`, replacing).Scan(&count); err != nil {
			return 0, false, err
		}
		if count >= MaxSessionUseOutstanding {
			return 0, false, ErrSessionUseOutstandingFull
		}
	}
	if next == nil {
		return 0, false, errors.New("own session-use number is exhausted")
	}
	own.Number = *next
	inserted, err := insertOwnSessionUseIn(ctx, tx, own, brokerConfigured, false)
	return own.Number, inserted, err
}

func insertOwnSessionUseIn(ctx context.Context, tx pgx.Tx, own oauthwire.OwnSessionUse, brokerConfigured, retained bool) (bool, error) {
	payload, err := json.Marshal(own)
	if err != nil {
		return false, err
	}
	_, identity, err := ownIdentity(own)
	if err != nil {
		return false, err
	}
	hash := ownSessionHash(own)
	var same bool
	if err := tx.QueryRow(ctx, `select coalesce((select use=$2::jsonb from public.session_use_own_records where number=$1),true)
		and coalesce((select session_sha256=$3 from public.session_use_floor_losses where number=$1),true)`, own.Number, payload, hash).Scan(&same); err != nil {
		return false, err
	}
	if !same {
		return false, fmt.Errorf("%w: own %d", ErrBrokerUseConflict, own.Number)
	}
	tag, err := tx.Exec(ctx, `insert into public.session_use_own_records(number,session_id,session_sha256,use,identity_sha256,broker_required,broker_retained)
		values($1,$2,$3,$4,$5,$6,$7) on conflict(number) do nothing`, own.Number, own.Session, hash, payload, identity, brokerConfigured, retained)
	if err != nil {
		return false, err
	}
	if retained {
		if _, err := tx.Exec(ctx, `update public.session_use_own_records set broker_retained=true where number=$1 and not broker_retained`, own.Number); err != nil {
			return false, err
		}
	}
	if _, err := tx.Exec(ctx, `update public.session_use_state set own_any=$1 where singleton and own_any<$1`, own.Number); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `update public.session_use_floor_losses set resolution='replayed' where number=$1 and session_sha256=$2 and resolution is null`, own.Number, hash); err != nil {
		return false, err
	}
	if err := touchEvidenceSession(ctx, tx, own.Session); err != nil {
		return false, err
	}
	if own.Kind == oauthwire.OwnTranscriptSources {
		for _, source := range listenerwire.ParseTranscriptSources(own.TranscriptSources).Sessions {
			if err := touchEvidenceSession(ctx, tx, source); err != nil {
				return false, err
			}
		}
	}
	if own.Kind == oauthwire.OwnRestoreClosed {
		if err := storeEvidenceClosure(ctx, tx, hash, own.Session, *own.Projects, own.Number, retained); err != nil {
			return false, err
		}
	}
	return tag.RowsAffected() != 0, nil
}

func storeEvidenceClosure(ctx context.Context, tx pgx.Tx, hash, session string, projects []string, ownNumber int64, retained bool) error {
	if projects == nil {
		projects = []string{}
	}
	_, err := tx.Exec(ctx, `insert into public.session_use_closures as held(session_sha256,session_id,project_keys,own_number,broker_retained)
		values($1,nullif($2,''),$3,nullif($4::bigint,0),$5) on conflict(session_sha256) do update set
		session_id=coalesce(held.session_id,excluded.session_id),
		project_keys=array(select distinct p from unnest(held.project_keys||excluded.project_keys) p order by p),
		own_number=case when excluded.own_number is not null then greatest(held.own_number,excluded.own_number) else held.own_number end,
		broker_retained=case when held.broker_retained and excluded.broker_retained then true
			when excluded.project_keys @> held.project_keys and excluded.broker_retained then true
			when held.project_keys @> excluded.project_keys then held.broker_retained else false end
		where held.session_id is null and excluded.session_id is not null or not held.project_keys @> excluded.project_keys
			or excluded.own_number is not null and held.own_number is distinct from excluded.own_number or excluded.broker_retained and not held.broker_retained`, hash, session, canonicalEvidenceStrings(projects), ownNumber, retained)
	return err
}

func closeEvidenceIdentity(ctx context.Context, tx pgx.Tx, hash, session string, projects []string, brokerConfigured bool, replacing int64) (int64, error) {
	var held []string
	if err := tx.QueryRow(ctx, `select coalesce((select project_keys from public.session_use_closures where session_sha256=$1),'{}'::text[])`, hash).Scan(&held); err != nil {
		return 0, err
	}
	projects = canonicalEvidenceStrings(append(held, projects...))
	if projects == nil {
		projects = []string{}
	}
	own := oauthwire.OwnSessionUse{Kind: oauthwire.OwnRestoreClosed, Projects: &projects, TranscriptSources: json.RawMessage("null")}
	if session != "" {
		own.Session = session
	} else {
		own.SessionSHA256 = &hash
	}
	number, _, err := allocateOwnSessionUseIn(ctx, tx, own, brokerConfigured, replacing)
	if err != nil {
		return 0, err
	}
	var retained bool
	if err := tx.QueryRow(ctx, `select broker_retained from public.session_use_own_records where number=$1`, number).Scan(&retained); err != nil {
		return 0, err
	}
	if err := storeEvidenceClosure(ctx, tx, hash, session, projects, number, retained); err != nil {
		return 0, err
	}
	return number, nil
}

func gatherEvidenceSessions(ctx context.Context, tx pgx.Tx, batch oauthwire.NumberedUses) ([]string, error) {
	sessions := make([]string, 0, len(batch.Uses)+len(batch.OwnUses))
	hashes := make([]string, 0)
	for _, use := range batch.Uses {
		if use.Session != "" {
			sessions = append(sessions, use.Session)
		}
		if use.Own != nil && use.Own.SessionSHA256 != nil {
			hashes = append(hashes, *use.Own.SessionSHA256)
		}
	}
	for _, own := range batch.OwnUses {
		if own.Session != "" {
			sessions = append(sessions, own.Session)
		} else {
			hashes = append(hashes, ownSessionHash(own))
		}
	}
	if len(batch.NotHeldOwn) != 0 {
		rows, err := tx.Query(ctx, `select session_sha256 from public.session_use_floor_losses where number=any($1::bigint[])`, batch.NotHeldOwn)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var hash string
			if err := rows.Scan(&hash); err != nil {
				rows.Close()
				return nil, err
			}
			hashes = append(hashes, hash)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	if len(hashes) != 0 {
		rows, err := tx.Query(ctx, `select session_id from public.session_use_sessions where session_sha256=any($1::text[])`, hashes)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var session string
			if err := rows.Scan(&session); err != nil {
				rows.Close()
				return nil, err
			}
			sessions = append(sessions, session)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return canonicalEvidenceStrings(sessions), nil
}

// IngestBrokerUses stores both immutable streams and exact proofs in the caller's transaction.
func IngestBrokerUses(ctx context.Context, tx pgx.Tx, batch oauthwire.NumberedUses) (oauthwire.UseConfirmation, error) {
	answer := oauthwire.UseConfirmation{OwnUses: []oauthwire.OwnSessionUse{}, BrokerUses: []oauthwire.NumberedUse{}, SessionsToSeal: []string{}, ConfirmedOwn: []int64{}, MissingOwn: []int64{}}
	if err := validateBrokerUseBatch(batch); err != nil {
		return answer, err
	}
	if _, err := tx.Exec(ctx, limitSessionUse); err != nil {
		return answer, err
	}
	if err := ExecLockWait(ctx, tx, `select from public.row_security_switch where singleton for share`); err != nil {
		return answer, err
	}
	before, err := ReadSessionUseState(ctx, tx)
	if err != nil {
		return answer, err
	}
	if batch.After > before.Broker {
		if err := lockSessionUseState(ctx, tx); err != nil {
			return answer, err
		}
		if _, err := observeSessionUseFloorIn(ctx, tx, batch.After, nil); err != nil {
			return answer, err
		}
		answer.Reset, answer.Confirmed = true, before.Broker
		return sessionUseReceiptIn(ctx, tx, batch, answer)
	}
	sessions, err := gatherEvidenceSessions(ctx, tx, batch)
	if err != nil {
		return answer, err
	}
	if err := lockEvidenceSessions(ctx, tx, sessions); err != nil {
		return answer, err
	}
	if err := lockSessionUseState(ctx, tx); err != nil {
		return answer, err
	}
	if err := enterEvidenceSessions(ctx, tx, sessions); err != nil {
		return answer, err
	}
	state, err := ReadSessionUseState(ctx, tx)
	if err != nil {
		return answer, err
	}
	changed, err := storeHistoricalAccounts(ctx, tx, batch.HistoricalAccounts)
	if err != nil {
		return answer, err
	}
	for _, own := range batch.OwnUses {
		var expected bool
		if err := tx.QueryRow(ctx, `select exists(select from public.session_use_floor_losses where number=$1 and requested and session_sha256=$2)`, own.Number, ownSessionHash(own)).Scan(&expected); err != nil {
			return answer, err
		}
		if !expected {
			return answer, errors.New("exact own replay was not requested for that session hash")
		}
		inserted, err := insertOwnSessionUseIn(ctx, tx, own, true, true)
		if err != nil {
			return answer, err
		}
		if inserted {
			if err := applyOwnEvidence(ctx, tx, own); err != nil {
				return answer, err
			}
			changed = true
		}
	}
	last := batch.After
	preissue := state.RowRulesSince != nil && batch.KnewRowRulesSince != nil && *state.RowRulesSince == *batch.KnewRowRulesSince && batch.KnewEffectiveOn != nil && *batch.KnewEffectiveOn && state.ObservedBroker <= state.Broker && len(state.MissingOwn) == 0
	for _, use := range batch.Uses {
		payload, err := json.Marshal(use)
		if err != nil {
			return answer, err
		}
		var same *bool
		if err := tx.QueryRow(ctx, `select (select payload=$2::jsonb from public.session_use_broker_records where number=$1)`, use.Number, payload).Scan(&same); err != nil {
			return answer, err
		}
		if same != nil {
			if !*same {
				return answer, fmt.Errorf("%w: broker %d", ErrBrokerUseConflict, use.Number)
			}
			last = use.Number
			continue
		}
		var activation *string
		alreadyIssued := slices.ContainsFunc(batch.Uses, func(row oauthwire.NumberedUse) bool {
			return (row.Kind == oauthwire.IssuedWithYes || row.Kind == oauthwire.IssuedWithCoverage) && row.UseNumber != nil && *row.UseNumber == use.Number
		})
		if preissue && use.Kind == oauthwire.UseRecord && use.Number > max(state.Broker, state.ObservedBroker) && !alreadyIssued {
			activation = state.RowRulesSince
		}
		if _, err := tx.Exec(ctx, `insert into public.session_use_broker_records(number,session_id,kind,use_number,payload,preissue_activation) values($1,$2,$3,$4,$5,$6)`, use.Number, use.Session, use.Kind, use.UseNumber, payload, activation); err != nil {
			return answer, err
		}
		if err := applyBrokerUseIn(ctx, tx, use); err != nil {
			return answer, err
		}
		changed, last = true, use.Number
	}
	negativeReady := last == batch.BrokerNewest
	if len(batch.NotHeldOwn) != 0 {
		var ownHead int64
		if err := tx.QueryRow(ctx, `select coalesce((select number from public.session_use_own_records order by number desc limit 1),0)`).Scan(&ownHead); err != nil {
			return answer, err
		}
		negativeReady = negativeReady && batch.OwnNewest >= ownHead
	}
	if _, err := tx.Exec(ctx, `update public.session_use_state set broker=greatest(broker,$1),broker_own=greatest(broker_own,$2) where singleton and (broker<$1 or broker_own<$2)`, last, batch.OwnNewest); err != nil {
		return answer, err
	}
	for _, number := range batch.NotHeldOwn {
		if slices.ContainsFunc(batch.OwnUses, func(own oauthwire.OwnSessionUse) bool { return own.Number == number }) {
			return answer, errors.New("exact own proof cannot both return and deny a row")
		}
		var hash string
		var projects []string
		var resolution *string
		err := tx.QueryRow(ctx, `select session_sha256,project_keys,resolution from public.session_use_floor_losses where number=$1 and requested`, number).Scan(&hash, &projects, &resolution)
		if err != nil {
			return answer, errors.New("exact own no-hold was not requested")
		}
		if resolution != nil {
			if *resolution == "replayed" {
				return answer, errors.New("peer denied an exact own row already replayed")
			}
			continue
		}
		var held bool
		if err := tx.QueryRow(ctx, `select exists(select from public.session_use_own_records where number=$1)`, number).Scan(&held); err != nil {
			return answer, err
		}
		if held {
			return answer, errors.New("peer no-hold cannot close a locally retained exact row")
		}
		if !negativeReady {
			continue
		}
		closureNumber, err := closeEvidenceIdentity(ctx, tx, hash, "", projects, true, number)
		if err != nil {
			return answer, err
		}
		if _, err := tx.Exec(ctx, `update public.session_use_floor_losses set resolution='closed',closure_number=$2 where number=$1`, number, closureNumber); err != nil {
			return answer, err
		}
		changed = true
	}
	if len(batch.HeldOwn) != 0 {
		rows, err := tx.Query(ctx, `select number from public.session_use_own_records where number=any($1::bigint[]) order by number`, batch.HeldOwn)
		if err != nil {
			return answer, err
		}
		for rows.Next() {
			var number int64
			if err := rows.Scan(&number); err != nil {
				rows.Close()
				return answer, err
			}
			answer.ConfirmedOwn = append(answer.ConfirmedOwn, number)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return answer, err
		}
		tag, err := tx.Exec(ctx, `update public.session_use_own_records set broker_retained=true where number=any($1::bigint[]) and not broker_retained`, answer.ConfirmedOwn)
		if err != nil {
			return answer, err
		}
		changed = changed || tag.RowsAffected() != 0
		if _, err := tx.Exec(ctx, `update public.session_use_closures c set broker_retained=true
			where not c.broker_retained and c.session_sha256 in (select session_sha256 from public.session_use_own_records where number=any($1::bigint[]))
			and (exists(select from public.session_use_own_records own where own.session_sha256=c.session_sha256 and own.broker_retained and own.use->>'kind'='restore_closed')
				or exists(select from public.session_use_broker_records b where b.session_id=c.session_id and b.kind='restore_closed'))
			and not exists(select from unnest(c.project_keys) p where
				not exists(select from public.session_use_own_records own where own.session_sha256=c.session_sha256
					and own.broker_retained and own.use->>'kind'='restore_closed' and own.use->'projects' ? p)
				and not exists(select from public.session_use_broker_records b where b.session_id=c.session_id
					and b.kind='restore_closed' and b.payload->'projects' ? p))`, answer.ConfirmedOwn); err != nil {
			return answer, err
		}
	}
	for _, session := range sessions {
		if err := rebuildSessionUseEvidence(ctx, tx, session); err != nil {
			return answer, err
		}
	}
	answer.Confirmed = last
	answer, err = sessionUseReceiptIn(ctx, tx, batch, answer)
	if err != nil {
		return answer, err
	}
	complete := answer.BrokerComplete && answer.OwnComplete && answer.SealsComplete && batch.KnewEffectiveOn != nil && *batch.KnewEffectiveOn && state.RowRulesSince != nil && batch.KnewRowRulesSince != nil && *state.RowRulesSince == *batch.KnewRowRulesSince
	if complete {
		var retained bool
		if err := tx.QueryRow(ctx, `select not exists(select from (`+outstandingEvidenceSQL+`) pending)`).Scan(&retained); err != nil {
			return answer, err
		}
		ready, err := sessionUseFloorHeld(ctx, tx, state.ObservedBroker, nil)
		if err != nil {
			return answer, err
		}
		if retained && ready {
			tag, err := tx.Exec(ctx, `update public.session_use_state set takeover_end=clock_timestamp(),takeover_activation=$1 where singleton and (takeover_end is null or takeover_activation is distinct from $1)`, state.RowRulesSince)
			if err != nil {
				return answer, err
			}
			changed = changed || tag.RowsAffected() != 0
		}
	}
	changed = changed || last > state.Broker || batch.OwnNewest > state.BrokerOwn
	if changed {
		if err := announceSessionUseEvidence(ctx, tx); err != nil {
			return answer, err
		}
	}
	return answer, nil
}

// ReadSessionUseConfirmation answers batch again after its ingest has committed, from what the database holds now. It
// stores no use, and it keeps what committed acknowledges: Confirmed, Reset, EffectiveOn and ConfirmedOwn, except that it
// resets where more rows are missing by now than one answer takes. Every other part is read anew. The transaction must
// allow writes, because an exact own row that the answer asks for is marked as requested.
func ReadSessionUseConfirmation(ctx context.Context, tx pgx.Tx, batch oauthwire.NumberedUses, committed oauthwire.UseConfirmation) (oauthwire.UseConfirmation, error) {
	if _, err := tx.Exec(ctx, limitSessionUse); err != nil {
		return committed, err
	}
	return sessionUseReceiptIn(ctx, tx, batch, committed)
}

func sessionUseReceiptIn(ctx context.Context, tx pgx.Tx, batch oauthwire.NumberedUses, answer oauthwire.UseConfirmation) (oauthwire.UseConfirmation, error) {
	state, err := ReadSessionUseState(ctx, tx)
	if err != nil {
		return answer, err
	}
	answer.RowRulesSince, answer.BrokerNewest = state.RowRulesSince, state.Broker
	if err := tx.QueryRow(ctx, `select coalesce((select number from public.session_use_own_records order by number desc limit 1),0)`).Scan(&answer.OwnNewest); err != nil {
		return answer, err
	}
	last, carried := batch.After, make([]int64, 0, len(batch.Uses))
	for _, use := range batch.Uses {
		last, carried = use.Number, append(carried, use.Number)
	}
	var unsent bool
	answer.BrokerUses, unsent, err = sessionUseReplay[oauthwire.NumberedUse](ctx, tx, `select number,payload as body,number<$2 as in_range from public.session_use_broker_records
		where number>$1 and number<$2 and number<>all($3::bigint[]) or $2=$4 and number>$4 and number<=$5`, batch.After, last, carried, batch.BrokerNewest, answer.BrokerNewest)
	if err != nil {
		return answer, err
	}
	if unsent && !answer.Reset {
		answer.Reset, answer.Confirmed = true, batch.After
	}
	answer.OwnUses, _, err = sessionUseReplay[oauthwire.OwnSessionUse](ctx, tx, `select number,use as body,false as in_range from public.session_use_own_records
		where number>$1 and number<=$2`, batch.OwnNewest, answer.OwnNewest)
	if err != nil {
		return answer, err
	}
	brokerThrough, ownThrough := last, batch.OwnNewest
	if count := len(answer.BrokerUses); count != 0 {
		brokerThrough = max(last, answer.BrokerUses[count-1].Number)
	}
	if count := len(answer.OwnUses); count != 0 {
		ownThrough = answer.OwnUses[count-1].Number
	}
	answer.BrokerComplete = !answer.Reset && last == batch.BrokerNewest && brokerThrough >= answer.BrokerNewest
	answer.OwnComplete = ownThrough >= answer.OwnNewest
	if err := tx.QueryRow(ctx, `select coalesce(array_agg(number order by number),'{}') from (select number from public.session_use_floor_losses where resolution is null order by number limit 500) missing`).Scan(&answer.MissingOwn); err != nil {
		return answer, err
	}
	if len(answer.MissingOwn) != 0 {
		if _, err := tx.Exec(ctx, `update public.session_use_floor_losses set requested=true where number=any($1::bigint[]) and not requested`, answer.MissingOwn); err != nil {
			return answer, err
		}
	}
	answer.SessionsToSeal, answer.SealCursor, answer.SealsComplete, err = SessionUseSessionsToSeal(ctx, tx, batch.SealCursor)
	return answer, err
}

// sessionUseReplay returns the missing rows that fit into one list of an answer, from the lowest number on, and whether
// the first row that it leaves out is in the range of the message. The bound counts the JSON that the answer writes, which
// escapes what the database's text of a row does not. A first row that is larger goes alone.
func sessionUseReplay[Use any](ctx context.Context, tx pgx.Tx, missing string, arguments ...any) (uses []Use, unsent bool, err error) {
	rows, err := tx.Query(ctx, fmt.Sprintf(`select body,in_range from (%s) missing order by number limit %d`, missing, oauthwire.MaxNumberedUses+1), arguments...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	uses = []Use{}
	size := len("[")
	for rows.Next() {
		var use Use
		var inRange bool
		if err := rows.Scan(&use, &inRange); err != nil {
			return nil, false, err
		}
		body, err := json.Marshal(use)
		if err != nil {
			return nil, false, err
		}
		size += len(body) + len(",")
		if len(uses) == oauthwire.MaxNumberedUses || len(uses) != 0 && size > oauthwire.MaxUseBytes {
			return uses, inRange, nil
		}
		uses = append(uses, use)
	}
	return uses, false, rows.Err()
}

func storeHistoricalAccounts(ctx context.Context, tx pgx.Tx, accounts []oauthwire.HistoricalAccount) (bool, error) {
	changed := false
	for _, account := range accounts {
		hash := evidenceSessionSHA256(account.Principal)
		projects := []string{}
		if account.Projects != nil {
			projects = canonicalEvidenceStrings(*account.Projects)
		}
		var same, known, covers bool
		err := tx.QueryRow(ctx, `select principal=$2,known,project_keys @> $3::text[]
			from public.session_use_historical_accounts where principal_sha256=$1`, hash, account.Principal, projects).Scan(&same, &known, &covers)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, err
		}
		if err == nil {
			if !same {
				return false, errors.New("historical account hash conflicts with another principal")
			}
			if covers && (known || account.Projects == nil) {
				continue
			}
		}
		tag, err := tx.Exec(ctx, `insert into public.session_use_historical_accounts as held(principal_sha256,principal,known,project_keys) values($1,$2,$3,$4)
			on conflict(principal_sha256) do update set known=held.known or excluded.known,
			project_keys=array(select distinct p from unnest(held.project_keys||excluded.project_keys) p order by p)
			where not held.known and excluded.known or not held.project_keys @> excluded.project_keys`, hash, account.Principal, account.Projects != nil, projects)
		if err != nil {
			return false, err
		}
		changed = changed || tag.RowsAffected() != 0
	}
	return changed, nil
}

func applyBrokerUseIn(ctx context.Context, tx pgx.Tx, use oauthwire.NumberedUse) error {
	if err := touchEvidenceSession(ctx, tx, use.Session); err != nil {
		return err
	}
	switch use.Kind {
	case oauthwire.DispatchOwnRecord:
		inserted, err := insertOwnSessionUseIn(ctx, tx, *use.Own, true, true)
		if err != nil {
			return err
		}
		if inserted {
			return applyOwnEvidence(ctx, tx, *use.Own)
		}
	case oauthwire.SealedRecord:
		_, err := tx.Exec(ctx, `update public.session_use_sessions set broker_sealed=true where session_id=$1 and not broker_sealed`, use.Session)
		return err
	case oauthwire.RestoreClosedRecord:
		projects := []string{}
		if use.Projects != nil {
			projects = *use.Projects
		}
		return storeEvidenceClosure(ctx, tx, evidenceSessionSHA256(use.Session), use.Session, projects, 0, true)
	case oauthwire.IssuedWithYes:
		var valid bool
		if err := tx.QueryRow(ctx, `select exists(select from public.session_use_broker_records where number=$1 and kind='use' and session_id=$2)`, *use.UseNumber, use.Session).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return errors.New("YES attestation does not reference that session's exact use")
		}
	case oauthwire.IssuedWithCoverage:
		return validateBrokerCoverageIn(ctx, tx, use)
	case oauthwire.BeforeRecords:
		if _, err := tx.Exec(ctx, `insert into public.agent_sessions(id,person,seen_before,broker_history,broker_principals) values($1,null,true,'before_records',$2)
			on conflict(id) do update set person=null,seen_before=true,broker_history='before_records',
			broker_principals=array(select distinct p from unnest(coalesce(agent_sessions.broker_principals,'{}')||excluded.broker_principals) p order by p)`, use.Session, use.Principals); err != nil {
			return err
		}
	case oauthwire.UseRecord, oauthwire.IssuedWithoutYes:
		var known bool
		if err := tx.QueryRow(ctx, `select exists(select from public.agent_sessions where id=$1)`, use.Session).Scan(&known); err != nil {
			return err
		}
		person, projects := "", []string{}
		if use.Person != nil {
			person = *use.Person
		}
		if use.Projects != nil {
			projects = *use.Projects
		}
		if _, err := recordSessionUseIn(ctx, tx, SessionUse{Session: use.Session, Person: person, Projects: projects, Broker: true}); err != nil {
			return err
		}
		if !known {
			if _, err := tx.Exec(ctx, `update public.agent_sessions set broker_use_placement=true where id=$1`, use.Session); err != nil {
				return err
			}
		}
		return reconcileBrokerEvidencePlacement(ctx, tx, use.Session)
	}
	return nil
}

func applyOwnEvidence(ctx context.Context, tx pgx.Tx, own oauthwire.OwnSessionUse) error {
	switch {
	case own.Kind == oauthwire.OwnTranscriptSources:
		return rebuildSessionOrigin(ctx, tx, own.Session)
	case own.Kind == oauthwire.OwnRestoreClosed || own.Unresolved:
		return nil
	}
	_, err := recordSessionUseIn(ctx, tx, ownUseOf(own))
	return err
}

func ownUseOf(own oauthwire.OwnSessionUse) SessionUse {
	use := SessionUse{Session: own.Session}
	if own.Person != nil {
		use.Person = *own.Person
	}
	if own.Projects != nil {
		use.Projects = *own.Projects
	}
	return use
}

func validateBrokerCoverageIn(ctx context.Context, tx pgx.Tx, attestation oauthwire.NumberedUse) error {
	var target oauthwire.NumberedUse
	if err := tx.QueryRow(ctx, `select payload from public.session_use_broker_records where number=$1 and kind='use' and session_id=$2`, *attestation.UseNumber, attestation.Session).Scan(&target); err != nil {
		return err
	}
	if target.Person == nil || target.Projects == nil {
		return errors.New("coverage cannot resolve unknown target authority")
	}
	personCovered := false
	projects := map[string]bool{}
	for _, number := range attestation.CoveredBy {
		var reference oauthwire.NumberedUse
		if err := tx.QueryRow(ctx, `select payload from public.session_use_broker_records where number=$1`, number).Scan(&reference); err != nil {
			return err
		}
		if reference.Session != target.Session {
			return errors.New("coverage reference names another session")
		}
		person, listed, service := reference.Person, reference.Projects, reference.Service
		switch reference.Kind {
		case oauthwire.UseRecord:
			var issued bool
			if err := tx.QueryRow(ctx, `select exists(select from public.session_use_broker_records where use_number=$1 and number<$2 and kind in ('issued_with_yes','issued_with_coverage'))`, number, attestation.Number).Scan(&issued); err != nil {
				return err
			}
			if !issued {
				return errors.New("coverage reference has no earlier issuance proof")
			}
		case oauthwire.IssuedWithoutYes:
		case oauthwire.DispatchOwnRecord:
			if reference.Own == nil || reference.Own.Kind != oauthwire.OwnUseRecord {
				return errors.New("coverage own reference is not credential use")
			}
			person, listed, service = reference.Own.Person, reference.Own.Projects, nil
		default:
			return errors.New("coverage reference is not issued authority")
		}
		if listed != nil {
			for _, project := range *listed {
				projects[project] = true
			}
		}
		identity := person != nil && *person == *target.Person
		if *target.Person == "" {
			identity = identity && service != nil && target.Service != nil && *service == *target.Service
		}
		personCovered = personCovered || identity
	}
	if !personCovered {
		return errors.New("coverage omits the target person or personless service")
	}
	for _, project := range *target.Projects {
		if !projects[project] {
			return errors.New("coverage omits a target project")
		}
	}
	return nil
}

func reconcileBrokerEvidencePlacement(ctx context.Context, tx pgx.Tx, session string) error {
	_, err := tx.Exec(ctx, `with facts as (select payload->'projects' projects,payload->>'project_scope' scope from public.session_use_broker_records where session_id=$1 and kind in ('use','issued_without_yes')),
		agreed as (select case when bool_and(case when jsonb_typeof(projects)='array' then jsonb_array_length(projects)=1 else false end)
		and count(distinct projects->>0)=1 and bool_or(scope in ('named','read-named','delegated','results')) then min(projects->>0) end project from facts)
		update public.agent_sessions held set project_key=(select key from public.projects where key=agreed.project),placed_by_broker=case when agreed.project is not null then true end
		from agreed where held.id=$1 and held.broker_use_placement is true and held.project_key is distinct from (select key from public.projects where key=agreed.project)`, session)
	return err
}

// readHeldUse says whether a use is on record already, by the number of its own record or in the broker's words, which
// have the number zero, and whether the session's row has all that the use gives it: the row is built from its evidence,
// and a use that a request proved has taken the row's place from the broker.
func readHeldUse(ctx context.Context, tx pgx.Tx, own oauthwire.OwnSessionUse, proven *oauthwire.SessionUse) (number int64, held, whole bool, err error) {
	body, identity, err := ownIdentity(own)
	if err != nil {
		return 0, false, false, err
	}
	told, err := json.Marshal(proven)
	if err != nil {
		return 0, false, false, err
	}
	err = tx.QueryRow(ctx, `select coalesce(case when not told.use then record.number end,0), told.use or record.number is not null,
			exists(select from public.agent_sessions where id=$1 and session_use_times is not null and ($2::jsonb='null' or broker_use_placement is false))
		from (select exists(select from public.session_use_broker_records where session_id=$1 and kind in ('use','issued_without_yes')
			and payload->'principal'=$2::jsonb->'principal' and payload->'person'=$2::jsonb->'person' and payload->'service'=$2::jsonb->'service'
			and payload->'held_for'=$2::jsonb->'held_for' and payload->'project_scope'=$2::jsonb->'project_scope' and payload->'projects'=$2::jsonb->'projects') as use) told
		cross join (select min(number) as number from public.session_use_own_records where identity_sha256=$3 and use-'number'=$4::jsonb-'number') record`,
		own.Session, told, identity, body).Scan(&number, &held, &whole)
	return number, held, whole, err
}

// RecordOwnSessionUse records a personal/shared use, also in the session's row, and answers its number and what
// RecordSessionUse says of the row. heldTo is the one project that the credential itself is held to. Unresolved evidence
// takes no session lock and has no row. The number is zero for a session longer than MaxSessionIDBytes, which holds no
// evidence, so what it writes counts as of an unknown session.
func RecordOwnSessionUse(ctx context.Context, tx pgx.Tx, own oauthwire.OwnSessionUse, heldTo string, brokerConfigured bool) (number int64, settled bool, err error) {
	if own.Number != 0 || own.Kind != oauthwire.OwnUseRecord {
		return 0, false, errors.New("new own credential use requires number zero and kind use")
	}
	if len(own.Session) > MaxSessionIDBytes {
		return 0, true, nil
	}
	if err := validateOwnSessionUse(own, true); err != nil {
		return 0, false, err
	}
	number, held, whole, err := readHeldUse(ctx, tx, own, nil)
	if err != nil {
		return 0, false, err
	}
	repeated, inserted := held && (whole || own.Unresolved), false
	if !repeated {
		if !own.Unresolved {
			if err := lockEvidenceSessions(ctx, tx, []string{own.Session}); err != nil {
				return 0, false, err
			}
		}
		if err := lockSessionUseState(ctx, tx); err != nil {
			return 0, false, err
		}
		if !own.Unresolved {
			if err := enterEvidenceSessions(ctx, tx, []string{own.Session}); err != nil {
				return 0, false, err
			}
		}
		if number, inserted, err = allocateOwnSessionUseIn(ctx, tx, own, brokerConfigured, 0); err != nil {
			return 0, false, err
		}
	}
	if !own.Unresolved {
		use := ownUseOf(own)
		use.Project = heldTo
		if settled, err = writeEvidencedUse(ctx, tx, use, repeated); err != nil {
			return 0, false, err
		}
		if !repeated {
			if err := rebuildSessionUseEvidence(ctx, tx, own.Session); err != nil {
				return 0, false, err
			}
		}
	}
	if inserted {
		if err := announceSessionUseEvidence(ctx, tx); err != nil {
			return 0, false, err
		}
	}
	return number, settled, nil
}

// writeEvidencedUse writes the session's row. The caller holds both locks of the session, but not for a repeated use: that
// one changes nothing, so it waits for no writer that names the session.
func writeEvidencedUse(ctx context.Context, tx pgx.Tx, use SessionUse, repeated bool) (settled bool, err error) {
	if repeated {
		return recordSessionUseIn(ctx, tx, use)
	}
	return writeSessionUse(ctx, tx, use)
}

// RecordProvenSessionUse records an actual request or non-edge listener's full broker credential. use is what the session's
// row takes of it, and proven is what the broker says of it, unchanged. The answers are those of RecordOwnSessionUse, and
// the number is zero too where the broker has told that very use.
func RecordProvenSessionUse(ctx context.Context, tx pgx.Tx, use SessionUse, proven oauthwire.SessionUse, brokerConfigured bool) (number int64, settled bool, err error) {
	if len(proven.Session) > MaxSessionIDBytes {
		return 0, true, nil
	}
	if !validEvidenceSession(proven.Session) || proven.Session != use.Session {
		return 0, false, errors.New("proven use requires a valid session credential")
	}
	for _, claim := range []*string{proven.Principal, proven.Person, proven.Service, proven.HeldFor, proven.ProjectScope} {
		if claim != nil && !validEvidenceText(*claim) {
			return 0, false, errors.New("proven credential identity must be UTF-8 without NUL")
		}
	}
	if err := validateEvidenceProjects(proven.Projects); err != nil {
		return 0, false, err
	}
	own := oauthwire.OwnSessionUse{Kind: oauthwire.OwnUseRecord, Session: proven.Session, Person: proven.Person, Projects: proven.Projects, TranscriptSources: json.RawMessage("null")}
	number, held, whole, err := readHeldUse(ctx, tx, own, &proven)
	if err != nil {
		return 0, false, err
	}
	repeated := held && whole
	if !repeated {
		if err := lockEvidenceSessions(ctx, tx, []string{proven.Session}); err != nil {
			return 0, false, err
		}
		if err := lockSessionUseState(ctx, tx); err != nil {
			return 0, false, err
		}
		if err := enterEvidenceSessions(ctx, tx, []string{proven.Session}); err != nil {
			return 0, false, err
		}
		if number, held, _, err = readHeldUse(ctx, tx, own, &proven); err != nil {
			return 0, false, err
		}
	}
	if settled, err = writeEvidencedUse(ctx, tx, use, repeated); err != nil {
		return 0, false, err
	}
	if repeated {
		return number, settled, nil
	}
	if _, err := tx.Exec(ctx, `update public.agent_sessions set broker_use_placement=false where id=$1 and broker_use_placement is distinct from false`, proven.Session); err != nil {
		return 0, false, err
	}
	inserted := false
	if !held {
		if number, inserted, err = allocateOwnSessionUseIn(ctx, tx, own, brokerConfigured, 0); err != nil {
			return 0, false, err
		}
	}
	if err := rebuildSessionUseEvidence(ctx, tx, proven.Session); err != nil {
		return 0, false, err
	}
	if inserted {
		if err := announceSessionUseEvidence(ctx, tx); err != nil {
			return 0, false, err
		}
	}
	return number, settled, nil
}

// RecordSessionOrigin records a registration without manufacturing a first credential use. It answers zero for a session
// longer than MaxSessionIDBytes, as RecordOwnSessionUse does.
func RecordSessionOrigin(ctx context.Context, tx pgx.Tx, session, opaqueRegistration string, registeredAt int64, rawSources json.RawMessage, brokerConfigured bool) (int64, error) {
	if len(session) > MaxSessionIDBytes {
		return 0, nil
	}
	canonical := listenerwire.CanonicalTranscriptSources(rawSources)
	if len(canonical) == 0 {
		canonical = json.RawMessage(`{"kind":"incomplete"}`)
	}
	own := oauthwire.OwnSessionUse{Kind: oauthwire.OwnTranscriptSources, Session: session, Registration: &opaqueRegistration, RegisteredAt: &registeredAt, TranscriptSources: canonical}
	if len(rawSources) != 0 {
		own.TranscriptSourcesAt = &registeredAt
	}
	if err := validateOwnSessionUse(own, true); err != nil {
		return 0, err
	}
	if err := lockEvidenceSessions(ctx, tx, []string{session}); err != nil {
		return 0, err
	}
	if err := lockSessionUseState(ctx, tx); err != nil {
		return 0, err
	}
	if err := enterEvidenceSessions(ctx, tx, []string{session}); err != nil {
		return 0, err
	}
	number, inserted, err := allocateOwnSessionUseIn(ctx, tx, own, brokerConfigured, 0)
	if err != nil {
		return 0, err
	}
	if inserted {
		if err := rebuildSessionOrigin(ctx, tx, session); err != nil {
			return 0, err
		}
		if err := rebuildSessionUseEvidence(ctx, tx, session); err != nil {
			return 0, err
		}
		if err := announceSessionUseEvidence(ctx, tx); err != nil {
			return 0, err
		}
	}
	return number, nil
}

func readOwnEvidence(ctx context.Context, q Queryer, session string) ([]oauthwire.OwnSessionUse, error) {
	rows, err := q.Query(ctx, `select use from public.session_use_own_records where session_id=$1 order by number`, session)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []oauthwire.OwnSessionUse
	for rows.Next() {
		var own oauthwire.OwnSessionUse
		if err := rows.Scan(&own); err != nil {
			return nil, err
		}
		result = append(result, own)
	}
	return result, rows.Err()
}

func originEvidence(rows []oauthwire.OwnSessionUse) (bool, *string, *int64, *int64, listenerwire.TranscriptSources) {
	registered := false
	var selected *oauthwire.OwnSessionUse
	known := []string{}
	unknownTime := false
	for index := range rows {
		own := &rows[index]
		if own.Kind != oauthwire.OwnTranscriptSources {
			continue
		}
		registered = true
		source := listenerwire.ParseTranscriptSources(own.TranscriptSources)
		known = append(known, source.Sessions...)
		if own.RegisteredAt == nil || *own.RegisteredAt <= 0 {
			unknownTime = true
			continue
		}
		if selected == nil || *own.RegisteredAt > *selected.RegisteredAt || *own.RegisteredAt == *selected.RegisteredAt && selected.TranscriptSourcesAt == nil && own.TranscriptSourcesAt != nil {
			selected = own
		}
	}
	known = canonicalEvidenceStrings(known)
	result := listenerwire.TranscriptSources{Kind: "incomplete", Sessions: known}
	if selected == nil {
		return registered, nil, nil, nil, result
	}
	valid := !unknownTime && selected.Registration != nil && *selected.Registration != "" && selected.TranscriptSourcesAt != nil && *selected.TranscriptSourcesAt == *selected.RegisteredAt
	selectedSource := listenerwire.ParseTranscriptSources(selected.TranscriptSources)
	valid = valid && selectedSource.Complete()
	for _, own := range rows {
		if own.Kind != oauthwire.OwnTranscriptSources || own.RegisteredAt == nil || *own.RegisteredAt != *selected.RegisteredAt {
			continue
		}
		if own.Registration == nil || selected.Registration == nil || *own.Registration != *selected.Registration {
			valid = false
			continue
		}
		if own.TranscriptSourcesAt == nil {
			continue
		}
		source := listenerwire.ParseTranscriptSources(own.TranscriptSources)
		if *own.TranscriptSourcesAt != *own.RegisteredAt || !source.Complete() || source.Kind != selectedSource.Kind || !slices.Equal(canonicalEvidenceStrings(source.Sessions), canonicalEvidenceStrings(selectedSource.Sessions)) {
			valid = false
		}
	}
	for _, session := range known {
		if !slices.Contains(selectedSource.Sessions, session) {
			valid = false
		}
	}
	var sourcesAt *int64
	if valid {
		result = selectedSource
		sourcesAt = selected.TranscriptSourcesAt
	}
	return registered, selected.Registration, selected.RegisteredAt, sourcesAt, result
}

func rebuildSessionOrigin(ctx context.Context, tx pgx.Tx, session string) error {
	rows, err := readOwnEvidence(ctx, tx, session)
	if err != nil {
		return err
	}
	registered, registration, at, sourcesAt, source := originEvidence(rows)
	if !registered {
		return nil
	}
	body, err := json.Marshal(source)
	if err != nil {
		return err
	}
	var stored json.RawMessage
	if sourcesAt != nil {
		stored = body
	}
	_, err = tx.Exec(ctx, `update public.session_use_sessions set ever_registered=true,transcript_registration=$2,transcript_registered_at=$3,
		transcript_sources_at=$4,transcript_sources=$5,origin_unknown=$6,source_sessions=coalesce($7::text[],'{}') where session_id=$1 and
		(ever_registered,transcript_registration,transcript_registered_at,transcript_sources_at,transcript_sources,origin_unknown,source_sessions)
		is distinct from (true,$2::text,$3::bigint,$4::bigint,$5::jsonb,$6::boolean,coalesce($7::text[],'{}'))`, session, registration, at, sourcesAt, stored, !source.Complete(), canonicalEvidenceStrings(source.Sessions))
	return err
}

func mergeEvidenceLine(lines map[string]*time.Time, key string, line *time.Time) {
	previous, exists := lines[key]
	if !exists {
		lines[key] = line
		return
	}
	if previous == nil || line == nil {
		lines[key] = nil
	} else if line.Before(*previous) {
		lines[key] = line
	}
}

func ownFact(result *SessionUseSession, person *string, projects *[]string, line *time.Time) {
	key := "*"
	if person != nil {
		key = *person
	}
	mergeEvidenceLine(result.PersonTimes, key, line)
	if projects == nil {
		result.ProjectsUnknown = true
		return
	}
	for _, project := range *projects {
		mergeEvidenceLine(result.ProjectTimes, project, line)
	}
}

func historicalAccountProjects(ctx context.Context, q Queryer, session string) (bool, []string, error) {
	var complete bool
	var projects []string
	err := q.QueryRow(ctx, `select complete,projects from public.session_use_account_projects($1)`, session).Scan(&complete, &projects)
	return complete, projects, err
}

func readSessionEvidence(ctx context.Context, q Queryer, session string, brokerConfigured bool, activation *string, includeUnprojected bool) (SessionUseSession, error) {
	result := SessionUseSession{Session: session, ProjectTimes: map[string]*time.Time{}, PersonTimes: map[string]*time.Time{}, Sources: []string{}, BrokerPrincipals: []string{}}
	var historicalPerson, historicalUnknown bool
	var historicalProjects []string
	if err := q.QueryRow(ctx, `select coalesce((select broker_sealed from public.session_use_sessions where session_id=$1),false),
		coalesce((select historical_projects_unknown from public.session_use_sessions where session_id=$1),`+historicalSessionEvidenceSQL+`)
			or $2 and exists(select from public.agent_sessions s where s.id=$1 and `+usedBeforeRecordsSQL("s")+`),
		coalesce((select historical_person_unknown from public.session_use_sessions where session_id=$1),`+historicalSessionEvidenceSQL+`)
			or $2 and exists(select from public.agent_sessions s where s.id=$1 and `+usedBeforeRecordsSQL("s")+`),
		array(select p from public.session_use_sessions cross join lateral unnest(historical_project_keys) p where session_id=$1
			union select p from public.agent_sessions s cross join lateral unnest(coalesce(s.target_project_keys,'{}')||array[s.project_key]) p
				where $2 and s.id=$1 and `+usedBeforeRecordsSQL("s")+` and p<>'')`,
		session, includeUnprojected).Scan(&result.Sealed, &historicalUnknown, &historicalPerson, &historicalProjects); err != nil {
		return result, err
	}
	if !brokerConfigured {
		result.Sealed = true
	}
	ownRows, err := readOwnEvidence(ctx, q, session)
	if err != nil {
		return result, err
	}
	registered, registration, registeredAt, sourcesAt, source := originEvidence(ownRows)
	result.Registered, result.Registration, result.RegisteredAt = registered, registration, registeredAt
	result.Sources = source.Sessions
	result.SourcesComplete = registered && source.Complete() && sourcesAt != nil
	if registered {
		result.TranscriptSources, err = json.Marshal(source)
		if err != nil {
			return result, err
		}
	}
	rows, err := q.Query(ctx, `select r.payload,r.ingested_at,r.preissue_activation,
		exists(select from public.session_use_broker_records a where a.use_number=r.number and a.kind='issued_with_yes'),
		exists(select from public.session_use_broker_records a where a.use_number=r.number and a.kind='issued_with_coverage')
		from public.session_use_broker_records r where r.session_id=$1 order by r.number`, session)
	if err != nil {
		return result, err
	}
	facts := 0
	historicalPrincipals := []string{}
	unidentifiedHistory := false
	for rows.Next() {
		var use oauthwire.NumberedUse
		var at time.Time
		var candidate *string
		var yes, covered bool
		if err := rows.Scan(&use, &at, &candidate, &yes, &covered); err != nil {
			rows.Close()
			return result, err
		}
		if use.Principal != nil {
			result.BrokerPrincipals = append(result.BrokerPrincipals, *use.Principal)
		}
		result.BrokerPrincipals = append(result.BrokerPrincipals, use.Principals...)
		switch use.Kind {
		case oauthwire.BeforeRecords:
			result.BrokerHistory = "before_records"
			historicalPerson, historicalUnknown = true, true
			historicalPrincipals = append(historicalPrincipals, use.Principals...)
			unidentifiedHistory = unidentifiedHistory || len(use.Principals) == 0
			result.PersonTimes["*"] = nil
			if use.Projects != nil {
				for _, project := range *use.Projects {
					mergeEvidenceLine(result.ProjectTimes, project, nil)
				}
			}
			facts++
		case oauthwire.UseRecord, oauthwire.IssuedWithoutYes:
			if result.BrokerHistory == "" {
				result.BrokerHistory = "recorded"
			}
			if covered && use.Kind == oauthwire.UseRecord {
				continue
			}
			var line *time.Time
			if yes && use.Kind == oauthwire.UseRecord && candidate != nil && activation != nil && *candidate == *activation {
				line = new(at)
			}
			ownFact(&result, use.Person, use.Projects, line)
			facts++
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return result, err
	}
	for _, own := range ownRows {
		if own.Kind == oauthwire.OwnUseRecord {
			ownFact(&result, own.Person, own.Projects, nil)
			facts++
		}
	}
	if historicalUnknown {
		complete, projects, err := historicalAccountProjects(ctx, q, session)
		if err != nil {
			return result, err
		}
		for _, project := range projects {
			mergeEvidenceLine(result.ProjectTimes, project, nil)
		}
		result.ProjectsUnknown = result.ProjectsUnknown || !complete || unidentifiedHistory || len(historicalPrincipals) == 0
	}
	for _, project := range historicalProjects {
		mergeEvidenceLine(result.ProjectTimes, project, nil)
	}
	var closureProjects []string
	if err := q.QueryRow(ctx, `select coalesce((select project_keys from public.session_use_closures where session_sha256=$1),'{}'::text[]),
		exists(select from public.session_use_closures where session_sha256=$1)`, evidenceSessionSHA256(session)).Scan(&closureProjects, &result.Closed); err != nil {
		return result, err
	}
	result.CloseEntries = result.Closed
	for _, project := range closureProjects {
		mergeEvidenceLine(result.ProjectTimes, project, nil)
	}
	if result.Closed || result.BrokerHistory == "before_records" {
		result.PersonTimes["*"] = nil
		for project := range result.ProjectTimes {
			result.ProjectTimes[project] = nil
		}
	}
	if historicalPerson {
		result.PersonTimes["*"] = nil
	}
	result.BrokerPrincipals = canonicalEvidenceStrings(result.BrokerPrincipals)
	result.Projects = slices.Sorted(maps.Keys(result.ProjectTimes))
	if !registered && !isAgentSessionName(session) && facts != 0 {
		result.SourcesComplete = true
	}
	return result, nil
}

func isAgentSessionName(session string) bool {
	if len(session) != 36 {
		return false
	}
	for index, char := range session {
		if index == 8 || index == 13 || index == 18 || index == 23 {
			if char != '-' {
				return false
			}
			continue
		}
		if !(char >= '0' && char <= '9' || char >= 'a' && char <= 'f' || char >= 'A' && char <= 'F') {
			return false
		}
	}
	return true
}

// ReadSessionUseSession includes transitive source closures and compares temporal lines on the DB clock only.
func ReadSessionUseSession(ctx context.Context, q Queryer, session string, brokerConfigured bool) (SessionUseSession, error) {
	if !validEvidenceSession(session) {
		return SessionUseSession{}, errors.New("invalid session evidence name")
	}
	activation, err := readEvidenceActivation(ctx, q)
	if err != nil {
		return SessionUseSession{}, err
	}
	cache := map[string]SessionUseSession{}
	path := map[string]bool{}
	var read func(string) (SessionUseSession, error)
	read = func(name string) (SessionUseSession, error) {
		if found, ok := cache[name]; ok {
			return found, nil
		}
		result, err := readSessionEvidence(ctx, q, name, brokerConfigured, activation, true)
		if err != nil {
			return result, err
		}
		if path[name] {
			result.SourcesComplete = false
			return result, nil
		}
		path[name] = true
		for _, source := range result.Sources {
			above, err := read(source)
			if err != nil {
				return result, err
			}
			result.SourcesComplete = result.SourcesComplete && above.SourcesComplete
			result.Sealed = result.Sealed && above.Sealed
			result.ProjectsUnknown = result.ProjectsUnknown || above.ProjectsUnknown
			result.Closed = result.Closed || above.Closed
			result.CloseEntries = result.CloseEntries || above.CloseEntries
			for project, line := range above.ProjectTimes {
				mergeEvidenceLine(result.ProjectTimes, project, line)
			}
			for person, line := range above.PersonTimes {
				mergeEvidenceLine(result.PersonTimes, person, line)
			}
		}
		delete(path, name)
		if !result.SourcesComplete {
			for project := range result.ProjectTimes {
				result.ProjectTimes[project] = nil
			}
			for person := range result.PersonTimes {
				result.PersonTimes[person] = nil
			}
		}
		result.Projects = slices.Sorted(maps.Keys(result.ProjectTimes))
		cache[name] = result
		return result, nil
	}
	return read(session)
}

func rebuildSessionUseEvidence(ctx context.Context, tx pgx.Tx, session string) error {
	if session == "" {
		return nil
	}
	activation, err := readEvidenceActivation(ctx, tx)
	if err != nil {
		return err
	}
	facts, err := readSessionEvidence(ctx, tx, session, true, activation, false)
	if err != nil {
		return err
	}
	projects, err := json.Marshal(facts.ProjectTimes)
	if err != nil {
		return err
	}
	people, err := json.Marshal(facts.PersonTimes)
	if err != nil {
		return err
	}
	var registeredAt *time.Time
	var sourcesAt *time.Time
	if facts.RegisteredAt != nil && *facts.RegisteredAt > 0 {
		registeredAt = new(time.UnixMilli(*facts.RegisteredAt).UTC())
	}
	if facts.SourcesComplete && registeredAt != nil {
		sourcesAt = registeredAt
	}
	var raw json.RawMessage
	if sourcesAt != nil {
		raw = facts.TranscriptSources
	}
	_, unknownPerson := facts.PersonTimes["*"]
	_, personless := facts.PersonTimes[""]
	multiple := unknownPerson || personless || len(facts.PersonTimes) > 1 || facts.Closed || facts.BrokerHistory == "before_records"
	_, err = tx.Exec(ctx, `update public.agent_sessions held set session_use_times=$2,session_person_times=$3,session_use_activation=$4,
		session_projects_unknown=$5,broker_history=nullif($6,''),broker_principals=$7,broker_sealed=$8,
		ever_registered=case when $9 then true else ever_registered end,transcript_sources=$10,transcript_registration=$11,
		transcript_registered_at=$12,transcript_sources_at=$13,restore_closed=case when $14 then true else restore_closed end,
		person=case when $15 then null else person end,seen_before=seen_before or $14 or $6='before_records',
		target_project_keys=array(select distinct p from unnest(coalesce(target_project_keys,'{}')||$16::text[]) p order by p)
		where id=$1 and (session_use_times,session_person_times,session_use_activation,session_projects_unknown,broker_history,broker_principals,broker_sealed,
		coalesce(ever_registered,false),transcript_sources,transcript_registration,transcript_registered_at,transcript_sources_at,coalesce(restore_closed,false),person,seen_before,target_project_keys)
		is distinct from ($2::jsonb,$3::jsonb,$4::text,$5::boolean,nullif($6,''),$7::text[],$8::boolean,$9::boolean,$10::jsonb,$11::text,$12::timestamptz,$13::timestamptz,$14::boolean,
		case when $15 then null else person end,seen_before or $14 or $6='before_records',array(select distinct p from unnest(coalesce(target_project_keys,'{}')||$16::text[]) p order by p))`,
		session, projects, people, activation, facts.ProjectsUnknown, facts.BrokerHistory, facts.BrokerPrincipals, facts.Sealed, facts.Registered, raw, facts.Registration, registeredAt, sourcesAt, facts.Closed, multiple, facts.Projects)
	return err
}

type evidenceCensusSource struct {
	table   string
	origins []RowSecuritySessionOrigin
}

func evidenceCensusSources() []evidenceCensusSource {
	catalogue := sessionOriginCatalogue()
	catalogue["agent_sessions"] = []RowSecuritySessionOrigin{{Session: "t.id"}}
	catalogue["events"] = append(catalogue["events"], RowSecuritySessionOrigin{Session: `case when t.actor->>'kind'='session' then t.actor->>'id' else t.actor->'act'->>'session' end`})
	sources := make([]evidenceCensusSource, 0, len(catalogue))
	for _, name := range slices.Sorted(maps.Keys(catalogue)) {
		sources = append(sources, evidenceCensusSource{table: name, origins: catalogue[name]})
	}
	return sources
}

// StepSessionUseCensus reads at most 500 primary-key ordered rows of one canonical source.
func StepSessionUseCensus(ctx context.Context, tx pgx.Tx) (bool, error) {
	if _, err := tx.Exec(ctx, limitSessionUse); err != nil {
		return false, err
	}
	if err := ExecLockWait(ctx, tx, `select from public.row_security_switch where singleton for share`); err != nil {
		return false, err
	}
	var sourceIndex int
	var after json.RawMessage
	var activation *string
	if err := tx.QueryRow(ctx, `select source_index,after_key,activation from public.session_use_census where singleton for update skip locked`).Scan(&sourceIndex, &after, &activation); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	current, err := readEvidenceActivation(ctx, tx)
	if err != nil {
		return false, err
	}
	currentText := ""
	if current != nil {
		at, err := time.Parse(time.RFC3339Nano, *current)
		if err != nil {
			return false, err
		}
		currentText = at.UTC().Format("2006-01-02T15:04:05.000000Z")
	}
	if activation == nil || *activation != currentText {
		sourceIndex, after = 0, nil
	}
	sources := evidenceCensusSources()
	if sourceIndex >= len(sources) {
		sourceIndex, after = 0, nil
	}
	source := sources[sourceIndex]
	var keys []string
	if err := tx.QueryRow(ctx, `select array_agg(a.attname order by k.ordinality) from pg_catalog.pg_index i
		cross join lateral unnest(i.indkey) with ordinality k(attnum,ordinality)
		join pg_catalog.pg_attribute a on a.attrelid=i.indrelid and a.attnum=k.attnum
		where i.indrelid=$1::regclass and i.indisprimary and k.ordinality<=i.indnkeyatts`, "public."+source.table).Scan(&keys); err != nil {
		return false, err
	}
	var plain bool
	if err := tx.QueryRow(ctx, `select relkind in ('r','p') from pg_catalog.pg_class where oid=$1::regclass`, "public."+source.table).Scan(&plain); err != nil {
		return false, err
	}
	if !plain {
		return false, fmt.Errorf("session census requires a canonical table, not a view: %s", source.table)
	}
	if len(keys) == 0 {
		return false, fmt.Errorf("session census requires the canonical primary key of %s", source.table)
	}
	columns, prior, object := make([]string, 0, len(keys)), make([]string, 0, len(keys)), make([]string, 0, 2*len(keys))
	for _, key := range keys {
		column := pgx.Identifier{key}.Sanitize()
		columns = append(columns, "t."+column)
		prior = append(prior, "saved."+column)
		object = append(object, "'"+strings.ReplaceAll(key, "'", "''")+"'", "t."+column)
	}
	table := "public." + pgx.Identifier{source.table}.Sanitize()
	order := strings.Join(columns, ",")
	where := ""
	args := []any{}
	if len(after) != 0 {
		where = " where (" + order + ") > (select " + strings.Join(prior, ",") + " from jsonb_populate_record(null::" + table + ",$1::jsonb) saved)"
		args = append(args, after)
	}
	origins := make([]string, 0, len(source.origins))
	for _, origin := range source.origins {
		row := "select (" + origin.Session + ")::text as session"
		if origin.When != "" {
			row += " where " + origin.When
		}
		origins = append(origins, row)
	}
	query := `with page as materialized (select t.* from ` + table + ` t` + where + ` order by ` + order + ` limit 500)
		select jsonb_build_object(` + strings.Join(object, ",") + `),array(select distinct named.session from (` + strings.Join(origins, ` union all `) + `) named
			where named.session<>'' and octet_length(named.session)<=1024 order by named.session)
		from page t order by ` + order
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return false, err
	}
	var last json.RawMessage
	sessions := make([]string, 0)
	count := 0
	for rows.Next() {
		var names []string
		if err := rows.Scan(&last, &names); err != nil {
			rows.Close()
			return false, err
		}
		sessions = append(sessions, names...)
		count++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	if err := lockSessionUseState(ctx, tx); err != nil {
		return false, err
	}
	for _, session := range canonicalEvidenceStrings(sessions) {
		if err := touchEvidenceSession(ctx, tx, session); err != nil {
			return false, err
		}
	}
	done := false
	if count < 500 {
		sourceIndex++
		last = nil
	}
	if sourceIndex == len(sources) {
		sourceIndex = 0
		done = true
	}
	_, err = tx.Exec(ctx, `update public.session_use_census set source_index=$1,after_key=$2,activation=$3,
		completed_activation=case when $4 then nullif($3,'') else completed_activation end,
		completed_at=case when $4 then clock_timestamp() else completed_at end,generation=generation+case when $4 then 1 else 0 end where singleton`, sourceIndex, last, currentText, done)
	return done, err
}

type evidenceSealCursor struct {
	Activation string `json:"activation"`
	After      string `json:"after"`
}

// SessionUseSessionsToSeal uses an indexed stable cursor and never equates a first page with complete seals.
func SessionUseSessionsToSeal(ctx context.Context, q Queryer, cursor string) ([]string, string, bool, error) {
	state, err := ReadSessionUseState(ctx, q)
	if err != nil {
		return nil, "", false, err
	}
	activation := ""
	if state.RowRulesSince != nil {
		activation = *state.RowRulesSince
	}
	position := evidenceSealCursor{}
	if cursor != "" {
		body, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || json.Unmarshal(body, &position) != nil || !validEvidenceText(position.After) {
			return nil, "", false, errors.New("invalid session-seal cursor")
		}
		if position.Activation != activation {
			position.After = ""
		}
	}
	rows, err := q.Query(ctx, `select session_id from public.session_use_sessions where not broker_sealed and session_id>$1 collate "C" order by session_id limit 500`, position.After)
	if err != nil {
		return nil, "", false, err
	}
	sessions := make([]string, 0)
	for rows.Next() {
		var session string
		if err := rows.Scan(&session); err != nil {
			rows.Close()
			return nil, "", false, err
		}
		sessions = append(sessions, session)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, "", false, err
	}
	var sealed bool
	if err := q.QueryRow(ctx, `select not exists(select from public.session_use_sessions where not broker_sealed)`).Scan(&sealed); err != nil {
		return nil, "", false, err
	}
	next := ""
	if len(sessions) == oauthwire.MaxNumberedUses {
		body, err := json.Marshal(evidenceSealCursor{Activation: activation, After: sessions[len(sessions)-1]})
		if err != nil {
			return nil, "", false, err
		}
		next = base64.RawURLEncoding.EncodeToString(body)
	}
	return sessions, next, state.CensusComplete && sealed, nil
}

func validateSessionUseOutstanding(broker int64, outstanding []SessionUseOutstanding) error {
	if broker < 0 || len(outstanding) > MaxSessionUseOutstanding {
		return errors.New("invalid broker floor or outstanding-list size")
	}
	var previous int64
	for _, row := range outstanding {
		if row.Number <= previous || !validEvidenceHash(row.SessionSHA256) {
			return errors.New("outstanding own identities require ordered positive numbers and lowercase SHA256 hashes")
		}
		previous = row.Number
	}
	return nil
}

// ObserveSessionUseFloor retains every absent exact identity before any later hub publication.
func ObserveSessionUseFloor(ctx context.Context, tx pgx.Tx, broker int64, outstanding []SessionUseOutstanding) (SessionUseState, error) {
	if err := validateSessionUseOutstanding(broker, outstanding); err != nil {
		return SessionUseState{}, err
	}
	if err := lockSessionUseState(ctx, tx); err != nil {
		return SessionUseState{}, err
	}
	return observeSessionUseFloorIn(ctx, tx, broker, outstanding)
}

func observeSessionUseFloorIn(ctx context.Context, tx pgx.Tx, broker int64, outstanding []SessionUseOutstanding) (SessionUseState, error) {
	state, err := ReadSessionUseState(ctx, tx)
	if err != nil {
		return state, err
	}
	missing := make([]SessionUseOutstanding, 0)
	for _, row := range outstanding {
		var hash *string
		if err := tx.QueryRow(ctx, `select (select session_sha256 from public.session_use_own_records where number=$1)`, row.Number).Scan(&hash); err != nil {
			return state, err
		}
		if hash != nil {
			if *hash != row.SessionSHA256 {
				return state, ErrBrokerUseConflict
			}
			continue
		}
		if err := tx.QueryRow(ctx, `select (select session_sha256 from public.session_use_floor_losses where number=$1)`, row.Number).Scan(&hash); err != nil {
			return state, err
		}
		if hash != nil {
			if *hash != row.SessionSHA256 {
				return state, ErrBrokerUseConflict
			}
			continue
		}
		missing = append(missing, row)
	}
	if len(missing) != 0 || broker > state.Broker && broker > state.ObservedBroker {
		if state.RestoreRevision == math.MaxInt64 {
			return state, errors.New("restore revision is exhausted")
		}
		var at time.Time
		var projects []string
		if err := tx.QueryRow(ctx, `select clock_timestamp(),array(select key from public.projects order by key)`).Scan(&at, &projects); err != nil {
			return state, err
		}
		revision := state.RestoreRevision + 1
		for _, row := range missing {
			if _, err := tx.Exec(ctx, `insert into public.session_use_floor_losses(number,session_sha256,project_keys,restore_revision,observed_at) values($1,$2,$3,$4,$5)`, row.Number, row.SessionSHA256, projects, revision, at); err != nil {
				return state, err
			}
		}
		if _, err := tx.Exec(ctx, `update public.session_use_state set restore_revision=$1,restored_at=$2,takeover_end=null,takeover_activation=null,
			restore_projects=array(select distinct p from unnest(coalesce(restore_projects,'{}')||$3::text[]) p order by p) where singleton`, revision, at, projects); err != nil {
			return state, err
		}
		if err := announceSessionUseEvidence(ctx, tx); err != nil {
			return state, err
		}
	}
	var largest int64
	if len(outstanding) != 0 {
		largest = outstanding[len(outstanding)-1].Number
	}
	if _, err := tx.Exec(ctx, `update public.session_use_state set observed_broker=greatest(observed_broker,$1),own_any=greatest(own_any,$2) where singleton and (observed_broker<$1 or own_any<$2)`, broker, largest); err != nil {
		return state, err
	}
	return ReadSessionUseState(ctx, tx)
}

// ReadSessionUseOutstanding returns every unretained required own row and unresolved exact floor identity.
func ReadSessionUseOutstanding(ctx context.Context, q Queryer) ([]SessionUseOutstanding, error) {
	rows, err := q.Query(ctx, `select number,session_sha256 from (`+outstandingEvidenceSQL+`) pending order by number limit 10001`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]SessionUseOutstanding, 0)
	for rows.Next() {
		var row SessionUseOutstanding
		if err := rows.Scan(&row.Number, &row.SessionSHA256); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	if len(result) > MaxSessionUseOutstanding {
		return nil, ErrSessionUseOutstandingFull
	}
	return result, rows.Err()
}

func sessionUseFloorHeld(ctx context.Context, q Queryer, broker int64, outstanding []SessionUseOutstanding) (bool, error) {
	var held bool
	if err := q.QueryRow(ctx, `select broker>=$1 and not exists(select from public.session_use_floor_losses where resolution is null) from public.session_use_state where singleton`, broker).Scan(&held); err != nil || !held {
		return false, err
	}
	for _, row := range outstanding {
		var exact bool
		if err := q.QueryRow(ctx, `select exists(select from public.session_use_own_records where number=$1 and session_sha256=$2)
			or exists(select from public.session_use_floor_losses where number=$1 and session_sha256=$2 and resolution='closed')`, row.Number, row.SessionSHA256).Scan(&exact); err != nil || !exact {
			return false, err
		}
	}
	return true, nil
}

// SessionUseEvidenceReady is read-only; the caller also needs its own fresh hub observation. Without a configured broker
// no use is numbered there, so only the database's own unresolved losses keep the evidence incomplete.
func SessionUseEvidenceReady(ctx context.Context, q Queryer, broker int64, outstanding []SessionUseOutstanding, brokerConfigured bool) (bool, error) {
	if !brokerConfigured {
		var ready bool
		err := q.QueryRow(ctx, `select not exists(select from public.session_use_floor_losses where resolution is null)`).Scan(&ready)
		return ready, err
	}
	if err := validateSessionUseOutstanding(broker, outstanding); err != nil {
		return false, err
	}
	state, err := ReadSessionUseState(ctx, q)
	if err != nil {
		return false, err
	}
	held, err := sessionUseFloorHeld(ctx, q, max(broker, state.ObservedBroker), outstanding)
	return held && state.TakeoverEnd != nil, err
}

// BeginSessionUseRestore stores one page of the operator's exact input before bounded resumable closure steps. The first
// page of a restore also stores what the database said then: every project and the last seal. Each later page reads both,
// so a project or a seal that comes between two pages does not change what the restore closes.
func BeginSessionUseRestore(ctx context.Context, tx pgx.Tx, restore oauthwire.SessionUseRestore, brokerConfigured bool) error {
	for _, name := range []string{restore.Restore, restore.ID} {
		if name == "" || !validEvidenceText(name) {
			return errors.New("restore page requires the name of its restore and an identity of its own")
		}
	}
	if restore.BrokerNewest < 0 || len(restore.Sessions) > oauthwire.MaxNumberedUses {
		return errors.New("restore page requires a nonnegative broker bound and at most 500 names")
	}
	for _, session := range restore.Sessions {
		if !validEvidenceSession(session) {
			return errors.New("restore names an invalid session")
		}
	}
	if restore.Projects == nil {
		restore.Projects = []string{}
	}
	if err := validateEvidenceProjects(&restore.Projects); err != nil {
		return err
	}
	restore.Sessions = canonicalEvidenceStrings(restore.Sessions)
	restore.Projects = canonicalEvidenceStrings(restore.Projects)
	body, err := json.Marshal(restore)
	if err != nil {
		return err
	}
	var agrees *bool
	if err := tx.QueryRow(ctx, `select (select input=$2::jsonb and broker_required=$3 from public.session_use_restore_jobs where restore_id=$1)`, restore.ID, body, brokerConfigured).Scan(&agrees); err != nil {
		return err
	}
	if agrees != nil {
		if !*agrees {
			return errors.New("restore identity already holds different operator input")
		}
		return nil
	}
	state, err := ReadSessionUseState(ctx, tx)
	if err != nil {
		return err
	}
	if !state.CensusComplete {
		return errors.New("finish the canonical session census before beginning a restore")
	}
	if err := lockSessionUseState(ctx, tx); err != nil {
		return err
	}
	for _, session := range restore.Sessions {
		if err := touchEvidenceSession(ctx, tx, session); err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `insert into public.session_use_restore_jobs(restore_id,restore,input,broker_required,project_keys,every_project,seals_through,through_session)
		select $1,$2,$3,$4,case when cardinality($5::text[])=0 then said.every_project else $5 end,said.every_project,said.seals_through,
			(select coalesce(max(session_id),'') from public.session_use_sessions)
		from (select coalesce((select every_project from public.session_use_restore_jobs where restore=$2 limit 1),array(select key from public.projects order by key)) as every_project,
			coalesce((select seals_through from public.session_use_restore_jobs where restore=$2 limit 1),(select broker from public.session_use_state where singleton)) as seals_through) said
		on conflict do nothing`, restore.ID, restore.Restore, body, brokerConfigured, restore.Projects)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		var same bool
		if err := tx.QueryRow(ctx, `select input=$2::jsonb and broker_required=$3 from public.session_use_restore_jobs where restore_id=$1`, restore.ID, body, brokerConfigured).Scan(&same); err != nil {
			return err
		}
		if !same {
			return errors.New("restore identity already holds different operator input")
		}
	}
	return nil
}

// StepSessionUseRestore closes at most 250 names and waits without allocation when exact retention fills the hub list.
func StepSessionUseRestore(ctx context.Context, tx pgx.Tx, restoreID string) (SessionUseRestoreStep, error) {
	step := SessionUseRestoreStep{Sessions: []string{}}
	var restore oauthwire.SessionUseRestore
	var projects []string
	var after, through string
	var sealsThrough int64
	var brokerConfigured, done bool
	if err := tx.QueryRow(ctx, `select input,project_keys,seals_through,after_session,through_session,broker_required,done from public.session_use_restore_jobs where restore_id=$1 for update`, restoreID).Scan(&restore, &projects, &sealsThrough, &after, &through, &brokerConfigured, &done); err != nil {
		return step, err
	}
	if done {
		step.Done = true
		return step, nil
	}
	rows, err := tx.Query(ctx, `select session_id from public.session_use_sessions where session_id>$1 collate "C" and session_id<=$2 collate "C" order by session_id limit 250`, after, through)
	if err != nil {
		return step, err
	}
	var sessions []string
	for rows.Next() {
		var session string
		if err := rows.Scan(&session); err != nil {
			rows.Close()
			return step, err
		}
		sessions = append(sessions, session)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return step, err
	}
	if err := lockEvidenceSessions(ctx, tx, sessions); err != nil {
		return step, err
	}
	if err := lockSessionUseState(ctx, tx); err != nil {
		return step, err
	}
	if err := enterEvidenceSessions(ctx, tx, sessions); err != nil {
		return step, err
	}
	for _, session := range sessions {
		var sealed bool
		if err := tx.QueryRow(ctx, `select exists(select from public.session_use_broker_records where session_id=$1 and kind='sealed' and number<=$2)`, session, sealsThrough).Scan(&sealed); err != nil {
			return step, err
		}
		if brokerConfigured && !restore.All && !restore.RulesWereOff && restore.RowRulesSince != "" && sealed {
			after = session
			continue
		}
		if _, err := closeEvidenceIdentity(ctx, tx, evidenceSessionSHA256(session), session, projects, brokerConfigured, 0); err != nil {
			if errors.Is(err, ErrSessionUseOutstandingFull) {
				step.WaitingForBroker = true
				break
			}
			return step, err
		}
		if err := rebuildSessionUseEvidence(ctx, tx, session); err != nil {
			return step, err
		}
		step.Sessions = append(step.Sessions, session)
		after = session
	}
	var more bool
	if err := tx.QueryRow(ctx, `select exists(select from public.session_use_sessions where session_id>$1 collate "C" and session_id<=$2 collate "C")`, after, through).Scan(&more); err != nil {
		return step, err
	}
	if !more && brokerConfigured {
		if err := tx.QueryRow(ctx, `select exists(select from public.session_use_closures c where c.session_id is not null and c.session_id<=$1 collate "C" and not c.broker_retained)`, after).Scan(&step.WaitingForBroker); err != nil {
			return step, err
		}
	}
	step.Done = !more && !step.WaitingForBroker
	if _, err := tx.Exec(ctx, `update public.session_use_restore_jobs set after_session=$2,done=$3 where restore_id=$1`, restoreID, after, step.Done); err != nil {
		return step, err
	}
	if len(step.Sessions) != 0 {
		if err := announceSessionUseEvidence(ctx, tx); err != nil {
			return step, err
		}
	}
	return step, nil
}
