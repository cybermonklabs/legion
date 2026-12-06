package evals

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
)

// The read of the stored figures (figures.go): the eval list's read of an offered range answers
// each eval from its stored rows, by lookup, where the day rows' read (DayWindowIn) would fold every
// row of the window and the compare range again. Measured on the farm's slowest node, the first
// paint of 84 days with a compare range took 95.6 ms of database time over the day rows, 12.2 ms
// over the stored rows, with the answers equal byte for byte.

// FiguresOffered reports whether the stored figures can answer a read of window and compare (nil
// for none) of repos: window and compare each whole UTC days of one of FigureLengths, and at most
// one repository named, whose cut a stored row folds (none: the project's own rows). A read of
// another length, or of two or more repositories, whose fold merges several cuts' rows that no
// stored row holds, folds the day rows.
func FiguresOffered(repos []string, window Range, compare *Range) bool {
	if len(repos) > 1 || !figureRange(window) {
		return false
	}
	return compare == nil || figureRange(*compare)
}

// figureRange reports whether r is whole UTC days of one of FigureLengths.
func figureRange(r Range) bool {
	if !r.From.Equal(measures.Midnight(r.From)) || !r.To.Equal(measures.Midnight(r.To)) {
		return false
	}
	return slices.Contains(FigureLengths, rangeDays(r))
}

// rangeDays is how many whole days r spans.
func rangeDays(r Range) int {
	return int(r.To.Sub(r.From) / (24 * time.Hour))
}

// storedRange is a stored range row as the read reads it: its fold key, its figures and the oldest
// updated_at of the rows it folds.
type storedRange struct {
	key     int64
	figures []byte
	oldest  time.Time
}

// storedDay is a stored day row as the read reads it: its day, its fold key and its figures.
type storedDay struct {
	day     time.Time
	key     int64
	figures []byte
}

// StoredFigures is what a read of the stored figures read for one window, compare range and cut
// (ReadStoredFiguresIn): the evals the stored figures of the cut serve over both ranges, each
// eval's stored row of the window and of the compare range, and each eval's stored day rows of the
// window.
type StoredFigures struct {
	served          map[string]bool
	window, compare map[string]storedRange
	days            map[string][]storedDay
	// painted holds each served eval the read reads as a first paint of its cut
	// (builtCut.firstPaintRead), which the stored rows answer whatever fold key folded them
	// (SeriesValues, storedListing).
	painted map[string]bool
}

