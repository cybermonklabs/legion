package store

// The text the stale marks of the eval figures' cuts are read and written by, kept here once:
// evals imports store, and store cannot import evals, so the statements of both packages are built
// from these constants. A move of a published default (evals.publishDefaults) and the rename pass
// (markRenamedCuts) so read the same rows of a default, and every mark evals writes
// (evals.markStaleCuts) and the pass's merge with a standing mark alike.

// DefaultRepo is the repository a stored Legion row names for an issue whose own chain names
// none, which stands for the project's default repository, whichever it is
// (legionfacts.DefaultRepo, which is this name). eval_days stores it as the repository of a
// project's own Legion rows of such issues. No repository name starts with ':'.
const DefaultRepo = ":default"

// DefaultDayRow is true of a row d of eval_days that the cut of a project's published default
// holds through DefaultRepo: a listed row stored under DefaultRepo, which a read folds into the
// cut of the repository the project publishes as its default (evals' cutOf). A move of that
// default, or a rename of it, moves those rows from the one cut to the other, so the evals to
// mark in both cuts are those of the project's rows it is true of (evals.DefaultRowEvalsQuery,
// markRenamedCuts). A statement that bounds d.project_key by its projects reads it as one range
// of eval_days_window (project_key, repo, day) for each project.
const DefaultDayRow = `d.repo = '` + DefaultRepo + `' and d.listed`

// StaleCutMerge is the conflict clause of an insert of marks into eval_figure_cuts_stale whose
// rows mark each cut at generation 1, naming its evals (null for every eval), its first paint and
// its refold to begin (ready_through and next_day null), held at the end day its project's figures
// are built through (held_through), where the cut's first paint stood whole, and made at the
// insert's now() (marked_at's default). A cut a mark holds already, whose refold may have begun, it
// marks at that mark's next generation, its first paint owed again and its refold to begin again
// from the cut's last end day (ready_through and next_day null), naming the evals of both marks in
// byte order, or every eval (null) where either mark names every one, and leaves the standing
// mark's held_through, the end day the cut was last whole through, which only a fold of its first
// paint moves, and its marked_at, when the mark was made (evals.markStaleCuts, markRenamedCuts).
const StaleCutMerge = `on conflict (project_key, repo) do update set generation = eval_figure_cuts_stale.generation + 1, ready_through = null, next_day = null,
	evals = case when eval_figure_cuts_stale.evals is not null and excluded.evals is not null then array(
		select id from unnest(eval_figure_cuts_stale.evals || excluded.evals) as id group by id order by id collate "C") end`
