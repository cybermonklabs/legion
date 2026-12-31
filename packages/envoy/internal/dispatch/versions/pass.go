package versions

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/sqlstate"
)

// DemoteStatement turns the whole row $1 (its artifact_versions id) into a delta on version $2:
// it sets the row's markdown null and writes its form row's delta ($3), the SHA-256 ($4) and
// byte length ($5) of its text, keeping the schema version the form row records. A row that is
// no longer whole is left as it is, so a second demotion of a row writes nothing. Each trigger
// of artifact_versions that an update of markdown fires answers a demotion: the search vector
// stays, and no question revision, coverage refresh or document_search row moves.
const DemoteStatement = `
	with demoted as (
		update artifact_versions set markdown = null where id = $1::uuid and markdown is not null returning id
	)
	insert into public.artifact_version_forms as f (version_id, text_form, delta_base, delta, text_sha256, text_length)
	select id, 2, $2, $3::jsonb, $4, $5 from demoted
	on conflict (version_id) do update
	   set text_form = excluded.text_form, delta_base = excluded.delta_base, delta = excluded.delta,
	       text_sha256 = excluded.text_sha256, text_length = excluded.text_length`

// RepointStatement moves the delta_base of every delta member of the run of document $1 from
// version $2, the run's lowest, to $3 − 1 onto $3, the run's top, where it is below $3. It
// writes form rows alone: a member's delta is one copy of its base, whichever version of the
// run it names.
const RepointStatement = `
	update public.artifact_version_forms f set delta_base = $3
	  from artifact_versions v
	 where v.id = f.version_id and v.artifact_id = $1::uuid and v.number between $2 and $3 - 1
	   and f.text_form = 2 and f.delta_base < $3`