// ReadStoredFiguresIn reads in q the stored figures a read of window and compare (nil for none) of
// repos folds for entries, evals of projects, where the rows are recorded under deployRepo (""
// where none is set; DeployRepoIn): of an eval keyed by the deploy repository the fold of that
// repository's rows, and of every other the fold of the rows of none (DeployRepoOf). Its cut is the
// one repository repos names, or the projects' own rows ("") where it names none (figures.go's
// cuts): the read is FiguresOffered's to make, which offers none of two or more. It reads, one
// after the other: how far each project's figures are built, which of its evals a stale mark of
// the cut names, what the mark's generation has folded again of them, the end day the cut answers
// through (builtCut.answers) and which stagings the mark lays over the stored rows
// (figuresThrough), answering at once where no eval is left whose cut answers through the end of
// both ranges and which the stored rows of the cut this read reads answer (builtCut.serves); then
// of those evals alone, which it serves, the staged rows of each staging a mark lays over them
// (readStagedPaints), the range rows of the window and of the compare range, the `union all` of
// two ranges of eval_range_figures' primary key, and the day rows of the window of those with a
// headline series, one range of eval_day_figures' primary key for each project. Every other eval
// the caller folds from the day rows: those of a project not built yet, those of a cut that
// answers through an end day before the read's (an owed cut, below), and those whose rows in the
// cut a stale mark names, where the read is no first paint of the cut (an older window and compare
// range), until the refold, newest end day first, has come down past them.
//
// No first paint folds day rows, but in the one case left, below. A default move and a settings
// rewrite fold the first paint of each cut they mark in the transaction that publishes them, stage
// it and point the cut's mark at the staging (painted, precommit.go): the staged rows of the same
// keys lie over the stored rows (commitStaging) until the refresher writes them into the stored
// figures (mergeStagedPaints). A batched flip's first transaction marks every cut whose figures its
// rebuild staged, naming the rebuild (staged_rebuild): of a cut whose mark lays them (flipLaid),
// the rebuild's staged rows lie over the stored rows where the batch that applies them would write
// them now (flipStaging), under the commit's staging. So from that transaction's commit a first
// paint of the cut reads the figures the flip moves to, though its batches have yet to write them.
// Every other mark leaves a first paint of its cut on the stored figures as they stand, the state
// before the write that marked it, until the refresher's first-paint batch of the mark commits
// (FoldFirstPaint), which logs a change of the cut so its open views read it again
// (delivery.EvalDaysWrittenByFirstPaint): a large readings write's mark that names another eval
// too, a register write's that names another logged eval too, a moved-key mark from markMovedKeys,
// a rename's mark, and the mark of the walked figures a person's write left unfolded (markWalked).
// A cut whose mark owes its first paint answers through the end
// day the mark holds it was last whole through (held_through, builtCut.answers), whatever walk of a
// new UTC day moved the figures' through on since: that walk folds the new last end day of every
// cut, a marked one among them, beside the rows of the cut's first paint from before it. On UTC day
// N the live view's window ends on N+1, whose ranges the walk of day N-1 wrote (FigureLead); the
// walk of day N moves the figures on to N+2, and the cut answers N+1, so every live read of it
// reads the stored figures from before that walk, with the stagings its mark lays over them, and
// folds no day row, until the first-paint batch of the new end day commits. Only a window ending
// on N+2 folds the day rows, and no live view reads one until the next UTC midnight. That is the
// one case left: a first paint of the built end day that reads past the end day its cut answers
// through, which a mark owed until that midnight meets, folds the day rows, and the read logs it
// at WARN (logPastHeld), once for each such cut it reads. An older window or compare range, whose
// day rows the evals a mark names fold by design, logs nothing. A read in one snapshot
// (BeginSnapshot), as the eval list reads, sees the day rows, marks, staged rows and figures from
// the same state. On the pool each statement reads the rows that stand when it runs.
func ReadStoredFiguresIn(ctx context.Context, q delivery.Querier, projects []string, entries []Entry, deployRepo string, repos []string, window Range, compare *Range) (StoredFigures, error) {
	repo := ""
	if len(repos) == 1 {
		repo = repos[0]
	}
	built, err := figuresThrough(ctx, q, projects, repo)
	if err != nil {
		return StoredFigures{}, err
	}
	read := StoredFigures{served: map[string]bool{}, window: map[string]storedRange{}, compare: map[string]storedRange{}, days: map[string][]storedDay{},
		painted: map[string]bool{}}
	var served []Entry
	var servedProjects, evalIDs, headlined []string
	var checked map[string]bool
	for _, entry := range entries {
		definition := entry.Definition
		cut, held := built[definition.ProjectKey]
		if !held {
			continue
		}
		if cut.answers.Before(window.To) || compare != nil && cut.answers.Before(compare.To) {
			if !checked[definition.ProjectKey] {
				if checked == nil {
					checked = map[string]bool{}
				}
				checked[definition.ProjectKey] = true
				if cut.firstPaintPastHeld(window, compare) {
					logPastHeld(definition.ProjectKey, repo, cut)
				}
			}
			continue
		}
		if !cut.serves(definition.EvalID, window, compare) {
			continue
		}
		read.served[definition.EvalID] = true
		read.painted[definition.EvalID] = cut.firstPaintRead(window, compare)
		served, evalIDs = append(served, entry), append(evalIDs, definition.EvalID)
		if !slices.Contains(servedProjects, definition.ProjectKey) {
			servedProjects = append(servedProjects, definition.ProjectKey)
		}
		if _, headline := listedAndHeadline(entry); len(headline) > 0 {
			headlined = append(headlined, definition.EvalID)
		}
	}
	if len(served) == 0 {
		return read, nil
	}
	keyed := keyedEvals(served)
	flip, err := readStagedPaints(ctx, q, flipStaging, built, servedProjects, repo, evalIDs, headlined, keyed, deployRepo, window, compare)
	if err != nil {
		return StoredFigures{}, err
	}
	staged, err := readStagedPaints(ctx, q, commitStaging, built, servedProjects, repo, evalIDs, headlined, keyed, deployRepo, window, compare)
	if err != nil {
		return StoredFigures{}, err
	}
	ranged := `select days, end_day, eval_id, fold_key, figures, oldest_updated_at from eval_range_figures
		where project_key = any($1::text[]) and repo = $2 and eval_id = any($3::text[]) and days = $%d and end_day = $%d::date
			and ` + deployRepoCase("deploy_repo", "$4", "$5")
	query := fmt.Sprintf(ranged, 6, 7)
	args := []any{servedProjects, repo, evalIDs, keyed, deployRepo, rangeDays(window), window.To}
	if compare != nil {
		query += "\n\t\tunion all\n\t\t" + fmt.Sprintf(ranged, 8, 9)
		args = append(args, rangeDays(*compare), compare.To)
	}
	ranges, err := q.Query(ctx, query, args...)
	if err != nil {
		return StoredFigures{}, fmt.Errorf("read the stored range figures of %v: %w", servedProjects, err)
	}
	defer ranges.Close()
	for ranges.Next() {
		var days int32
		var end time.Time
		var evalID string
		var row storedRange
		if err := ranges.Scan(&days, &end, &evalID, &row.key, &row.figures, &row.oldest); err != nil {
			return StoredFigures{}, fmt.Errorf("read the stored range figures of %v: %w", servedProjects, err)
		}
		end, row.oldest = end.UTC(), row.oldest.UTC()
		if int(days) == rangeDays(window) && end.Equal(window.To) {
			read.window[evalID] = row
		}
		if compare != nil && int(days) == rangeDays(*compare) && end.Equal(compare.To) {
			read.compare[evalID] = row
		}
	}
	if err := ranges.Err(); err != nil {
		return StoredFigures{}, fmt.Errorf("read the stored range figures of %v: %w", servedProjects, err)
	}
	flip.overRanges(&read)
	staged.overRanges(&read)
	if len(headlined) == 0 {
		return read, nil
	}
	days, err := q.Query(ctx, `
		select eval_id, day, fold_key, figures from eval_day_figures
		where project_key = any($1::text[]) and repo = $2 and day >= $3::date and day < $4::date and eval_id = any($5::text[])
			and `+deployRepoCase("deploy_repo", "$6", "$7")+`
	`, servedProjects, repo, window.From, window.To, headlined, keyed, deployRepo)
	if err != nil {
		return StoredFigures{}, fmt.Errorf("read the stored day figures of %v: %w", servedProjects, err)
	}
	defer days.Close()
	for days.Next() {
		var evalID string
		var row storedDay
		if err := days.Scan(&evalID, &row.day, &row.key, &row.figures); err != nil {
			return StoredFigures{}, fmt.Errorf("read the stored day figures of %v: %w", servedProjects, err)
		}
		row.day = row.day.UTC()
		read.days[evalID] = append(read.days[evalID], row)
	}
	if err := days.Err(); err != nil {
		return StoredFigures{}, fmt.Errorf("read the stored day figures of %v: %w", servedProjects, err)
	}
	flip.overDays(&read)
	staged.overDays(&read)
	return read, nil
}

