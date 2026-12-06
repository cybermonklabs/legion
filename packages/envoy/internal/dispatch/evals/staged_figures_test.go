package evals

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// staged_figures_test.go holds the checks of the parts the statements of staged figures are built
// from (staged_figures.go).

// TestAFlipReadLeavesOutTheStagedDayRowsTheWritersLeaveForAMovedDay: EVAL and PEER each publish
// acme/widgets as their default, so each reads its own key and the repository's plain owner key
// (eval_project_owners), and each holds the staging of a flipped rebuild of its own, nine staged
// day rows in all, of one window. eval_rebuild_moved records days moved since those rebuilds
// began, of either rebuild, under EVAL's own key, PEER's and the owner key, and under an owner key
// neither project reads. Of both stagings, read in one statement as readStagedPaints reads them,
// the read of a flip's staged day rows, which reads the moved days of its window once
// (flipStaging.daysWith, flipMoved.windowDays) and looks each row up in them
// (flipMoved.unmovedInWindow), leaves out each row the writers' probe leaves out
// (flipMoved.unmoved, over flipStaging.with's owners), and keeps every other. The probe leaves out
// a row moved under each project's own key and one moved under the owner key of each staging's
// rebuild; it keeps a row whose eval's moved day under the project's own key is another day, one
// whose eval's moved day under the owner key is another day, two whose owner key's moved day is of
// the other staging's rebuild, and one whose day is moved only under keys its project does not
// read (PEER's, and the key neither reads). Red where unmovedInWindow looks up s's whole eval id
// in place of the rest past its project key (evalIDSuffix): it leaves out no row; and red where
// windowDays reads a key's moved days of every rebuild in place of its staging's (no
// `m.rebuild_id = staging.id`): it leaves out EVAL's alpha of the third day and PEER's beta of the
// second too.
func TestAFlipReadLeavesOutTheStagedDayRowsTheWritersLeaveForAMovedDay(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx, pool := t.Context(), r.database.Pool
	const repo, peer = "acme/widgets", "PEER"
	owner, unread := OwnerKey(repo, nil, nil), OwnerKey("acme/other", nil, nil)
	projects := []string{r.project, peer}
	r.exec(t, "make the project PEER", `insert into projects (key, name, default_assignee) values ($1, 'Peer', 'alice')`, peer)
	r.exec(t, "publish both projects' default", `insert into eval_days_defaults (project_key, repo) values ($1, $3), ($2, $3)`, r.project, peer, repo)
	r.exec(t, "record the repository's owner key", `insert into eval_day_owners (owner, repo) values ($1, $2)`, owner, repo)
	rows, err := pool.Query(ctx, `
		select project_key || ' ' || owner from eval_project_owners where project_key = any($1::text[])
		order by project_key collate "C", owner collate "C"`, projects)
	if err != nil {
		t.Fatalf("read the keys the projects read: %v", err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the keys the projects read: %v", err)
	}
	if wantRead := []string{r.project + " " + owner, r.project + " " + r.project, peer + " " + owner, peer + " " + peer}; !slices.Equal(read, wantRead) {
		t.Fatalf("the projects read the keys %q, and the check needs %q", read, wantRead)
	}

	stagings := map[string]int64{}
	for _, project := range projects {
		var id int64
		if err := pool.QueryRow(ctx,
			`insert into eval_rebuilds (reason, built_by, state) values ('release', 'new-build', 'flipped') returning id`).Scan(&id); err != nil {
			t.Fatalf("make the flipped rebuild of %s's staging: %v", project, err)
		}
		stagings[project] = id
	}
	from := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 0, 7)

	// Each moved day of the eval of slug under key, recorded by the rebuild of project's staging.
	moved := []struct {
		project, key, slug string
		day                int
	}{
		{r.project, r.project, "alpha", 0},
		{r.project, owner, "beta", 1},
		{peer, owner, "alpha", 2},
		{peer, peer, "gamma", 0},
		{r.project, unread, "gamma", 0},
	}
	var movedRebuilds []int64
	var movedKeys, movedEvals []string
	var movedOn []time.Time
	for _, row := range moved {
		movedRebuilds, movedKeys = append(movedRebuilds, stagings[row.project]), append(movedKeys, row.key)
		movedEvals, movedOn = append(movedEvals, EvalID(row.key, row.slug)), append(movedOn, from.AddDate(0, 0, row.day))
	}
	r.exec(t, "record the moved days", `
		insert into eval_rebuild_moved (rebuild_id, project_key, eval_id, day)
		select * from unnest($1::bigint[], $2::text[], $3::text[], $4::date[])`,
		movedRebuilds, movedKeys, movedEvals, movedOn)

	// Each staged day row of the eval of slug in project's staging, and whether the probe leaves it out.
	staged := []struct {
		project, slug string
		day           int
		out           bool
	}{
		{r.project, "alpha", 0, true},  // moved under EVAL's own key
		{r.project, "alpha", 1, false}, // alpha's moved day under EVAL's own key is the first
		{r.project, "alpha", 2, false}, // the owner key's alpha of the third day is PEER's rebuild's
		{r.project, "beta", 0, false},  // the owner key's beta moved on the second day
		{r.project, "beta", 1, true},   // moved under the owner key, of EVAL's rebuild
		{r.project, "gamma", 0, false}, // moved under a key EVAL does not read, and under PEER's
		{peer, "alpha", 2, true},       // moved under the owner key, of PEER's rebuild
		{peer, "beta", 1, false},       // the owner key's beta of the second day is EVAL's rebuild's
		{peer, "gamma", 0, true},       // moved under PEER's own key
	}
	var stagedRebuilds []int64
	var stagedProjects, stagedEvals []string
	var stagedOn []time.Time
	want := map[string]bool{}
	for _, row := range staged {
		evalID, day := EvalID(row.project, row.slug), from.AddDate(0, 0, row.day)
		stagedRebuilds, stagedProjects = append(stagedRebuilds, stagings[row.project]), append(stagedProjects, row.project)
		stagedEvals, stagedOn = append(stagedEvals, evalID), append(stagedOn, day)
		want[evalID+" "+day.Format(time.DateOnly)] = row.out
	}
	r.exec(t, "stage the day figures", `
		insert into eval_rebuild_day_figures (rebuild_id, op, project_key, repo, day, eval_id, deploy_repo, fold_key, figures, rows_stamp, held)
		select staged.rebuild_id, 'u', staged.project_key, '', staged.day, staged.eval_id, '', 1, '\x00'::bytea, 1, false
		from unnest($1::bigint[], $2::text[], $3::date[], $4::text[]) as staged(rebuild_id, project_key, day, eval_id)`,
		stagedRebuilds, stagedProjects, stagedOn, stagedEvals)

	// leftOut reads every staged day row of both stagings with whether unmoved, after with, leaves
	// it out, by its eval id and day.
	leftOut := func(what, with, unmoved string) map[string]bool {
		t.Helper()
		rows, err := pool.Query(ctx, with+`
			select s.eval_id, s.day, not (true`+unmoved+`)
			from unnest($1::text[], $2::bigint[]) as staging(project, id)
			join eval_rebuild_day_figures s on s.rebuild_id = staging.id and s.project_key = staging.project
			where s.repo = $3 and s.day >= $4::date and s.day < $5::date
		`, projects, []int64{stagings[r.project], stagings[peer]}, "", from, to)
		if err != nil {
			t.Fatalf("read the staged day rows %s leaves out: %v", what, err)
		}
		out := map[string]bool{}
		var evalID string
		var day time.Time
		var left bool
		if _, err := pgx.ForEachRow(rows, []any{&evalID, &day, &left}, func() error {
			out[evalID+" "+day.Format(time.DateOnly)] = left
			return nil
		}); err != nil {
			t.Fatalf("read the staged day rows %s leaves out: %v", what, err)
		}
		return out
	}
	probed := leftOut("the probe", flipStaging.with, flipMoved.unmoved(stagedDays))
	if !maps.Equal(probed, want) {
		t.Fatalf("the probe leaves out of the staged day rows %v, and the check needs %v", probed, want)
	}
	looked := leftOut("the lookup", flipStaging.daysWith, flipMoved.unmovedInWindow(stagedDays))
	for _, key := range slices.Sorted(maps.Keys(probed)) {
		if left, held := looked[key]; !held || left != probed[key] {
			t.Errorf("the lookup in the window's moved days leaves out the staged day row %s: %t (read %t), where the probe leaves it out: %t",
				key, left, held, probed[key])
		}
	}
	if len(looked) != len(probed) {
		t.Errorf("the lookup read %d staged day rows, where the probe read %d", len(looked), len(probed))
	}
}