// DB is what the pass runs on. *store.Pool meets it.
type DB interface {
	Querier
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Gate names each live process of a build that reads no delta row. Pass reads it once, at the
// start of each call, and writes nothing in a call where it names any.
type Gate func(ctx context.Context, q Querier) (lacking []string, err error)

// LockWait runs sql in tx, a statement whose only work is to take a lock, and waits for the lock past
// the default statement_timeout of the server's role. store.ExecLockWait meets it: package store
// imports this one, so Pass takes the wait from its caller.
type LockWait func(ctx context.Context, tx pgx.Tx, sql string, args ...any) error

// RoomTry tries the room lock of document artifactID for tx's transaction without waiting, and
// answers whether it was granted; the lock ends with tx. docs.TryLockDocumentRoom is the one
// that a deployment passes.
type RoomTry func(ctx context.Context, tx pgx.Tx, artifactID string) (bool, error)

// PassLimits bound one call of Pass: the documents it claims, the changes it writes (a repoint
// counts as one), and the bytes of version text it reads to compute deltas. A document gets at
// least one change of a call that reaches it.
type PassLimits struct {
	Documents, Rows int
	TextBytes       int64
}

// DefaultPassLimits are a call's limits in a deployment.
var DefaultPassLimits = PassLimits{Documents: 16, Rows: 64, TextBytes: 32 << 20}

// SweepFinish is what the call whose sweep finished reports: the documents the sweep marked owed,
// and the rows the pass still owes once that call's writes committed (Left).
type SweepFinish struct {
	Marked int64
	Left   int
}

// PassReport is what one call of Pass did. Changed counts the rows it changed, each demoted row
// and each member a repoint moved, and Repointed the members among them. Skipped counts the
// documents whose room another transaction held or that a save reached after their rows were
// read, and Failed those whose work an error rolled back, named in FailedArtifacts. OwedLeft
// counts the owed marks left, and ClaimableLeft those no live claim holds. SweepMarked counts the
// documents this call's sweep marked owed, and FinishedSweep is set on the one call whose sweep
// finished. Waiting names the live processes the gate named, for which the call wrote nothing.
type PassReport struct {
	Documents, Changed, Repointed, Skipped, Failed, OwedLeft, ClaimableLeft, SweepMarked int
	FinishedSweep                                                                        *SweepFinish
	FailedArtifacts, Waiting                                                             []string
}

var beforeWrite func(artifactID string)

const touchIssueSlotStatement = `
	select public.search_upkeep_touch_issues(array(
		select issue_key from public.artifacts where id = $1::uuid and issue_key is not null))`

const claimFor = 5 * time.Minute

const sweepBatch = 500

// Pass turns each older version of the documents it claims into a delta, under the storage rule
// (plan), and repacks the stored versions. A call:
//
//  1. reads gate, and writes nothing while it names a process;
//  2. runs one call of the sweep, which marks each stored document owed once, while the sweep
//     has not finished;
//  3. claims up to limits.Documents owed marks, oldest first, and for each claimed document,
//     while limits.Rows and limits.TextBytes are not spent, reads its rows, computes the deltas
//     of the changes plan answers outside any transaction, and writes them in one transaction
//     under the document's room lock, which tryRoom tries in that transaction, and which it skips
//     the document for when another transaction holds it or a version was written since its rows
//     were read. The transaction reads each changed version back through artifact_version_text
//     and checks every member it wrote against its top, and deletes the mark, where its stamp is
//     the one claimed, once the document has no change left. An error rolls back that document
//     alone, whose claim then lapses after claimFor. A write that demotes a version takes the
//     search upkeep's slot of the document's issue first (search_upkeep_touch_issues), which each
//     demotion's trigger holds: it waits for the slot with no room lock held, and it never waits
//     for the room lock, so it can stand in no cycle of the two with a write that takes the slot
//     first and then the room;
//  4. clears the claim of each document it claimed and did not finish.
func Pass(ctx context.Context, db DB, gate Gate, wait LockWait, tryRoom RoomTry, limits PassLimits, logger *slog.Logger) (PassReport, error) {
	var report PassReport
	lacking, err := gate(ctx, db)
	if err != nil {
		return report, fmt.Errorf("read the live processes that read no delta row: %w", err)
	}
	if len(lacking) > 0 {
		report.Waiting = lacking
		return report, nil
	}

	marked, finished, err := sweep(ctx, db)
	if err != nil {
		return report, err
	}
	report.SweepMarked = marked

	claims, err := claim(ctx, db, limits.Documents)
	if err != nil {
		return report, err
	}
	budget := passBudget{rows: limits.Rows, textBytes: limits.TextBytes}
	var unfinished []ownedMark
	for _, mark := range claims {
		if ctx.Err() != nil || budget.spent() {
			unfinished = append(unfinished, mark)
			continue
		}
		report.Documents++
		outcome, err := passDocument(ctx, db, wait, tryRoom, mark, &budget)
		switch {
		case err != nil:
			report.Failed++
			report.FailedArtifacts = append(report.FailedArtifacts, mark.artifactID)
			logger.ErrorContext(ctx, "dispatch: version pass could not repack a document", "artifact", mark.artifactID, "err", err)
		case outcome.skipped:
			report.Skipped++
			unfinished = append(unfinished, mark)
		default:
			report.Changed += outcome.changed
			report.Repointed += outcome.repointed
			if !outcome.done {
				unfinished = append(unfinished, mark)
			}
		}
	}
	if err := releaseClaims(ctx, db, unfinished); err != nil {
		return report, err
	}
	if err := db.QueryRow(ctx, `
		select count(*), count(*) filter (where claimed_until is null or claimed_until < now())
		  from artifact_version_pass_owed`).Scan(&report.OwedLeft, &report.ClaimableLeft); err != nil {
		return report, fmt.Errorf("count the documents the version pass owes: %w", err)
	}
	if finished {
		var total int64
		if err := db.QueryRow(ctx, `select marked from artifact_version_pass_sweep`).Scan(&total); err != nil {
			return report, fmt.Errorf("read what the version pass's sweep marked: %w", err)
		}
		left, err := recordLeft(ctx, db)
		if err != nil {
			return report, err
		}
		report.FinishedSweep = &SweepFinish{Marked: total, Left: left}
	}
	return report, nil
}

// SweepFinished reports whether the version pass has marked every stored document owed.
func SweepFinished(ctx context.Context, q Querier) (bool, error) {
	var finished bool
	if err := q.QueryRow(ctx, `select finished_at is not null from artifact_version_pass_sweep`).Scan(&finished); err != nil {
		return false, fmt.Errorf("read whether the version pass's sweep has finished: %w", err)
	}
	return finished, nil
}

type passBudget struct {
	rows      int
	textBytes int64
}

func (b passBudget) spent() bool { return b.rows <= 0 || b.textBytes <= 0 }

type ownedMark struct {
	artifactID string
	owedAt     time.Time
}

func sweep(ctx context.Context, db DB) (marked int, finished bool, err error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin the version pass's sweep: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local lock_timeout = '100ms'`); err != nil {
		return 0, false, fmt.Errorf("bound the version pass's sweep: %w", err)
	}
	var after *string
	var done bool
	err = tx.QueryRow(ctx, `
		select after_artifact::text, finished_at is not null
		  from artifact_version_pass_sweep for update skip locked`).Scan(&after, &done)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, sweepError(err)
	}
	if done {
		return 0, false, nil
	}
	var last *string
	err = tx.QueryRow(ctx, `
		with batch as (
			select id from artifacts
			 where kind = 'doc' and ($1::uuid is null or id > $1::uuid)
			 order by id
			 limit $2
		), owed as (
			insert into artifact_version_pass_owed (artifact_id, owed_at, claimed_until)
			select id, clock_timestamp(), null from batch
			on conflict (artifact_id) do nothing
		)
		select count(*), (select id::text from batch order by id desc limit 1) from batch`,
		after, sweepBatch).Scan(&marked, &last)
	if err != nil {
		return 0, false, sweepError(err)
	}
	if marked == 0 {
		_, err = tx.Exec(ctx, `update artifact_version_pass_sweep set finished_at = now()`)
	} else {
		_, err = tx.Exec(ctx, `update artifact_version_pass_sweep set after_artifact = $1::uuid, marked = marked + $2`, last, marked)
	}
	if err != nil {
		return 0, false, sweepError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, sweepError(err)
	}
	return marked, marked == 0, nil
}