// pastHeldMessage is the WARN line of a first paint that read past the end day its cut answers
// through (logPastHeld).
const pastHeldMessage = "dispatch: a first paint of a stale cut read past the end day its mark holds, and falls back to the day rows"

// logPastHeld logs at WARN that a read of project's cut of repo ("" for its own rows), a first
// paint of the end day its figures are built through, reads past the end day the cut answers
// through (builtCut.firstPaintPastHeld), so its caller folds the day rows of every eval of the cut
// it reads: the one case left of a first paint that folds day rows, a mark whose first paint stays
// owed until the UTC midnight after the walk that moved the figures on (builtCut.answers). It names
// the end day the mark holds the cut whole through (held_through; empty where it holds none), the
// end day the figures are built through (through), when the write that made the mark ran
// (marked_at, the mark's column) and the milliseconds since then (owed_ms), the longest the first
// paint can have been owed. A line of it marks a defect to find: every pass folds the owed first
// paints before any other batch (refoldStaleCuts), so the first paint of a cut it names stayed
// owed for about a day, through passes that did not run, failed or yielded before their
// first-paint batches, and why it stayed owed is to be found.
func logPastHeld(project, repo string, cut builtCut) {
	held := ""
	if !cut.answers.IsZero() {
		held = cut.answers.Format(time.DateOnly)
	}
	slog.Warn(pastHeldMessage, "project", project, "repo", repo, "held_through", held, "through", cut.through.Format(time.DateOnly),
		"marked_at", cut.marked.UTC().Format(time.RFC3339), "owed_ms", time.Since(cut.marked).Milliseconds())
}

