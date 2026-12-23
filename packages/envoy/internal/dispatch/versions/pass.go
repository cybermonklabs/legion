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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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

// DB is what the pass runs on: it reads and deletes a mark outside a transaction and writes a
// document inside one. *store.Pool meets it.
type DB interface {
	Querier
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Gate names each live process of a build that reads no delta row, the pass's reason to write
// none: while it names any, Pass writes nothing.
type Gate func(ctx context.Context, q Querier) (lacking []string, err error)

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

// beforeWrite runs after a document's deltas are computed and before its transaction opens, nil
// outside tests.
var beforeWrite func(artifactID string)

// claimFor is how long a claim of an owed mark holds before another process may take the mark:
// the backoff of a document whose work failed.
const claimFor = 5 * time.Minute

// sweepBatch is the most documents one call of the sweep marks owed.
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
//     under the document's room lock (pg_try_advisory_xact_lock(hashtext(id)), the key of
//     docs.lockDocumentRoom), which it skips the document for when another transaction holds it
//     or a version was written since its rows were read. The transaction reads each changed
//     version back through artifact_version_text and checks every member it wrote against its
//     top, and deletes the mark, where its stamp is the one claimed, once the document has no
//     change left. An error rolls back that document alone, whose claim then lapses after
//     claimFor;
//  4. clears the claim of each document it claimed and did not finish.
func Pass(ctx context.Context, db DB, gate Gate, limits PassLimits, logger *slog.Logger) (PassReport, error) {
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
		outcome, err := passDocument(ctx, db, mark, &budget)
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

// passBudget is what a call of Pass has left to spend: changes and bytes of text read.
type passBudget struct {
	rows      int
	textBytes int64
}

func (b passBudget) spent() bool { return b.rows <= 0 || b.textBytes <= 0 }

// ownedMark is a claimed owed mark: its document and the stamp the claim read.
type ownedMark struct {
	artifactID string
	owedAt     time.Time
}

// sweep runs one call of the sweep: in one short transaction under a lock timeout of 100 ms, it
// takes the sweep's row unless another process holds it, and marks owed the next sweepBatch
// documents after its cursor, in id order, or sets finished_at where none is left. It answers the
// documents it marked and whether it finished the sweep. A call that meets the lock timeout, as an
// insert that waits on a writer's uncommitted mark, rolls back and leaves the batch to the next.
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

// sweepError is nil for a lock timeout (SQLSTATE 55P03), which leaves the batch to the next call,
// and err otherwise.
func sweepError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
		return nil
	}
	return fmt.Errorf("run the version pass's sweep: %w", err)
}

// claim claims up to documents owed marks that no live claim holds, oldest stamp first, for
// claimFor, in one short statement that skips each mark another transaction holds.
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

// releaseClaims clears the claim of each of marks whose stamp is still the one claimed, so the
// next call takes it up. It updates only the marks it can lock at once: a mark another
// transaction holds is being stamped again by a save, which clears its claim anyway, so it never
// waits on a save. It runs whatever ctx says, within 5 s, so a process's shutdown leaves no claim
// held.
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

// passRow is a version row as the pass reads it: plan's planRow, the row's id, and the byte
// length of its text.
type passRow struct {
	planRow
	id     string
	length int64
}

// planRowsStatement reads the rows of document $1 for plan, in number order: each row's id,
// number, form (0 whole, 1 delta, 2 file), delta_base, the byte length of its text, and whether
// its text equals the text of the version after it. The equality compares the byte lengths first,
// which read no body, and then the two markdowns where both rows are whole, a whole row's SHA-256
// with a delta row's text_sha256, or two delta rows' text_sha256. A file row, whose text_form is
// null or missing, is no document row, so it equals neither neighbour.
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

// readPlanRows reads the rows of artifactID for plan (planRowsStatement).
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

// documentOutcome is what the pass did to one document: skipped it, or changed rows (repointed
// of them by a repoint) and whether no change is left.
type documentOutcome struct {
	skipped            bool
	changed, repointed int
	done               bool
}

// demotion is a demote change with its delta computed: the row's id, its base, its delta, and
// the SHA-256 and byte length of its text.
type demotion struct {
	change
	id     string
	delta  []byte
	sum    [32]byte
	length int
}

// passDocument applies, within budget, the changes plan answers for mark's document.
func passDocument(ctx context.Context, db DB, mark ownedMark, budget *passBudget) (documentOutcome, error) {
	rows, err := readPlanRows(ctx, db, mark.artifactID)
	if err != nil {
		return documentOutcome{}, err
	}
	changes := plan(planRowsOf(rows))
	if len(changes) == 0 {
		// Even with nothing to change, the mark ends only under the room lock and while the newest
		// version is still the one read: a version that a build whose insert stamps no mark writes
		// under the room can commit after this read.
		newest := 0
		if len(rows) > 0 {
			newest = rows[len(rows)-1].number
		}
		return writeDocument(ctx, db, mark, newest, nil, nil, readBack{}, true)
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
	return writeDocument(ctx, db, mark, rows[len(rows)-1].number, taken, demotions, check, len(taken) == len(changes))
}

// takeChanges takes changes in order while budget allows, at least one, and reads the texts the
// demotions among them need: each demoted version's, and its base's where it is a top, unless the
// text is already read. It spends budget on what it takes.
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

// readBack is what a document's transaction checks once its changes are written: the changed
// versions it reads back through artifact_version_text, each the lowest changed version of its
// walk, so every changed version is on a walk read back, and each member a change repointed or
// demoted, with its top.
type readBack struct {
	starts  []int
	members map[int]int
}

// readBackAfter is the readBack of taken, from the forms rows hold once taken is written.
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

// writeDocument writes taken, whose demotions are demotions, to mark's document in one
// transaction under its room lock, skipping the document where another transaction holds the lock
// or its newest version (0 for none) is no longer newest. It checks what it wrote (checkDocument),
// and deletes the mark where done; taken can be empty, so that a mark with no change also ends
// under the lock.
func writeDocument(ctx context.Context, db DB, mark ownedMark, newest int, taken []change, demotions map[int]demotion, check readBack, done bool) (documentOutcome, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return documentOutcome{}, fmt.Errorf("begin the version pass's write of document %s: %w", mark.artifactID, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var locked bool
	var highest int
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtext($1))`, mark.artifactID).Scan(&locked); err != nil {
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

// checkMembersStatement answers the numbers among $2, members of document $1 whose tops are $3,
// that are not one copy of their top: a delta row whose delta is [[0, L]], or [] where L is 0, that
// names its top in delta_base, with the text_length L and the SHA-256 of its top's text as the
// accessor gives them. It reads each distinct top's SHA-256 and length once.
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

// checkDocument reads back each of check's starts through artifact_version_text, whose walk checks
// the length and SHA-256 of every step up to a whole row, and checks each of its members against
// its top (checkMembersStatement). Either check failing is an error, which rolls the document's
// changes back.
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

// recordLeft counts Left and records it, with its time, in the sweep's row.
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

// CountLeft counts Left and records it where no process has counted it within the hour, and
// answers the count and whether this call counted it: a short statement first stamps the sweep's
// row, so at most one process an hour counts it.
func CountLeft(ctx context.Context, db DB) (left int, counted bool, err error) {
	rows, err := db.Query(ctx, `
		update artifact_version_pass_sweep set left_at = now()
		 where left_at is null or left_at < now() - interval '1 hour'
		returning true`)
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
	left, err = recordLeft(ctx, db)
	return left, err == nil, err
}