func sweepError(err error) error {
	if sqlstate.Read(err).Is(pgerrcode.LockNotAvailable) {
		return nil
	}
	return fmt.Errorf("run the version pass's sweep: %w", err)
}

func claim(ctx context.Context, db DB, documents int) ([]ownedMark, error) {
	rows, err := db.Query(ctx, `
		with claimable as (
			select artifact_id from artifact_version_pass_owed
			 where claimed_until is null or claimed_until < now()
			 order by owed_at
			 limit $1
			 for update skip locked
		)
		update artifact_version_pass_owed o set claimed_until = now() + make_interval(secs => $2)
		  from claimable c where o.artifact_id = c.artifact_id
		returning o.artifact_id::text, o.owed_at`, documents, claimFor.Seconds())
	if err != nil {
		return nil, fmt.Errorf("claim the documents the version pass owes: %w", err)
	}
	claims, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ownedMark, error) {
		var mark ownedMark
		err := row.Scan(&mark.artifactID, &mark.owedAt)
		return mark, err
	})
	if err != nil {
		return nil, fmt.Errorf("claim the documents the version pass owes: %w", err)
	}
	slices.SortFunc(claims, func(a, b ownedMark) int { return a.owedAt.Compare(b.owedAt) })
	return claims, nil
}

func releaseClaims(ctx context.Context, db DB, marks []ownedMark) error {
	if len(marks) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	ids := make([]string, len(marks))
	stamps := make([]time.Time, len(marks))
	for i, mark := range marks {
		ids[i], stamps[i] = mark.artifactID, mark.owedAt
	}
	if _, err := db.Exec(ctx, `
		update artifact_version_pass_owed set claimed_until = null
		 where (artifact_id, owed_at) in (
			select artifact_id, owed_at from artifact_version_pass_owed
			 where (artifact_id, owed_at) in (select * from unnest($1::uuid[], $2::timestamptz[]))
			 for update skip locked)`, ids, stamps); err != nil {
		return fmt.Errorf("release the version pass's unfinished claims: %w", err)
	}
	return nil
}