// stagedPaints is what a read of the stored figures reads of one layer of staged rows that lie
// over the stored ones (stagedLayer): of each served eval of a project whose cut's mark names a
// staging of the layer, the staged range row of the window and of the compare range, and the
// staged day rows of the window, each nil where the staging deletes the stored row. Each lies over
// the stored row of its key.
type stagedPaints struct {
	window, compare map[string]*storedRange
	days            map[string]map[time.Time]*storedDay
}

// stagedLayer is one layer of staged rows a read lays over the stored ones: what it names in an
// error, the staging a cut's mark names for it (of), and, of the range rows and of the day rows,
// what their statement reads before them (with, daysWith) and the condition that picks the staged
// rows (s) that lie over the stored ones now (rangesLaid, daysLaid; none for a layer all of whose
// rows do). A condition names the stored rows in subqueries of its own alone, so the statement's
// other conditions, which name the staged rows' columns unqualified (deployRepoCase), read no
// other table's.
type stagedLayer struct {
	what                 string
	of                   func(builtCut) *int64
	with, daysWith       string
	rangesLaid, daysLaid string
}

// flipLaid is the condition that a read lays the staged figures of the batched flip a mark (s)
// names (staged_rebuild) over the stored ones (flipStaging): the mark the flip wrote, whatever its
// generation (staged_generation), whose refold applies them; or one a later write made again whose
// first paint is still owed (ready_through null), until the refold of its generation has folded
// that first paint from the rows that stand. The flip's figures are the fold of the rows it
// flipped, with every move of what a cut reads and every new definition since the rebuild's fold
// folded again before the flip (stagedOf), and a later write that moves a figure folds it from the
// rows that stand, or leaves it to the refold that the mark it writes owes, or records its days
// moved (eval_rebuild_moved, whose trigger records while a mark holds flipLaid, migration
// 20261120072042); so up to that first paint they answer the state the flip left, with every
// figure a later write folded in its own commit.
const flipLaid = `(s.generation = s.staged_generation or s.ready_through is null)`

// commitStaging is the layer of the first paints a publishing transaction folded and staged
// (precommit.go), until the merge after its commit writes them into the stored figures
// (mergeStagedPaint): each lies over the stored row of its key wherever the merge would write it
// now (stagedLaid, stagedKind.applies). A stored figure a write folded since the staging's fold, a
// readings write of the eval a register write staged or a batch of the cut's refold, stands as
// that write left it, the fold of the rows that stand.
var commitStaging = stagedLayer{
	what:       "first paints",
	of:         func(cut builtCut) *int64 { return cut.staged },
	rangesLaid: stagedLaid(stagedRanges, nil),
	daysLaid:   stagedLaid(stagedDays, nil),
}

// flipOwners is the CTE (owners) of the keys whose day rows each project a read of a batched
// flip's staged figures reads: eval_project_owners for the projects read ($1).
const flipOwners = `owners as materialized (select o.project_key, o.owner from eval_project_owners o where o.project_key = any($1::text[]))`

// flipMoved is the moved-day lookup a read of a batched flip's staged range figures runs against
// owners (flipOwners): each staged figure s names its own rebuild_id and project_key. A read of
// the flip's staged day figures tests the same condition in a form of its own (flipDayUnmoved).
var flipMoved = movedDays{rebuild: "s.rebuild_id", ownerWhere: " where o.project_key = s.project_key"}

