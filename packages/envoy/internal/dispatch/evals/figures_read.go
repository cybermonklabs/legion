package evals

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
)

// The read of the stored figures (figures.go): the eval list's read of an offered range answers
// each eval from its stored rows, by lookup, where the day rows' read (DayWindowIn) would fold every
// row of the window and the compare range again. k8 measured the first paint of 84 days with a
// compare range on the farm's slowest node: 95.6 ms of database time over the day rows, 12.2 ms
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
// eval's stored row of the window and of the compare range, each eval's stored day rows of the
// window and of the compare range, and which per-day arrays the read answers (arrays), the day
// rows of whose series alone it read.
type StoredFigures struct {
	served            map[string]bool
	window, compare   map[string]storedRange
	days, compareDays map[string][]storedDay
	arrays            Days
}

// ReadStoredFiguresIn reads in q the stored figures a read of window and compare (nil for none) of
// repos folds for entries, evals of projects: of an eval keyed by the deploy repository the fold of
// its project's union cut (`deploy_repo` `*`, unionDeployRepo), which folds all of the project's
// currently recorded deploy repositories (its GitHub sources and its events repository), and of
// every other the fold of the rows of none (`""`). Its cut is the one repository repos names, or
// the projects' own rows (`""`) where it names none (figures.go's cuts): the read is
// FiguresOffered's to make, which offers none of two or more. It reads, one after the other: how
// far each project's figures are built, which of its evals a stale mark of the cut names and what
// the mark's generation has folded again of them
// (figuresThrough), answering at once where no eval is left whose project's figures are built
// through the end of both ranges and which the stored rows of the cut this read reads answer
// (builtCut.serves), an eval keyed by the deploy repository only where its project's union cut is
// folded through them too (builtCut.unionServes); then of those evals alone, which it serves, the
// range rows of the window and of the compare range, the `union all` of two ranges of
// eval_range_figures' primary key, and the day rows of the window and of the compare range of
// those with a headline series whose per-day arrays arrays answers (answersDays: under ListDays none
// of legion-phase-time's or legion-idle-time's, whose series a chart draws by role alone), the
// `union all` of one range of eval_day_figures' primary key for each project and range, each row
// tagged with the range it is of. Every other eval the caller folds
// from the day rows: those of a project not built yet, those keyed by the deploy repository whose
// union cut no build that folds it has folded through the ranges (the database of the release
// before this one, which folds none and marks the figures built all the same, until this release's
// rebuild flips or its figures walk folds them, and the end days a process of that release folded
// or deleted the union rows of since), and those whose rows in the cut a stale mark names (one
// mark of the cut, its union's fold among its deploy repositories), until the refresher or the
// boot has folded again the stored rows this read reads of them: a first paint's from its
// first-paint batch on, and those of an older window and compare range once the refold, newest
// end day first, has come down past them. A move of a default repository or a deploy source, a
// rule's rewrite, a readings write past the days and series it folds itself
// (inlineFoldDaySeries) and a register write that moves an eval's fold key each mark cuts in its
// own transaction. A read in one snapshot (BeginSnapshot), as the eval list reads, sees the day
// rows, marks and figures from the same state. On the pool each statement reads the rows that
// stand when it runs.
func ReadStoredFiguresIn(ctx context.Context, q delivery.Querier, projects []string, entries []Entry, repos []string, window Range, compare *Range, arrays Days) (StoredFigures, error) {
	repo := ""
	if len(repos) == 1 {
		repo = repos[0]
	}
	built, err := figuresThrough(ctx, q, projects, repo)
	if err != nil {
		return StoredFigures{}, err
	}
	read := StoredFigures{
		served: map[string]bool{}, window: map[string]storedRange{}, compare: map[string]storedRange{},
		days: map[string][]storedDay{}, compareDays: map[string][]storedDay{}, arrays: arrays,
	}
	var served []Entry
	var servedProjects, evalIDs, headlined []string
	for _, entry := range entries {
		definition := entry.Definition
		cut, held := built[definition.ProjectKey]
		if !held || cut.through.Before(window.To) || compare != nil && cut.through.Before(compare.To) || !cut.serves(definition.EvalID, window, compare) ||
			KeyedByDeployRepo(definition) && !cut.unionServes(window, compare) {
			continue
		}
		read.served[definition.EvalID] = true
		served, evalIDs = append(served, entry), append(evalIDs, definition.EvalID)
		if !slices.Contains(servedProjects, definition.ProjectKey) {
			servedProjects = append(servedProjects, definition.ProjectKey)
		}
		if _, headline := listedAndHeadline(entry); slices.ContainsFunc(headline, func(series Series) bool { return answersDays(definition, series, arrays) }) {
			headlined = append(headlined, definition.EvalID)
		}
	}
	if len(served) == 0 {
		return read, nil
	}
	pairProjects, pairRepos := unionPairs(servedProjects)
	keyed := keyedEvals(served)
	ranged := `select days, end_day, eval_id, fold_key, figures, oldest_updated_at from eval_range_figures
		where project_key = any($1::text[]) and repo = $2 and eval_id = any($3::text[]) and days = $%d and end_day = $%d::date
			and ` + deployRepoCase("deploy_repo", "$4", "$5", "$6")
	query := fmt.Sprintf(ranged, 7, 8)
	args := []any{servedProjects, repo, evalIDs, keyed, pairProjects, pairRepos, rangeDays(window), window.To}
	if compare != nil {
		query += "\n\t\tunion all\n\t\t" + fmt.Sprintf(ranged, 9, 10)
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
	if len(headlined) == 0 {
		return read, nil
	}
	dayRows := `select %s, eval_id, day, fold_key, figures from eval_day_figures
		where project_key = any($1::text[]) and repo = $2 and day >= $%d::date and day < $%d::date and eval_id = any($3::text[])
			and ` + deployRepoCase("deploy_repo", "$4", "$5", "$6")
	query = fmt.Sprintf(dayRows, "true", 7, 8)
	args = []any{servedProjects, repo, headlined, keyed, pairProjects, pairRepos, window.From, window.To}
	if compare != nil {
		query += "\n\t\tunion all\n\t\t" + fmt.Sprintf(dayRows, "false", 9, 10)
		args = append(args, compare.From, compare.To)
	}
	days, err := q.Query(ctx, query, args...)
	if err != nil {
		return StoredFigures{}, fmt.Errorf("read the stored day figures of %v: %w", servedProjects, err)
	}
	defer days.Close()
	for days.Next() {
		var inWindow bool
		var evalID string
		var row storedDay
		if err := days.Scan(&inWindow, &evalID, &row.day, &row.key, &row.figures); err != nil {
			return StoredFigures{}, fmt.Errorf("read the stored day figures of %v: %w", servedProjects, err)
		}
		row.day = row.day.UTC()
		if inWindow {
			read.days[evalID] = append(read.days[evalID], row)
		} else {
			read.compareDays[evalID] = append(read.compareDays[evalID], row)
		}
	}
	if err := days.Err(); err != nil {
		return StoredFigures{}, fmt.Errorf("read the stored day figures of %v: %w", servedProjects, err)
	}
	return read, nil
}

// SeriesValues is SeriesValuesOf over the stored figures: entry's listed series with their values
// over window and compare (nil for none), the ranges the read read, and the per-day arrays the
// read's Days answers, read against firsts, each series' first day, the answer SeriesValuesOf gives
// over the day rows with those Days, bit for bit, each
// statistic a lookup; and the oldest updated_at of the rows the stored rows it read fold, nil where
// it read none. A range of which the eval has no stored row reads the fold of no parts, as the day
// rows' read folds none where the range holds none of the eval's listed rows, which every write
// that folds the rows it moves keeps true; a register write that lists or unlists a series folds
// none of its rows (relistDays) and marks stale, in its own transaction, every cut holding a row of
// the eval, so this read does not serve it (below) and the caller folds the day rows until the
// refresher's refold has passed the cut. ok is
// false where the stored figures cannot answer the eval, which the caller answers from its day
// rows: the read did not serve it (its project's figures are not built through the end of both
// ranges, its union cut is not folded through them where it is keyed by the deploy repository
// (builtCut.unionServes), or a stale mark of its cut names it and its generation has not folded
// again the stored rows the read reads; builtCut.serves), a stored row it would read was folded
// under another fold key than the eval's definition now has (a register write the refresher has
// not folded yet), or one does not decode.
func (f StoredFigures) SeriesValues(entry Entry, firsts map[string]time.Time, window Range, compare *Range) ([]SeriesValues, *time.Time, bool) {
	definition := entry.Definition
	if !f.served[definition.EvalID] {
		return nil, nil, false
	}
	listed, _ := listedAndHeadline(entry)
	key := foldKeyOf(entry)
	var oldest *time.Time
	fold := func(rows map[string]storedRange, r Range) (map[string]Statistics, map[string]int, bool) {
		row, held := rows[definition.EvalID]
		if !held {
			return FoldStatistics(definition, listed, nil, r), nil, true
		}
		if row.key != key {
			return nil, nil, false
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
	daily, ok := storedDailyOf(f.days[definition.EvalID], key)
	if !ok {
		return nil, nil, false
	}
	var compareDaily []dayFold
	if compare != nil {
		if compareDaily, ok = storedDailyOf(f.compareDays[definition.EvalID], key); !ok {
			return nil, nil, false
		}
	}
	return valuesOf(definition, listed, windowed, via, compared, daily, compareDaily, firsts, window, compare, f.arrays), oldest, true
}

// storedDailyOf is stored, an eval's stored day rows of one range, as the day folds they hold, in
// day order; false where one was folded under another fold key than key, or does not decode.
func storedDailyOf(stored []storedDay, key int64) ([]dayFold, bool) {
	sorted := slices.SortedFunc(slices.Values(stored), func(a, b storedDay) int { return a.day.Compare(b.day) })
	daily := make([]dayFold, len(sorted))
	for index, day := range sorted {
		if day.key != key {
			return nil, false
		}
		folded, _, err := decodeFigures(day.figures)
		if err != nil {
			return nil, false
		}
		daily[index] = dayFold{day: day.day, folded: folded}
	}
	return daily, true
}

// StoredJobs is the jobs of an eval whose ranges fold them (foldsJobs) over one range as its
// stored figures hold them (StoredJobsIn): each job's cell over the range by name (the fold
// measures.JobCells makes of the range's job rows), and the newest day of each job's rows.
type StoredJobs struct {
	Cells  []measures.JobCell
	Newest map[string]time.Time
}

// StoredJobsIn reads in q the jobs of entry's eval over r of repos (none, or the one repository
// whose cut the stored figures fold) from the eval's stored range row of the range (withJobFigures):
// of its project's union cut (`deploy_repo` `*`, unionDeployRepo) where the eval is keyed by the
// deploy repository, as ReadStoredFiguresIn reads it, the fold of the rows the day rows' read of
// the range reads (EvalDaysIn of every deploy repository of the project). It reads how far the
// project's figures are built and what a stale mark of the cut names (figuresThrough), and then
// the one range row by its primary key. ok is false where the stored figures cannot answer the
// jobs, which the caller answers from the day rows (api's jobItemRows): an eval whose ranges fold
// no job; a range FiguresOffered offers no stored row of (a length the tab does not offer, or two
// repositories); a cut ReadStoredFiguresIn would not serve the eval from either (its project's
// figures not built through the range's end, its union cut not folded through it, or a stale mark
// of the cut naming it whose generation has not folded the range again: builtCut.serves); and a
// stored row folded under another fold key than the eval's definition now has, one that does not
// decode, or one that holds no jobsFolded entry, which a build that folds no job folded, or whose
// jobs would have passed what one statement takes. A range of which the eval holds no stored row
// holds no job: it holds no listed row of the eval, and a job series is held only beside its
// eval's listed series (heldDays), so the day rows' read of it answers none either.
func StoredJobsIn(ctx context.Context, q delivery.Querier, entry Entry, repos []string, r Range) (StoredJobs, bool, error) {
	definition := entry.Definition
	if !foldsJobs(definition) || !FiguresOffered(repos, r, nil) {
		return StoredJobs{}, false, nil
	}
	repo := ""
	if len(repos) == 1 {
		repo = repos[0]
	}
	built, err := figuresThrough(ctx, q, []string{definition.ProjectKey}, repo)
	if err != nil {
		return StoredJobs{}, false, err
	}
	cut, held := built[definition.ProjectKey]
	if !held || cut.through.Before(r.To) || !cut.serves(definition.EvalID, r, nil) || KeyedByDeployRepo(definition) && !cut.unionServes(r, nil) {
		return StoredJobs{}, false, nil
	}
	deployRepo := ""
	if KeyedByDeployRepo(definition) {
		deployRepo = unionDeployRepo
	}
	var key int64
	var figures []byte
	err = q.QueryRow(ctx, `
		select fold_key, figures from eval_range_figures
		where project_key = $1 and repo = $2 and days = $3 and end_day = $4::date and eval_id = $5 and deploy_repo = $6
	`, definition.ProjectKey, repo, rangeDays(r), r.To, definition.EvalID, deployRepo).Scan(&key, &figures)
	if errors.Is(err, pgx.ErrNoRows) {
		return StoredJobs{Cells: []measures.JobCell{}, Newest: map[string]time.Time{}}, true, nil
	}
	if err != nil {
		return StoredJobs{}, false, fmt.Errorf("read the stored jobs of %s over %s to %s: %w", definition.EvalID, r.From.Format(time.DateOnly), r.To.Format(time.DateOnly), err)
	}
	if key != foldKeyOf(entry) {
		return StoredJobs{}, false, nil
	}
	folded, _, err := decodeFigures(figures)
	if err != nil {
		return StoredJobs{}, false, nil
	}
	cells, newest, ok := jobCellsOf(folded)
	if !ok {
		return StoredJobs{}, false, nil
	}
	return StoredJobs{Cells: cells, Newest: newest}, true, nil
}