type passRow struct {
	planRow
	id     string
	length int64
}

const planRowsStatement = `
	select v.id::text, v.number,
	       case when v.markdown is not null then 0 when f.text_form = 2 then 1 else 2 end,
	       coalesce(f.delta_base, 0),
	       coalesce(octet_length(v.markdown), f.text_length, 0),
	       case
	         when lead(v.number) over w is distinct from v.number + 1 then false
	         when not (v.markdown is not null or f.text_form is not distinct from 2) then false
	         when not lead(v.markdown is not null or f.text_form is not distinct from 2) over w then false
	         when coalesce(octet_length(v.markdown), f.text_length)
	                is distinct from lead(coalesce(octet_length(v.markdown), f.text_length)) over w then false
	         when v.markdown is not null and lead(v.markdown is not null) over w
	           then v.markdown = lead(v.markdown) over w
	         when v.markdown is not null
	           then sha256(convert_to(v.markdown, 'UTF8')) = lead(f.text_sha256) over w
	         when lead(v.markdown is not null) over w
	           then f.text_sha256 = sha256(convert_to(lead(v.markdown) over w, 'UTF8'))
	         else f.text_sha256 = lead(f.text_sha256) over w
	       end
	  from artifact_versions v
	  left join public.artifact_version_forms f on f.version_id = v.id
	 where v.artifact_id = $1::uuid
	window w as (order by v.number)
	 order by v.number`

func readPlanRows(ctx context.Context, q Querier, artifactID string) ([]passRow, error) {
	rows, err := q.Query(ctx, planRowsStatement, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the version rows of document %s: %w", artifactID, err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (passRow, error) {
		var r passRow
		var form int
		err := row.Scan(&r.id, &r.number, &form, &r.base, &r.length, &r.equalsNext)
		r.form = rowForm(form)
		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the version rows of document %s: %w", artifactID, wrapReadError(err))
	}
	return read, nil
}

func planRowsOf(rows []passRow) []planRow {
	out := make([]planRow, len(rows))
	for i, row := range rows {
		out[i] = row.planRow
	}
	return out
}

type documentOutcome struct {
	skipped            bool
	changed, repointed int
	done               bool
}

type demotion struct {
	change
	id     string
	delta  []byte
	sum    [32]byte
	length int
}

func passDocument(ctx context.Context, db DB, wait LockWait, tryRoom RoomTry, mark ownedMark, budget *passBudget) (documentOutcome, error) {
	rows, err := readPlanRows(ctx, db, mark.artifactID)
	if err != nil {
		return documentOutcome{}, err
	}
	changes := plan(planRowsOf(rows))
	if len(changes) == 0 {
		newest := 0
		if len(rows) > 0 {
			newest = rows[len(rows)-1].number
		}
		return writeDocument(ctx, db, wait, tryRoom, mark, newest, nil, nil, readBack{}, true)
	}
	byNumber := make(map[int]passRow, len(rows))
	for _, row := range rows {
		byNumber[row.number] = row
	}

	taken, texts, err := takeChanges(ctx, db, mark.artifactID, changes, byNumber, budget)
	if err != nil {
		return documentOutcome{}, err
	}
	demotions := map[int]demotion{}
	for _, c := range taken {
		if c.kind != demote {
			continue
		}
		text := texts[c.number]
		d := demotion{change: c, id: byNumber[c.number].id, sum: sha256.Sum256([]byte(text)), length: len(text)}
		if byNumber[c.number].equalsNext {
			d.delta = Encode(text, text)
		} else {
			d.delta = Encode(texts[c.base], text)
		}
		demotions[c.number] = d
	}
	check := readBackAfter(rows, taken)
	if beforeWrite != nil {
		beforeWrite(mark.artifactID)
	}
	return writeDocument(ctx, db, wait, tryRoom, mark, rows[len(rows)-1].number, taken, demotions, check, len(taken) == len(changes))
}