// flipMovedDays is the CTE (moved_days) of the days a statement moved since a batched flip's
// rebuild began building that the statement of a read's staged day rows of the flip
// (readStagedPaints) reads once, in that statement's own parameters: of each project it reads
// ($1) with the project's staging ($2), under each key the project reads (owners), each eval and
// day of the window ($4, $5) that eval_rebuild_moved holds of the staging's rebuild and that key,
// of an eval id that starts with the key, as the project's key, the rest of the eval id past the
// key (suffix) and the day. A lateral subquery reads each owner's rows by the leading columns of
// eval_rebuild_moved's primary key (rebuild_id, project_key), so each owner's moved days are one
// range of it.
const flipMovedDays = `moved_days as materialized (select o.project_key, substr(m.eval_id, length(o.owner) + 1) as suffix, m.day
			from unnest($1::text[], $2::bigint[]) as staging(project, id)
			join owners o on o.project_key = staging.project
			cross join lateral (select m.eval_id, m.day from eval_rebuild_moved m
				where m.rebuild_id = staging.id and m.project_key = o.owner and m.day >= $4::date and m.day < $5::date) m
			where starts_with(m.eval_id, o.owner))`

// flipDayUnmoved is the condition that leaves out of a read of a batched flip's staged day rows
// each staged figure s that folds a moved day: the condition flipMoved.unmoved(stagedDays) states,
// tested as a lookup of s's project key, the rest of its eval id past that key and its day in
// moved_days (flipMovedDays). The two are equivalent. ReadStoredFiguresIn names each project once,
// so a staged row s of project P is joined to P's staging id alone, s.rebuild_id, the one
// moved_days reads under P's owners. On dates, `m.day >= s.day and m.day < s.day + 1`
// (movedDays.folds) is `m.day = s.day`, which lies in the window, as s.day does. The match of the
// eval id (evalIDAs), `m.eval_id = o.owner || substr(s.eval_id, length(s.project_key) + 1)`,
// holds exactly where m.eval_id starts with o.owner and the rest of it equals the rest of
// s.eval_id past its project key. Every column on both sides is not null (primary-key columns,
// and keys owners filters to $1), so the `not in` meets no null and holds exactly where no row of
// moved_days equals s's. Postgres plans an uncorrelated `not in` whose rows fit in work_mem as
// one hashed SubPlan: one hash probe a staged row, where movedDays.probe reads each owner of s's
// project for each row. The read takes this form where the writers keep movedDays.folds: it lays
// thousands of day rows at once, and the probe of each owner for each row was most of its
// database time. Its range rows keep flipMoved (rangesLaid), since a range folds a span of days,
// which an equality lookup does not test.
const flipDayUnmoved = "\n\t\t\tand (s.project_key, substr(s.eval_id, length(s.project_key) + 1), s.day) not in (select project_key, suffix, day from moved_days)"

// flipStaging is the layer of a batched flip's staged figures of a cut whose mark names it
// (flipLaid): each lies over the stored row of its key wherever the batch that applies it would
// write it now (stagedLaid, stagedKind.applies, flipMoved, and flipDayUnmoved for the day rows),
// and nowhere else. A stored figure that a write moved since it was staged, or made, stands as
// that write left it, and so does one of a day a write moved, whose figures the figures' read of
// the write's change folds from the rows that stand (leaveToRefolds leaves them to no apply). The
// statement of its range rows reads owners before them (flipOwners), and that of its day rows
// owners and moved_days (flipMovedDays).
var flipStaging = stagedLayer{
	what:       "flipped figures",
	of:         func(cut builtCut) *int64 { return cut.flip },
	with:       "with " + flipOwners + "\n\t\t",
	daysWith:   "with " + flipOwners + ",\n\t\t" + flipMovedDays + "\n\t\t",
	rangesLaid: stagedLaid(stagedRanges, &flipMoved),
	daysLaid:   "\n\t\t\tand " + stagedDays.applies() + flipDayUnmoved,
}