func takeChanges(ctx context.Context, q Querier, artifactID string, changes []change, rows map[int]passRow, budget *passBudget) ([]change, map[int]string, error) {
	var taken []change
	needed := map[int]bool{}
	for _, c := range changes {
		var cost int64
		var numbers []int
		if c.kind == demote {
			numbers = append(numbers, c.number)
			if !rows[c.number].equalsNext {
				numbers = append(numbers, c.base)
			}
		}
		for _, number := range numbers {
			if !needed[number] {
				cost += rows[number].length
			}
		}
		if len(taken) > 0 && (budget.rows < 1 || cost > budget.textBytes) {
			break
		}
		taken = append(taken, c)
		budget.rows--
		budget.textBytes -= cost
		for _, number := range numbers {
			needed[number] = true
		}
	}
	if len(needed) == 0 {
		return taken, nil, nil
	}
	read, err := Texts(ctx, q, artifactID, slices.Sorted(maps.Keys(needed)))
	if err != nil {
		return nil, nil, fmt.Errorf("read the texts of document %s to compute its deltas: %w", artifactID, err)
	}
	texts := make(map[int]string, len(read))
	for number := range needed {
		stored, ok := read[number]
		if !ok || stored.File {
			return nil, nil, fmt.Errorf("document %s has no text of version %d", artifactID, number)
		}
		texts[number] = stored.Text
	}
	return taken, texts, nil
}

type readBack struct {
	starts  []int
	members map[int]int
}

func readBackAfter(rows []passRow, taken []change) readBack {
	forms := make(map[int]planRow, len(rows))
	for _, row := range rows {
		forms[row.number] = row.planRow
	}
	changed := map[int]bool{}
	members := map[int]int{}
	for _, c := range taken {
		switch c.kind {
		case repoint:
			for number := c.number; number < c.base; number++ {
				if row := forms[number]; row.form == formDelta && row.base < c.base {
					row.base = c.base
					forms[number] = row
					changed[number] = true
					members[number] = c.base
				}
			}
		case demote:
			row := forms[c.number]
			row.form, row.base = formDelta, c.base
			forms[c.number] = row
			changed[c.number] = true
			if row.equalsNext {
				members[c.number] = c.base
			}
		}
	}
	covered := map[int]bool{}
	var starts []int
	for _, number := range slices.Sorted(maps.Keys(changed)) {
		if covered[number] {
			continue
		}
		starts = append(starts, number)
		for walk := number; !covered[walk]; {
			covered[walk] = true
			row, ok := forms[walk]
			if !ok || row.form != formDelta || row.base <= walk {
				break
			}
			walk = row.base
		}
	}
	return readBack{starts: starts, members: members}
}

func takeIssueSlot(ctx context.Context, tx pgx.Tx, wait LockWait, artifactID string) error {
	return wait(ctx, tx, touchIssueSlotStatement, artifactID)
}

func writeDocument(ctx context.Context, db DB, wait LockWait, tryRoom RoomTry, mark ownedMark, newest int, taken []change, demotions map[int]demotion, check readBack, done bool) (documentOutcome, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return documentOutcome{}, fmt.Errorf("begin the version pass's write of document %s: %w", mark.artifactID, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if len(demotions) > 0 {
		if err := takeIssueSlot(ctx, tx, wait, mark.artifactID); err != nil {
			return documentOutcome{}, fmt.Errorf("take the search upkeep's slot of document %s: %w", mark.artifactID, err)
		}
	}
	var highest int
	locked, err := tryRoom(ctx, tx, mark.artifactID)
	if err != nil {
		return documentOutcome{}, fmt.Errorf("lock the room of document %s: %w", mark.artifactID, err)
	}
	if !locked {
		return documentOutcome{skipped: true}, nil
	}
	if err := tx.QueryRow(ctx, `select coalesce(max(number), 0) from artifact_versions where artifact_id = $1::uuid`, mark.artifactID).Scan(&highest); err != nil {
		return documentOutcome{}, fmt.Errorf("read the newest version of document %s: %w", mark.artifactID, err)
	}
	if highest != newest {
		return documentOutcome{skipped: true}, nil
	}

	var outcome documentOutcome
	for _, c := range taken {
		switch c.kind {
		case repoint:
			tag, err := tx.Exec(ctx, RepointStatement, mark.artifactID, c.number, c.base)
			if err != nil {
				return documentOutcome{}, fmt.Errorf("repoint the run %d to %d of document %s: %w", c.number, c.base, mark.artifactID, err)
			}
			outcome.changed += int(tag.RowsAffected())
			outcome.repointed += int(tag.RowsAffected())
		case demote:
			d := demotions[c.number]
			tag, err := tx.Exec(ctx, DemoteStatement, d.id, d.base, string(d.delta), d.sum[:], d.length)
			if err != nil {
				return documentOutcome{}, fmt.Errorf("demote version %d of document %s: %w", c.number, mark.artifactID, err)
			}
			outcome.changed += int(tag.RowsAffected())
		}
	}
	if err := checkDocument(ctx, tx, mark.artifactID, check); err != nil {
		return documentOutcome{}, err
	}
	if done {
		if _, err := tx.Exec(ctx, `delete from artifact_version_pass_owed where artifact_id = $1::uuid and owed_at = $2`,
			mark.artifactID, mark.owedAt); err != nil {
			return documentOutcome{}, fmt.Errorf("delete the version pass's mark of document %s: %w", mark.artifactID, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return documentOutcome{}, fmt.Errorf("commit the version pass's write of document %s: %w", mark.artifactID, err)
	}
	outcome.done = done
	return outcome, nil
}

const checkMembersStatement = `
	with expected as (
		select * from unnest($2::integer[], $3::integer[]) as e(number, top)
	), checked as (
		select e.number, e.top, v.markdown is null as delta_row, f.text_form, f.delta, f.delta_base,
		       f.text_length, f.text_sha256
		  from expected e
		  left join artifact_versions v on v.artifact_id = $1::uuid and v.number = e.number
		  left join public.artifact_version_forms f on f.version_id = v.id
	), tops as (
		select t.number, artifact_version_text_sha256($1::uuid, t.number) as sha,
		       coalesce(octet_length(t.markdown), tf.text_length) as length
		  from artifact_versions t
		  left join public.artifact_version_forms tf on tf.version_id = t.id
		 where t.artifact_id = $1::uuid and t.number in (select distinct e.top from expected e)
	)
	select coalesce(array_agg(c.number order by c.number), '{}')
	  from checked c left join tops t on t.number = c.top
	 where not coalesce(
	         c.delta_row and c.text_form = 2 and c.delta_base = c.top and c.text_length = t.length
	         and encode(c.text_sha256, 'hex') = t.sha
	         and c.delta = case when c.text_length = 0 then '[]'::jsonb
	                            else jsonb_build_array(jsonb_build_array(0, c.text_length)) end,
	         false)`

func checkDocument(ctx context.Context, tx pgx.Tx, artifactID string, check readBack) error {
	for _, number := range check.starts {
		var length *int
		if err := tx.QueryRow(ctx, `select octet_length(artifact_version_text($1::uuid, $2))`, artifactID, number).Scan(&length); err != nil {
			return fmt.Errorf("read back version %d of document %s: %w", number, artifactID, wrapReadError(err))
		}
		if length == nil {
			return fmt.Errorf("read back version %d of document %s: it reads no text", number, artifactID)
		}
	}
	if len(check.members) == 0 {
		return nil
	}
	numbers := slices.Sorted(maps.Keys(check.members))
	tops := make([]int, len(numbers))
	for i, number := range numbers {
		tops[i] = check.members[number]
	}
	var bad []int
	if err := tx.QueryRow(ctx, checkMembersStatement, artifactID, numbers, tops).Scan(&bad); err != nil {
		return fmt.Errorf("check the members of document %s: %w", artifactID, wrapReadError(err))
	}
	if len(bad) > 0 {
		return fmt.Errorf("check the members of document %s: versions %v are not one copy of their top", artifactID, bad)
	}
	return nil
}

// Left counts the rows plan would still change, each version it would demote and each member a
// repoint would move, over every document that holds a whole version below its newest.
func Left(ctx context.Context, q Querier) (int, error) {
	rows, err := q.Query(ctx, `
		select distinct v.artifact_id::text from artifact_versions v
		 where v.markdown is not null
		   and exists (select from artifact_versions n where n.artifact_id = v.artifact_id and n.number > v.number)`)
	if err != nil {
		return 0, fmt.Errorf("read the documents the version pass may owe: %w", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("read the documents the version pass may owe: %w", err)
	}
	left := 0
	for _, artifactID := range documents {
		read, err := readPlanRows(ctx, q, artifactID)
		if err != nil {
			return 0, err
		}
		for _, c := range plan(planRowsOf(read)) {
			if c.kind == repoint {
				left += c.moves
			} else {
				left++
			}
		}
	}
	return left, nil
}

func recordLeft(ctx context.Context, db DB) (int, error) {
	left, err := Left(ctx, db)
	if err != nil {
		return 0, err
	}
	if _, err := db.Exec(ctx, `update artifact_version_pass_sweep set left_rows = $1, left_at = now()`, left); err != nil {
		return 0, fmt.Errorf("record the rows the version pass owes: %w", err)
	}
	return left, nil
}

// CountLeft counts the rows the version pass still owes and records that count where no process has
// counted it within the hour, answering the count and whether this call counted it: a short
// statement first stamps the sweep's row, so at most one process an hour counts it. Before the
// sweep finishes it counts through Left over every document; once the sweep has finished it counts
// only documents in artifact_version_pass_owed.
func CountLeft(ctx context.Context, db DB) (left int, counted bool, err error) {
	rows, err := db.Query(ctx, `
		update artifact_version_pass_sweep set left_at = now()
		 where left_at is null or left_at < now() - interval '1 hour'
		returning finished_at is not null`)
	if err != nil {
		return 0, false, fmt.Errorf("take the hourly count of the rows the version pass owes: %w", err)
	}
	took, err := pgx.CollectRows(rows, pgx.RowTo[bool])
	if err != nil {
		return 0, false, fmt.Errorf("take the hourly count of the rows the version pass owes: %w", err)
	}
	if len(took) == 0 {
		return 0, false, nil
	}
	if !took[0] {
		left, err = recordLeft(ctx, db)
		return left, err == nil, err
	}
	left, err = countOwedLeft(ctx, db)
	if err != nil {
		return 0, false, err
	}
	if _, err := db.Exec(ctx, `update artifact_version_pass_sweep set left_rows = $1, left_at = now()`, left); err != nil {
		return 0, false, fmt.Errorf("record the rows the version pass owes: %w", err)
	}
	return left, true, nil
}

func countOwedLeft(ctx context.Context, q Querier) (int, error) {
	rows, err := q.Query(ctx, `select artifact_id::text from artifact_version_pass_owed`)
	if err != nil {
		return 0, fmt.Errorf("read the owed documents the version pass may count: %w", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("read the owed documents the version pass may count: %w", err)
	}
	left := 0
	for _, artifactID := range documents {
		read, err := readPlanRows(ctx, q, artifactID)
		if err != nil {
			return 0, err
		}
		for _, c := range plan(planRowsOf(read)) {
			if c.kind == repoint {
				left += c.moves
			} else {
				left++
			}
		}
	}
	return left, nil
}