// readStagedPaints reads, in q, layer's stagedPaints of the served evals evalIDs, the day rows of
// those of headlined, of each of projects whose cut of repo a mark names a staging of the layer
// (built), by ReadStoredFiguresIn's keys of the stored rows (keyed and deployRepo: deployRepoCase):
// none, and no statement, where no mark names one. ReadStoredFiguresIn reads them before the
// stored rows, so a read on the pool that finds none reads stored rows that hold them: the
// refresher deletes a staging's rows only after the commit that writes them into the stored
// figures (mergeStagedPaint, cleanRebuilds), and a batched flip's once no mark lays them
// (flipLaid).
func readStagedPaints(ctx context.Context, q delivery.Querier, layer stagedLayer, built map[string]builtCut, projects []string, repo string,
	evalIDs, headlined, keyed []string, deployRepo string, window Range, compare *Range) (stagedPaints, error) {
	var stagedProjects []string
	var stagings []int64
	for _, project := range projects {
		if id := layer.of(built[project]); id != nil {
			stagedProjects, stagings = append(stagedProjects, project), append(stagings, *id)
		}
	}
	var staged stagedPaints
	if len(stagedProjects) == 0 {
		return staged, nil
	}
	staged.window, staged.compare, staged.days = map[string]*storedRange{}, map[string]*storedRange{}, map[string]map[time.Time]*storedDay{}
	ranged := `select s.op, s.days, s.end_day, s.eval_id, s.fold_key, s.figures, s.oldest_updated_at
		from unnest($1::text[], $2::bigint[]) as staging(project, id)
		join eval_rebuild_range_figures s on s.rebuild_id = staging.id and s.project_key = staging.project
		where s.repo = $3 and s.eval_id = any($4::text[]) and s.days = $%d and s.end_day = $%d::date
			and ` + deployRepoCase("s.deploy_repo", "$5", "$6") + layer.rangesLaid
	query := layer.with + fmt.Sprintf(ranged, 7, 8)
	args := []any{stagedProjects, stagings, repo, evalIDs, keyed, deployRepo, rangeDays(window), window.To}
	if compare != nil {
		query += "\n\t\tunion all\n\t\t" + fmt.Sprintf(ranged, 9, 10)
		args = append(args, rangeDays(*compare), compare.To)
	}
	ranges, err := q.Query(ctx, query, args...)
	if err != nil {
		return stagedPaints{}, fmt.Errorf("read the staged %s of %v: %w", layer.what, stagedProjects, err)
	}
	defer ranges.Close()
	for ranges.Next() {
		var op, evalID string
		var days int32
		var end time.Time
		var key *int64
		var figures []byte
		var oldest *time.Time
		if err := ranges.Scan(&op, &days, &end, &evalID, &key, &figures, &oldest); err != nil {
			return stagedPaints{}, fmt.Errorf("read the staged %s of %v: %w", layer.what, stagedProjects, err)
		}
		end = end.UTC()
		var row *storedRange
		if op == "u" {
			row = &storedRange{key: *key, figures: figures, oldest: oldest.UTC()}
		}
		if int(days) == rangeDays(window) && end.Equal(window.To) {
			staged.window[evalID] = row
		}
		if compare != nil && int(days) == rangeDays(*compare) && end.Equal(compare.To) {
			staged.compare[evalID] = row
		}
	}
	if err := ranges.Err(); err != nil {
		return stagedPaints{}, fmt.Errorf("read the staged %s of %v: %w", layer.what, stagedProjects, err)
	}
	if len(headlined) == 0 {
		return staged, nil
	}
	days, err := q.Query(ctx, layer.daysWith+`
		select s.op, s.eval_id, s.day, s.fold_key, s.figures
		from unnest($1::text[], $2::bigint[]) as staging(project, id)
		join eval_rebuild_day_figures s on s.rebuild_id = staging.id and s.project_key = staging.project
		where s.repo = $3 and s.day >= $4::date and s.day < $5::date and s.eval_id = any($6::text[])
			and `+deployRepoCase("s.deploy_repo", "$7", "$8")+layer.daysLaid+`
	`, stagedProjects, stagings, repo, window.From, window.To, headlined, keyed, deployRepo)
	if err != nil {
		return stagedPaints{}, fmt.Errorf("read the staged %s' day figures of %v: %w", layer.what, stagedProjects, err)
	}
	defer days.Close()
	for days.Next() {
		var op, evalID string
		var day time.Time
		var key *int64
		var figures []byte
		if err := days.Scan(&op, &evalID, &day, &key, &figures); err != nil {
			return stagedPaints{}, fmt.Errorf("read the staged %s' day figures of %v: %w", layer.what, stagedProjects, err)
		}
		day = day.UTC()
		var row *storedDay
		if op == "u" {
			row = &storedDay{day: day, key: *key, figures: figures}
		}
		if staged.days[evalID] == nil {
			staged.days[evalID] = map[time.Time]*storedDay{}
		}
		staged.days[evalID][day] = row
	}
	if err := days.Err(); err != nil {
		return stagedPaints{}, fmt.Errorf("read the staged %s' day figures of %v: %w", layer.what, stagedProjects, err)
	}
	return staged, nil
}

// overRanges lays s's staged range rows over read's stored ones of the same evals and ranges.
func (s stagedPaints) overRanges(read *StoredFigures) {
	for _, over := range []struct {
		staged map[string]*storedRange
		stored map[string]storedRange
	}{{s.window, read.window}, {s.compare, read.compare}} {
		for evalID, row := range over.staged {
			if row == nil {
				delete(over.stored, evalID)
			} else {
				over.stored[evalID] = *row
			}
		}
	}
}

// overDays lays s's staged day rows over read's stored ones of the same evals and days.
func (s stagedPaints) overDays(read *StoredFigures) {
	for evalID, staged := range s.days {
		kept := slices.DeleteFunc(read.days[evalID], func(day storedDay) bool {
			_, over := staged[day.day]
			return over
		})
		for _, row := range staged {
			if row != nil {
				kept = append(kept, *row)
			}
		}
		if len(kept) == 0 {
			delete(read.days, evalID)
		} else {
			read.days[evalID] = kept
		}
	}
}

// SeriesValues is SeriesValuesOf over the stored figures: entry's listed series with their values
// over window and compare (nil for none), the ranges the read read, read against firsts, each
// series' first day, the answer SeriesValuesOf gives over the day rows, bit for bit, each
// statistic a lookup; and the oldest updated_at of the rows the stored rows it read fold, nil where
// it read none. A range of which the eval has no stored row reads the fold of no parts, as the day
// rows' read folds none where the range holds none of the eval's listed rows, which every write
// that folds the rows it moves keeps true. ok is false where the stored figures cannot answer the
// eval, which the caller answers from its day rows: the read did not serve it (its cut does not
// answer through the end of both ranges, builtCut.answers, or a stale mark of its cut names it, the
// read is no first paint of the cut, and its generation has not folded again the stored rows the
// read reads; builtCut.serves), a stored row it would read was folded under another fold key than
// the eval's definition now has and the read is no first paint, or one does not decode.
//
// A release adds no first paint that folds day rows to the one case ReadStoredFiguresIn names
// (held_through, logPastHeld). A release whose foldKeyOf differs from the
// build that folded the stored rows (a new key for every eval, or a catalogue eval whose listing or
// agg it changed) reads, until its rebuild flips, rows of the previous release's key, and from the
// flip's first transaction on the rebuild's staged figures under its own key (flipStaging). A
// first paint that reads a row of another key answers wholly by the stored rows' definition
// (storedListing): the series every range row it reads holds, each with the statistics those rows
// hold, so no series is answered from one definition's window beside another's compare range.
// Where only the key's spelling moved, that is entry's listing, and the answer is the one entry's
// key would give. A series the release listed is answered once every row the read reads holds it,
// from the flip on; one it unlisted, until a row of the new key drops it. A series' statistics are
// a fold of its own rows (FoldStatistics: a computed eval's source folds each series by its name, a
// logged eval each by its agg, and a release moves no logged eval's agg: only a register write
// does, which folds the first paint of the eval's cuts in its own transaction, markMovedKey), so a
// series both definitions list states the same statistics under either key.
func (f StoredFigures) SeriesValues(entry Entry, firsts map[string]time.Time, window Range, compare *Range) ([]SeriesValues, *time.Time, bool) {
	definition := entry.Definition
	id := definition.EvalID
	if !f.served[id] {
		return nil, nil, false
	}
	listed, _ := listedAndHeadline(entry)
	if f.keyedOtherwise(id, foldKeyOf(entry), compare != nil) {
		if !f.painted[id] {
			return nil, nil, false
		}
		var ok bool
		if listed, ok = f.storedListing(entry, compare != nil); !ok {
			return nil, nil, false
		}
	}
	var oldest *time.Time
	fold := func(rows map[string]storedRange, r Range) (map[string]Statistics, map[string]int, bool) {
		row, held := rows[id]
		if !held {
			return FoldStatistics(definition, listed, nil, r), nil, true
		}
		folded, via, err := decodeFigures(row.figures)
		if err != nil {
			return nil, nil, false
		}
		if oldest == nil || row.oldest.Before(*oldest) {
			oldest = &row.oldest
		}
		return folded, via, true
	}
	windowed, via, ok := fold(f.window, window)
	if !ok {
		return nil, nil, false
	}
	var compared map[string]Statistics
	if compare != nil {
		if compared, _, ok = fold(f.compare, *compare); !ok {
			return nil, nil, false
		}
	}
	stored := slices.SortedFunc(slices.Values(f.days[id]), func(a, b storedDay) int { return a.day.Compare(b.day) })
	daily := make([]dayFold, len(stored))
	for index, day := range stored {
		folded, _, err := decodeFigures(day.figures)
		if err != nil {
			return nil, nil, false
		}
		daily[index] = dayFold{day: day.day, folded: folded}
	}
	return valuesOf(listed, windowed, via, compared, daily, firsts, window, compare), oldest, true
}

// keyedOtherwise reports whether a row the read holds of evalID, its window's range row, its
// compare range's where compared, or a day row of its window, was folded under another fold key
// than key.
func (f StoredFigures) keyedOtherwise(evalID string, key int64, compared bool) bool {
	if row, held := f.window[evalID]; held && row.key != key {
		return true
	}
	if row, held := f.compare[evalID]; compared && held && row.key != key {
		return true
	}
	return slices.ContainsFunc(f.days[evalID], func(day storedDay) bool { return day.key != key })
}

// storedListing is the series a first paint of entry's eval answers where a row it reads was
// folded under another fold key (keyedOtherwise): each series every range row it reads holds (its
// window's, and its compare range's where compared), as a stored figure holds every series its
// definition listed, in entry's order of its series and then by name, each listed, and a headline
// one where entry's record marks it so or a day row of the window holds it (a day row holds the
// headline series that hold a part that day). A series entry holds no record of is answered by
// its name alone. Where the read holds no range row, it is entry's listing. ok is false where a row
// does not decode.
func (f StoredFigures) storedListing(entry Entry, compared bool) ([]Series, bool) {
	id := entry.Definition.EvalID
	ranges := []map[string]storedRange{f.window}
	if compared {
		ranges = append(ranges, f.compare)
	}
	var held []map[string]Statistics
	for _, rows := range ranges {
		row, ok := rows[id]
		if !ok {
			continue
		}
		folded, _, err := decodeFigures(row.figures)
		if err != nil {
			return nil, false
		}
		held = append(held, folded)
	}
	if len(held) == 0 {
		listed, _ := listedAndHeadline(entry)
		return listed, true
	}
	daily := map[string]bool{}
	for _, day := range f.days[id] {
		folded, _, err := decodeFigures(day.figures)
		if err != nil {
			return nil, false
		}
		for name := range folded {
			daily[name] = true
		}
	}
	names := map[string]bool{}
	for name := range held[0] {
		if !slices.ContainsFunc(held[1:], func(other map[string]Statistics) bool { _, in := other[name]; return !in }) {
			names[name] = true
		}
	}
	listed := make([]Series, 0, len(names))
	for _, series := range entry.Series {
		if !names[series.Series] {
			continue
		}
		delete(names, series.Series)
		series.Listed = true
		if daily[series.Series] {
			series.Role = RoleHeadline
		}
		listed = append(listed, series)
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		series := Series{EvalID: id, Series: name, SeriesComputation: SeriesComputation{Listed: true}}
		if daily[name] {
			series.Role = RoleHeadline
		}
		listed = append(listed, series)
	}
	return listed, true
}
