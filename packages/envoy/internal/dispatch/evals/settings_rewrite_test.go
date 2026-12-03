package evals

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The checks of the refresher's answer to a change of the delivery settings (settings_rewrite.go):
// one pass rewrites what the change moves as the whole delivery walk would write it, and begins no
// walk; a change that moves no eval writes nothing; and the members write sends only the members
// that moved.

// settingsApplyStep is the apply step newSettingsRig records on the production jobs.
const settingsApplyStep = "terraform apply"

// newSettingsRig is a refresher over a database of its own loaded with deliverytest's history of
// five days (newSettingsHistory) and settled by its passes, each walking batch days.
func newSettingsRig(t *testing.T, batch int) (*refresherRig, deliveryseed.Fixture) {
	t.Helper()
	r, deliveries := newSettingsHistory(t, batch)
	r.settle(t)
	return r, deliveries
}

// newSettingsRigByIssue is newSettingsRig with the history's attribution inputs left unread before
// it settles (leaveInputsUnread), so the issue each row names is its attribution: the rig of a test
// whose oracle is the issue deliverytest names each pull request after.
func newSettingsRigByIssue(t *testing.T, batch int) (*refresherRig, deliveryseed.Fixture) {
	t.Helper()
	r, deliveries := newSettingsHistory(t, batch)
	r.leaveInputsUnread(t)
	r.settle(t)
	return r, deliveries
}

// newSettingsHistory is a refresher over a database of its own loaded with deliverytest's history
// of five days, whose passes each walk batch days, and none run yet. Every production job that
// succeeded records an apply step, settingsApplyStep, which succeeded but on the runs whose id ends
// in 3, where it was skipped; no setting names the step, so each job counts by its own conclusion.
func newSettingsHistory(t *testing.T, batch int) (*refresherRig, deliveryseed.Fixture) {
	t.Helper()
	r := newRefresherRig(t)
	r.batch = batch
	deliveries := deliverytest.Seed(t, r.database.Pool, deliveryseed.Spec{Days: 5})
	r.exec(t, "record the production jobs' apply step", `
		update delivery_run_jobs
		set apply_step = $2, apply_step_conclusion = case when run_id % 10 = 3 then 'skipped' else 'success' end
		where repo = $1 and name = any($3) and conclusion = 'success'
	`, deliveries.DeployRepo, settingsApplyStep, deliveries.Settings.ProductionJobNames)
	return r, deliveries
}

// putSettings saves settings as actor, as PUT /api/v1/settings/delivery does, and as the rule of
// every GitHub source of the project that holds delivery settings (putSources), each keeping the
// repository it names: the one that names none reads the project's default repository, and names
// settings.DeployRepo where that is another repository, so each source repository's rule moves
// alike. The singleton is saved too, for the release before this one; the pass reads the
// project's sources.
func (r *refresherRig) putSettings(t *testing.T, settings delivery.DeliverySettings, actor model.Actor) {
	t.Helper()
	if _, err := delivery.PutSettings(t.Context(), r.database.Pool, settings, actor); err != nil {
		t.Fatalf("save the delivery settings: %v", err)
	}
	var project string
	var defaultRepo *string
	if err := r.database.Pool.QueryRow(t.Context(), `
		select s.project_key, p.default_repo from project_delivery_settings s join projects p on p.key = s.project_key
		order by (p.default_repo = lower($1)) desc nulls last, s.project_key limit 1
	`, settings.DeployRepo).Scan(&project, &defaultRepo); err != nil {
		t.Fatalf("read the project that holds delivery settings: %v", err)
	}
	held, err := delivery.GetProjectSettings(t.Context(), r.database.Pool, project)
	if err != nil {
		t.Fatalf("read the delivery settings of %s: %v", project, err)
	}
	var main *string
	if defaultRepo == nil || !strings.EqualFold(*defaultRepo, settings.DeployRepo) {
		main = new(settings.DeployRepo)
	}
	// The first source is the one settings move; every later one keeps its repository.
	sources := []delivery.SourceInput{deliveryseed.SourceOf(settings, main)}
	for i, source := range held.Sources {
		switch {
		case source.Kind == delivery.SourceKindEvents:
			sources = append(sources, eventsSource)
		case i > 0 && source.Repo != nil && (main == nil || !strings.EqualFold(*source.Repo, *main)):
			sources = append(sources, deliveryseed.SourceOf(settings, source.Repo))
		}
	}
	// A save that changes nothing is not made: delivery.PutProjectSettings moves every kept source's
	// position out of the way and back, which logs settings changes though nothing moved, where the
	// release before's singleton save of the same settings logs none (migration 20261120111107).
	if slices.Equal(held.PopulationAuthors, settings.PopulationAuthors) && slices.EqualFunc(held.Sources, sources, sameSource) {
		return
	}
	putSources(t, r.database.Pool, project, settings.PopulationAuthors, sources...)
}

// sameSource reports whether stored holds input's kind, repository and rule.
func sameSource(stored delivery.DeploySource, input delivery.SourceInput) bool {
	return stored.Kind == input.Kind && sameName(stored.Repo, input.Repo) && sameName(stored.DeployWorkflowPath, input.DeployWorkflowPath) &&
		slices.Equal(stored.ProductionJobNames, input.ProductionJobNames) && sameName(stored.ProductionApplyStepName, input.ProductionApplyStepName) &&
		sameName(stored.StagingE2EJobName, input.StagingE2EJobName) && sameName(stored.StagingApplyJobName, input.StagingApplyJobName) &&
		sameName(stored.PRChecksWorkflowPath, input.PRChecksWorkflowPath) && sameName(stored.PRChecksRollupJobName, input.PRChecksRollupJobName)
}

// readAlso saves fixture's project's settings with one GitHub source more for each of repos, each
// naming it under the fixture's rule, so the pass keeps each as a source repository and builds its
// rows.
func readAlso(t *testing.T, r *refresherRig, fixture deliveryseed.Fixture, repos ...string) {
	t.Helper()
	sources := []delivery.SourceInput{deliveryseed.SourceOf(fixture.Settings, nil)}
	for _, repo := range repos {
		sources = append(sources, deliveryseed.SourceOf(fixture.Settings, new(repo)))
	}
	putSources(t, r.database.Pool, fixture.Project, fixture.Settings.PopulationAuthors, sources...)
}

// isDeliveryEval reports whether evalID is a delivery or CI eval's, one a delivery day writes: a
// project's or an owner key's (owners.go), whose key holds its repository's '/', so the slug is
// what follows the id's last '/'.
func isDeliveryEval(evalID string) bool {
	return slices.Contains(deliveryDaySlugs, evalID[strings.LastIndex(evalID, "/")+1:])
}

// walkCut is what two databases' rows and stored figures of one family compare by
// (expectCutAsWalk): its rows (row), its stored figures by eval id (figure), and the rows' name in
// a failure.
type walkCut struct {
	name   string
	row    func(DayRow) bool
	figure func(evalID string) bool
}

var (
	deliveryCut = walkCut{name: "day rows", row: func(row DayRow) bool { return isDeliveryEval(row.EvalID) }, figure: isDeliveryEval}
	legionCut   = walkCut{name: "Legion day rows", row: func(row DayRow) bool { return familyOf(row) == walkLegion },
		figure: func(evalID string) bool {
			_, slug, _ := strings.Cut(evalID, "/")
			return slices.Contains(legionDaySlugs, slug)
		}}
)

// valuesOf is every stored row of cut, by rowKey, without the moment and the build of its last
// write: what two databases' rows compare by.
func (r *refresherRig) valuesOf(t *testing.T, cut walkCut) map[string]DayRow {
	t.Helper()
	values := map[string]DayRow{}
	for key, row := range r.dayRows(t) {
		if cut.row(row) {
			row.UpdatedAt, row.BuiltBy = time.Time{}, ""
			values[key] = row
		}
	}
	return values
}

// memberLines is every eval_day_members row, `<project> <family> <row key>` mapped to
// `<day> <repo> <shipped by>`.
func (r *refresherRig) memberLines(t *testing.T) map[string]string {
	t.Helper()
	rows, err := r.database.Pool.Query(t.Context(), `
		select project_key || ' ' || family || ' ' || deploy_repo || ' ' || row_key, day::text || ' ' || repo || ' ' || shipped_by from eval_day_members`)
	if err != nil {
		t.Fatalf("read the members: %v", err)
	}
	members := map[string]string{}
	var key, at string
	if _, err := pgx.ForEachRow(rows, []any{&key, &at}, func() error {
		members[key] = at
		return nil
	}); err != nil {
		t.Fatalf("read the members: %v", err)
	}
	return members
}

// figureValuesOf is the fold key and figures of each stored figures row of cut, by its line: what
// two databases' figures compare by, since the oldest updated_at and the stamp a row records are
// each database's own moments.
func figureValuesOf(stored map[string]figureRow, cut walkCut) map[string]string {
	values := map[string]string{}
	for line, row := range stored {
		if cut.figure(line[strings.LastIndex(line, " ")+1:]) {
			values[line] = fmt.Sprintf("%d %x", row.foldKey, row.figures)
		}
	}
	return values
}

// xmins is the transaction that last wrote each row query reads, by the row's name: the query's
// first column, its xmin the second.
func (r *refresherRig) xmins(t *testing.T, query string) map[string]string {
	t.Helper()
	rows, err := r.database.Pool.Query(t.Context(), query)
	if err != nil {
		t.Fatalf("read %q: %v", query, err)
	}
	written := map[string]string{}
	var name, xmin string
	if _, err := pgx.ForEachRow(rows, []any{&name, &xmin}, func() error {
		written[name] = xmin
		return nil
	}); err != nil {
		t.Fatalf("read %q: %v", query, err)
	}
	return written
}

// walkXmin is the transaction that last wrote the record of the delivery walk, which a walk begun
// again rewrites.
func (r *refresherRig) walkXmin(t *testing.T) string {
	t.Helper()
	var xmin string
	if err := r.database.Pool.QueryRow(t.Context(), `
		select xmin::text from eval_days_walks where family = $1 and project_key = ''
	`, walkDelivery).Scan(&xmin); err != nil {
		t.Fatalf("read the delivery walk's record: %v", err)
	}
	return xmin
}

// movedRows is each row that appeared, went, or whose updated_at moved from before to after: a
// row whose values moved, as after holds it, or as before held it where it went.
func movedRows(before, after map[string]DayRow) []DayRow {
	var moved []DayRow
	for key, row := range after {
		if old, held := before[key]; !held || !old.UpdatedAt.Equal(row.UpdatedAt) {
			moved = append(moved, row)
		}
	}
	for key, row := range before {
		if _, kept := after[key]; !kept {
			moved = append(moved, row)
		}
	}
	return moved
}

// movedEvals is each eval with a row whose values moved from before to after (movedRows).
func movedEvals(before, after map[string]DayRow) []string {
	moved := map[string]bool{}
	for _, row := range movedRows(before, after) {
		moved[row.EvalID] = true
	}
	return slices.Sorted(maps.Keys(moved))
}

// changedEvals is how many eval_days changes each eval logged after seq: the refresher's words of
// no eval, that the rows stand at the settings (delivery.SettingsApplied) and that it recorded them
// (delivery.SettingsRecorded), left out.
func (r *refresherRig) changedEvals(t *testing.T, seq int64) map[string]int {
	t.Helper()
	changes, err := delivery.ChangesSince(t.Context(), r.database.Pool, seq, 100000)
	if err != nil {
		t.Fatalf("read the delivery changes after %d: %v", seq, err)
	}
	changed := map[string]int{}
	for _, change := range changes {
		if change.Kind == delivery.ChangeKindEvalDays && !delivery.SettingsApplied(change) && !delivery.SettingsRecorded(change) {
			changed[change.Ref]++
		}
	}
	return changed
}

// sameValues answers, sorted, the keys a and b do not hold alike, each with show of both sides,
// the first ten of them.
func sameValues[V any](a, b map[string]V, show func(V) string) []string {
	keys := map[string]bool{}
	for key := range a {
		keys[key] = true
	}
	for key := range b {
		keys[key] = true
	}
	var differ []string
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		one, inA := a[key]
		other, inB := b[key]
		if inA != inB || !reflect.DeepEqual(one, other) {
			left, right := "none", "none"
			if inA {
				left = show(one)
			}
			if inB {
				right = show(other)
			}
			differ = append(differ, fmt.Sprintf("%s: %s, want %s", key, left, right))
		}
	}
	return differ[:min(len(differ), 10)]
}

// expectSameAsWalk is expectCutAsWalk of the delivery and CI rows (deliveryCut).
func (r *refresherRig) expectSameAsWalk(t *testing.T, what string, walk *refresherRig) {
	t.Helper()
	r.expectCutAsWalk(t, what, deliveryCut, walk)
}

// expectSelectedAsWalk is expectSameAsWalk over what a read of the evals selects
// (dispatch://INFRA-978, plan T19 path 1): the delivery and CI rows, the members and the stored
// figures of r, and of walk, but those of the repositories r records with no project
// (eval_days_rules), which no source reads any more. Such a repository keeps its rows and its rule
// once its source leaves it, and a whole walk under the settings, whose record never held it,
// holds none of its rows. Every stored figure of r is still the fold of the rows that stand. Where
// r records no such repository it is expectSameAsWalk.
func (r *refresherRig) expectSelectedAsWalk(t *testing.T, what string, walk *refresherRig) {
	t.Helper()
	left := map[string]bool{}
	for repo := range r.xmins(t, `select repo, '' from eval_days_rules where project_key is null`) {
		left[repo] = true
	}
	rows := func(of *refresherRig) map[string]DayRow {
		held := of.valuesOf(t, deliveryCut)
		maps.DeleteFunc(held, func(_ string, row DayRow) bool { return left[row.DeployRepo] })
		return held
	}
	members := func(of *refresherRig) map[string]string {
		held := of.memberLines(t)
		maps.DeleteFunc(held, func(key, _ string) bool { return left[strings.Fields(key)[2]] })
		return held
	}
	figures := func(stored map[string]figureRow) map[string]string {
		held := figureValuesOf(stored, deliveryCut)
		maps.DeleteFunc(held, func(line, _ string) bool { return left[strings.Trim(strings.Fields(line)[3], `"`)] })
		return held
	}
	if differ := sameValues(rows(r), rows(walk), rowFacts); len(differ) > 0 {
		t.Errorf("%s: the %s of the repositories a read selects differ from the whole walk's, first ones:\n\t%s", what, deliveryCut.name, strings.Join(differ, "\n\t"))
	}
	if differ := sameValues(members(r), members(walk), func(at string) string { return at }); len(differ) > 0 {
		t.Errorf("%s: the members of the repositories a read selects differ from the whole walk's, first ones:\n\t%s", what, strings.Join(differ, "\n\t"))
	}
	stored := r.storedFigures(t)
	expectTruth(t, what, stored, r.truthFigures(t))
	if differ := sameValues(figures(stored), figures(walk.storedFigures(t)), func(figures string) string { return figures }); len(differ) > 0 {
		t.Errorf("%s: the stored figures of the repositories a read selects differ from the whole walk's, first ones:\n\t%s", what, strings.Join(differ, "\n\t"))
	}
}

// expectCutAsWalk checks that r holds the day rows of cut, the members and the stored figures of
// cut walk holds, and that r's stored figures are the fold of its rows.
func (r *refresherRig) expectCutAsWalk(t *testing.T, what string, cut walkCut, walk *refresherRig) {
	t.Helper()
	if differ := sameValues(r.valuesOf(t, cut), walk.valuesOf(t, cut), rowFacts); len(differ) > 0 {
		t.Errorf("%s: the %s differ from the whole walk's, first ones:\n\t%s", what, cut.name, strings.Join(differ, "\n\t"))
	}
	if differ := sameValues(r.memberLines(t), walk.memberLines(t), func(at string) string { return at }); len(differ) > 0 {
		t.Errorf("%s: the members differ from the whole walk's, first ones:\n\t%s", what, strings.Join(differ, "\n\t"))
	}
	stored := r.storedFigures(t)
	expectTruth(t, what, stored, r.truthFigures(t))
	if differ := sameValues(figureValuesOf(stored, cut), figureValuesOf(walk.storedFigures(t), cut), func(figures string) string { return figures }); len(differ) > 0 {
		t.Errorf("%s: the stored figures differ from the whole walk's, first ones:\n\t%s", what, strings.Join(differ, "\n\t"))
	}
}

// rebuildChanges moves the change log's outbox into the log and answers how many eval_days
// changes of each eval the log holds after seq, failing t where one does not carry the rebuild's
// mark (delivery.EvalDaysWrittenByRebuild) or one eval logged more than one; who names the writer
// in a failure.
func (r *refresherRig) rebuildChanges(t *testing.T, seq int64, who string) map[string]int {
	t.Helper()
	if _, err := delivery.DrainPending(t.Context(), r.database.Pool); err != nil {
		t.Fatalf("drain the change log's outbox: %v", err)
	}
	changes, err := delivery.ChangesSince(t.Context(), r.database.Pool, seq, 100000)
	if err != nil {
		t.Fatalf("read the delivery changes after %d: %v", seq, err)
	}
	logged := map[string]int{}
	for _, one := range changes {
		if one.Kind != delivery.ChangeKindEvalDays || one.Ref == "" {
			continue
		}
		logged[one.Ref]++
		if one.RunKind != delivery.EvalDaysWrittenByRebuild {
			t.Errorf("the eval_days change of %s carries run_kind %q, want %q", one.Ref, one.RunKind, delivery.EvalDaysWrittenByRebuild)
		}
	}
	for evalID, count := range logged {
		if count > 1 {
			t.Errorf("%s logged %d eval_days changes of %s, want one", who, count, evalID)
		}
	}
	return logged
}

// TestASettingsChangeRewritesInOnePassWhatAWholeWalkWrites: two databases load one history and
// settle alike, the first walking two days a pass, so a walk begun again would leave days for later
// passes. Each change of a setting k8's phase D measured ("What each setting moves") is saved in
// both, in turn: a staging gate renamed to a job no run holds and then to one every run holds, and
// back; the staging deploy job renamed and back; the production job named as the staging gate's
// job, which moves the staging gate too (a name two cards follow counts for the first), and back;
// the apply step named, and cleared. One pass of the first then rewrites what the change moves and
// begins no walk, while the second begins its delivery walk again from no record of the settings
// its rows stand built under, and walks every day. After each, the two hold the same delivery and
// CI day rows, the same members and the same stored figures, the first's the fold of its rows;
// every eval whose rows moved is one settingsMoves names; and each, as the projects that read it
// read it (an owner key's under each project that reads the key, readerEvals), has exactly one
// eval_days change of the pass, and no other eval one, so an evals view hears of the change
// once. Then the project's source is moved to a repository with pull requests and no run, and
// back: the pass begins no walk, the repository no source reads any more keeps its rows as they
// stood (dispatch://INFRA-978, plan T19 path 1: which repositories a project reads is a selection),
// the read of the evals keyed by the deploy repository answers none of their rows and then the old
// repository's again, and the first still holds, of the repositories a read selects, what the
// second's whole walk under the new settings holds (expectSelectedAsWalk).
func TestASettingsChangeRewritesInOnePassWhatAWholeWalkWrites(t *testing.T) {
	t.Parallel()
	rewriting, deliveries := newSettingsRig(t, 2)
	walking, _ := newSettingsRig(t, walkBatch)
	compare := func(what string) {
		t.Helper()
		rewriting.expectSameAsWalk(t, what, walking)
	}
	compare("the first whole walk")

	original := deliveries.Settings
	api := deliveries.Repos[1]
	steps := []struct {
		name   string
		change func(*delivery.DeliverySettings)
	}{
		{"the staging gate renamed to a job no run holds", func(s *delivery.DeliverySettings) { s.StagingE2EJobName = new("staging-e2e / run-v2") }},
		{"the staging gate named as a job every run holds", func(s *delivery.DeliverySettings) { s.StagingE2EJobName = new("build / image") }},
		{"the staging gate named back", func(s *delivery.DeliverySettings) { s.StagingE2EJobName = original.StagingE2EJobName }},
		{"the staging deploy job renamed", func(s *delivery.DeliverySettings) { s.StagingApplyJobName = new("staging-release / apply-v2") }},
		{"the staging deploy job named back", func(s *delivery.DeliverySettings) { s.StagingApplyJobName = original.StagingApplyJobName }},
		{"the production job named as the staging gate's", func(s *delivery.DeliverySettings) {
			s.ProductionJobNames = []string{*original.StagingE2EJobName}
		}},
		{"the production job named back", func(s *delivery.DeliverySettings) { s.ProductionJobNames = original.ProductionJobNames }},
		{"the apply step named", func(s *delivery.DeliverySettings) { s.ProductionApplyStepName = new(settingsApplyStep) }},
		{"the apply step cleared", func(s *delivery.DeliverySettings) { s.ProductionApplyStepName = nil }},
	}
	settings := original
	for _, step := range steps {
		prev := settings
		step.change(&settings)
		slugs, _ := settingsMoves(prev, settings)
		rewriting.putSettings(t, settings, alice)
		walking.putSettings(t, settings, alice)

		seq, walk, before := rewriting.latestSeq(t), rewriting.walkXmin(t), rewriting.dayRows(t)
		if report, _ := rewriting.pass(t); report.walksLeft {
			t.Errorf("%s: the pass left a walk with days to build", step.name)
		}
		if rewriting.walkXmin(t) != walk {
			t.Errorf("%s: the pass began the delivery walk again", step.name)
		}
		moved, changed := movedEvals(before, rewriting.dayRows(t)), rewriting.changedEvals(t, seq)
		if len(moved) == 0 {
			t.Errorf("%s: no eval's rows moved, and the change moves %v", step.name, slugs)
		}
		for _, evalID := range moved {
			if slug := evalID[strings.LastIndex(evalID, "/")+1:]; !slices.Contains(slugs, slug) {
				t.Errorf("%s: %s's rows moved, and the change moves %v alone", step.name, evalID, slugs)
			}
		}
		// An owner key's rows (owners.go) log their change under each project that reads them, and
		// none where no project does.
		want := readerEvals(moved, rewriting.ownerReaders(t))
		if got := slices.Sorted(maps.Keys(changed)); !slices.Equal(got, want) || slices.ContainsFunc(got, func(evalID string) bool { return changed[evalID] != 1 }) {
			t.Errorf("%s: the pass logged the eval_days changes %v, want one of each eval whose rows moved, as its readers read it, %v", step.name, changed, want)
		}

		walking.exec(t, "forget the rules the rows stand built under", `delete from eval_days_rules`)
		walking.settle(t)
		compare(step.name)
		t.Logf("%s: one pass rewrote %v, one eval_days change each", step.name, moved)
	}

	held := rewriting.keyedRead(t, deliveries.Project, original.DeployRepo)
	if len(held) == 0 {
		t.Fatalf("the read of %s's evals keyed by the deploy repository answers no row under %s", deliveries.Project, original.DeployRepo)
	}
	for _, move := range []struct {
		name, repo string
		want       []string
	}{
		{"the deploy repository moved to one with no run", api, nil},
		{"the deploy repository moved back", original.DeployRepo, held},
	} {
		// The project's one source moves to another repository: the rows of the repository no source
		// reads any more stay as they stood, and the one it reads now, which holds no run, gets none,
		// in the page's commit, beginning no walk, as a whole walk under the moved source holds them.
		kept := map[string]map[string]string{}
		for _, other := range []string{api, original.DeployRepo} {
			kept[other] = rewriting.xmins(t, `select project_key || ' ' || eval_id || ' ' || series || ' ' || repo || ' ' || day::text, xmin::text
				from eval_days where deploy_repo = '`+other+`'`)
		}
		settings.DeployRepo = move.repo
		rewriting.putSettings(t, settings, alice)
		walking.putSettings(t, settings, alice)
		walk := rewriting.walkXmin(t)
		if report, _ := rewriting.pass(t); report.walksLeft {
			t.Errorf("%s: the pass left a walk with days to build", move.name)
		}
		if rewriting.walkXmin(t) != walk {
			t.Errorf("%s: the pass began the delivery walk again", move.name)
		}
		for _, other := range []string{api, original.DeployRepo} {
			if other == move.repo {
				continue
			}
			now := rewriting.xmins(t, `select project_key || ' ' || eval_id || ' ' || series || ' ' || repo || ' ' || day::text, xmin::text
				from eval_days where deploy_repo = '`+other+`'`)
			if differ := sameValues(now, kept[other], func(xmin string) string { return "written by " + xmin }); len(differ) > 0 {
				t.Errorf("%s: %s, which no source reads, did not keep its rows as they stood, first ones:\n\t%s", move.name, other, strings.Join(differ, "\n\t"))
			}
		}
		if got := rewriting.keyedRead(t, deliveries.Project, move.repo); !slices.Equal(got, move.want) {
			t.Errorf("%s: the read of the evals keyed by the deploy repository answers %d rows, want %d", move.name, len(got), len(move.want))
		}
		walking.exec(t, "forget the rules the rows stand built under", `delete from eval_days_rules`)
		walking.settle(t)
		rewriting.expectSelectedAsWalk(t, move.name, walking)
		t.Logf("%s: the keyed evals read %d rows", move.name, len(move.want))
	}
}

// TestASettingsRewriteFoldsTheFirstPaintOnlyIfAllMarkedEvalsAreComputed covers two cuts with
// refolds still owed. The rewrite folds the standing computed eval as well as the staging gate
// it moves, but defers the paint of the cut whose standing mark names a logged eval.
func TestASettingsRewriteFoldsTheFirstPaintOnlyIfAllMarkedEvalsAreComputed(t *testing.T) {
	t.Parallel()
	r, deliveries := newSettingsHistory(t, walkBatch)
	project, repo := deliveries.Project, deliveries.DeployRepo
	r.logReviews(t, project, refresherToday.AddDate(0, 0, -1), repo)
	r.settle(t)

	own, named := staleCut{project: project}, staleCut{project: project, repo: repo}
	gate, other := EvalID(project, SlugStagingE2E), EvalID(project, SlugDeployFrequency)
	logged := EvalID(project, "review-latency")
	// Both cuts already owe a paint, just as after a mark that has not been refolded yet.
	r.exec(t, "leave first paints owed for a computed eval and a logged eval", `
		insert into eval_figure_cuts_stale (project_key, repo, generation, evals)
		values ($1, '', 1, array[$2::text]), ($1, $3, 1, array[$4::text])`, project, other, repo, logged)
	r.exec(t, "leave the computed eval's range figures older than its rows", `
		update eval_range_figures set oldest_updated_at = oldest_updated_at - interval '1 day'
		where project_key = $1 and repo = '' and eval_id = $2`, project, other)

	settings := deliveries.Settings
	settings.StagingE2EJobName = new("no-such-job")
	r.putSettings(t, settings, alice)
	r.pageAlone(t)

	marks := r.staleMarks(t)
	through := refresherToday.AddDate(0, 0, FigureLead)
	computed := []string{other, gate}
	mixed := []string{logged, gate}
	if mark := marks[own]; mark.generation != 2 || mark.ready == nil || !mark.ready.Equal(through) || mark.next != nil || !slices.Equal(mark.evals, computed) {
		t.Errorf("the rewrite's own cut has %s, want generation 2 with %v and its first paint folded", mark, computed)
	}
	if mark := marks[named]; mark.generation != 2 || mark.ready != nil || mark.next != nil || !slices.Equal(mark.evals, mixed) {
		t.Errorf("the rewrite's repository cut has %s, want generation 2 with %v and its first paint owed", mark, mixed)
	}
	expectPaintTruth(t, "the settings rewrite's computed first paint", through, map[staleCut][]string{own: computed}, r.storedFigures(t), r.truthFigures(t))
	want := map[staleCut][]string{own: computed, named: mixed}
	r.expectReads(t, "after the settings rewrite", want, readsOf(moveShapes()), func(cut staleCut) bool { return cut == own })
	r.wokenPass(t)
	if marks := r.staleMarks(t); len(marks) != 0 {
		t.Errorf("the refold left stale cuts %v, want none", marks)
	}
	expectTruth(t, "after the settings refold", r.storedFigures(t), r.truthFigures(t))
	r.expectReads(t, "after the settings refold", want, readsOf(moveShapes()), func(staleCut) bool { return true })
}

// dayRowXmins and memberXmins read the transaction that last wrote each day row and each member,
// by its key (xmins).
const (
	dayRowXmins = `select project_key || ' ' || eval_id || ' ' || deploy_repo || ' ' || series || ' ' || repo || ' ' || day::text, xmin::text from eval_days`
	memberXmins = `select project_key || ' ' || family || ' ' || deploy_repo || ' ' || row_key, xmin::text from eval_day_members`
)

// keyedRead is the day rows the eval list reads of project's evals keyed by the deploy repository
// where the delivery settings name deployRepo (DayWindowIn over every day through today), each as
// `<eval> <series> <day> n=<n>`, sorted.
func (r *refresherRig) keyedRead(t *testing.T, project, deployRepo string) []string {
	t.Helper()
	page, err := r.registry.Current(t.Context(), []string{project}, "", 100, 0)
	if err != nil {
		t.Fatalf("read the evals of %s: %v", project, err)
	}
	var keyed []Entry
	for _, entry := range page.Items {
		if KeyedByDeployRepo(entry.Definition) {
			keyed = append(keyed, entry)
		}
	}
	rows, err := DayWindowIn(t.Context(), r.database.Pool, []string{project}, keyed, DeployReposOf(project, deployRepo), nil,
		Range{From: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), To: r.now.AddDate(0, 0, 1)}, nil)
	if err != nil {
		t.Fatalf("read the keyed evals of %s under %s: %v", project, deployRepo, err)
	}
	labels := make([]string, len(rows))
	for i, row := range rows {
		labels[i] = fmt.Sprintf("%s %s %s n=%d", row.EvalID, row.Part.Series, row.Part.Day.Format(time.DateOnly), row.Part.N)
	}
	slices.Sort(labels)
	return labels
}

// TestASettingsChangeThatMovesNoEvalWritesNothing: over a settled history whose staging gate
// follows the production job, each change of a setting no day row reads (the two workflow paths,
// the population rule's authors and excluded repositories, the roll-up job), a production job name
// no run holds, listed beside the one that is, the production job names in another order, and the
// staging gate renamed from one name the production rule follows to the other (a name two cards
// follow counts for the first, the production card), logs its settings change, and the pass after
// it builds no delivery day (its report holds none: the rewrite records there each day it builds
// and writes, as the walk does), writes no day row, member or stored figure, logs no eval_days
// change of an eval, begins no walk, and leaves the rule the rows stand built under agreeing with
// the new settings on every field a day row reads. Where the change moves one of those fields, the
// pass logs one eval_days change of no project that the rules are recorded
// (delivery.SettingsRecorded), in the transaction that records them in eval_days_rules (a trigger
// of the test's own database notes the transaction of each), and none where it moves none. The
// same settings saved again by another person log no change at all (migration 20261120111107),
// and the pass after them writes nothing either.
func TestASettingsChangeThatMovesNoEvalWritesNothing(t *testing.T) {
	t.Parallel()
	r, deliveries := newSettingsRig(t, walkBatch)
	settings := deliveries.Settings
	settings.StagingE2EJobName = new(settings.ProductionJobNames[0])
	r.putSettings(t, settings, alice)
	r.settle(t)
	for _, statement := range []string{
		`create table evals_test_recorded (txid bigint not null, what text not null)`,
		`create function evals_test_recorded() returns trigger language plpgsql as $$
		begin
			insert into evals_test_recorded values (txid_current(), tg_argv[0]);
			return null;
		end $$`,
		`create trigger evals_test_recorded after insert on delivery_changes_pending for each row
			when (new.ref = '` + delivery.SettingsRecordedRef + `') execute function evals_test_recorded('change')`,
		`create trigger evals_test_recorded after insert or update on eval_days_rules for each row
			execute function evals_test_recorded('settings')`,
	} {
		r.exec(t, "note the transactions that record the settings", statement)
	}
	for _, change := range []struct {
		name          string
		change        func(*delivery.DeliverySettings)
		actor         model.Actor
		logs, records bool
	}{
		{"the deploy workflow's path", func(s *delivery.DeliverySettings) { s.DeployWorkflowPath = ".github/workflows/deploy-next.yml" }, alice, true, false},
		{"the PR-checks workflow's path", func(s *delivery.DeliverySettings) { s.PRChecksWorkflowPath = ".github/workflows/pr-checks-next.yml" }, alice, true, false},
		{"one population author fewer", func(s *delivery.DeliverySettings) {
			s.PopulationAuthors = s.PopulationAuthors[:len(s.PopulationAuthors)-1]
		}, alice, true, false},
		{"one excluded repository more", func(s *delivery.DeliverySettings) { s.ExcludedRepos = []string{"acme/elsewhere"} }, alice, true, false},
		{"the roll-up job renamed", func(s *delivery.DeliverySettings) { s.PRChecksRollupJobName = new("checks-complete-v2") }, alice, true, false},
		{"a production job name no run holds", func(s *delivery.DeliverySettings) {
			s.ProductionJobNames = append(slices.Clone(s.ProductionJobNames), "production-release / apply-v2")
		}, alice, true, true},
		{"the production job names in another order", func(s *delivery.DeliverySettings) {
			s.ProductionJobNames = slices.Clone(s.ProductionJobNames)
			slices.Reverse(s.ProductionJobNames)
		}, alice, true, true},
		{"the staging gate renamed between two names the production rule follows", func(s *delivery.DeliverySettings) {
			s.StagingE2EJobName = new(s.ProductionJobNames[0])
		}, alice, true, true},
		{"the same settings saved by another person", func(*delivery.DeliverySettings) {}, implementer, false, false},
	} {
		change.change(&settings)
		seq, walk, before := r.latestSeq(t), r.walkXmin(t), r.writtenState(t)
		r.putSettings(t, settings, change.actor)
		changes, err := delivery.ChangesSince(t.Context(), r.database.Pool, seq, 100)
		if err != nil {
			t.Fatalf("read the changes after %d: %v", seq, err)
		}
		logged := slices.ContainsFunc(changes, func(c delivery.Change) bool { return c.Kind == delivery.ChangeKindSettings })
		if logged != change.logs {
			t.Errorf("%s: a settings change logged is %t, want %t (%+v)", change.name, logged, change.logs, changes)
		}

		report, _ := r.pass(t)
		if built := builtDeliveryDays(report); len(built) > 0 {
			t.Errorf("%s: the pass built the delivery days %v, want none", change.name, built)
		}
		r.expectUnwritten(t, change.name, before)
		if changes, err = delivery.ChangesSince(t.Context(), r.database.Pool, seq, 1000); err != nil {
			t.Fatalf("read the changes after %d: %v", seq, err)
		}
		var words, others []delivery.Change
		for _, one := range changes {
			switch {
			case one.Kind != delivery.ChangeKindEvalDays:
			case delivery.SettingsRecorded(one):
				words = append(words, one)
			default:
				others = append(others, one)
			}
		}
		if len(others) > 0 {
			t.Errorf("%s: the pass logged the eval_days changes %+v, want none of an eval", change.name, others)
		}
		want := 0
		if change.records {
			want = 1
		}
		if len(words) != want {
			t.Errorf("%s: the pass logged %d changes that the settings are recorded (%+v), want %d", change.name, len(words), words, want)
		}
		// The change is logged by the transaction that records the settings.
		txs := map[string][]string{}
		rows, err := r.database.Pool.Query(t.Context(), `with taken as (delete from evals_test_recorded returning txid, what) select what, txid::text from taken`)
		if err != nil {
			t.Fatalf("read the transactions that recorded the settings: %v", err)
		}
		var what, txid string
		if _, err := pgx.ForEachRow(rows, []any{&what, &txid}, func() error {
			txs[what] = append(txs[what], txid)
			return nil
		}); err != nil {
			t.Fatalf("read the transactions that recorded the settings: %v", err)
		}
		if len(txs["change"]) != want || want == 1 && !slices.Contains(txs["settings"], txs["change"][0]) {
			t.Errorf("%s: the change that the rules are recorded was logged by the transactions %v, and eval_days_rules written by %v", change.name, txs["change"], txs["settings"])
		}
		if r.walkXmin(t) != walk {
			t.Errorf("%s: the pass began the delivery walk again", change.name)
		}
		recorded, err := r.registry.readBuiltUnder(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		wantRule := settings
		wantRule.Project = deliveries.Project
		if held, found := recorded[delivery.RuleKey(settings.DeployRepo)]; !found || !RecordedOf(held.rule).same(RecordedOf(wantRule)) {
			t.Fatalf("%s: the rows stand built under %+v, want the new settings, production jobs %v", change.name, recorded, settings.ProductionJobNames)
		}
	}
}

// TestAProductionRuleChangeSendsOnlyTheMembersItMoves: over a settled history, the apply step
// named moves the deploys whose step was skipped out of production, so the pull requests they
// shipped ship with a later deploy and those deploys count for other projects; the rewrite sends
// eval_day_members (as a trigger of the test's own database records each row an insert or a
// delete is handed) exactly the members whose day, repository or shipping run moved, or that are
// new, and deletes exactly those the days no longer hold: none of the members that stand.
func TestAProductionRuleChangeSendsOnlyTheMembersItMoves(t *testing.T) {
	t.Parallel()
	r, deliveries := newSettingsRig(t, walkBatch)
	if owed := r.count(t, `select count(*) from eval_days_owed`); owed != 0 {
		t.Fatalf("the settled history owes %d days a rewrite, which the pass would write with their members", owed)
	}
	for _, statement := range []string{
		`create table evals_test_members_sent (op text not null, member text not null)`,
		`create function evals_test_members_sent() returns trigger language plpgsql as $$
		begin
			if tg_op = 'DELETE' then
				insert into evals_test_members_sent values ('delete', old.project_key || ' ' || old.family || ' ' || old.deploy_repo || ' ' || old.row_key);
				return old;
			end if;
			insert into evals_test_members_sent values ('insert', new.project_key || ' ' || new.family || ' ' || new.deploy_repo || ' ' || new.row_key);
			return new;
		end $$`,
		`create trigger evals_test_members_sent before insert or delete on eval_day_members
			for each row execute function evals_test_members_sent()`,
	} {
		r.exec(t, "record the members the writes are handed", statement)
	}
	before := r.memberLines(t)
	settings := deliveries.Settings
	settings.ProductionApplyStepName = new(settingsApplyStep)
	r.putSettings(t, settings, alice)
	r.pass(t)
	after := r.memberLines(t)

	sent := map[string][]string{}
	rows, err := r.database.Pool.Query(t.Context(), `select op, member from evals_test_members_sent`)
	if err != nil {
		t.Fatalf("read the members sent: %v", err)
	}
	var op, member string
	if _, err := pgx.ForEachRow(rows, []any{&op, &member}, func() error {
		sent[op] = append(sent[op], member)
		return nil
	}); err != nil {
		t.Fatalf("read the members sent: %v", err)
	}
	var moved, gone []string
	standing := 0
	for key, at := range after {
		if was, held := before[key]; !held || was != at {
			moved = append(moved, key)
		} else {
			standing++
		}
	}
	for key := range before {
		if _, kept := after[key]; !kept {
			gone = append(gone, key)
		}
	}
	slices.Sort(moved)
	slices.Sort(gone)
	slices.Sort(sent["insert"])
	slices.Sort(sent["delete"])
	if !slices.Equal(sent["insert"], moved) {
		t.Errorf("the rewrite sent %d members to its upsert, want the %d that moved:\n\tsent %v\n\tmoved %v",
			len(sent["insert"]), len(moved), sent["insert"][:min(len(sent["insert"]), 10)], moved[:min(len(moved), 10)])
	}
	if !slices.Equal(sent["delete"], gone) {
		t.Errorf("the rewrite deleted the members %v, want those its days no longer hold, %v", sent["delete"], gone)
	}
	if len(moved) == 0 || standing <= len(moved) {
		t.Errorf("the apply step moved %d members and left %d standing, want some moved and more standing", len(moved), standing)
	}
	t.Logf("the apply step moved %d, deleted %d and left %d of %d members standing; the rewrite sent the moved and the deleted alone",
		len(moved), len(gone), standing, len(before))
}

// TestTheMembersDiffIsTheSameOnAnyNumberOfShards: movedMembersOn answers, on one shard and on each
// count up to nine, exactly the members built moves (to another day, repository or shipping run,
// or new) and exactly those stored on a day written that built does not hold, each in the byte
// order of their keys: none that stands, and none stored on a day not written. The members stand
// on 7,000 days in a row from 1969-12-20, so every shard holds some, and the first twelve, one of
// each kind or more, stand before the Unix epoch. It is red where the shards lose a member,
// answer one twice or answer it out of order.
func TestTheMembersDiffIsTheSameOnAnyNumberOfShards(t *testing.T) {
	t.Parallel()
	stored, built, written := map[memberKey]memberAt{}, map[memberKey]memberAt{}, map[projectDay]bool{}
	var wantMoved, wantGone []memberKey
	first := time.Date(1969, 12, 20, 0, 0, 0, 0, time.UTC)
	for i := range 7_000 {
		day := first.AddDate(0, 0, i)
		key := memberKey{project: []string{"ACME", "MIXED"}[i%2], family: []string{KindDelivery, KindCI}[i/2%2],
			deployRepo: "acme/deliv-api", rowKey: PullRequestMember("acme/deliv-api", i)}
		at := memberAt{day: day, repo: "acme/deliv-api", shippedBy: RunMember("acme/deliv-api", int64(i/5))}
		moved := at
		switch i % 7 {
		case 0:
			stored[key], built[key] = at, at
		case 1:
			moved.day = day.AddDate(0, 0, 2)
		case 2:
			moved.repo = "acme/deliv-web"
		case 3:
			moved.shippedBy = RunMember("acme/deliv-api", int64(i))
		case 4:
			built[key] = at
			wantMoved = append(wantMoved, key)
		case 5:
			stored[key] = at
			wantGone = append(wantGone, key)
		case 6:
			// A project no day written holds.
			key.project = "OTHER"
			stored[key] = at
		}
		if i%7 >= 1 && i%7 <= 3 {
			stored[key], built[key] = at, moved
			wantMoved = append(wantMoved, key)
		}
		if i%7 != 6 {
			written[projectDay{project: key.project, day: day}] = true
			written[projectDay{project: key.project, day: moved.day}] = true
		}
	}
	slices.SortFunc(wantMoved, compareMemberKeys)
	slices.SortFunc(wantGone, compareMemberKeys)
	for shards := 1; shards <= 9; shards++ {
		moved, gone := movedMembersOn(stored, built, written, shards)
		if !slices.Equal(moved, wantMoved) {
			t.Errorf("on %d shards %d members moved, want the %d built moves in key order", shards, len(moved), len(wantMoved))
		}
		if !slices.Equal(gone, wantGone) {
			t.Errorf("on %d shards %d members go, want the %d stored on a day written that built does not hold, in key order", shards, len(gone), len(wantGone))
		}
	}
	t.Logf("%d stored and %d built members: %d moved and %d gone on each count of shards", len(stored), len(built), len(wantMoved), len(wantGone))
}

// TestAProductionRuleChangeSendsOnlyTheDayRowsItMoves: over a settled history, the apply step
// named moves the deploys whose step was skipped out of production; the rewrite sends eval_days
// (as a trigger of the test's own database records each row an insert, and so an upsert, or a
// delete is handed) exactly the rows whose values moved or that are new, and deletes exactly those
// the days no longer hold: none of the rows that stand, which the rewrite builds all the same.
func TestAProductionRuleChangeSendsOnlyTheDayRowsItMoves(t *testing.T) {
	t.Parallel()
	r, deliveries := newSettingsRig(t, walkBatch)
	for _, statement := range []string{
		`create table evals_test_rows_sent (op text not null, project_key text not null, eval_id text not null, deploy_repo text not null,
			series text not null, repo text not null, day date not null)`,
		`create function evals_test_rows_sent() returns trigger language plpgsql as $$
		begin
			if tg_op = 'DELETE' then
				insert into evals_test_rows_sent values ('delete', old.project_key, old.eval_id, old.deploy_repo, old.series, old.repo, old.day);
				return old;
			end if;
			insert into evals_test_rows_sent values ('insert', new.project_key, new.eval_id, new.deploy_repo, new.series, new.repo, new.day);
			return new;
		end $$`,
		`create trigger evals_test_rows_sent before insert or delete on eval_days for each row execute function evals_test_rows_sent()`,
	} {
		r.exec(t, "record the day rows the writes are handed", statement)
	}
	before := r.dayRows(t)
	settings := deliveries.Settings
	settings.ProductionApplyStepName = new(settingsApplyStep)
	r.putSettings(t, settings, alice)
	r.exec(t, "forget the rows the setup was handed", `delete from evals_test_rows_sent`)
	r.pass(t)
	after := r.dayRows(t)

	sent := map[string][]string{}
	rows, err := r.database.Pool.Query(t.Context(), `select op, project_key, eval_id, deploy_repo, series, repo, day from evals_test_rows_sent`)
	if err != nil {
		t.Fatalf("read the day rows sent: %v", err)
	}
	var op string
	var row DayRow
	if _, err := pgx.ForEachRow(rows, []any{&op, &row.ProjectKey, &row.EvalID, &row.DeployRepo, &row.Series, &row.Repo, &row.Day}, func() error {
		sent[op] = append(sent[op], rowKey(row))
		return nil
	}); err != nil {
		t.Fatalf("read the day rows sent: %v", err)
	}
	var moved, gone []string
	standing := 0
	for key, now := range after {
		if was, held := before[key]; !held || !was.UpdatedAt.Equal(now.UpdatedAt) {
			moved = append(moved, key)
		} else {
			standing++
		}
	}
	for key := range before {
		if _, kept := after[key]; !kept {
			gone = append(gone, key)
		}
	}
	slices.Sort(moved)
	slices.Sort(gone)
	slices.Sort(sent["insert"])
	slices.Sort(sent["delete"])
	if !slices.Equal(sent["insert"], moved) {
		t.Errorf("the rewrite sent %d day rows to its upsert, want the %d that moved:\n\tsent %v\n\tmoved %v",
			len(sent["insert"]), len(moved), sent["insert"][:min(len(sent["insert"]), 10)], moved[:min(len(moved), 10)])
	}
	if !slices.Equal(sent["delete"], gone) {
		t.Errorf("the rewrite deleted the day rows %v, want those its days no longer hold, %v", sent["delete"], gone)
	}
	if len(moved) == 0 || standing <= len(moved) {
		t.Errorf("the apply step moved %d day rows and left %d standing, want some moved and more standing", len(moved), standing)
	}
	t.Logf("the apply step moved %d day rows, deleted %d and left %d of %d standing; the rewrite sent the moved and the deleted alone",
		len(moved), len(gone), standing, len(before))
}

// TestTheDeployHistoryReadForContainmentBuildsEveryDayTheFullReadBuilds: a settings rewrite reads
// of each deploy run the fields it reads alone (delivery.ReadDeployHistoryForContainment), and
// builds of them what it builds of the whole runs ReadHistoryRows reads of the same history. Over
// a settled history whose deploy runs hold runs stored before created_at or event were, runs run
// by hand, re-run after their creation and in progress, under the rule before the apply step is
// named and the rule after: the same containment (historyOf: each run's apply, each pull request's
// first shipping apply), the same owner keys (historyOwners), and each day's rows and members of
// each project or owner key either day counts an item for (repoHistory.deliveryDay,
// deliveryRead.Rows); and between the two rules, the same days moved (movedDeliveryDays) and the
// same stored members kept as push runs (keepPushRuns).
func TestTheDeployHistoryReadForContainmentBuildsEveryDayTheFullReadBuilds(t *testing.T) {
	t.Parallel()
	r, deliveries := newSettingsRig(t, walkBatch)
	ctx, pool, repo := t.Context(), r.database.Pool, deliveries.DeployRepo
	for _, edit := range []struct{ what, statement string }{
		{"store some runs before created_at was", `update delivery_runs set created_at = null where repo = $1 and kind = 'deploy' and run_id % 7 = 1`},
		{"run some by hand", `update delivery_runs set event = 'workflow_dispatch' where repo = $1 and kind = 'deploy' and run_id % 7 = 2`},
		{"store some before event was", `update delivery_runs set event = null where repo = $1 and kind = 'deploy' and run_id % 7 = 3`},
		{"re-run some after their creation", `update delivery_runs set started_at = started_at + interval '90 minutes' where repo = $1 and kind = 'deploy' and run_id % 7 = 4`},
		{"leave some in progress", `update delivery_runs set completed_at = null, conclusion = null where repo = $1 and kind = 'deploy' and run_id % 7 = 5`},
	} {
		r.exec(t, edit.what, edit.statement, repo)
	}
	settings := deliveries.Settings
	stepped := settings
	stepped.ProductionApplyStepName = new(settingsApplyStep)
	before, after := measures.DeployCards(settings), measures.DeployCards(stepped)
	// The names rewriteSettings reads the jobs of for this change.
	judged := slices.Compact(slices.Sorted(slices.Values(slices.Concat(settings.Production().JudgedJobNames(), stepped.Production().JudgedJobNames(),
		measures.DeployCardJobNames(before), measures.DeployCardJobNames(after)))))
	full, err := delivery.ReadHistoryRows(ctx, pool, []string{repo}, judged, refresherToday.AddDate(0, 0, 1))
	if err != nil {
		t.Fatalf("read the whole history: %v", err)
	}
	narrow, _, err := delivery.ReadDeployHistoryForContainment(ctx, pool, []string{repo}, judged, rewriteHistoryReaders, rewriteRunsPerRead)
	if err != nil {
		t.Fatalf("read the history for containment: %v", err)
	}
	prs := full.PullRequests
	attribute, err := readAttribution(ctx, r.registry, prs, nil)
	if err != nil {
		t.Fatalf("read the attribution of the history's pull requests: %v", err)
	}
	kept, err := readDeployRepos(ctx, pool)
	if err != nil {
		t.Fatalf("read the kept repositories: %v", err)
	}
	at := slices.IndexFunc(kept, func(one keptRepo) bool { return one.rule.DeployRepo == repo && one.deploys })
	if at < 0 {
		t.Fatalf("no kept repository is %s with its deploy runs: %+v", repo, kept)
	}
	since, byDay := kept[at].since, prsByMergeDay(prs)
	var got, want [2]repoHistory
	for i, rule := range []delivery.DeliverySettings{settings, stepped} {
		one := keptRepo{deploys: true, since: since, rule: rule}
		got[i], want[i] = historyOf(one, narrow[repo], prs), historyOf(one, full.Deploys[repo], prs)
		if len(want[i].applied) == 0 || !slices.ContainsFunc(want[i].containing, func(apply *delivery.Apply) bool { return apply != nil }) || len(want[i].pushesByDay) == 0 {
			t.Fatalf("under rule %d the whole history holds %d deploys, %d of them shipping pull requests, and %d days of push runs: want some of each",
				i, len(want[i].applied), len(want[i].shipped), len(want[i].pushesByDay))
		}
		if !reflect.DeepEqual(got[i].containment, want[i].containment) {
			t.Errorf("under rule %d the history for containment judges the deploys %v, the whole history %v", i, got[i].applied, want[i].applied)
		}
		if owners, wantOwners := historyOwners(&got[i], prs, attribute), historyOwners(&want[i], prs, attribute); !slices.Equal(owners, wantOwners) {
			t.Errorf("under rule %d the history for containment counts the owner keys %v, the whole history %v", i, owners, wantOwners)
		}
		rows, members := 0, 0
		for day := since; !day.After(refresherToday); day = day.AddDate(0, 0, 1) {
			days := []DeliveryDay{got[i].deliveryDay(day, prs, byDay, attribute), want[i].deliveryDay(day, prs, byDay, attribute)}
			for _, project := range dayProjects(deliveryRead{days: days}) {
				built := deliveryRead{Day: day, rules: []delivery.DeliverySettings{rule}, days: days[:1]}.Rows(project)
				wantBuilt := deliveryRead{Day: day, rules: []delivery.DeliverySettings{rule}, days: days[1:]}.Rows(project)
				if !reflect.DeepEqual(built, wantBuilt) {
					t.Errorf("under rule %d %s's day %s of the history for containment builds\n%+v\nof the whole history\n%+v",
						i, project, day.Format(time.DateOnly), built, wantBuilt)
				}
				rows, members = rows+len(wantBuilt.Rows), members+len(wantBuilt.Members)
			}
		}
		if rows == 0 || members == 0 {
			t.Fatalf("under rule %d the whole history's days build %d rows and %d members: want some of each", i, rows, members)
		}
	}
	slugs, _ := settingsMoves(settings, stepped)
	movedOf := func(history repoHistory, deploys delivery.RunsWithJobs) []time.Time {
		was := containmentOf(repo, deploys, prs, settings.Production())
		return movedDeliveryDays(&history, was, prs, before, after, slugs, since, refresherToday)
	}
	moved, wantMoved := movedOf(got[1], narrow[repo]), movedOf(want[1], full.Deploys[repo])
	if len(wantMoved) == 0 {
		t.Fatal("naming the apply step moves no day of the whole history: want some moved")
	}
	if !slices.Equal(moved, wantMoved) {
		t.Errorf("naming the apply step moves the days %v of the history for containment, %v of the whole history", moved, wantMoved)
	}
	// The CI family's stored members of every deploy run, and of a run no deploy run is (a PR-checks
	// run's).
	stored := map[memberKey]memberAt{}
	member := func(runID int64, started time.Time) {
		stored[memberKey{project: deliveries.Project, family: KindCI, deployRepo: repo, rowKey: RunMember(repo, runID)}] = memberAt{day: measures.Midnight(started), repo: repo}
	}
	for _, run := range full.Deploys[repo].Runs {
		member(run.RunID, run.StartedAt)
	}
	member(1, refresherToday)
	pushes, wantPushes := maps.Clone(stored), maps.Clone(stored)
	keepPushRuns(pushes, narrow)
	keepPushRuns(wantPushes, full.Deploys)
	if len(wantPushes) == 0 || len(wantPushes) == len(stored) {
		t.Fatalf("the whole history keeps %d of %d stored members as push runs: want some kept and some dropped", len(wantPushes), len(stored))
	}
	if !maps.Equal(pushes, wantPushes) {
		t.Errorf("the history for containment keeps %d stored members as push runs, the whole history %d", len(pushes), len(wantPushes))
	}
}

// TestOnlyTheSettingsRewritesEvalDaysChangesCarryItsMark: over a settled history, the eval_days
// changes of the passes that walked it carry no cause in run_kind, but the changes of no eval
// with which the first page publishes the projects' default repositories, which carry that
// publishing's mark (delivery.EvalDaysWrittenByDefaults); the pass after the apply step is named
// rewrites the evals that moves, and each eval_days change it logs carries the rewrite's mark
// (delivery.EvalDaysWrittenBySettingsRewrite), for which the Delivery page's live hub recomputes
// an evals view at once; and the ordinary pass after a merged pull request's opening moves an hour
// earlier rewrites its merge day and logs eval_days changes that carry none. Each pass's changes
// are read from the change log once a drain has moved the outbox's rows there.
func TestOnlyTheSettingsRewritesEvalDaysChangesCarryItsMark(t *testing.T) {
	t.Parallel()
	r, deliveries := newSettingsRig(t, walkBatch)
	// expect requires that the eval_days changes logged after seq are some, each with runKind.
	expect := func(what string, seq int64, runKind string) {
		t.Helper()
		if _, err := delivery.DrainPending(t.Context(), r.database.Pool); err != nil {
			t.Fatalf("drain the change log's outbox: %v", err)
		}
		changes, err := delivery.ChangesSince(t.Context(), r.database.Pool, seq, 100000)
		if err != nil {
			t.Fatalf("read the delivery changes after %d: %v", seq, err)
		}
		logged, carrying := 0, 0
		for _, change := range changes {
			if change.Kind != delivery.ChangeKindEvalDays {
				continue
			}
			if change.RunKind == delivery.EvalDaysWrittenByDefaults && (change.Ref == "" || delivery.JudgingMoved(change)) || delivery.SettingsRecorded(change) {
				// The page's publishing of the default repositories (evals.publishDefaults), or the
				// record of the rules the rows stand built under (recordRules, recordRule): a change of
				// no eval.
				continue
			}
			logged++
			if change.RunKind == runKind {
				carrying++
			} else {
				t.Errorf("%s: the eval_days change of %s carries run_kind %q, want %q", what, change.Ref, change.RunKind, runKind)
			}
		}
		if logged == 0 {
			t.Fatalf("%s logged no eval_days change", what)
		}
		t.Logf("%s logged %d eval_days changes, %d of them with run_kind %q", what, logged, carrying, runKind)
	}

	expect("the passes that walked the history", 0, "")

	seq := r.latestSeq(t)
	settings := deliveries.Settings
	settings.ProductionApplyStepName = new(settingsApplyStep)
	r.putSettings(t, settings, alice)
	r.pass(t)
	expect("the settings rewrite", seq, delivery.EvalDaysWrittenBySettingsRewrite)

	var opened *delivery.DeliveryPullRequest
	for i, pr := range deliveries.PullRequests {
		if pr.MergedAt != nil && pr.CreatedAt != nil && !pr.Partial && slices.Contains(settings.PopulationAuthors, pr.Author) {
			opened = &deliveries.PullRequests[i]
		}
	}
	if opened == nil {
		t.Fatal("the history holds no merged pull request of the population")
	}
	seq = r.latestSeq(t)
	r.exec(t, "open a merged pull request an hour earlier", `
		update delivery_pull_requests set created_at = created_at - interval '1 hour' where repo = $1 and number = $2
	`, opened.Repo, opened.Number)
	r.pass(t)
	expect("the ordinary pass after "+opened.Repo+"#"+strconv.Itoa(opened.Number)+" opened earlier", seq, "")
}

// historyJobReads is a tracer (storetest.Traced) that records each read of the history's jobs on
// the pool it traces: delivery.ReadDeployHistoryForContainment's read of the jobs of a
// repository's deploy runs by their ids (ListRunJobsForRuns), one statement for every
// rewriteRunsPerRead runs, with the job names it asks for and the rows it answers.
type historyJobReads struct {
	mu    sync.Mutex
	reads []historyJobRead
}

// historyJobRead is one read historyJobReads records.
type historyJobRead struct {
	names []string
	rows  int64
}

// historyJobReadAt marks the context of a recorded read with its index among the reads.
type historyJobReadAt struct{}

func (h *historyJobReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "from delivery_run_jobs") || !strings.Contains(data.SQL, "run_id = any($2)") || !strings.Contains(data.SQL, "name = any($3)") || len(data.Args) < 3 {
		return ctx
	}
	names, ok := data.Args[2].([]string)
	if !ok {
		return ctx
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reads = append(h.reads, historyJobRead{names: slices.Clone(names)})
	return context.WithValue(ctx, historyJobReadAt{}, len(h.reads)-1)
}

func (h *historyJobReads) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if index, ok := ctx.Value(historyJobReadAt{}).(int); ok {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.reads[index].rows = data.CommandTag.RowsAffected()
	}
}

// take answers the reads recorded since the last take, each of them ended, and forgets them.
func (h *historyJobReads) take() []historyJobRead {
	h.mu.Lock()
	defer h.mu.Unlock()
	taken := h.reads
	h.reads = nil
	return taken
}

// TestASettingsChangeReadsTheJobsOfTheCardsItMovesAlone: over a settled history, the pass after
// each change reads the history's jobs (historyJobReads, on the registry's pool) of the production
// rule's names and of the cards the change moves (settingsMoves) alone. The apply step named moves
// the production rule and with it every card: a push run counts for the projects of the deploy it
// is, which the rule's containment decides, so the read asks for every card's names. The staging
// gate renamed moves the gate alone, and the read asks for its old and new names and the
// production rule's, whose verdicts decide which projects each deploy counts for and so which rows
// each project's day holds, and not the staging deploy's.
// Each read is logged with the rows it answered beside those a read of both rules' names and of
// every card's under both settings answers.
func TestASettingsChangeReadsTheJobsOfTheCardsItMovesAlone(t *testing.T) {
	t.Parallel()
	r, deliveries := newSettingsRig(t, walkBatch)
	reads := &historyJobReads{}
	r.registry = r.tracedStore(t, reads)
	original := deliveries.Settings
	gate, deploy := *original.StagingE2EJobName, *original.StagingApplyJobName
	const renamed = "staging-e2e / run-v2"
	settings := original
	for _, change := range []struct {
		name   string
		change func(*delivery.DeliverySettings)
		// moves is the evals the change moves; asked the names the read asks for, and left those
		// of the cards it leaves, which it does not.
		moves, asked, left []string
	}{
		{"the apply step named", func(s *delivery.DeliverySettings) { s.ProductionApplyStepName = new(settingsApplyStep) },
			slices.Concat(leadTimeSlugs, []string{SlugDeployFrequency, SlugDeployRunSuccess, SlugProductionDeploy, SlugStagingE2E, SlugStagingDeploy}),
			slices.Concat(original.ProductionJobNames, []string{gate, deploy}), nil},
		{"the staging gate renamed", func(s *delivery.DeliverySettings) { s.StagingE2EJobName = new(renamed) },
			[]string{SlugStagingE2E}, slices.Concat(original.ProductionJobNames, []string{gate, renamed}), []string{deploy}},
	} {
		prev := settings
		change.change(&settings)
		moves := slices.Sorted(slices.Values(change.moves))
		if slugs, _ := settingsMoves(prev, settings); !slices.Equal(slugs, moves) {
			t.Fatalf("%s moves %v, and the check needs %v", change.name, slugs, moves)
		}
		r.putSettings(t, settings, alice)
		r.pass(t)
		taken := reads.take()
		if len(taken) != 1 {
			t.Fatalf("%s: the pass read the history's jobs %d times, want once, of %s, the one repository that holds deploy runs", change.name, len(taken), deliveries.DeployRepo)
		}
		read := taken[0]
		for _, name := range change.asked {
			if !slices.Contains(read.names, name) {
				t.Errorf("%s: the read of the history's jobs asks for %q, and not %q", change.name, read.names, name)
			}
		}
		for _, name := range change.left {
			if slices.Contains(read.names, name) {
				t.Errorf("%s: the read of the history's jobs asks for %q, among them %q, which only a card the change leaves follows (it answered %d rows)",
					change.name, read.names, name, read.rows)
			}
		}
		every := slices.Concat(prev.Production().JudgedJobNames(), settings.Production().JudgedJobNames(),
			measures.DeployCardJobNames(measures.DeployCards(prev)), measures.DeployCardJobNames(measures.DeployCards(settings)))
		all := r.count(t, `
			select count(*) from delivery_run_jobs
			where repo = $1 and name = any($2) and run_id in (select run_id from delivery_runs where repo = $1 and kind = 'deploy' and head_branch = 'main')
		`, deliveries.DeployRepo, every)
		t.Logf("%s: the read of the history's jobs asked for %q and answered %d rows; one of both rules' names and every card's answers %d",
			change.name, read.names, read.rows, all)
	}
}

// copyRuns writes, as runs of to, every run of from of kind with its jobs: the same ids, times,
// conclusions and jobs, so to holds runs of its own as from does.
func (r *refresherRig) copyRuns(t *testing.T, from, to string, kind delivery.DeliveryRunKind) {
	t.Helper()
	r.copyRunsBefore(t, from, to, kind, nil)
}

// copyRunsBefore is copyRuns of the runs of from that started before before alone (every run,
// where it is nil).
func (r *refresherRig) copyRunsBefore(t *testing.T, from, to string, kind delivery.DeliveryRunKind, before *time.Time) {
	t.Helper()
	r.exec(t, "copy the "+string(kind)+" runs of "+from+" to "+to, `
		insert into delivery_runs
		select (jsonb_populate_record(null::delivery_runs, to_jsonb(run) || jsonb_build_object('repo', $2::text))).*
		from delivery_runs run where run.repo = $1 and run.kind = $3 and ($4::timestamptz is null or run.started_at < $4)`, from, to, string(kind), before)
	r.exec(t, "copy the jobs of those runs", `
		insert into delivery_run_jobs
		select (jsonb_populate_record(null::delivery_run_jobs, to_jsonb(job) || jsonb_build_object('repo', $2::text))).*
		from delivery_run_jobs job join delivery_runs run on run.repo = job.repo and run.run_id = job.run_id
		where job.repo = $1 and run.kind = $3 and ($4::timestamptz is null or run.started_at < $4)`, from, to, string(kind), before)
}

// TestAProductionRuleChangeRewritesEachRepositoryThatHoldsDeploys: two databases load one history
// in which a second repository holds deploy runs of its own (the deploy repository's, copied) and a
// third PR-checks runs alone, and each walks it whole, so both keep the three repositories' rows of
// the evals that read the deploy repository. The apply step named moves the deploys whose step was
// skipped out of production in both repositories that hold deploy runs: the pass of the first
// rewrites the rows of each of them, writes no row and no member of the repository that holds
// PR-checks runs alone, and begins no walk; the first then holds what the second's whole walk under
// the new rule holds.
func TestAProductionRuleChangeRewritesEachRepositoryThatHoldsDeploys(t *testing.T) {
	t.Parallel()
	rigs := make([]*refresherRig, 2)
	var deliveries deliveryseed.Fixture
	for i := range rigs {
		rigs[i], deliveries = newSettingsRig(t, walkBatch)
		// Only source repositories are kept (dispatch://INFRA-978, D1): the project's sources read
		// the two repositories the runs are copied to, under the history's rule.
		readAlso(t, rigs[i], deliveries, deliveries.Repos[1], deliveries.Repos[2])
		rigs[i].copyRuns(t, deliveries.DeployRepo, deliveries.Repos[1], delivery.DeliveryRunKindDeploy)
		rigs[i].copyRuns(t, deliveries.DeployRepo, deliveries.Repos[2], delivery.DeliveryRunKindPRChecks)
		rigs[i].exec(t, "forget the rules the rows stand built under", `delete from eval_days_rules`)
		rigs[i].settle(t)
	}
	rewriting, walking := rigs[0], rigs[1]
	rewriting.expectSameAsWalk(t, "the first whole walk", walking)

	checksOnly := deliveries.Repos[2]
	ofChecksOnly := ` where deploy_repo = '` + checksOnly + `'`
	untouched, untouchedMembers := rewriting.xmins(t, dayRowXmins+ofChecksOnly), rewriting.xmins(t, memberXmins+ofChecksOnly)
	if len(untouched) == 0 || len(untouchedMembers) == 0 {
		t.Fatalf("%s holds %d rows and %d members, and the check needs some of each", checksOnly, len(untouched), len(untouchedMembers))
	}
	before, walk := rewriting.dayRows(t), rewriting.walkXmin(t)
	settings := deliveries.Settings
	settings.ProductionApplyStepName = new(settingsApplyStep)
	rewriting.putSettings(t, settings, alice)
	walking.putSettings(t, settings, alice)
	rewriting.pass(t)
	if rewriting.walkXmin(t) != walk {
		t.Error("the pass began the delivery walk again")
	}
	moved := map[string]int{}
	for _, row := range movedRows(before, rewriting.dayRows(t)) {
		moved[row.DeployRepo]++
	}
	if moved[deliveries.DeployRepo] == 0 || moved[deliveries.Repos[1]] == 0 || moved[checksOnly] != 0 {
		t.Errorf("the pass moved the rows of each deploy repository %v, want some of %s's and %s's and none of %s's",
			moved, deliveries.DeployRepo, deliveries.Repos[1], checksOnly)
	}
	show := func(xmin string) string { return "written by " + xmin }
	if differ := sameValues(rewriting.xmins(t, dayRowXmins+ofChecksOnly), untouched, show); len(differ) > 0 {
		t.Errorf("the pass wrote rows of %s, which holds no deploy run, first ones:\n\t%s", checksOnly, strings.Join(differ, "\n\t"))
	}
	if differ := sameValues(rewriting.xmins(t, memberXmins+ofChecksOnly), untouchedMembers, show); len(differ) > 0 {
		t.Errorf("the pass wrote members of %s, which holds no deploy run, first ones:\n\t%s", checksOnly, strings.Join(differ, "\n\t"))
	}
	walking.exec(t, "forget the rules the rows stand built under", `delete from eval_days_rules`)
	walking.settle(t)
	rewriting.expectSameAsWalk(t, "the apply step named", walking)
	t.Logf("the apply step moved rows of %v; %s's %d rows and %d members stand", moved, checksOnly, len(untouched), len(untouchedMembers))
}

// TestAProductionRuleChangeDuringTheFirstWalkRewritesWhatAWholeWalkWrites: a history whose passes
// walk two days each is walked by one pass, so the delivery walk has days left, and the apply step
// is then named. The pass after it rewrites every day of the evals the step moves, each day of the
// history among them (rewriteSettings, where the walk has not written today), as a whole walk
// under the step would write them, and the passes after it finish the walk; the database then
// holds what a second database whose first walk ran under the step holds.
func TestAProductionRuleChangeDuringTheFirstWalkRewritesWhatAWholeWalkWrites(t *testing.T) {
	t.Parallel()
	rewriting, deliveries := newSettingsHistory(t, 2)
	if report, _ := rewriting.pass(t); !report.walksLeft {
		t.Fatal("the first pass of a walk of two days a pass left no day to walk, and the check needs a walk with days left")
	}
	walking, _ := newSettingsHistory(t, walkBatch)
	settings := deliveries.Settings
	settings.ProductionApplyStepName = new(settingsApplyStep)
	rewriting.putSettings(t, settings, alice)
	walking.putSettings(t, settings, alice)
	report, _ := rewriting.pass(t)
	built := builtDeliveryDays(report)
	for day := measures.Midnight(deliveries.From); day.Before(refresherToday); day = day.AddDate(0, 0, 1) {
		if !slices.Contains(built, day.Format(time.DateOnly)) {
			t.Errorf("the pass after the step built the days %v, and not %s, a day of the history", built, day.Format(time.DateOnly))
		}
	}
	rewriting.settle(t)
	walking.settle(t)
	rewriting.expectSameAsWalk(t, "the apply step named during the first walk", walking)
}

// TestAPageWriteAfterARewriteOfEveryDayKeepsTheZeroRowsOfARepositoryItDidNotRewrite: two databases
// load one history in which a third repository, which a source of the project reads (only source
// repositories are kept, dispatch://INFRA-978 D1), holds PR-checks runs alone (the deploy
// repository's, copied), so pr-ci's rows are kept for it as the deploy repository, and walk it
// whole. A UTC day passes, so the delivery walk has not written the new today; then, in one page,
// the apply step is named and that repository's PR-checks runs of the history's third day are
// deleted, so the day holds no input of its pr-ci, whose series began before it. The pass's
// rewrite builds every day of the repositories that hold a deploy run (rewriteSettings), and the
// page then writes the third day: its pr-ci rows of the repository of PR-checks runs alone are
// zero rows (R12: a day with no input of a series begun reads 0), as a whole walk holds them. Red
// where the pass's later writes build by the first input days the rewrite built, which hold none
// of a repository it did not rewrite, and so delete those rows.
func TestAPageWriteAfterARewriteOfEveryDayKeepsTheZeroRowsOfARepositoryItDidNotRewrite(t *testing.T) {
	t.Parallel()
	rigs := make([]*refresherRig, 2)
	var deliveries deliveryseed.Fixture
	for i := range rigs {
		rigs[i], deliveries = newSettingsRig(t, walkBatch)
		readAlso(t, rigs[i], deliveries, deliveries.Repos[2])
		rigs[i].copyRuns(t, deliveries.DeployRepo, deliveries.Repos[2], delivery.DeliveryRunKindPRChecks)
		rigs[i].exec(t, "forget the rules the rows stand built under", `delete from eval_days_rules`)
		rigs[i].settle(t)
		rigs[i].now = rigs[i].now.AddDate(0, 0, 1)
	}
	rewriting, walking := rigs[0], rigs[1]
	checksOnly, third := deliveries.Repos[2], measures.Midnight(deliveries.From).AddDate(0, 0, 2)
	settings := deliveries.Settings
	settings.ProductionApplyStepName = new(settingsApplyStep)
	for _, r := range rigs {
		r.putSettings(t, settings, alice)
		r.exec(t, "delete "+checksOnly+"'s PR-checks runs of "+third.Format(time.DateOnly), `
			with gone as (
				delete from delivery_runs where repo = $1 and kind = $2 and started_at >= $3 and started_at < $4 returning run_id
			)
			delete from delivery_run_jobs where repo = $1 and run_id in (select run_id from gone)
		`, checksOnly, string(delivery.DeliveryRunKindPRChecks), third, third.AddDate(0, 0, 1))
	}
	rewriting.pass(t)
	walking.exec(t, "forget the rules the rows stand built under", `delete from eval_days_rules`)
	walking.settle(t)
	zeros := `select count(*) from eval_days where deploy_repo = $1 and day = $2 and repo = '' and n = 0 and eval_id like '%/' || $3`
	held, kept := walking.count(t, zeros, checksOnly, third, SlugPRCI), rewriting.count(t, zeros, checksOnly, third, SlugPRCI)
	if held == 0 {
		t.Fatalf("a whole walk holds no pr-ci zero row of %s on %s, and the check needs some", checksOnly, third.Format(time.DateOnly))
	}
	if kept != held {
		t.Errorf("the pass left %d pr-ci zero rows of %s on %s, and a whole walk holds %d", kept, checksOnly, third.Format(time.DateOnly), held)
	}
	rewriting.expectSameAsWalk(t, "the apply step named beside "+checksOnly+"'s runs of "+third.Format(time.DateOnly)+" deleted", walking)
	t.Logf("%s holds %d pr-ci zero rows on %s", checksOnly, kept, third.Format(time.DateOnly))
}

// builtDeliveryDays is the days of the delivery writes a pass's report holds, YYYY-MM-DD, each once
// and sorted: the days a settings rewrite built and wrote, which it records as the walk does.
func builtDeliveryDays(report refreshed) []string {
	days := map[string]bool{}
	for day := range report.days {
		if day.family == walkDelivery {
			days[day.day.Format(time.DateOnly)] = true
		}
	}
	return slices.Sorted(maps.Keys(days))
}

// writtenState is the transaction that last wrote each day row, each member and each stored
// figures row, by its key: what a pass that writes nothing leaves as it was.
type writtenState struct {
	rows, members, figures map[string]string
}

func (r *refresherRig) writtenState(t *testing.T) writtenState {
	t.Helper()
	figures := map[string]string{}
	for line, row := range r.storedFigures(t) {
		figures[line] = row.xmin
	}
	return writtenState{rows: r.xmins(t, dayRowXmins), members: r.xmins(t, memberXmins), figures: figures}
}

// expectUnwritten checks that r holds every day row, member and stored figures row before held,
// each as the transaction before names last wrote it, and no other.
func (r *refresherRig) expectUnwritten(t *testing.T, what string, before writtenState) {
	t.Helper()
	after := r.writtenState(t)
	show := func(written string) string { return "written by " + written }
	for _, table := range []struct {
		name          string
		before, after map[string]string
	}{
		{"day rows", before.rows, after.rows},
		{"members", before.members, after.members},
		{"stored figures", before.figures, after.figures},
	} {
		if differ := sameValues(table.after, table.before, show); len(differ) > 0 {
			t.Errorf("%s: the pass wrote %s, first ones:\n\t%s", what, table.name, strings.Join(differ, "\n\t"))
		}
	}
}

// deliveryState is what a database's delivery and CI evals hold: their day rows (valuesOf), the
// members and their stored figures (figureValuesOf), each of deliveryCut, none with the moment or
// the build of its write.
type deliveryState struct {
	rows    map[string]DayRow
	members map[string]string
	figures map[string]string
}

func (r *refresherRig) deliveryState(t *testing.T) deliveryState {
	t.Helper()
	return deliveryState{rows: r.valuesOf(t, deliveryCut), members: r.memberLines(t), figures: figureValuesOf(r.storedFigures(t), deliveryCut)}
}

// The jobs and the step of the history a series of production rule changes runs over
// (newRuleChangeRig): ruleSecondJob names the production job of every deploy run started on the
// history's second day, and no setting names it at first; ruleSecondStep is the apply step the
// production jobs of the runs started on its fourth day record, skipped on each whose run id is a
// multiple of 3; and no run holds a job of ruleNoRunJobs.
const (
	ruleSecondJob  = "production-release / apply-v2"
	ruleSecondStep = "tofu apply"
)

var ruleNoRunJobs = []string{"production-release / apply-v3", "production-release / apply-v4"}

// newRuleChangeRig is newSettingsRig's history with the production jobs of its second day named
// ruleSecondJob and those of its fourth day recording ruleSecondStep, walked whole again: a rule
// that names ruleSecondJob beside the first name moves the verdicts of the second day's runs alone,
// and each apply step those of the runs whose jobs record it alone.
func newRuleChangeRig(t *testing.T) (*refresherRig, deliveryseed.Fixture) {
	t.Helper()
	r, deliveries := newSettingsRig(t, walkBatch)
	second, fourth := deliveries.From.AddDate(0, 0, 1), deliveries.From.AddDate(0, 0, 3)
	r.exec(t, "name the production jobs of the second day "+ruleSecondJob, `
		update delivery_run_jobs job set name = $2
		from delivery_runs run
		where job.repo = $1 and job.name = $3 and run.repo = job.repo and run.run_id = job.run_id
			and run.started_at >= $4 and run.started_at < $5
	`, deliveries.DeployRepo, ruleSecondJob, deliveries.Settings.ProductionJobNames[0], second, second.AddDate(0, 0, 1))
	r.exec(t, "record the apply step of the fourth day's production jobs as "+ruleSecondStep, `
		update delivery_run_jobs job set apply_step = $2,
			apply_step_conclusion = case when job.run_id % 3 = 0 then 'skipped' else 'success' end
		from delivery_runs run
		where job.repo = $1 and job.apply_step is not null and run.repo = job.repo and run.run_id = job.run_id
			and run.started_at >= $3 and run.started_at < $4
	`, deliveries.DeployRepo, ruleSecondStep, fourth, fourth.AddDate(0, 0, 1))
	r.exec(t, "forget the rules the rows stand built under", `delete from eval_days_rules`)
	r.settle(t)
	return r, deliveries
}

// ruleChange is one change of a series of production rule changes: its kind and the settings it
// saves.
type ruleChange struct {
	kind     string
	settings delivery.DeliverySettings
}

// ruleChanges is a series of at least twelve changes of the production rule of settings, drawn by
// rng, in which each kind below is at least once: a name some run holds added (the first name or
// ruleSecondJob), a name no run holds added, a name removed, a name renamed, a name renamed to one
// no run holds, and the apply step set, changed and cleared (settingsApplyStep, ruleSecondStep).
// Each change is one its settings admit (a name removed from a rule of two names or more), and
// until every kind has been drawn, half of them, and every one after the twelfth, are of a kind not
// drawn yet where one is admitted.
func ruleChanges(t *testing.T, rng *rand.Rand, settings delivery.DeliverySettings) []ruleChange {
	t.Helper()
	held := []string{settings.ProductionJobNames[0], ruleSecondJob}
	steps := []string{settingsApplyStep, ruleSecondStep}
	absent := func(listed, from []string) []string {
		return slices.DeleteFunc(slices.Clone(from), func(name string) bool { return slices.Contains(listed, name) })
	}
	add := func(from []string) func(*delivery.DeliverySettings) bool {
		return func(s *delivery.DeliverySettings) bool {
			missing := absent(s.ProductionJobNames, from)
			if len(missing) == 0 {
				return false
			}
			s.ProductionJobNames = append(s.ProductionJobNames, missing[rng.IntN(len(missing))])
			return true
		}
	}
	rename := func(from []string) func(*delivery.DeliverySettings) bool {
		return func(s *delivery.DeliverySettings) bool {
			missing := absent(s.ProductionJobNames, from)
			if len(missing) == 0 {
				return false
			}
			s.ProductionJobNames[rng.IntN(len(s.ProductionJobNames))] = missing[rng.IntN(len(missing))]
			return true
		}
	}
	kinds := []struct {
		name   string
		change func(*delivery.DeliverySettings) bool
	}{
		{"a name some runs hold added", add(held)},
		{"a name no run holds added", add(ruleNoRunJobs)},
		{"a name removed", func(s *delivery.DeliverySettings) bool {
			if len(s.ProductionJobNames) < 2 {
				return false
			}
			i := rng.IntN(len(s.ProductionJobNames))
			s.ProductionJobNames = slices.Delete(s.ProductionJobNames, i, i+1)
			return true
		}},
		{"a name renamed", rename(slices.Concat(held, ruleNoRunJobs))},
		{"a name renamed to one no run holds", rename(ruleNoRunJobs)},
		{"the apply step set", func(s *delivery.DeliverySettings) bool {
			if s.ProductionApplyStepName != nil {
				return false
			}
			s.ProductionApplyStepName = new(steps[rng.IntN(len(steps))])
			return true
		}},
		{"the apply step changed", func(s *delivery.DeliverySettings) bool {
			if s.ProductionApplyStepName == nil {
				return false
			}
			other := steps[0]
			if *s.ProductionApplyStepName == other {
				other = steps[1]
			}
			s.ProductionApplyStepName = new(other)
			return true
		}},
		{"the apply step cleared", func(s *delivery.DeliverySettings) bool {
			if s.ProductionApplyStepName == nil {
				return false
			}
			s.ProductionApplyStepName = nil
			return true
		}},
	}
	var series []ruleChange
	drawn := map[string]bool{}
	for len(series) < 12 || len(drawn) < len(kinds) {
		if len(series) == 60 {
			t.Fatalf("60 changes left the kinds %v undrawn", drawn)
		}
		fresh := len(series) >= 12 || rng.IntN(2) == 0
		made := false
		for _, onlyFresh := range []bool{fresh, false} {
			for _, k := range rng.Perm(len(kinds)) {
				if made || onlyFresh && drawn[kinds[k].name] {
					continue
				}
				candidate := settings
				candidate.ProductionJobNames = slices.Clone(settings.ProductionJobNames)
				if kinds[k].change(&candidate) {
					settings, drawn[kinds[k].name], made = candidate, true, true
					series = append(series, ruleChange{kind: kinds[k].name, settings: candidate})
				}
			}
		}
	}
	return series
}

// TestASeededSeriesOfProductionRuleChangesRewritesWhatAWholeWalkWrites: two databases load one
// history (newRuleChangeRig) and walk it whole. A seeded series of at least twelve changes of the
// production rule (ruleChanges: a name some runs hold added, a name no run holds added, a name
// removed, a name renamed, a name renamed to one no run holds, and the apply step set, changed and
// cleared) is saved in both, one after another; the test prints the seed, and
// EVALS_RULE_CHANGES_SEED draws a series again. After each change one pass of the first rewrites
// what it moves, and the second walks every day again from no record of its rows' settings; the
// first then holds the same day rows, members and stored figures as the second (expectSameAsWalk).
// A change after which the whole walk holds what it held before moves no verdict and no card's
// part: its pass builds no day (its report holds none) and writes no day row, member or figure.
// Each change is logged with the days its pass built and the day rows it wrote.
func TestASeededSeriesOfProductionRuleChangesRewritesWhatAWholeWalkWrites(t *testing.T) {
	t.Parallel()
	seed := rand.Uint64()
	if given := os.Getenv("EVALS_RULE_CHANGES_SEED"); given != "" {
		parsed, err := strconv.ParseUint(given, 10, 64)
		if err != nil {
			t.Fatalf("EVALS_RULE_CHANGES_SEED=%q is no seed: %v", given, err)
		}
		seed = parsed
	}
	t.Logf("the series' seed is %d: EVALS_RULE_CHANGES_SEED=%d draws it again", seed, seed)
	rewriting, deliveries := newRuleChangeRig(t)
	walking, _ := newRuleChangeRig(t)
	rewriting.expectSameAsWalk(t, "the first whole walk", walking)
	series := ruleChanges(t, rand.New(rand.NewPCG(seed, 0)), deliveries.Settings)

	walked := walking.deliveryState(t)
	quiet := 0
	for index, change := range series {
		step := "no step"
		if change.settings.ProductionApplyStepName != nil {
			step = "the step " + *change.settings.ProductionApplyStepName
		}
		what := fmt.Sprintf("change %d, %s (production jobs %q, %s)", index+1, change.kind, change.settings.ProductionJobNames, step)
		rewriting.putSettings(t, change.settings, alice)
		walking.putSettings(t, change.settings, alice)
		rows, state := rewriting.dayRows(t), rewriting.writtenState(t)
		report, _ := rewriting.pass(t)
		built, written := builtDeliveryDays(report), len(movedRows(rows, rewriting.dayRows(t)))

		walking.exec(t, "forget the rules the rows stand built under", `delete from eval_days_rules`)
		walking.settle(t)
		rewriting.expectSameAsWalk(t, what, walking)
		// Nothing writes the walking rig's rows between its walk of one change and the next change's
		// settings, which write none.
		now := walking.deliveryState(t)
		if reflect.DeepEqual(now, walked) {
			quiet++
			if len(built) > 0 {
				t.Errorf("%s: the whole walk holds what it held before, and the pass built the days %v", what, built)
			}
			rewriting.expectUnwritten(t, what, state)
		}
		walked = now
		t.Logf("%s: the pass built %d days %v and wrote %d day rows", what, len(built), built, written)
	}
	if quiet == 0 {
		t.Errorf("every change of the series moved the whole walk's rows, and a name no run holds added moves none")
	}
}

// TestAProductionRuleThatShipsAnEarlierPullRequestFirstRewritesTheDaysUpToTheOldFirstDay: two
// databases load one history, its pull requests' attribution inputs left unread so the issue each
// row names is its attribution (leaveInputsUnread), under a production rule whose one job no run
// holds, and walk it whole: no deploy reaches production and no pull request ships, so the deploy
// repository's lead times hold no row and no first day. The rule then names the history's
// production job, under which
// the repository's first pull request ships first: containment ships every pull request merged
// before an apply's creation, so a rule that ships any ships the first, and the first shipped pull
// request moves earlier only from none. One pass of the first rewrites the change, and the lead
// times' rows of every day from the new first day up to the old one, which is none, so through
// today, are the second's whole walk's: today's zero rows among them, which no input of today moves
// (movedDeliveryDays' first days). The first then holds what the second's whole walk holds.
func TestAProductionRuleThatShipsAnEarlierPullRequestFirstRewritesTheDaysUpToTheOldFirstDay(t *testing.T) {
	t.Parallel()
	rigs := make([]*refresherRig, 2)
	var deliveries deliveryseed.Fixture
	for i := range rigs {
		rigs[i] = newRefresherRig(t)
		deliveries = deliverytest.Seed(t, rigs[i].database.Pool, deliveryseed.Spec{Days: 5})
		rigs[i].leaveInputsUnread(t)
		none := deliveries.Settings
		none.ProductionJobNames = []string{"production-release / apply-v0"}
		rigs[i].putSettings(t, none, alice)
		rigs[i].settle(t)
	}
	rewriting, walking := rigs[0], rigs[1]
	leadTimes := func(r *refresherRig) map[string]DayRow {
		rows := map[string]DayRow{}
		for key, row := range r.valuesOf(t, deliveryCut) {
			if row.DeployRepo == deliveries.DeployRepo && slices.Contains(leadTimeSlugs, slugOf(row.ProjectKey, row.EvalID)) {
				rows[key] = row
			}
		}
		return rows
	}
	if held := leadTimes(rewriting); len(held) > 0 {
		t.Fatalf("under a rule no run holds the lead times of %s hold %d rows, and the check needs none", deliveries.DeployRepo, len(held))
	}
	for _, r := range rigs {
		r.putSettings(t, deliveries.Settings, alice)
	}
	report, _ := rewriting.pass(t)
	walking.exec(t, "forget the rules the rows stand built under", `delete from eval_days_rules`)
	walking.settle(t)

	shipped := leadTimes(rewriting)
	if differ := sameValues(shipped, leadTimes(walking), rowFacts); len(differ) > 0 {
		t.Errorf("the lead times' rows differ from the whole walk's, first ones:\n\t%s", strings.Join(differ, "\n\t"))
	}
	var span daySpan
	for _, row := range shipped {
		span = span.widen(row.Day)
	}
	if !measures.Midnight(span.last).Equal(refresherToday) {
		t.Errorf("the lead times' rows end on %s, want today's zero rows, %s", span.last.Format(time.DateOnly), refresherToday.Format(time.DateOnly))
	}
	rewriting.expectSameAsWalk(t, "the history's production job named", walking)
	t.Logf("the lead times of %s hold %d rows from %s through %s; the pass built the days %v",
		deliveries.DeployRepo, len(shipped), span.first.Format(time.DateOnly), span.last.Format(time.DateOnly), builtDeliveryDays(report))
}

// TestAStagingGateRenamedToAJobSomePushRunsHoldRewritesWhatAWholeWalkWrites: two databases load
// one history in which the push runs of its first two days name their staging gate's job
// `staging-e2e / legacy`, which no card follows, and those after them whose run id is even
// `staging-e2e / run-v2`, and walk it whole. The staging gate is renamed to `staging-e2e / run-v2`,
// a job only some push runs hold. One pass of the first rewrites what the rename moves and builds
// none of the first two days, whose push runs hold no job either name follows, so the gate's part
// of each is the same under both, and no day whose rows it moves none of: the gate's series
// begins on the third day under both names, so no first day it moves earlier reaches a day after
// its moved ones, whatever first days the projects the deploy repository's pull requests count
// for hold (movedDeliveryDays). The first then holds what the second's whole walk holds.
func TestAStagingGateRenamedToAJobSomePushRunsHoldRewritesWhatAWholeWalkWrites(t *testing.T) {
	t.Parallel()
	const legacy, renamed = "staging-e2e / legacy", "staging-e2e / run-v2"
	rigs := make([]*refresherRig, 2)
	var deliveries deliveryseed.Fixture
	for i := range rigs {
		rigs[i], deliveries = newSettingsRig(t, walkBatch)
		rigs[i].exec(t, "name the staging gate's jobs anew", `
			update delivery_run_jobs job set name = case when run.started_at < $4 then $5::text else $6::text end
			from delivery_runs run
			where job.repo = $1 and job.name = $2 and run.repo = job.repo and run.run_id = job.run_id and run.kind = $3
				and (run.started_at < $4 or job.run_id % 2 = 0)
		`, deliveries.DeployRepo, *deliveries.Settings.StagingE2EJobName, string(delivery.DeliveryRunKindDeploy),
			deliveries.From.AddDate(0, 0, 2), legacy, renamed)
		rigs[i].exec(t, "forget the rules the rows stand built under", `delete from eval_days_rules`)
		rigs[i].settle(t)
	}
	rewriting, walking := rigs[0], rigs[1]
	rewriting.expectSameAsWalk(t, "the first whole walk", walking)
	settings := deliveries.Settings
	settings.StagingE2EJobName = new(renamed)
	rewriting.putSettings(t, settings, alice)
	walking.putSettings(t, settings, alice)
	before := rewriting.dayRows(t)
	report, _ := rewriting.pass(t)
	built, third := builtDeliveryDays(report), deliveries.From.AddDate(0, 0, 2).Format(time.DateOnly)
	if len(built) == 0 || built[0] < third {
		t.Errorf("the pass built the days %v, want some and none before %s", built, third)
	}
	moved := movedRows(before, rewriting.dayRows(t))
	days := map[string]bool{}
	for _, row := range moved {
		days[row.Day.Format(time.DateOnly)] = true
	}
	for _, day := range built {
		if !days[day] {
			t.Errorf("the pass built %s, a day whose rows the rename moves none of (it built %v and moved the rows of %v)", day, built, slices.Sorted(maps.Keys(days)))
		}
	}
	walking.exec(t, "forget the rules the rows stand built under", `delete from eval_days_rules`)
	walking.settle(t)
	rewriting.expectSameAsWalk(t, "the staging gate renamed to a job some push runs hold", walking)
	t.Logf("the staging gate renamed to %s: the pass built the days %v and wrote %d day rows", renamed, built, len(moved))
}

// TestAParallelFoldOfTheStoredFiguresWritesWhatOneWorkerWrites: over a settled history of thirty
// days, foldMovedDays folds the stored figures of every day of every eval, cut and deploy
// repository of a project that holds a listed row it reads (its own rows, repo "", and each
// repository's, its own or an owner key's it reads, eval_project_owners), once on one worker and
// once on figureFoldWorkers, and the two answer the same rows, byte for byte, in the order
// writeFigures sends them (sortByKey): a group's folds share its rows and parts and write into
// neither (figurePlan.fold). Run it under -race, by name, which fails a fold that writes into what
// the others read. The history holds no row stored under legionfacts.DefaultRepo, so each row's
// cut is its repository.
func TestAParallelFoldOfTheStoredFiguresWritesWhatOneWorkerWrites(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	deliveries := deliverytest.Seed(t, r.database.Pool, deliveryseed.Spec{Days: 30})
	r.settle(t)
	ctx, project := t.Context(), deliveries.Project
	scope, folded, err := readFigureScope(ctx, r.database.Pool, r.build, project)
	if err != nil || !folded {
		t.Fatalf("read how far the figures of %s are folded: folded %t, %v", project, folded, err)
	}
	entries, err := readEntries(ctx, r.database.Pool, project, nil)
	if err != nil {
		t.Fatalf("read the evals of %s: %v", project, err)
	}
	rows, err := r.database.Pool.Query(ctx, `
		select distinct o.project_key || substr(d.eval_id, length(o.owner) + 1), d.deploy_repo, d.repo, d.day
		from eval_project_owners o join eval_days d on d.project_key = o.owner
		where o.project_key = $1 and d.listed and d.day < $2
	`, project, scope.through)
	if err != nil {
		t.Fatalf("read the days of %s's listed rows: %v", project, err)
	}
	moved := map[figureGroupKey]map[time.Time]bool{}
	var group figureGroupKey
	var day time.Time
	if _, err := pgx.ForEachRow(rows, []any{&group.eval, &group.deployRepo, &group.repo, &day}, func() error {
		if moved[group] == nil {
			moved[group] = map[time.Time]bool{}
		}
		moved[group][day.UTC()] = true
		return nil
	}); err != nil {
		t.Fatalf("read the days of %s's listed rows: %v", project, err)
	}
	fold := func(workers int) figureWrites {
		t.Helper()
		writes, err := foldMovedDays(ctx, r.database.Pool, scope, entriesByID(entries), moved, workers)
		if err != nil {
			t.Fatalf("fold the figures of %s on %d workers: %v", project, workers, err)
		}
		writes.sortByKey()
		return writes
	}
	one, parallel := fold(1), fold(figureFoldWorkers)
	if !reflect.DeepEqual(parallel, one) {
		t.Errorf("on %d workers the fold answers %d ranges, %d gone ranges, %d days and %d gone days, and on one %d, %d, %d and %d, or other bytes",
			figureFoldWorkers, len(parallel.ranges), len(parallel.goneRanges), len(parallel.days), len(parallel.goneDays),
			len(one.ranges), len(one.goneRanges), len(one.days), len(one.goneDays))
		for index := range min(len(one.ranges), len(parallel.ranges)) {
			if !reflect.DeepEqual(parallel.ranges[index], one.ranges[index]) {
				t.Errorf("the first range that differs: %+v on %d workers, %+v on one", parallel.ranges[index], figureFoldWorkers, one.ranges[index])
				break
			}
		}
	}
	ranges := map[figureGroupKey]int{}
	for _, row := range one.ranges {
		ranges[figureGroupKey{eval: row.eval, figureCut: figureCut{repo: row.repo, deployRepo: row.deployRepo}}]++
	}
	most := 0
	for _, count := range ranges {
		most = max(most, count)
	}
	if most < 200 {
		t.Errorf("the group of most ranges folds %d, and the check needs a group of many", most)
	}
	t.Logf("%d groups folded %d ranges (at most %d in a group) and %d days on one worker and on %d",
		len(moved), len(one.ranges), most, len(one.days), figureFoldWorkers)
}

// TestARepositoryThatNeverDeployedHoldsWhatAWholeWalkHoldsOnceItsFirstRunsArrive: over a settled
// history, the deploy repository moves to the history's second repository, which holds pull
// requests and no run, and that repository then gets its first deploy runs (the deploy
// repository's of the history's first three days, copied). The passes after them leave the
// database holding the delivery and CI rows, the members and the stored figures of a second
// database that held the same runs and settings before its first walk: every day of the new
// repository from its start on, the lead times of the days after its last deploy among them, and
// its members of every pull request it counts. The change that brings the runs names their days
// and those of the pull requests they ship alone; the repositories that hold runs move (syncKept),
// and the page builds every day of the new repository from its start on in its own commit
// (refresh.writeNamed), which moves no walk. Red where the page leaves the days after the new
// repository's last deploy without those lead times' rows or those members.
func TestARepositoryThatNeverDeployedHoldsWhatAWholeWalkHoldsOnceItsFirstRunsArrive(t *testing.T) {
	t.Parallel()
	live, deliveries := newSettingsRig(t, walkBatch)
	api := deliveries.Repos[1]
	moved := deliveries.Settings
	moved.DeployRepo = api
	cutoff := deliveries.From.AddDate(0, 0, 3)
	live.putSettings(t, moved, alice)
	live.pass(t)
	live.copyRunsBefore(t, deliveries.DeployRepo, api, delivery.DeliveryRunKindDeploy, &cutoff)
	live.settle(t)

	walk, _ := newSettingsHistory(t, walkBatch)
	walk.putSettings(t, moved, alice)
	walk.copyRunsBefore(t, deliveries.DeployRepo, api, delivery.DeliveryRunKindDeploy, &cutoff)
	walk.settle(t)
	// The deploy repository the source left keeps its rows and its rule (plan T19 path 1), which a
	// whole walk under the moved source never held: the two are compared over what a read selects.
	if n := live.count(t, `select count(*) from eval_days where deploy_repo = $1`, deliveries.DeployRepo); n == 0 {
		t.Errorf("%s, which no source reads any more, keeps no row", deliveries.DeployRepo)
	}
	live.expectSelectedAsWalk(t, api+"'s first runs", walk)
	rows := live.count(t, `select count(*) from eval_days where deploy_repo = $1 and day >= $2`, api, cutoff)
	members := live.count(t, `select count(*) from eval_day_members where deploy_repo = $1 and day >= $2`, api, cutoff)
	if rows == 0 || members == 0 {
		t.Errorf("%s holds %d rows and %d members from %s on, after its last deploy, and the check needs some of each", api, rows, members, cutoff.Format(time.DateOnly))
	}
	t.Logf("%s holds %d rows and %d members from %s on, after its last deploy", api, rows, members, cutoff.Format(time.DateOnly))
}

// TestAnUnmappedRepositorysFirstRunsKeepWhatAWholeWalkKeeps: over a settled history, a repository
// with no pull request gets deploy runs (the deploy repository's, copied), which ship none of its
// pull requests (it has none) and count for no project, so the change that brings them
// writes no day. The passes after them leave the database holding the delivery and CI rows, the
// members and the stored figures of a second database that held the same runs before its first
// walk: the members of every project's pull requests under that repository from its start on,
// which the walk keeps for every repository that holds a run. The repositories that hold runs move
// (syncKept), and the page builds the new repository's members of every day from its start on in
// its own commit (refresh.writeNamed). Red where the page leaves those members out.
func TestAnUnmappedRepositorysFirstRunsKeepWhatAWholeWalkKeeps(t *testing.T) {
	t.Parallel()
	const unmapped = "acme/unmapped"
	live, deliveries := newSettingsRig(t, walkBatch)
	readAlso(t, live, deliveries, unmapped)
	live.copyRuns(t, deliveries.DeployRepo, unmapped, delivery.DeliveryRunKindDeploy)
	live.settle(t)

	walk, _ := newSettingsHistory(t, walkBatch)
	readAlso(t, walk, deliveries, unmapped)
	walk.copyRuns(t, deliveries.DeployRepo, unmapped, delivery.DeliveryRunKindDeploy)
	walk.settle(t)
	live.expectSameAsWalk(t, unmapped+"'s first runs", walk)
	members := live.count(t, `select count(*) from eval_day_members where deploy_repo = $1`, unmapped)
	if members == 0 {
		t.Errorf("%s holds no member, and a whole walk keeps the members of every project's pull requests under it", unmapped)
	}
	t.Logf("%s holds %d members", unmapped, members)
}

// TestASeriesWhoseFirstDayLosesItsInputBeginsWhereAWholeWalkBeginsIt: over a settled history,
// every pull request merged on the first day of the main project's pr-open-to-merge is merged a
// day later, so that day holds no input of it. The passes after it leave the database holding the
// delivery and CI rows, the members and the stored figures of a second database that made the
// same move before its first walk: the series begins on the next day with input, and the day that
// lost its input holds no row of it, where it kept its zero row before (the store's first day of
// the series was that day itself). The page drops the zero row and, in the same commit, the
// series' rows of every day up to its next day with input (refresh.writeNamed), which is where a
// whole walk begins it.
func TestASeriesWhoseFirstDayLosesItsInputBeginsWhereAWholeWalkBeginsIt(t *testing.T) {
	t.Parallel()
	live, deliveries := newSettingsRig(t, walkBatch)
	main := deliveries.Project
	days, _ := seriesDays(live.readRows(t), main, SlugPROpenToMerge, measures.SeriesMinutes)
	if len(days) < 2 {
		t.Fatalf("%s's pr-open-to-merge holds rows of %v, and the check needs two days", main, days)
	}
	first := days[0]
	move := func(r *refresherRig) {
		t.Helper()
		r.exec(t, "merge every pull request of "+first.Format(time.DateOnly)+" a day later", `
			update delivery_pull_requests set merged_at = merged_at + interval '1 day' where merged_at >= $1 and merged_at < $2
		`, first, first.AddDate(0, 0, 1))
	}
	move(live)
	live.settle(t)

	walk, _ := newSettingsHistory(t, walkBatch)
	move(walk)
	walk.settle(t)
	live.expectSameAsWalk(t, "every pull request of "+first.Format(time.DateOnly)+" merged a day later", walk)
	after, _ := seriesDays(live.readRows(t), main, SlugPROpenToMerge, measures.SeriesMinutes)
	if len(after) == 0 || !after[0].After(first) {
		t.Errorf("%s's pr-open-to-merge holds rows of %v, want none on %s, which lost its input", main, after, first.Format(time.DateOnly))
	}
	t.Logf("%s's pr-open-to-merge began on %s and holds rows of %v after", main, first.Format(time.DateOnly), after)
}

// recordWrites makes every transaction that writes a day row, a member or a stored figure record
// itself as it commits: a constraint trigger deferred to the commit on eval_days, eval_day_members,
// eval_range_figures and eval_day_figures notes the transaction's id beside the table. It answers
// the tables each transaction recorded since the last call wrote, by transaction id. The table and
// the triggers are the test database's alone.
func recordWrites(t *testing.T, r rig) func() map[int64][]string {
	t.Helper()
	statements := []string{
		`create table evals_test_writes (txid bigint not null, written text not null, primary key (txid, written))`,
		`create function evals_test_record_write() returns trigger language plpgsql as $$
		begin
			insert into evals_test_writes (txid, written) values (txid_current(), tg_table_name) on conflict do nothing;
			return null;
		end $$`,
	}
	for _, table := range []string{"eval_days", "eval_day_members", "eval_range_figures", "eval_day_figures"} {
		statements = append(statements, `create constraint trigger evals_test_record_write after insert or update or delete on `+table+`
			deferrable initially deferred for each row execute function evals_test_record_write()`)
	}
	for _, statement := range statements {
		if _, err := r.database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("record the writing transactions: %v", err)
		}
	}
	return func() map[int64][]string {
		t.Helper()
		rows, err := r.database.Pool.Query(t.Context(), `
			with taken as (delete from evals_test_writes returning txid, written)
			select txid, written from taken order by txid, written`)
		if err != nil {
			t.Fatalf("read the writing transactions: %v", err)
		}
		wrote := map[int64][]string{}
		var txid int64
		var table string
		if _, err := pgx.ForEachRow(rows, []any{&txid, &table}, func() error {
			wrote[txid] = append(wrote[txid], table)
			return nil
		}); err != nil {
			t.Fatalf("read the writing transactions: %v", err)
		}
		return wrote
	}
}

// The parts of the fingerprints below, each one table's rows or two of them, in an order of
// their own: the day rows, the members, the stored figures and the rules the rows stand built
// under (eval_days_rules, every field a read takes of them, BuiltSettingsIn and DeployReposIn).
const (
	dayRowsPrint = `coalesce((select string_agg(md5(d::text), '' order by d.project_key, d.eval_id, d.writer, d.deploy_repo, d.series, d.repo, d.day) from eval_days d), '')`
	membersPrint = `coalesce((select string_agg(md5(m::text), '' order by m.project_key, m.family, m.deploy_repo, m.row_key) from eval_day_members m), '')`
	figuresPrint = `coalesce((select string_agg(md5(f::text), '' order by md5(f::text)) from eval_range_figures f), '') || '|' ||
		coalesce((select string_agg(md5(f::text), '' order by md5(f::text)) from eval_day_figures f), '')`
	rulesPrint = `coalesce((
		select string_agg(md5(s::text), '' order by s.repo) from (
			select repo, project_key, production_job_names, production_apply_step_name, staging_e2e_job_name, staging_apply_job_name,
				kept_since
			from eval_days_rules) s), 'none')`
)

// storedPrint is one fingerprint of every stored day row, member and stored figure, read by one
// statement, so of one snapshot: what a reader of that moment can see of them.
const storedPrint = `select md5(` + dayRowsPrint + ` || '|' || ` + membersPrint + ` || '|' || ` + figuresPrint + `)`

// storedRowsPrint is storedPrint without the stored figures: every stored day row and member.
const storedRowsPrint = `select md5(` + dayRowsPrint + ` || '|' || ` + membersPrint + `)`

// storedSettingsPrint is storedPrint beside the rules the rows stand built under, read by one
// statement, so of one snapshot: what a reader of the evals can see of the rows and of the rules
// it reads them under at that moment.
const storedSettingsPrint = `select (` + storedPrint + `) || ' ' || ` + rulesPrint

// storedRowsSettingsPrint is storedSettingsPrint without the stored figures: the rows and members
// beside the rules they stand built under, of one snapshot.
const storedRowsSettingsPrint = `select (` + storedRowsPrint + `) || ' ' || ` + rulesPrint

// readSettingsSnapshot fingerprints, in one snapshot, the day rows, members and the rules they stand
// built under (storedRowsSettingsPrint) beside what a first paint and an older window of the
// project's own cut and of repo's answer, not the raw figures of marked evals.
func readSettingsSnapshot(t *testing.T, registry *Store, project, repo string) string {
	t.Helper()
	ctx := t.Context()
	tx, err := registry.BeginSnapshot(ctx)
	if err != nil {
		t.Errorf("begin the settings snapshot: %v", err)
		return ""
	}
	defer tx.Rollback(ctx)
	var print string
	if err := tx.QueryRow(ctx, storedRowsSettingsPrint).Scan(&print); err != nil {
		t.Errorf("read the day rows, members and settings: %v", err)
		return ""
	}
	page, err := CurrentIn(ctx, tx, []string{project}, "", 200, 0)
	if err != nil {
		t.Errorf("read %s's evals in the settings snapshot: %v", project, err)
		return ""
	}
	first, past := moveShapes()[0], pastShapes()[0]
	var out strings.Builder
	out.WriteString(print)
	for _, repos := range [][]string{nil, {repo}} {
		state := readListStateIn(t, tx, project, repos, page.Items, first.window, first.compare, past.window, past.compare)
		for _, shape := range []readShape{first, past} {
			stated, _, _ := state.values(t, shape.window, &shape.compare)
			fmt.Fprint(&out, " ", stated)
		}
	}
	return out.String()
}

// commitPrints is a tracer (storetest.TracedStore) that records, on the rig's own pool, after each
// transaction the traced pool commits, what snapshot reads, or else query (storedPrint where it is
// empty): every state of what it reads that a reader can see between two commits of a pass.
type commitPrints struct {
	t        *testing.T
	rig      rig
	query    string
	snapshot func() string
	mu       sync.Mutex
	seen     []string
}

type commitPrintAt struct{}

func (c *commitPrints) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.EqualFold(strings.TrimSpace(data.SQL), "commit") {
		return context.WithValue(ctx, commitPrintAt{}, true)
	}
	return ctx
}

func (c *commitPrints) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(commitPrintAt{}) == nil || data.Err != nil {
		return
	}
	print := c.read()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen = append(c.seen, print)
}

// read records the state the test's snapshot reads as it stands now, or else its query
// (storedPrint where it is empty).
func (c *commitPrints) read() string {
	if c.snapshot != nil {
		return c.snapshot()
	}
	var print string
	if err := c.rig.database.Pool.QueryRow(context.Background(), cmp.Or(c.query, storedPrint)).Scan(&print); err != nil {
		c.t.Errorf("read the fingerprint of the stored rows: %v", err)
	}
	return print
}

// others is how many states c saw after its commits since the last call that are neither before
// nor after, and it forgets them.
func (c *commitPrints) others(before, after string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	states := map[string]bool{}
	for _, print := range c.seen {
		states[print] = true
	}
	c.seen = nil
	delete(states, before)
	delete(states, after)
	return len(states)
}

// spanChange is one change that moved a walk back before a rewound span landed in one commit: its
// name, what it does to a settled rig before the pass the test judges (prepare, nil for nothing),
// the change itself, and what a rig that never walked does to stand where prepare left the first
// (prepareWalk, nil for nothing).
type spanChange struct {
	name        string
	prepare     func(t *testing.T, r *refresherRig)
	change      func(t *testing.T, r *refresherRig)
	prepareWalk func(t *testing.T, r *refresherRig)
}

// spanChanges is the changes TestARewoundSpanLandsInOneCommitAsAWholeWalkHoldsIt makes over
// deliveries' history, where first is the first day of the main project's pr-open-to-merge:
//
//   - B: a pull request of the main project merged again six days before that first day, which
//     moves the first input day of its series earlier;
//   - E: every pull request merged on that first day merged a day later, so the day loses its input;
//   - C: the deploy repository moved to the history's second repository, which holds pull requests
//     and no run, and that repository's first deploy runs, the deploy repository's of the history's
//     first three days, copied; and a repository no project's default is given the deploy
//     repository's deploy runs.
//
// B's pull request is one of the deploy repository that names an issue of the main project, which
// it counts for through that issue whatever repository is the project's default.
func spanChanges(deliveries deliveryseed.Fixture, first time.Time) []spanChange {
	var early *delivery.DeliveryPullRequest
	for i, pr := range deliveries.PullRequests {
		if early == nil && pr.Repo == deliveries.DeployRepo && namesIssueOf(deliveries, pr) && pr.MergedAt != nil && pr.CreatedAt != nil && !pr.Partial &&
			slices.Contains(deliveries.Settings.PopulationAuthors, pr.Author) {
			early = &deliveries.PullRequests[i]
		}
	}
	api, cutoff := deliveries.Repos[1], deliveries.From.AddDate(0, 0, 3)
	moved := deliveries.Settings
	moved.DeployRepo = api
	const unmapped = "acme/unmapped"
	return []spanChange{
		{name: "B, a pull request merged six days before its project's first day", change: func(t *testing.T, r *refresherRig) {
			t.Helper()
			if early == nil {
				t.Fatal("the history holds no merged pull request of the deploy repository that names an issue of the main project")
			}
			r.exec(t, "merge "+PullRequestMember(early.Repo, early.Number)+" six days before the first day", `
				update delivery_pull_requests set merged_at = $3, created_at = least(created_at, $3::timestamptz - interval '1 hour')
				where repo = $1 and number = $2
			`, early.Repo, early.Number, first.AddDate(0, 0, -6).Add(12*time.Hour))
		}},
		{name: "E, the first day's pull requests merged a day later", change: func(t *testing.T, r *refresherRig) {
			t.Helper()
			r.exec(t, "merge every pull request of "+first.Format(time.DateOnly)+" a day later", `
				update delivery_pull_requests set merged_at = merged_at + interval '1 day' where merged_at >= $1 and merged_at < $2
			`, first, first.AddDate(0, 0, 1))
		}},
		{name: "C, the first runs of a repository that never deployed",
			prepare: func(t *testing.T, r *refresherRig) {
				t.Helper()
				r.putSettings(t, moved, alice)
				r.pass(t)
			},
			change: func(t *testing.T, r *refresherRig) {
				t.Helper()
				r.copyRunsBefore(t, deliveries.DeployRepo, api, delivery.DeliveryRunKindDeploy, &cutoff)
			},
			prepareWalk: func(t *testing.T, r *refresherRig) {
				t.Helper()
				r.putSettings(t, moved, alice)
			}},
		{name: "C, the first runs of a repository that is no project's default", change: func(t *testing.T, r *refresherRig) {
			t.Helper()
			readAlso(t, r, deliveries, unmapped)
			r.copyRuns(t, deliveries.DeployRepo, unmapped, delivery.DeliveryRunKindDeploy)
		}},
	}
}

// walkRecord is the record of the delivery walk: the transaction that last wrote it and the day it
// stands at.
func (r *refresherRig) walkRecord(t *testing.T) string {
	t.Helper()
	var record string
	if err := r.database.Pool.QueryRow(t.Context(), `
		select xmin::text || ' ' || coalesce(next_day::text, 'to begin') from eval_days_walks where family = $1 and project_key = ''
	`, walkDelivery).Scan(&record); err != nil {
		t.Fatalf("read the delivery walk's record: %v", err)
	}
	return record
}

// TestARewoundSpanLandsInOneCommitAsAWholeWalkHoldsIt: a change that moved a walk back, whose days
// the walk then rebuilt a batch a pass, each day a commit of its own, now lands in one commit
// (dispatch://INFRA-2916, R14's 2 s for every change kind). Over a settled history whose passes
// walk two days each, so a walk moved back would need several, each of spanChanges is made, and
// then one pass. That pass:
//
//   - commits every day row, member and stored figure it writes in one transaction (recordWrites);
//   - logs one eval_days change of each eval whose rows moved, as the projects that read it read
//     it (readerEvals: an owner key's under each project that reads the key, none where no
//     project does), and none of any other eval, each carrying the rebuild's mark
//     (delivery.EvalDaysWrittenByRebuild), for which the live hub recomputes an evals view at once;
//   - leaves no reader a state other than the one before it and the one after it: the fingerprint
//     of the rows, members and figures read after each of its commits (commitPrints) is one of the
//     two;
//   - leaves the delivery walk's record as it stood, and no walk with days to build;
//   - and leaves the database holding the delivery and CI rows, the members and the stored figures
//     of a second database that made the same change before its first walk (expectSameAsWalk).
func TestARewoundSpanLandsInOneCommitAsAWholeWalkHoldsIt(t *testing.T) {
	t.Parallel()
	probe, deliveries := newSettingsHistory(t, walkBatch)
	probe.settle(t)
	days, _ := seriesDays(probe.readRows(t), deliveries.Project, SlugPROpenToMerge, measures.SeriesMinutes)
	if len(days) < 2 {
		t.Fatalf("%s's pr-open-to-merge holds rows of %v, and the check needs two days", deliveries.Project, days)
	}
	for _, change := range spanChanges(deliveries, days[0]) {
		t.Run(change.name, func(t *testing.T) {
			live, _ := newSettingsRig(t, 2)
			if change.prepare != nil {
				change.prepare(t, live)
			}
			if _, err := delivery.DrainPending(t.Context(), live.database.Pool); err != nil {
				t.Fatalf("drain the change log's outbox: %v", err)
			}
			seq, record := live.latestSeq(t), live.walkRecord(t)
			change.change(t, live)
			rows := live.dayRows(t)
			wrote := recordWrites(t, live.rig)
			prints := &commitPrints{t: t, rig: live.rig}
			before := prints.read()
			live.registry = live.tracedStore(t, prints)
			report, _ := live.pass(t)
			after := prints.read()

			transactions := wrote()
			if len(transactions) != 1 {
				t.Errorf("the pass wrote day rows, members or figures in %d transactions, want one: %v", len(transactions), transactions)
			}
			if before == after {
				t.Errorf("the pass left the rows, the members and the figures as they stood, and the change moves them")
			}
			commits := len(prints.seen)
			states := prints.others(before, after)
			if states > 0 {
				t.Errorf("a reader between two commits of the pass saw %d states that are neither the one before it nor the one after it", states)
			}
			if report.walksLeft {
				t.Errorf("the pass left a walk with days to build")
			}
			if got := live.walkRecord(t); got != record {
				t.Errorf("the delivery walk's record is %q after the pass, want it as it stood, %q", got, record)
			}
			logged := live.rebuildChanges(t, seq, "the pass")
			// A repository that is no project's default brings the rows of its owner key alone
			// (owners.go), which no project reads, and so no change.
			want := readerEvals(movedEvals(rows, live.dayRows(t)), live.ownerReaders(t))
			if got := slices.Sorted(maps.Keys(logged)); !slices.Equal(got, want) {
				t.Errorf("the pass logged the eval_days changes %v, want one of each eval whose rows moved, as its readers read it, %v", logged, want)
			}

			walk, _ := newSettingsHistory(t, walkBatch)
			if change.prepareWalk != nil {
				change.prepareWalk(t, walk)
			}
			change.change(t, walk)
			walk.settle(t)
			live.expectSelectedAsWalk(t, change.name, walk)
			t.Logf("%s: one pass wrote in the transactions %v, logged the eval_days changes %v and left %d states between its %d commits",
				change.name, transactions, logged, states, commits)
		})
	}
}

// memberWrites is a tracer that records the arguments of each statement that takes members as
// arrays on the pool it traces, and counts those of them that stage members aside (staged) and the
// statements that write staged members, set-based over the staging (published).
type memberWrites struct {
	mu                sync.Mutex
	sent              [][]any
	staged, published int
}

func (m *memberWrites) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	// Every statement that takes the members of a day or of a span as arrays: the upserts and
	// deletes of eval_day_members, the statements that find the days their items leave, and the
	// staging of members aside (eval_rebuild_members, ruleStaging); and apart from them, the
	// statements that write the staged members, which send none.
	day, staging := strings.Contains(data.SQL, "eval_day_members"), strings.Contains(data.SQL, "eval_rebuild_members")
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case (day || staging) && strings.Contains(data.SQL, "unnest("):
		m.sent = append(m.sent, slices.Clone(data.Args))
		if staging {
			m.staged++
		}
	case day && staging:
		m.published++
	}
	return ctx
}

func (m *memberWrites) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestARebuiltSpansMembersPastTheBoundGoInSeveralStatements: over a settled history in which 3,000
// pull requests of the deploy repository merged on the history's last day, a repository that is no
// project's default gets its first deploy runs, the deploy repository's of the first three days,
// copied, and a source that reads it under its first rule. The rows of the evals that read the
// deploy repository are kept for the new repository from its start on, and so are the members:
// every pull request of every day from then on, the 3,000 of the last day among them, a day no
// change of the page names. The one pass after the runs stages those members aside
// (ruleStaging, stageKept) in statements of at most statementBytes of parameters each, several of
// them, and its commit writes them from the staging, set-based, sending none; the database then
// holds what a second database that held the runs before its first walk holds.
func TestARebuiltSpansMembersPastTheBoundGoInSeveralStatements(t *testing.T) {
	t.Parallel()
	const unmapped, copies = "acme/unmapped", 3000
	crowd := func(t *testing.T, r *refresherRig, deliveries deliveryseed.Fixture) {
		t.Helper()
		crowdLastDay(t, r, deliveries, copies)
	}
	live, deliveries := newSettingsHistory(t, walkBatch)
	crowd(t, live, deliveries)
	live.settle(t)
	cutoff := deliveries.From.AddDate(0, 0, 3)
	readAlso(t, live, deliveries, unmapped)
	live.copyRunsBefore(t, deliveries.DeployRepo, unmapped, delivery.DeliveryRunKindDeploy, &cutoff)
	writes := &memberWrites{}
	live.registry = live.tracedStore(t, writes)
	report, _ := live.pass(t)
	if report.walksLeft {
		t.Errorf("the pass left a walk with days to build")
	}
	largest, total := 0, 0
	for index, args := range writes.sent {
		size := paramEstimate(t, args)
		largest, total = max(largest, size), total+size
		if size > statementBytes {
			t.Errorf("statement %d that takes members takes %d bytes of parameters, past %d", index, size, statementBytes)
		}
	}
	if total <= statementBytes || writes.staged < 2 {
		t.Errorf("the pass sent members in %d statements of %d bytes of parameters together, %d of them staging them, and the check needs more than %d bytes staged in several",
			len(writes.sent), total, writes.staged, statementBytes)
	}
	if writes.published == 0 {
		t.Errorf("the pass staged %s's members and wrote none of them from the staging", unmapped)
	}
	held := live.count(t, `select count(*) from eval_day_members where deploy_repo = $1`, unmapped)
	if held < copies {
		t.Errorf("%s holds %d members, want the %d pull requests of the last day among them", unmapped, held, copies)
	}

	walk, _ := newSettingsHistory(t, walkBatch)
	crowd(t, walk, deliveries)
	readAlso(t, walk, deliveries, unmapped)
	walk.copyRunsBefore(t, deliveries.DeployRepo, unmapped, delivery.DeliveryRunKindDeploy, &cutoff)
	walk.settle(t)
	live.expectSameAsWalk(t, unmapped+"'s first runs beside "+strconv.Itoa(copies)+" pull requests of one day", walk)
	t.Logf("%s's %d members went in %d statements of %d bytes of parameters together, %d of them staging them, the largest %d of %d, and %d statements wrote them from the staging",
		unmapped, held, len(writes.sent), total, writes.staged, largest, statementBytes, writes.published)
}

// namesIssueOf reports whether pr names an issue of deliveries' main project, which it counts for
// through that issue whatever repository is the project's default.
func namesIssueOf(deliveries deliveryseed.Fixture, pr delivery.DeliveryPullRequest) bool {
	return pr.IssueKey != nil && slices.Contains(deliveries.Issues[deliveries.Project], *pr.IssueKey)
}

// crowdLastDay merges copies more pull requests of the deploy repository on the history's last
// day, each a copy of one merged that day that names an issue of the main project (namesIssueOf),
// and answers that one.
func crowdLastDay(t *testing.T, r *refresherRig, deliveries deliveryseed.Fixture, copies int) delivery.DeliveryPullRequest {
	t.Helper()
	var template *delivery.DeliveryPullRequest
	last := deliveries.To.AddDate(0, 0, -1)
	for i, pr := range deliveries.PullRequests {
		if pr.Repo == deliveries.DeployRepo && namesIssueOf(deliveries, pr) && pr.MergedAt != nil && pr.CreatedAt != nil && !pr.Partial &&
			!pr.MergedAt.Before(last) && slices.Contains(deliveries.Settings.PopulationAuthors, pr.Author) {
			template = &deliveries.PullRequests[i]
		}
	}
	if template == nil {
		t.Fatalf("the history holds no pull request of the deploy repository merged on its last day, %s, that names an issue of %s",
			last.Format(time.DateOnly), deliveries.Project)
	}
	r.exec(t, "merge "+strconv.Itoa(copies)+" more pull requests on the last day", `
		insert into delivery_pull_requests
		select (jsonb_populate_record(null::delivery_pull_requests, to_jsonb(pr) || jsonb_build_object('number', 100000 + n))).*
		from delivery_pull_requests pr, generate_series(1, $3::int) as n
		where pr.repo = $1 and pr.number = $2
	`, template.Repo, template.Number, copies)
	return *template
}

// TestADaysMembersPastTheBoundGoInSeveralStatements: over a history in which 3,000 pull requests
// of the deploy repository merged on its last day, their attribution inputs left unread so the
// issue each row names is its attribution (leaveInputsUnread), the walk writes that day, and then
// a page writes it again, once one of them opened an hour earlier. Each write sends the day's
// members, more than statementBytes of them, to the statements that record the days its items leave,
// upsert them and delete the ones the day no longer holds, and each of those statements takes at
// most statementBytes of parameters, the members cut into runs of their keys (memberRuns). The
// page's write leaves every member where the walk put it, and the day's rows as a second database
// holds them whose pull request opened so before its first walk. Before, each of the three
// statements took the day's members whole: 884,665 bytes in one.
func TestADaysMembersPastTheBoundGoInSeveralStatements(t *testing.T) {
	t.Parallel()
	const copies = 3000
	live, deliveries := newSettingsHistory(t, walkBatch)
	crowded := crowdLastDay(t, live, deliveries, copies)
	live.leaveInputsUnread(t)
	writes := &memberWrites{}
	live.registry = live.tracedStore(t, writes)
	check := func(what string) {
		t.Helper()
		largest, total := 0, 0
		for index, args := range writes.sent {
			size := paramEstimate(t, args)
			largest, total = max(largest, size), total+size
			if size > statementBytes {
				t.Errorf("%s: statement %d that takes members takes %d bytes of parameters, past %d", what, index, size, statementBytes)
			}
		}
		if total <= statementBytes {
			t.Errorf("%s sent members in %d statements of %d bytes of parameters together, and the check needs more than %d", what, len(writes.sent), total, statementBytes)
		}
		t.Logf("%s sent members in %d statements of %d bytes of parameters together, the largest %d of %d", what, len(writes.sent), total, largest, statementBytes)
		writes.sent = nil
	}
	live.settle(t)
	check("the walk")
	day := measures.Midnight(*crowded.MergedAt)
	members := live.memberLines(t)
	if len(members) < copies {
		t.Fatalf("the walk recorded %d members, want the %d pull requests of %s among them", len(members), copies, day.Format(time.DateOnly))
	}
	open := func(r *refresherRig) {
		t.Helper()
		r.exec(t, "open a pull request of the last day an hour earlier", `
			update delivery_pull_requests set created_at = created_at - interval '1 hour' where repo = $1 and number = $2
		`, crowded.Repo, 100000+copies)
	}
	open(live)
	report, _ := live.pass(t)
	if !report.days[builtDay{family: walkDelivery, project: deliveries.Project, day: day}] {
		t.Fatalf("the pass wrote %v, and not %s's day %s", report.sorted(), deliveries.Project, day.Format(time.DateOnly))
	}
	check("the page")
	if differ := sameValues(live.memberLines(t), members, func(at string) string { return at }); len(differ) > 0 {
		t.Errorf("the page's write moved members, first ones:\n\t%s", strings.Join(differ, "\n\t"))
	}
	walk, _ := newSettingsHistory(t, walkBatch)
	crowdLastDay(t, walk, deliveries, copies)
	walk.leaveInputsUnread(t)
	open(walk)
	walk.settle(t)
	live.expectSameAsWalk(t, "a day of "+strconv.Itoa(copies)+" pull requests written again", walk)
}

// stagedSends is a tracer that counts the rows the statements staging a rule's rows
// (stageRowsStatement) and members (stageMembers) send on the pool it traces, and the statements
// that begin its rebuild (ruleStaging.stage), whether or not their transaction commits. A chunk
// staged twice sends its rows twice, though its second staging leaves each of them standing once.
type stagedSends struct {
	mu                      sync.Mutex
	rows, members, rebuilds int
}

func (s *stagedSends) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case strings.Contains(data.SQL, "insert into eval_rebuild_days"):
		// stageRowsStatement's first array is the rows' projects.
		if projects, ok := data.Args[0].([]string); ok {
			s.rows += len(projects)
		}
	case strings.Contains(data.SQL, "insert into eval_rebuild_members"):
		// stageMembers' first array, after the rebuild's id, is the members' ops.
		if ops, ok := data.Args[1].([]string); ok {
			s.members += len(ops)
		}
	case strings.Contains(data.SQL, "insert into eval_rebuilds ("):
		s.rebuilds++
	}
	return ctx
}

func (s *stagedSends) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// stagedChunk is one chunk of rows handed to a rule's staging (stageDayRowsBeside's send): the
// built rows whose stored row holds other values or is missing, and the stored rows gone.
type stagedChunk struct{ changed, gone []DayRow }

// ruleStagingInput is what the checks of a rule's staging (ruleStaging) stage over the settled
// history (newSettingsHistory): built rows of 3*rewriteDays+2 days (the rows of the history's last
// day laid on each, a third of each day's gone and the rest changed), in chunks of rewriteDays days
// (four, the last of two), and members over the same days (of each day one that stands, one moved
// to the next day under another shipping run, one new and one gone, every day written), as
// stageMovedMembers takes them.
type ruleStagingInput struct {
	days          []time.Time
	chunks        []stagedChunk
	stored, built map[memberKey]memberAt
	written       map[projectDay]bool
}

// newRuleStagingInput is the ruleStagingInput of deliveries' settled history, which live holds.
func newRuleStagingInput(t *testing.T, live *refresherRig, deliveries deliveryseed.Fixture) ruleStagingInput {
	t.Helper()
	last := measures.Midnight(deliveries.To.AddDate(0, 0, -1))
	var template []DayRow
	for _, row := range live.dayRows(t) {
		if measures.Midnight(row.Day).Equal(last) {
			template = append(template, row)
		}
	}
	if len(template) < 3 {
		t.Fatalf("the history's last day, %s, holds %d rows, and the check needs some changed and some gone on each day", last.Format(time.DateOnly), len(template))
	}
	slices.SortFunc(template, func(a, b DayRow) int { return compareDayRows(&a, &b) })
	var days []time.Time
	for day := refresherToday.AddDate(0, 0, -(3*rewriteDays + 1)); !day.After(refresherToday); day = day.AddDate(0, 0, 1) {
		days = append(days, day)
	}
	var chunks []stagedChunk
	for start := 0; start < len(days); start += rewriteDays {
		var one stagedChunk
		for _, day := range days[start:min(start+rewriteDays, len(days))] {
			for i, row := range template {
				row.Day = day
				if i%3 == 0 {
					one.gone = append(one.gone, row)
				} else {
					one.changed = append(one.changed, row)
				}
			}
		}
		chunks = append(chunks, one)
	}

	stored, built := map[memberKey]memberAt{}, map[memberKey]memberAt{}
	written := map[projectDay]bool{}
	for d, day := range days {
		key := func(n int) memberKey {
			return memberKey{project: deliveries.Project, family: KindDelivery, rowKey: PullRequestMember(deliveries.DeployRepo, 100000+4*d+n)}
		}
		at := memberAt{day: day, repo: deliveries.DeployRepo, shippedBy: RunMember(deliveries.DeployRepo, int64(d))}
		moved := memberAt{day: days[min(d+1, len(days)-1)], repo: at.repo, shippedBy: RunMember(deliveries.DeployRepo, int64(len(days)+d))}
		stored[key(0)], built[key(0)] = at, at
		stored[key(1)], built[key(1)] = at, moved
		built[key(2)] = at
		stored[key(3)] = at
		written[projectDay{project: deliveries.Project, day: day}] = true
	}
	return ruleStagingInput{days: days, chunks: chunks, stored: stored, built: built, written: written}
}

// TestARulesStagingSideBySideStagesWhatOneAtATimeStages: over the settled history
// (newSettingsHistory), built rows of 3*rewriteDays+2 days (the rows of the history's last day laid
// on each, a third of each day's gone and the rest changed: four chunks of rewriteDays days, the
// last of two) and members over the same days (of each day one that stands, one moved to the next
// day under another shipping run, one new and one gone, every day written) are staged twice, each
// time under a staging of its own (ruleStaging) on a context tracked as the refresher loop's is
// (store.WithTransactionTracking), as rewriteSettings stages them: each chunk of rows handed on as
// it is built (stageDayRowsBeside), then the members staged (stageMovedMembers) beside the last
// rows' stagings; once with one stager of the rows and one of the members, and once with
// ruleStagers of each. Each staging begins one rebuild, sends every row and member once, holds
// every row and member it was handed, and answers a moment for every day, which is the updated_at
// of each row it staged of that day; and the two hold the same rows of eval_rebuild_days and the
// same members of eval_rebuild_members, every column alike but rebuild_id and updated_at. It is red
// where side-by-side staging stages a chunk twice (its rows or members sent twice), loses one (a
// row, a member or a day's moment missing) or stamps one with another chunk's moment, or where its
// stagers share one hold mark (store.ErrNestedAcquire). Run it under -race, by name.
func TestARulesStagingSideBySideStagesWhatOneAtATimeStages(t *testing.T) {
	t.Parallel()
	live, deliveries := newSettingsHistory(t, walkBatch)
	live.settle(t)
	ctx := store.WithTransactionTracking(t.Context())
	input := newRuleStagingInput(t, live, deliveries)
	wantRows := 0
	for _, one := range input.chunks {
		wantRows += len(one.changed) + len(one.gone)
	}
	wantMembers := 3 * len(input.days)

	// run is one staging of the rows and members: the staging, the moment it answered for each day,
	// what its statements sent, and the rows and members it holds, by key, every column but
	// rebuild_id and updated_at.
	type run struct {
		stagers       int
		staging       *ruleStaging
		at            map[time.Time]time.Time
		sends         *stagedSends
		rows, members map[string]string
	}
	rebuilds := live.count(t, `select coalesce(max(id), 0)::int from eval_rebuilds`)
	stage := func(stagers int) run {
		t.Helper()
		staged := run{stagers: stagers, staging: &ruleStaging{build: live.build, stagers: stagers}, sends: &stagedSends{}}
		registry := live.tracedStore(t, staged.sends)
		sendRows, waitRows, stagingCtx := staged.staging.stageDayRowsBeside(ctx, registry)
		var sendErr, membersErr error
		for _, one := range input.chunks {
			if sendErr = sendRows(one.changed, one.gone); sendErr != nil {
				break
			}
		}
		if sendErr == nil {
			membersErr = staged.staging.stageMovedMembers(stagingCtx, registry, input.stored, input.built, input.written)
		}
		at, _, rowsErr := waitRows()
		if err := cmp.Or(rowsErr, sendErr, membersErr); err != nil {
			t.Fatalf("stage the rows and members on %d stagers: %v", stagers, err)
		}
		if staged.staging.rb == nil {
			t.Fatalf("the staging on %d stagers began no rebuild", stagers)
		}
		staged.at = at

		rows, err := live.database.Pool.Query(t.Context(), `
			select jsonb_build_array(s.project_key, s.eval_id, s.deploy_repo, s.series, s.repo, s.day)::text,
				(to_jsonb(s) - 'rebuild_id' - 'updated_at')::text, s.day, s.updated_at
			from eval_rebuild_days s where s.rebuild_id = $1
		`, staged.staging.rb.id)
		if err != nil {
			t.Fatalf("read the rows staged on %d stagers: %v", stagers, err)
		}
		staged.rows = map[string]string{}
		stamped, first := 0, ""
		var key, values string
		var day, updated time.Time
		if _, err := pgx.ForEachRow(rows, []any{&key, &values, &day, &updated}, func() error {
			staged.rows[key] = values
			if moment, found := at[measures.Midnight(day)]; !found || !updated.Equal(moment) {
				if stamped == 0 {
					first = fmt.Sprintf("%s at %s, where its day's moment is %s", key, updated.Format(time.RFC3339Nano), moment.Format(time.RFC3339Nano))
				}
				stamped++
			}
			return nil
		}); err != nil {
			t.Fatalf("read the rows staged on %d stagers: %v", stagers, err)
		}
		if stamped > 0 {
			t.Errorf("on %d stagers %d of the %d staged rows stand at another moment than the one the staging answered for their day, the first %s",
				stagers, stamped, len(staged.rows), first)
		}
		members, err := live.database.Pool.Query(t.Context(), `
			select jsonb_build_array(s.project_key, s.family, s.deploy_repo, s.row_key)::text, (to_jsonb(s) - 'rebuild_id')::text
			from eval_rebuild_members s where s.rebuild_id = $1
		`, staged.staging.rb.id)
		if err != nil {
			t.Fatalf("read the members staged on %d stagers: %v", stagers, err)
		}
		staged.members = map[string]string{}
		if _, err := pgx.ForEachRow(members, []any{&key, &values}, func() error {
			staged.members[key] = values
			return nil
		}); err != nil {
			t.Fatalf("read the members staged on %d stagers: %v", stagers, err)
		}
		return staged
	}
	one, beside := stage(1), stage(ruleStagers)

	if begun := live.count(t, `select count(*) from eval_rebuilds where id > $1`, rebuilds); begun != 2 {
		t.Errorf("the two stagings began %d rebuilds, want one each", begun)
	}
	for _, staged := range []run{one, beside} {
		staged.sends.mu.Lock()
		sentRows, sentMembers := staged.sends.rows, staged.sends.members
		staged.sends.mu.Unlock()
		if len(staged.rows) != wantRows || sentRows != wantRows {
			t.Errorf("on %d stagers the staging holds %d rows and its statements sent %d, want each of the %d it was handed once",
				staged.stagers, len(staged.rows), sentRows, wantRows)
		}
		if len(staged.members) != wantMembers || sentMembers != wantMembers {
			t.Errorf("on %d stagers the staging holds %d members and its statements sent %d, want each of the %d that moved once",
				staged.stagers, len(staged.members), sentMembers, wantMembers)
		}
		for _, day := range input.days {
			if _, found := staged.at[day]; !found {
				t.Errorf("on %d stagers the staging answered no moment for %s, a day it staged rows of", staged.stagers, day.Format(time.DateOnly))
			}
		}
		if len(staged.at) != len(input.days) {
			t.Errorf("on %d stagers the staging answered moments for %d days, want the %d it staged rows of", staged.stagers, len(staged.at), len(input.days))
		}
	}
	same := func(values string) string { return values }
	if differ := sameValues(beside.rows, one.rows, same); len(differ) > 0 {
		t.Errorf("on %d stagers the staging holds other rows than on one, first ones:\n\t%s", ruleStagers, strings.Join(differ, "\n\t"))
	}
	if differ := sameValues(beside.members, one.members, same); len(differ) > 0 {
		t.Errorf("on %d stagers the staging holds other members than on one, first ones:\n\t%s", ruleStagers, strings.Join(differ, "\n\t"))
	}
	t.Logf("%d rows of %d chunks and %d members of %d days staged alike on one stager and on %d", wantRows, len(input.chunks), wantMembers, len(input.days), ruleStagers)
}

// TestARowStagingThatFailsStagesNoMemberAndBeginsNoSecondRebuild: over the settled history
// (newSettingsHistory), the rows and members TestARulesStagingSideBySideStagesWhatOneAtATimeStages
// stages (newRuleStagingInput) are staged on one stager under a staging of their own
// (ruleStaging), where a trigger of the test's database refuses each row staged of the first day,
// so the staging's first transaction, the one that begins its rebuild, fails. They are staged as
// rewriteSettings stages them: each chunk handed on until send answers an error, then the members
// staged on the staging's context (stageMovedMembers), as after a build whose last send came
// before the failure, then the rows' stagings awaited (wait). send answers the trigger's error, so
// the build stops, and so do the members' staging and wait; no statement stages a member, no
// statement begins a rebuild but the failed transaction's, and eval_rebuilds gains no row. It is
// red where a failed row staging lets the members be staged (members sent, and a second rebuild
// begun for them, whose row stands), or where send answers nil after it, so the build goes on.
func TestARowStagingThatFailsStagesNoMemberAndBeginsNoSecondRebuild(t *testing.T) {
	t.Parallel()
	live, deliveries := newSettingsHistory(t, walkBatch)
	live.settle(t)
	ctx := store.WithTransactionTracking(t.Context())
	input := newRuleStagingInput(t, live, deliveries)
	if len(input.chunks) < 3 {
		t.Fatalf("the input holds %d chunks of rows, and the failure lands before the members only once a third is sent", len(input.chunks))
	}
	const refused = "evals test: the staging of the first day is refused"
	for _, statement := range []string{
		`create function evals_test_refuse_staging() returns trigger language plpgsql as $$
		begin
			raise exception '` + refused + `';
		end $$`,
		`create trigger evals_test_refuse_staging before insert on eval_rebuild_days for each row
			when (new.day = '` + input.days[0].Format(time.DateOnly) + `') execute function evals_test_refuse_staging()`,
	} {
		live.exec(t, "refuse the staged rows of the first day", statement)
	}
	rebuilds := live.count(t, `select coalesce(max(id), 0)::int from eval_rebuilds`)

	staging, sends := &ruleStaging{build: live.build, stagers: 1}, &stagedSends{}
	registry := live.tracedStore(t, sends)
	sendRows, waitRows, stagingCtx := staging.stageDayRowsBeside(ctx, registry)
	// With one stager and room for one chunk, a send hands its chunk on only once the stager has
	// taken the one before it, which it takes once it has staged the one before that: by the
	// third send's answer the first chunk's staging has failed, so the failure lands before the
	// members begin, whatever send answers.
	var sendErr error
	handed := 0
	for _, one := range input.chunks {
		if sendErr = sendRows(one.changed, one.gone); sendErr != nil {
			break
		}
		handed++
	}
	// rewriteSettings stages no member once send has answered an error; they are staged here all
	// the same, as after a build whose last send came before the failure.
	membersErr := staging.stageMovedMembers(stagingCtx, registry, input.stored, input.built, input.written)
	_, _, rowsErr := waitRows()

	if rowsErr == nil || !strings.Contains(rowsErr.Error(), refused) {
		t.Fatalf("the staging answered %v, want the error of the rows the trigger refuses: %q", rowsErr, refused)
	}
	if !errors.Is(sendErr, rowsErr) {
		t.Errorf("send answered %v once %d of the %d chunks were handed on, want the staging's error, so the build stops", sendErr, handed, len(input.chunks))
	}
	if !errors.Is(membersErr, rowsErr) {
		t.Errorf("the members' staging answered %v, want the staging's error, which ended its context", membersErr)
	}
	sends.mu.Lock()
	members, begun := sends.members, sends.rebuilds
	sends.mu.Unlock()
	if members != 0 {
		t.Errorf("the staging's statements sent %d members after a row staging failed, want none", members)
	}
	if begun > 1 {
		t.Errorf("the staging's statements began %d rebuilds, want the failed transaction's alone", begun)
	}
	if gained := live.count(t, `select count(*) from eval_rebuilds where id > $1`, rebuilds); gained != 0 {
		t.Errorf("eval_rebuilds gained %d rows, want none: the one transaction that began a rebuild failed", gained)
	}
	t.Logf("send answered %v once %d of %d chunks were handed on; %d members sent, %d rebuilds begun", sendErr, handed, len(input.chunks), members, begun)
}

// TestARulesStagingBeginsNoSecondRebuildOnceItsFirstTransactionFailed: a rule's staging
// (ruleStaging) on a traced store stages twice, one call after the other (stage): first with a
// write that fails, so the transaction that begins its rebuild rolls back, then with a write that
// succeeds. The second answers the first's error and sends no statement: its write never runs,
// one statement began a rebuild in all, and eval_rebuilds gains no row. It is red where a staging
// whose first transaction failed begins another rebuild (its write run, a second statement
// beginning a rebuild, and that rebuild's row standing), as a member chunk that waited on the
// staging's lock while a row staging's first transaction failed would.
func TestARulesStagingBeginsNoSecondRebuildOnceItsFirstTransactionFailed(t *testing.T) {
	t.Parallel()
	live := newRefresherRig(t)
	ctx := store.WithTransactionTracking(t.Context())
	sends := &stagedSends{}
	registry := live.tracedStore(t, sends)
	rebuilds := live.count(t, `select coalesce(max(id), 0)::int from eval_rebuilds`)
	staging := &ruleStaging{build: live.build}

	refused := errors.New("evals test: the first staging's write is refused")
	firstErr := staging.stage(ctx, registry, "a staging the test refuses", func(pgx.Tx, *rebuildState) error { return refused })
	if !errors.Is(firstErr, refused) {
		t.Fatalf("the first staging answered %v, want its write's error: %v", firstErr, refused)
	}
	wrote := false
	secondErr := staging.stage(ctx, registry, "a staging after it", func(pgx.Tx, *rebuildState) error {
		wrote = true
		return nil
	})
	if !errors.Is(secondErr, firstErr) {
		t.Errorf("the second staging answered %v, want the first's error, whose transaction began the rebuild: %v", secondErr, firstErr)
	}
	if wrote {
		t.Errorf("the second staging ran its write, want none once the transaction that begins the rebuild has failed")
	}
	sends.mu.Lock()
	begun := sends.rebuilds
	sends.mu.Unlock()
	if begun != 1 {
		t.Errorf("the staging's statements began %d rebuilds, want the failed transaction's alone", begun)
	}
	if gained := live.count(t, `select count(*) from eval_rebuilds where id > $1`, rebuilds); gained != 0 {
		t.Errorf("eval_rebuilds gained %d rows, want none: the one transaction that began a rebuild failed", gained)
	}
}

// spanSeriesChange is one kind of change of a seeded series (TestASeededSeriesOfSpanChanges...): it
// reads what it needs of live, draws from rng, and answers the change to make in each database,
// nil where the history admits none of its kind now.
type spanSeriesChange struct {
	name string
	draw func(t *testing.T, rng *rand.Rand, live *refresherRig) func(t *testing.T, r *refresherRig)
}

// TestASeededSeriesOfSpanChangesLandsInOnePassEachAsAWholeWalkHoldsThem: two databases load one
// history and walk it whole, the first two days a pass. A seeded series of changes that each
// moved a walk back before (a pull request merged before every first day, B; the first merge day's
// pull requests merged a day later, E; a repository's first deploy runs, the runs of its earliest
// day gone, and all its runs gone, C; and the deploy repository's deploys of its first deploy day
// gone, E and C together) is made in both, one after another; the test prints the seed, and
// EVALS_SPAN_CHANGES_SEED draws a series again. After each change one pass of the first rebuilds
// what it moves and leaves no walk with days to build, and the second walks every day again from
// no record of its rows' settings; the first then holds the same day rows, members and stored
// figures as the second (expectSameAsWalk).
func TestASeededSeriesOfSpanChangesLandsInOnePassEachAsAWholeWalkHoldsThem(t *testing.T) {
	t.Parallel()
	seed := rand.Uint64()
	if given := os.Getenv("EVALS_SPAN_CHANGES_SEED"); given != "" {
		parsed, err := strconv.ParseUint(given, 10, 64)
		if err != nil {
			t.Fatalf("EVALS_SPAN_CHANGES_SEED=%q is no seed: %v", given, err)
		}
		seed = parsed
	}
	t.Logf("the series' seed is %d: EVALS_SPAN_CHANGES_SEED=%d draws it again", seed, seed)
	rng := rand.New(rand.NewPCG(seed, 0))
	live, deliveries := newSettingsRig(t, 2)
	walking, _ := newSettingsRig(t, walkBatch)
	live.expectSameAsWalk(t, "the first whole walk", walking)

	day := func(t *testing.T, r *refresherRig, query string, args ...any) (time.Time, bool) {
		t.Helper()
		var at *time.Time
		if err := r.database.Pool.QueryRow(t.Context(), query, args...).Scan(&at); err != nil {
			t.Fatalf("read %q: %v", query, err)
		}
		if at == nil {
			return time.Time{}, false
		}
		return measures.Midnight(*at), true
	}
	var added []string
	runDays := `select count(distinct (started_at at time zone 'UTC')::date) from delivery_runs where repo = $1`
	dropRuns := func(t *testing.T, r *refresherRig, repo string, kind *delivery.DeliveryRunKind, before time.Time) {
		t.Helper()
		var of *string
		if kind != nil {
			of = new(string(*kind))
		}
		r.exec(t, "delete the jobs of "+repo+"'s runs before "+before.Format(time.DateOnly), `
			delete from delivery_run_jobs job using delivery_runs run
			where run.repo = job.repo and run.run_id = job.run_id and run.repo = $1 and ($2::text is null or run.kind = $2) and run.started_at < $3
		`, repo, of, before)
		r.exec(t, "delete "+repo+"'s runs before "+before.Format(time.DateOnly), `
			delete from delivery_runs where repo = $1 and ($2::text is null or kind = $2) and started_at < $3
		`, repo, of, before)
	}
	kinds := []spanSeriesChange{
		{"a pull request merged before every first day", func(t *testing.T, rng *rand.Rand, live *refresherRig) func(*testing.T, *refresherRig) {
			earliest, held := day(t, live, `select min(merged_at) from delivery_pull_requests where merged_at is not null`)
			merged := live.count(t, `select count(*) from delivery_pull_requests where merged_at is not null and created_at is not null`)
			if !held || merged == 0 {
				return nil
			}
			pick, to := rng.IntN(merged), earliest.AddDate(0, 0, -1-rng.IntN(3)).Add(12*time.Hour)
			return func(t *testing.T, r *refresherRig) {
				t.Helper()
				r.exec(t, "merge a pull request before every first day", `
					update delivery_pull_requests request
					set merged_at = $2, created_at = least(request.created_at, $2::timestamptz - interval '1 hour')
					from (select repo, number from delivery_pull_requests where merged_at is not null and created_at is not null
						order by repo, number offset $1 limit 1) picked
					where request.repo = picked.repo and request.number = picked.number
				`, pick, to)
			}
		}},
		{"the first merge day's pull requests merged a day later", func(t *testing.T, _ *rand.Rand, live *refresherRig) func(*testing.T, *refresherRig) {
			first, held := day(t, live, `select min(merged_at) from delivery_pull_requests where merged_at is not null`)
			if !held || live.count(t, `select count(distinct (merged_at at time zone 'UTC')::date) from delivery_pull_requests where merged_at is not null`) < 3 {
				return nil
			}
			return func(t *testing.T, r *refresherRig) {
				t.Helper()
				r.exec(t, "merge the first merge day's pull requests a day later", `
					update delivery_pull_requests set merged_at = merged_at + interval '1 day' where merged_at >= $1 and merged_at < $2
				`, first, first.AddDate(0, 0, 1))
			}
		}},
		{"a repository's first deploy runs", func(t *testing.T, rng *rand.Rand, live *refresherRig) func(*testing.T, *refresherRig) {
			if len(added) == 3 {
				return nil
			}
			repo, cutoff := fmt.Sprintf("acme/span-%d", len(added)+1), deliveries.From.AddDate(0, 0, 2+rng.IntN(4))
			if len(added) == 0 {
				// The history's second repository, which a project is mapped to and whose pull requests
				// its deploys ship.
				repo = deliveries.Repos[1]
			}
			added = append(added, repo)
			return func(t *testing.T, r *refresherRig) {
				t.Helper()
				r.copyRunsBefore(t, deliveries.DeployRepo, repo, delivery.DeliveryRunKindDeploy, &cutoff)
			}
		}},
		{"the runs of a repository's earliest day gone", func(t *testing.T, rng *rand.Rand, live *refresherRig) func(*testing.T, *refresherRig) {
			var candidates []string
			for _, repo := range added {
				if live.count(t, runDays, repo) >= 2 {
					candidates = append(candidates, repo)
				}
			}
			if len(candidates) == 0 {
				return nil
			}
			repo := candidates[rng.IntN(len(candidates))]
			since, _ := day(t, live, `select min(started_at) from delivery_runs where repo = $1`, repo)
			return func(t *testing.T, r *refresherRig) {
				t.Helper()
				dropRuns(t, r, repo, nil, since.AddDate(0, 0, 1))
			}
		}},
		{"every run of a repository gone", func(t *testing.T, rng *rand.Rand, live *refresherRig) func(*testing.T, *refresherRig) {
			var candidates []string
			for _, repo := range added {
				if live.count(t, runDays, repo) >= 1 {
					candidates = append(candidates, repo)
				}
			}
			if len(candidates) == 0 {
				return nil
			}
			repo := candidates[rng.IntN(len(candidates))]
			return func(t *testing.T, r *refresherRig) {
				t.Helper()
				dropRuns(t, r, repo, nil, live.now.AddDate(1, 0, 0))
			}
		}},
		{"the deploy repository's deploys of its first deploy day gone", func(t *testing.T, _ *rand.Rand, live *refresherRig) func(*testing.T, *refresherRig) {
			deploy := delivery.DeliveryRunKindDeploy
			first, held := day(t, live, `select min(started_at) from delivery_runs where repo = $1 and kind = $2`, deliveries.DeployRepo, string(deploy))
			if !held || live.count(t, `select count(distinct (started_at at time zone 'UTC')::date) from delivery_runs where repo = $1 and kind = $2`,
				deliveries.DeployRepo, string(deploy)) < 3 {
				return nil
			}
			return func(t *testing.T, r *refresherRig) {
				t.Helper()
				dropRuns(t, r, deliveries.DeployRepo, &deploy, first.AddDate(0, 0, 1))
			}
		}},
	}
	// The series is at least 14 changes, and goes on, a kind not drawn yet first, until every kind
	// is drawn or 30 changes are made: a seed can leave a history that admits one kind never (the
	// runs of a repository's earliest day go only where an added repository holds runs of two days).
	drawn := map[string]bool{}
	defer func() {
		for _, kind := range kinds {
			if !drawn[kind.name] {
				t.Logf("the series drew no change of the kind %q: its history admitted none", kind.name)
			}
		}
	}()
	for step := 1; step <= 14 || len(drawn) < len(kinds) && step <= 30; step++ {
		var name string
		var change func(*testing.T, *refresherRig)
		fresh := step > 14 || rng.IntN(2) == 0
		for _, onlyFresh := range []bool{fresh, false} {
			for _, k := range rng.Perm(len(kinds)) {
				if change != nil || onlyFresh && drawn[kinds[k].name] {
					continue
				}
				if change = kinds[k].draw(t, rng, live); change != nil {
					name = kinds[k].name
				}
			}
		}
		if change == nil {
			t.Fatalf("change %d: the history admits no change of any kind", step)
		}
		drawn[name] = true
		what := fmt.Sprintf("change %d, %s", step, name)
		change(t, live)
		report, _ := live.pass(t)
		if report.walksLeft {
			t.Errorf("%s: the pass left a walk with days to build", what)
		}
		walking.exec(t, "forget the rules the rows stand built under", `delete from eval_days_rules`)
		change(t, walking)
		walking.settle(t)
		live.expectSameAsWalk(t, what, walking)
		if t.Failed() {
			t.Fatalf("%s: the series stops at its first change the pass did not rebuild as a whole walk does", what)
		}
		t.Logf("%s: one pass holds what the whole walk holds", what)
	}
}

// copyRunBack writes, as the run id of repo, a copy of the run from with its jobs, every time of
// them days days earlier; with fail, the copy's jobs named production and the run itself failed.
func (r *refresherRig) copyRunBack(t *testing.T, repo string, from, id int64, days int, production []string, fail bool) {
	t.Helper()
	r.exec(t, fmt.Sprintf("copy run %d as %d, %d days earlier", from, id, days), `
		insert into delivery_runs
		select (jsonb_populate_record(null::delivery_runs, to_jsonb(run) || jsonb_build_object(
			'run_id', $3::bigint, 'url', run.url || '-copy-' || $3::text,
			'started_at', run.started_at - make_interval(days => $4), 'completed_at', run.completed_at - make_interval(days => $4),
			'created_at', run.created_at - make_interval(days => $4), 'head_commit_at', run.head_commit_at - make_interval(days => $4),
			'conclusion', case when $5 then 'failure' else run.conclusion::text end))).*
		from delivery_runs run where run.repo = $1 and run.run_id = $2
	`, repo, from, id, days, fail)
	r.exec(t, fmt.Sprintf("copy the jobs of run %d as %d's", from, id), `
		insert into delivery_run_jobs
		select (jsonb_populate_record(null::delivery_run_jobs, to_jsonb(job) || jsonb_build_object(
			'run_id', $3::bigint,
			'started_at', job.started_at - make_interval(days => $4), 'completed_at', job.completed_at - make_interval(days => $4),
			'conclusion', case when $5 and job.name = any($6) then 'failure' else job.conclusion::text end))).*
		from delivery_run_jobs job where job.repo = $1 and job.run_id = $2
	`, repo, from, id, days, fail, production)
}

// The runs earlyDeploys writes.
const earlyFirstRun, earlyFailedRun, earlyNextRun = 9000001, 9000002, 9000003

// earlyDeploys writes, in the deploy repository, two days before the history's first, a deploy
// that reached production (earlyFirstRun) and one that failed (earlyFailedRun), and the day
// after them a deploy that reached production (earlyNextRun), each a copy of the history's first
// deploy that did, and answers the first of those two days: the start of the repository's
// history, which the deploy that failed holds once the first one's run is gone.
func (r *refresherRig) earlyDeploys(t *testing.T, deliveries deliveryseed.Fixture) time.Time {
	t.Helper()
	if len(deliveries.Applies) == 0 {
		t.Fatal("the history holds no deploy that reached production")
	}
	template := deliveries.Applies[0].RunID
	back := int(measures.Midnight(runStart(t, deliveries.Runs, template)).Sub(deliveries.From).Hours()/24) + 2
	repo, production := deliveries.DeployRepo, deliveries.Settings.ProductionJobNames
	r.copyRunBack(t, repo, template, earlyFirstRun, back, production, false)
	r.copyRunBack(t, repo, template, earlyFailedRun, back, production, true)
	r.copyRunBack(t, repo, template, earlyNextRun, back-1, production, false)
	return deliveries.From.AddDate(0, 0, -2)
}

// mergeBeforeHistory merges a population pull request of the deploy repository that names no
// issue at noon three days before early, the start of the repository's history, and answers the
// pull request as the history holds it. Merged then, it is an item of no day of the repository,
// and the first of the repository's deploys to complete ships it, which then counts, as every
// early deploy does, for the repository's owner key (owners.go, R15): the main project reads its
// rows, the deploy repository being its default, and the deploys' move between days moves no
// owner's first input day, as one through an issue would move the project's own.
func (r *refresherRig) mergeBeforeHistory(t *testing.T, deliveries deliveryseed.Fixture, early time.Time) delivery.DeliveryPullRequest {
	t.Helper()
	index := slices.IndexFunc(deliveries.PullRequests, func(pr delivery.DeliveryPullRequest) bool {
		return pr.Repo == deliveries.DeployRepo && pr.IssueKey == nil && pr.MergedAt != nil && pr.CreatedAt != nil && !pr.Partial &&
			slices.Contains(deliveries.Settings.PopulationAuthors, pr.Author)
	})
	if index < 0 {
		t.Fatal("the history holds no merged pull request of the deploy repository that names no issue")
	}
	moved := deliveries.PullRequests[index]
	r.exec(t, "merge a pull request before the deploy repository's history", `
		update delivery_pull_requests set merged_at = $3, created_at = least(created_at, $3::timestamptz - interval '1 hour')
		where repo = $1 and number = $2
	`, moved.Repo, moved.Number, early.AddDate(0, 0, -3).Add(12*time.Hour))
	return moved
}

// deploysWithPRs is how many deploys with pull requests project's deploy-frequency counts on day
// in its all-repositories rows kept for repo, its own and those of the owner keys it reads
// (eval_project_owners, owners.go), added as a read adds them; -1 where it reads no such row.
func (r *refresherRig) deploysWithPRs(t *testing.T, project, repo string, day time.Time) int {
	t.Helper()
	return r.count(t, `
		select coalesce((select sum((d.counts ->> 'with_prs')::float)::int from eval_project_owners o join eval_days d on d.project_key = o.owner
			where o.project_key = $1 and d.eval_id = o.owner || '/' || $2 and d.deploy_repo = $3 and d.series = $4 and d.repo = '' and d.day = $5), -1)
	`, project, SlugDeployFrequency, repo, measures.SeriesDeploys, day)
}

// earlyShipsRun is the deploy earlyShipper writes, and earlyShippedPR the pull request it ships.
const earlyShipsRun, earlyShippedPR = 9000004, 90001

// earlyShipper writes, in the deploy repository on the early day (earlyDeploys), a population pull
// request that names no issue, merged a minute after earlyFirstRun was created, and a copy of
// earlyFirstRun with its jobs two minutes later than it (earlyShipsRun), which completes after it
// and before the deploy of the day after: the first apply to complete that GitHub created after the
// pull request merged, so it ships that pull request, under the repository's plain owner key
// (dispatch://INFRA-2916 R15), as the first early deploy ships the one merged before the history.
func (r *refresherRig) earlyShipper(t *testing.T, deliveries deliveryseed.Fixture) {
	t.Helper()
	repo := deliveries.DeployRepo
	var created time.Time
	if err := r.database.Pool.QueryRow(t.Context(), `select created_at from delivery_runs where repo = $1 and run_id = $2`, repo, earlyFirstRun).Scan(&created); err != nil {
		t.Fatalf("read the first early deploy's creation: %v", err)
	}
	r.exec(t, "copy the first early deploy two minutes later", `
		insert into delivery_runs
		select (jsonb_populate_record(null::delivery_runs, to_jsonb(run) || jsonb_build_object(
			'run_id', $3::bigint, 'url', run.url || '-later',
			'started_at', run.started_at + interval '2 minutes', 'completed_at', run.completed_at + interval '2 minutes',
			'created_at', run.created_at + interval '2 minutes', 'head_commit_at', run.head_commit_at + interval '2 minutes'))).*
		from delivery_runs run where run.repo = $1 and run.run_id = $2
	`, repo, earlyFirstRun, earlyShipsRun)
	r.exec(t, "copy its jobs two minutes later", `
		insert into delivery_run_jobs
		select (jsonb_populate_record(null::delivery_run_jobs, to_jsonb(job) || jsonb_build_object(
			'run_id', $3::bigint,
			'started_at', job.started_at + interval '2 minutes', 'completed_at', job.completed_at + interval '2 minutes'))).*
		from delivery_run_jobs job where job.repo = $1 and job.run_id = $2
	`, repo, earlyFirstRun, earlyShipsRun)
	merged := created.Add(time.Minute)
	if err := delivery.UpsertPullRequest(t.Context(), r.database.Pool, delivery.DeliveryPullRequest{
		Repo: repo, Number: earlyShippedPR, Title: "A change of the early day", URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, earlyShippedPR),
		Author: deliveries.Settings.PopulationAuthors[0], CreatedAt: new(merged.Add(-time.Hour)), MergedAt: new(merged), Sessions: []string{},
	}); err != nil {
		t.Fatalf("write the early day's pull request: %v", err)
	}
}

// TestARunsRemovalRewritesTheDayOfTheDeployThatShipsItsPullRequestsNext: a deploy ships every pull
// request whose first shipping apply it is, whatever day the pull request merged, and a pull
// request merged before the deploy repository's history began is an item of no day, so no item
// names the deploy that ships it. Over a history whose deploy repository holds, two days before
// the rest, a deploy that reached production and one that failed, and the day after them a deploy
// that reached production (earlyDeploys), a pull request merged before them all ships with the
// first, counted, as it names no issue, under the deploy repository's plain owner key, which the
// main project reads (mergeBeforeHistory, deploysWithPRs). The first deploy's run is then deleted,
// and the pull request ships with the next apply to complete, as a second database holds it whose
// run was deleted before its first walk (expectSameAsWalk). Two cases:
//
//   - the key keeps its first input day: the early day holds one more deploy of that key, which
//     ships a pull request of the early day that names no issue (earlyShipper) and completes before
//     the deploy of the day after, so the pull request merged before the history ships with it once
//     the first deploy is gone; no series' first input day moves, and the page builds no span.
//   - the key loses its first input day, the base's case: under INFRA-978 R12 the early deploy that
//     failed, which ships none, counts under the repository's source key (sourceKey), not the plain
//     key as INFRA-2916 R15 had it, so no deploy of the plain key is left on the early day; the page
//     builds a span of exactly the days those moves need, the plain key's early day and the day
//     after, which the deploy of the day after now ships the pull request on (refresh.shippedNeighbours,
//     which no change names), and that deploy's day of the source key, which it leaves; no wider.
//
// The base's form of the test held the no-span check in the second case alone, which R12 reverses
// (dispatch://INFRA-978, plan T19 path 1); the first case holds it under R12.
func TestARunsRemovalRewritesTheDayOfTheDeployThatShipsItsPullRequestsNext(t *testing.T) {
	t.Parallel()
	remove := func(t *testing.T, r *refresherRig, deliveries deliveryseed.Fixture) {
		t.Helper()
		r.exec(t, "delete the first deploy's jobs", `delete from delivery_run_jobs where repo = $1 and run_id = $2`, deliveries.DeployRepo, earlyFirstRun)
		r.exec(t, "delete the first deploy's run", `delete from delivery_runs where repo = $1 and run_id = $2`, deliveries.DeployRepo, earlyFirstRun)
	}
	for _, c := range []struct {
		name          string
		shipper       bool
		before, after [2]int
	}{
		{"the key keeps its first input day", true, [2]int{2, 0}, [2]int{1, 0}},
		{"the key loses its first input day", false, [2]int{1, 0}, [2]int{0, 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			prepare := func(r *refresherRig, deliveries deliveryseed.Fixture) time.Time {
				early := r.earlyDeploys(t, deliveries)
				r.mergeBeforeHistory(t, deliveries, early)
				if c.shipper {
					r.earlyShipper(t, deliveries)
				}
				return early
			}
			live, deliveries := newSettingsHistory(t, walkBatch)
			early := prepare(live, deliveries)
			live.settle(t)
			main, repo := deliveries.Project, deliveries.DeployRepo
			if on, after := live.deploysWithPRs(t, main, repo, early), live.deploysWithPRs(t, main, repo, early.AddDate(0, 0, 1)); on != c.before[0] || after != c.before[1] {
				t.Fatalf("%s counts %d deploys with pull requests on %s and %d the day after, and the check needs %d and %d",
					main, on, early.Format(time.DateOnly), after, c.before[0], c.before[1])
			}
			if _, err := delivery.DrainPending(t.Context(), live.database.Pool); err != nil {
				t.Fatalf("drain the change log's outbox: %v", err)
			}
			seq := live.latestSeq(t)
			remove(t, live, deliveries)
			report, _ := live.pass(t)
			if report.walksLeft {
				t.Errorf("the pass left a walk with days to build")
			}
			if _, err := delivery.DrainPending(t.Context(), live.database.Pool); err != nil {
				t.Fatalf("drain the change log's outbox: %v", err)
			}
			changes, err := delivery.ChangesSince(t.Context(), live.database.Pool, seq, 100000)
			if err != nil {
				t.Fatalf("read the delivery changes after %d: %v", seq, err)
			}
			spanned := slices.ContainsFunc(changes, func(change delivery.Change) bool { return change.RunKind == delivery.EvalDaysWrittenByRebuild })
			if c.shipper && spanned {
				t.Errorf("the pass built a span (an eval_days change carries the rebuild's mark), and the check needs a page that builds none")
			}
			if !c.shipper {
				plain, source := OwnerKey(repo, nil, nil), sourceKey(repo)
				next := early.AddDate(0, 0, 1)
				want := []string{line(walkDelivery, plain, early), line(walkDelivery, plain, next), line(walkDelivery, source, next)}
				if got := report.sorted(); !slices.Equal(got, want) {
					t.Errorf("the pass wrote %v, want exactly %v: the plain key's lost first input day and the day it begins on now, and the source key's day its deploy leaves", got, want)
				}
			}
			if on, after := live.deploysWithPRs(t, main, repo, early), live.deploysWithPRs(t, main, repo, early.AddDate(0, 0, 1)); on != c.after[0] || after != c.after[1] {
				t.Errorf("%s counts %d deploys with pull requests on %s and %d the day after, want %d and %d: the next apply to complete ships the pull request now",
					main, on, early.Format(time.DateOnly), after, c.after[0], c.after[1])
			}
			walk, _ := newSettingsHistory(t, walkBatch)
			prepare(walk, deliveries)
			remove(t, walk, deliveries)
			walk.settle(t)
			live.expectSameAsWalk(t, "the first deploy's run deleted", walk)
			t.Logf("the pass wrote %v, a span %t", report.sorted(), spanned)
		})
	}
}

// TestAPullRequestLeavingTheDaysBeforeItsRepositorysHistoryRewritesTheDeployThatShippedIt: over
// the same history (earlyDeploys), whose first deploy ships a pull request merged before the
// repository's history began, the pull request's merge moves to the moment the history holds it
// at, inside the repository's history. The deploy that ships it there is named by the pull
// request's new merge day; the first deploy, which shipped it and ships none now, was recorded
// with no item, so it is the pull request's merge before the change that names it
// (refresh.shippedNeighbours): its day counts no deploy with pull requests, as a second database
// holds it that never moved the merge (expectSameAsWalk).
func TestAPullRequestLeavingTheDaysBeforeItsRepositorysHistoryRewritesTheDeployThatShippedIt(t *testing.T) {
	t.Parallel()
	live, deliveries := newSettingsHistory(t, walkBatch)
	early := live.earlyDeploys(t, deliveries)
	moved := live.mergeBeforeHistory(t, deliveries, early)
	live.settle(t)
	main, repo := deliveries.Project, deliveries.DeployRepo
	if on := live.deploysWithPRs(t, main, repo, early); on != 1 {
		t.Fatalf("%s counts %d deploys with pull requests on %s, and the check needs 1: the first deploy ships the pull request merged before the history",
			main, on, early.Format(time.DateOnly))
	}
	live.exec(t, "merge the pull request when the history merges it", `
		update delivery_pull_requests set merged_at = $3, created_at = $4 where repo = $1 and number = $2
	`, moved.Repo, moved.Number, moved.MergedAt, moved.CreatedAt)
	report, _ := live.pass(t)
	if report.walksLeft {
		t.Errorf("the pass left a walk with days to build")
	}
	if on := live.deploysWithPRs(t, main, repo, early); on != 0 {
		t.Errorf("%s counts %d deploys with pull requests on %s, want 0: the first deploy ships no pull request now", main, on, early.Format(time.DateOnly))
	}
	walk, _ := newSettingsHistory(t, walkBatch)
	walk.earlyDeploys(t, deliveries)
	walk.settle(t)
	live.expectSameAsWalk(t, "the pull request merged inside the history again", walk)
	t.Logf("the pass wrote %v", report.sorted())
}

// TestTheReadsSettingsMoveWithTheCommitThatBringsTheRowsToThem: over a settled history, a save of
// the project's source that moves its repository alone, and one that moves the production rule,
// each leave what a read of the evals takes (DeployReposIn's repository of the project,
// BuiltSettingsIn's every field eval_days_rules records of it) at the old settings until the
// refresher's pass commits, and at the new ones once it has: the record moves in the commit that
// brings the rows to the settings, not at the save. And no reader sees the one move without the
// other: at each commit of the pass, the rows, the members and the recorded rules, and the answers
// of a first paint and of an older window of the project's own cut and of its repository's, read
// in one snapshot (commitPrints of readSettingsSnapshot), all agree with the state before the
// pass or the state after it. A move of the source is a selection:
// the repository it left keeps its rows and its rule, recorded with no project, and the one it
// reads now holds no run, so it moves no row or member. The production rule is then the rule of
// that repository alone, which holds no deploy run, so its change records the rule
// and moves no row (syncSettings); and the move back finds the old repository's rows built under
// the rule they stand recorded with, so it moves no row either. The raw stored figures are no part
// of either fingerprint: the commit of a move of what a read selects marks the cuts it moves stale
// and folds their first paints, and the pass's refold folds the rest of them again, a batch a
// commit (plan T19 path 3, publishDefaults, refoldStaleCuts), while a read of an eval a mark names
// folds the day rows (builtCut.serves, which the path-3 tests hold); once the pass has ended, the
// stored figures of every cut are the fold of the rows that stand (expectTruth).
func TestTheReadsSettingsMoveWithTheCommitThatBringsTheRowsToThem(t *testing.T) {
	t.Parallel()
	r, deliveries := newSettingsRig(t, walkBatch)
	read := func(what string) (string, delivery.DeliverySettings) {
		t.Helper()
		owned := ownedRepos(t, r.database.Pool, deliveries.Project)
		if len(owned) != 1 {
			t.Fatalf("%s: %s's sources read the repositories %v, want one", what, deliveries.Project, owned)
		}
		repo := owned[0]
		built, err := BuiltSettingsIn(t.Context(), r.database.Pool, []string{repo})
		rule, held := built[delivery.RuleKey(repo)]
		if err != nil || !held {
			t.Fatalf("%s: the settings a read takes are %v (%v)", what, built, err)
		}
		return repo, rule
	}
	sameBuiltSettings := func(built, want delivery.DeliverySettings) bool {
		want.Project = deliveries.Project
		return RecordedOf(built).same(RecordedOf(want))
	}
	plain := r.registry
	prints := &commitPrints{t: t, rig: r.rig, snapshot: func() string {
		return readSettingsSnapshot(t, plain, deliveries.Project, deliveries.DeployRepo)
	}}
	rows := &commitPrints{t: t, rig: r.rig, query: storedRowsPrint}
	r.registry = r.tracedStore(t, prints)
	settings := deliveries.Settings
	for _, change := range []struct {
		name   string
		change func(*delivery.DeliverySettings)
		rows   bool
	}{
		{"the deploy repository moved alone", func(s *delivery.DeliverySettings) { s.DeployRepo = deliveries.Repos[1] }, false},
		{"the production rule moved", func(s *delivery.DeliverySettings) { s.ProductionJobNames = []string{"release / a job no run holds"} }, false},
		{"both moved back", func(s *delivery.DeliverySettings) { *s = deliveries.Settings }, false},
	} {
		was := settings
		change.change(&settings)
		r.putSettings(t, settings, alice)
		if repo, built := read(change.name + ", before the pass"); repo != was.DeployRepo || !sameBuiltSettings(built, was) {
			t.Errorf("%s: before the pass a read takes the deploy repository %s and the production jobs %v, want the old ones, %s and %v",
				change.name, repo, built.ProductionJobNames, was.DeployRepo, was.ProductionJobNames)
		}
		rowsBefore, before := rows.read(), prints.read()
		r.pass(t)
		after := prints.read()
		if repo, built := read(change.name + ", after the pass"); repo != settings.DeployRepo || !sameBuiltSettings(built, settings) {
			t.Errorf("%s: after the pass a read takes the deploy repository %s and the production jobs %v, want the new ones, %s and %v",
				change.name, repo, built.ProductionJobNames, settings.DeployRepo, settings.ProductionJobNames)
		}
		if moved := rows.read() != rowsBefore; moved != change.rows {
			t.Errorf("%s: the pass moved the rows or the members is %t, want %t", change.name, moved, change.rows)
		}
		if states := prints.others(before, after); states > 0 {
			t.Errorf("%s: a reader between two commits of the pass saw %d states of the rows and the settings that are neither the one before it nor the one after it",
				change.name, states)
		}
		expectTruth(t, change.name+", after the pass", r.storedFigures(t), r.truthFigures(t))
	}
}

// TestARuleChangeOfOneRepositoryRewritesThatRepositorysRowsAlone: over the settled three-source
// history, ALPHA's second source, which reads acme/alpha-ops, names alphaJob beside opsJob, so its
// run 2002 is a deploy too. The pass after the save rewrites acme/alpha-ops' rows (ALPHA's
// deploy-frequency there counts 2) and records its new rule, and leaves every row and every rule
// of acme/alpha-app and acme/omega-app as it was, their updated_at unmoved, though acme/alpha-app's
// rule names alphaJob too; so does every other row of no deploy repository or of another one, and
// every other repository's rule. Once the pass has published the rewrite, the stored figures of
// every cut are the fold of the day rows that stand (expectTruth), and the release before's one
// record of the settings (eval_days_settings), which this release reads and writes nowhere, stands
// as it was, byte for byte.
func TestARuleChangeOfOneRepositoryRewritesThatRepositorysRowsAlone(t *testing.T) {
	r := newRefresherRig(t)
	r.seedSources(t)
	r.settle(t)
	stamps := func(repo string) map[string]time.Time {
		t.Helper()
		held := map[string]time.Time{}
		for key, row := range r.dayRows(t) {
			if row.DeployRepo == repo {
				held[key] = row.UpdatedAt
			}
		}
		var at time.Time
		if err := r.database.Pool.QueryRow(t.Context(), `select updated_at from eval_days_rules where repo = $1`, repo).Scan(&at); err != nil {
			t.Fatalf("read the rule recorded for %s: %v", repo, err)
		}
		held["rule"] = at
		return held
	}
	// others is every day row of no deploy repository or of one other than acme/alpha-ops, by key,
	// and every other repository's recorded rule, as `rule <repo>`, each with its updated_at.
	others := func() map[string]time.Time {
		t.Helper()
		held := map[string]time.Time{}
		for key, row := range r.dayRows(t) {
			if row.DeployRepo != alphaOps {
				held[key] = row.UpdatedAt
			}
		}
		rows, err := r.database.Pool.Query(t.Context(), `select repo, updated_at from eval_days_rules where repo <> $1`, alphaOps)
		if err != nil {
			t.Fatalf("read the recorded rules: %v", err)
		}
		var repo string
		var at time.Time
		if _, err := pgx.ForEachRow(rows, []any{&repo, &at}, func() error {
			held["rule "+repo] = at
			return nil
		}); err != nil {
			t.Fatalf("read the recorded rules: %v", err)
		}
		return held
	}
	singleton := func() string {
		t.Helper()
		var row string
		if err := r.database.Pool.QueryRow(t.Context(), `select coalesce((select e::text from eval_days_settings e), 'none')`).Scan(&row); err != nil {
			t.Fatalf("read the release before's record of the settings: %v", err)
		}
		return row
	}
	r.exec(t, "record the settings as the release before records them", `
		insert into eval_days_settings (production_job_names, deploy_repo, kept_repos, kept_since, updated_at)
		values ($1, $2, $3, $4, $5) on conflict (singleton) do nothing
	`, []string{alphaJob}, alphaApp, []string{alphaApp}, []time.Time{sourcesDay}, sourcesDay.Add(-time.Hour))
	before := map[string]map[string]time.Time{alphaApp: stamps(alphaApp), omegaApp: stamps(omegaApp)}
	if len(before[alphaApp]) < 2 || len(before[omegaApp]) < 2 {
		t.Fatalf("the settled history holds %d rows of %s and %d of %s, want some of each", len(before[alphaApp])-1, alphaApp,
			len(before[omegaApp])-1, omegaApp)
	}
	othersBefore, singletonBefore := others(), singleton()
	if singletonBefore == "none" {
		t.Fatal("eval_days_settings holds no row, and the check needs the release before's record")
	}
	if got := r.deploysOn(t, "ALPHA", sourcesDay); got.n != 2 {
		t.Fatalf("ALPHA counts %d deploys before the change, want 2", got.n)
	}
	widened := ruleOfJob(opsJob)
	widened.ProductionJobNames = []string{opsJob, alphaJob}
	putSources(t, r.database.Pool, "ALPHA", []string{"dev-ana"}, deliveryseed.SourceOf(ruleOfJob(alphaJob), nil), deliveryseed.SourceOf(widened, new(alphaOps)))
	r.pass(t)
	if got := r.deploysOn(t, "ALPHA", sourcesDay); got.n != 3 {
		t.Errorf("ALPHA counts %d deploys after acme/alpha-ops' rule names alphaJob, want 3: 1001, 2001 and 2002", got.n)
	}
	var names []string
	if err := r.database.Pool.QueryRow(t.Context(), `select production_job_names from eval_days_rules where repo = $1`, alphaOps).Scan(&names); err != nil {
		t.Fatalf("read the rule recorded for %s: %v", alphaOps, err)
	}
	if !slices.Equal(names, widened.ProductionJobNames) {
		t.Errorf("acme/alpha-ops' rows stand recorded under the production jobs %v, want %v", names, widened.ProductionJobNames)
	}
	for _, repo := range []string{alphaApp, omegaApp} {
		after := stamps(repo)
		for key, was := range before[repo] {
			if now, held := after[key]; !held || !now.Equal(was) {
				t.Errorf("%s of %s moved from %s to %s (held %t), want it untouched", key, repo, was, now, held)
			}
		}
		if len(after) != len(before[repo]) {
			t.Errorf("%s holds %d rows after the change, want the %d it held", repo, len(after)-1, len(before[repo])-1)
		}
	}
	othersAfter := others()
	for _, key := range slices.Sorted(maps.Keys(othersBefore)) {
		if now, held := othersAfter[key]; !held || !now.Equal(othersBefore[key]) {
			t.Errorf("%s moved from %s to %s (held %t), and no row or rule of a repository but %s moves", key, othersBefore[key], now, held, alphaOps)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(othersAfter)) {
		if _, held := othersBefore[key]; !held {
			t.Errorf("%s is new after the change, and no row or rule of a repository but %s moves", key, alphaOps)
		}
	}
	expectTruth(t, "once the pass published acme/alpha-ops' new rule", r.storedFigures(t), r.truthFigures(t))
	if got := singleton(); got != singletonBefore {
		t.Errorf("the release before's record of the settings is %s after the change, want it as it stood, %s", got, singletonBefore)
	}
	t.Logf("the change left %d rows and rules of other repositories and of none as they stood", len(othersBefore))
}

// TestARuleChangeThatFlipsWhichDeployShipsAPullRequestFirstCountsItOnce (dispatch://INFRA-978,
// R24): over the three-source history, acme/omega-app#9 of OMEGA-1 merges at 09:00, a deploy posted
// to OMEGA at 11:00 names it, acme/omega-app's run 3001 ships it at 10:19 under omegaJob, before the
// post, and run 3002, created at 12:00, holds a job of another name alone. OMEGA's source then names
// that job alone, so 3002 ships #9 at 12:19, after the post; and then omegaJob again. After the one
// pass that follows each change OMEGA's merge-to-production counts #9 once, from the deploy that
// ships it first (79 minutes to 3001, then 120 to the post, then 79 again): the rewrite moves
// acme/omega-app's row and its member of #9 to the run that ships it under the rule (3001, 3002,
// 3001), OMEGA's events repository's row and member stand timing #9 to the post throughout, and the
// read keeps the first (dispatch://INFRA-978/comment/66926e49-2f97-4c05-8eb0-d62d1f31fee8), as the
// items route times the one item; the pass leaves no day owed; and the stored figures are the fold
// of the rows. Red where the read counts both rows' samples, or the rewrite leaves acme/omega-app's
// row as it stood.
func TestARuleChangeThatFlipsWhichDeployShipsAPullRequestFirstCountsItOnce(t *testing.T) {
	t.Parallel()
	const omegaRelease = "omega / release"
	r := newRefresherRig(t)
	r.seedSources(t)
	at := func(hour int) time.Time { return sourcesDay.Add(time.Duration(hour) * time.Hour) }
	if err := delivery.UpsertPullRequest(t.Context(), r.database.Pool, delivery.DeliveryPullRequest{
		Repo: omegaApp, Number: 9, Title: "OMEGA-1: change 9", URL: "https://github.com/" + omegaApp + "/pull/9", Author: "dev-ana",
		CreatedAt: new(at(8)), MergedAt: new(at(9)), IssueKey: new("OMEGA-1"), Sessions: []string{},
	}); err != nil {
		t.Fatalf("write %s#9: %v", omegaApp, err)
	}
	r.deployRun(t, omegaApp, 3002, at(12), omegaRelease)
	posted := r.post(t, "OMEGA", "release-9", at(11), omegaApp+"#9")
	r.settle(t)
	day := Range{From: sourcesDay, To: sourcesDay.AddDate(0, 0, 1)}
	expect := func(what string, minutes float64, run int64) {
		t.Helper()
		wantFigures(t, what, map[string]SeriesValues{SlugMergeToProduction: r.mergeValues(t, "OMEGA", day)}, map[string]*float64{
			SlugMergeToProduction + ".n": new(1.0), SlugMergeToProduction + ".max": new(minutes),
		})
		for deployRepo, shipper := range map[string]string{omegaApp: RunMember(omegaApp, run), EventsRepo("OMEGA"): PostedMember(posted.ID)} {
			if n := r.count(t, `select count(*) from eval_day_members where project_key = 'OMEGA' and deploy_repo = $1 and row_key = $2 and shipped_by = $3`,
				deployRepo, PullRequestMember(omegaApp, 9), shipper); n != 1 {
				t.Errorf("%s: OMEGA's member of %s#9 under %s names %s %d times, want once", what, omegaApp, deployRepo, shipper, n)
			}
		}
		if n := r.count(t, `select count(*) from eval_days_owed`); n != 0 {
			t.Errorf("%s: %d days are owed a rewrite after the pass, want none", what, n)
		}
		expectTruth(t, what, r.storedFigures(t), r.truthFigures(t))
	}
	expect("before the change", 79, 3001)
	authors := []string{"dev-ana"}
	putSources(t, r.database.Pool, "OMEGA", authors, deliveryseed.SourceOf(ruleOfJob(omegaRelease), nil), eventsSource)
	r.pass(t)
	expect("once 3002, after the post, is the deploy that ships #9", 120, 3002)
	putSources(t, r.database.Pool, "OMEGA", authors, deliveryseed.SourceOf(ruleOfJob(omegaJob), nil), eventsSource)
	r.pass(t)
	expect("once 3001, before the post, ships #9 again", 79, 3001)
}

// stagePauses is a tracer (storetest.TracedStore) that, while armed (passPausedAtStagings), holds
// the traced pool's commit of each transaction that staged rows or members of a rule (ruleStaging:
// an insert into eval_rebuild_days or eval_rebuild_members) once the commit has succeeded, until
// the test has read what it reads at that moment; and holds nothing once the test has ended
// (close), so the pool's connections go back before it closes.
type stagePauses struct {
	mu      sync.Mutex
	staging map[*pgx.Conn]bool
	armed   atomic.Bool
	reached chan struct{}
	resume  chan struct{}
	stop    chan struct{}
}

type stagePauseAt struct{}

func newStagePauses() *stagePauses {
	return &stagePauses{staging: map[*pgx.Conn]bool{}, reached: make(chan struct{}), resume: make(chan struct{}), stop: make(chan struct{})}
}

func (s *stagePauses) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch statement := strings.TrimSpace(data.SQL); {
	case strings.Contains(statement, "insert into eval_rebuild_days") || strings.Contains(statement, "insert into eval_rebuild_members"):
		s.staging[conn] = true
	case strings.EqualFold(statement, "commit") && s.staging[conn]:
		delete(s.staging, conn)
		return context.WithValue(ctx, stagePauseAt{}, true)
	case strings.EqualFold(statement, "rollback"):
		delete(s.staging, conn)
	}
	return ctx
}

func (s *stagePauses) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(stagePauseAt{}) == nil || data.Err != nil || !s.armed.Load() {
		return
	}
	select {
	case s.reached <- struct{}{}:
		select {
		case <-s.resume:
		case <-s.stop:
		}
	case <-s.stop:
	}
}

// close lets every commit held go on, and holds none from then on.
func (s *stagePauses) close() {
	close(s.stop)
}

// passPausedAtStagings makes one refresher pass of r in ctx, as refreshIn makes it, on a goroutine
// of its own, with pauses armed: at each commit of a staging it calls at on the test's goroutine,
// and then lets the pass go on. It answers how many stagings it paused at and the pass's error.
func (r *refresherRig) passPausedAtStagings(t *testing.T, ctx context.Context, pauses *stagePauses, at func()) (int, error) {
	t.Helper()
	if _, err := r.horizon.Await(ctx); err != nil {
		t.Fatalf("await the event log's safe horizon: %v", err)
	}
	pauses.armed.Store(true)
	defer pauses.armed.Store(false)
	done := make(chan error, 1)
	go func() {
		_, _, err := r.registry.refresh(ctx, RefresherDeps{Horizon: r.horizon, Build: r.build},
			refresherSchedule{gap: RefresherGap, page: refresherPage, batch: r.batch, now: func() time.Time { return r.now }}, r.seeds, &gapBatch{})
		done <- err
	}()
	paused := 0
	for {
		select {
		case <-pauses.reached:
			paused++
			at()
			pauses.resume <- struct{}{}
		case err := <-done:
			return paused, err
		}
	}
}

// TestAReadDuringARuleRebuildReadsTheOldRuleWhole: over a settled history, each save below makes
// the refresher build a repository's rows anew:
// production apply step named, which moves the deploys whose step was skipped out of production;
// the same rule moved to the second project's source with the main project's delivery turned off,
// so the repository's rule and the project that reads it move together (publishDefaults in the
// publication); and a repository that holds deploy runs, read by a second source under its first
// rule. Each pass stages what it builds aside, in transactions of their own (ruleStaging), and
// publishes it in one transaction with the rule it stands built under. At each staging's commit
// (stagePauses), staged rows standing, a read of every eval of every project as the eval list
// reads it (listValues: from the stored figures where they answer, else from the day rows)
// answers what it answered before the save; no commit of the pass leaves a reader the rows,
// members and rules of a state other than the one before it and the one after it (commitPrints of
// storedRowsSettingsPrint: the stored figures of a cut the move of a project marks are folded again
// in later commits, plan T19 path 3, while a read of the evals the mark names folds the day rows);
// and after the pass the reads answer the new rule. A first pass that fails at its first staging,
// its context ended there, leaves the reads, the rows and the rules as they stood and its staged
// rows to the cleanup, which the settled refresher leaves none of, and the next pass publishes the
// new rule whole, the stored figures then the fold of the rows that stand. Red where the rows are
// written in the transaction that records the rule, with nothing staged aside: no read falls
// between the save and the publication.
func TestAReadDuringARuleRebuildReadsTheOldRuleWhole(t *testing.T) {
	t.Parallel()
	const unmapped = "acme/unmapped"
	for _, change := range []struct {
		name    string
		prepare func(t *testing.T, r *refresherRig, deliveries deliveryseed.Fixture)
		save    func(t *testing.T, r *refresherRig, deliveries deliveryseed.Fixture)
	}{
		{name: "the production apply step named", save: func(t *testing.T, r *refresherRig, deliveries deliveryseed.Fixture) {
			t.Helper()
			settings := deliveries.Settings
			settings.ProductionApplyStepName = new(settingsApplyStep)
			r.putSettings(t, settings, alice)
		}},
		{name: "a rule change whose project moves too", save: func(t *testing.T, r *refresherRig, deliveries deliveryseed.Fixture) {
			t.Helper()
			settings := deliveries.Settings
			settings.ProductionApplyStepName = new(settingsApplyStep)
			putProjectSettings(t, r.database.Pool, delivery.ProjectSettingsInput{
				Project: deliveries.Project, Delivery: false, Sources: []delivery.SourceInput{eventsSource},
			})
			putSources(t, r.database.Pool, deliveries.SecondProject, settings.PopulationAuthors, deliveryseed.SourceOf(settings, new(deliveries.DeployRepo)))
		}},
		{name: "a repository's first rule",
			prepare: func(t *testing.T, r *refresherRig, deliveries deliveryseed.Fixture) {
				t.Helper()
				r.copyRuns(t, deliveries.DeployRepo, unmapped, delivery.DeliveryRunKindDeploy)
			},
			save: func(t *testing.T, r *refresherRig, deliveries deliveryseed.Fixture) {
				t.Helper()
				readAlso(t, r, deliveries, unmapped)
			}},
	} {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			r, deliveries := newSettingsHistory(t, walkBatch)
			if change.prepare != nil {
				change.prepare(t, r, deliveries)
			}
			r.settle(t)
			reader := *r
			rows, err := r.database.Pool.Query(t.Context(), `select key from projects order by key`)
			if err != nil {
				t.Fatalf("read the projects: %v", err)
			}
			projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the projects: %v", err)
			}
			window := Range{From: refresherToday.AddDate(0, 0, -27), To: refresherToday.AddDate(0, 0, 1)}
			readAll := func() map[string]string {
				t.Helper()
				values := map[string]string{}
				for _, project := range projects {
					stated, _, _ := reader.listValues(t, project, nil, window, nil)
					maps.Copy(values, stated)
				}
				return values
			}
			staged := func() int {
				t.Helper()
				return r.count(t, `select (select count(*) from eval_rebuild_days s join eval_rebuilds b on b.id = s.rebuild_id and b.state = 'abandoned')
					+ (select count(*) from eval_rebuild_members s join eval_rebuilds b on b.id = s.rebuild_id and b.state = 'abandoned')`)
			}
			old := readAll()
			expectOld := func(what string) {
				t.Helper()
				got := readAll()
				var moved []string
				for _, id := range slices.Sorted(maps.Keys(old)) {
					if got[id] != old[id] {
						moved = append(moved, id)
					}
				}
				if len(moved) > 0 || len(got) != len(old) {
					t.Errorf("%s: a read answers %d evals otherwise than before the save (%d evals read, %d before), first ones: %v",
						what, len(moved), len(got), len(old), moved[:min(len(moved), 8)])
				}
			}
			prints, pauses := &commitPrints{t: t, rig: r.rig, query: storedRowsSettingsPrint}, newStagePauses()
			whole := &commitPrints{t: t, rig: r.rig, query: storedSettingsPrint}
			r.registry = r.tracedStore(t, multitracer.New(prints, pauses))
			t.Cleanup(pauses.close)
			before, wholeBefore := prints.read(), whole.read()
			change.save(t, r, deliveries)

			ctx, cancel := context.WithCancel(t.Context())
			paused, err := r.passPausedAtStagings(t, ctx, pauses, func() {
				if staged() == 0 {
					t.Errorf("the pass that fails paused at a staging with no staged row standing")
				}
				expectOld("at the first staging of the pass that fails there")
				cancel()
			})
			cancel()
			if paused != 1 || err == nil {
				t.Errorf("the first pass paused at %d stagings and ended with error %v, want one staging, where its context ended, and its error", paused, err)
			}
			expectOld("after the pass that failed at its first staging")
			if got := whole.read(); got != wholeBefore {
				t.Errorf("the pass that failed at its first staging moved the rows, the members, the figures or the rules")
			}
			if building := r.count(t, `select count(*) from eval_rebuilds where state = 'building'`); building != 0 {
				t.Errorf("the pass that failed left %d rebuilds building, want none", building)
			}
			left := staged()

			paused, err = r.passPausedAtStagings(t, t.Context(), pauses, func() {
				if staged() <= left {
					t.Errorf("the pass paused at a staging with no staged row of its own standing")
				}
				expectOld("at a staging of the pass that publishes")
			})
			if err != nil {
				t.Fatalf("the pass that publishes failed: %v", err)
			}
			if paused == 0 {
				t.Errorf("the pass staged nothing aside before it published the new rule")
			}
			after := prints.read()
			if after == before {
				t.Errorf("the pass left the rows, the members and the rules as they stood, and the save moves them")
			}
			if states := prints.others(before, after); states > 0 {
				t.Errorf("a reader between two commits of the passes saw %d states of the rows and the rules that are neither the one before them nor the one after them", states)
			}
			got, moved := readAll(), 0
			for id, value := range got {
				if old[id] != value {
					moved++
				}
			}
			if moved == 0 {
				t.Errorf("after the pass a read answers every eval as before the save, and the check needs a save that moves one")
			}
			r.settle(t)
			if rows := r.count(t, `select (select count(*) from eval_rebuild_days) + (select count(*) from eval_rebuild_members)`); rows != 0 {
				t.Errorf("the settled refresher leaves %d staged rows and members, want the cleanup to have deleted them all", rows)
			}
			expectTruth(t, change.name+", settled", r.storedFigures(t), r.truthFigures(t))
			t.Logf("%s: the failed pass left %d staged rows to the cleanup; the next paused at %d stagings and then moved %d evals",
				change.name, left, paused, moved)
		})
	}
}

// TestASettingsChangeSaysTheRowsStandAtItWhereItMovesTheDeployRepository: over a settled history,
// the pass after a save of the delivery settings logs the eval_days change of no eval, the word
// that the rows stand at the settings (delivery.SettingsApplied), which every evals view is
// recomputed for, only where the save moved the repositories a read of the evals chooses among
// (the project's source moved to another repository, DeployReposIn): none after the production
// rule moved, whose rewrite moves rows and logs a change of each eval it moved, under that eval's
// project; exactly one after the source moved to the history's second repository, in the commit
// that records the move and moves no row (plan T19 path 1: the repository the source left keeps its
// rows, and the one it reads holds no run); and exactly one after both
// moved back together, beside the rewrite's own changes. After each, the stored figures are the
// fold of the day rows.
func TestASettingsChangeSaysTheRowsStandAtItWhereItMovesTheDeployRepository(t *testing.T) {
	t.Parallel()
	r, deliveries := newSettingsRig(t, walkBatch)
	drain := func(what string) {
		t.Helper()
		if _, err := delivery.DrainPending(t.Context(), r.database.Pool); err != nil {
			t.Fatalf("%s: drain the change log's outbox: %v", what, err)
		}
	}
	settings := deliveries.Settings
	for _, change := range []struct {
		name    string
		change  func(*delivery.DeliverySettings)
		applied int
		rows    bool
	}{
		{"the production rule moved", func(s *delivery.DeliverySettings) { s.ProductionJobNames = []string{"release / a job no run holds"} }, 0, true},
		{"the deploy repository moved alone", func(s *delivery.DeliverySettings) { s.DeployRepo = deliveries.Repos[1] }, 1, false},
		{"both moved back", func(s *delivery.DeliverySettings) { *s = deliveries.Settings }, 1, true},
	} {
		change.change(&settings)
		drain(change.name + ", before the save")
		seq := r.latestSeq(t)
		r.putSettings(t, settings, alice)
		r.pass(t)
		drain(change.name)
		changes, err := delivery.ChangesSince(t.Context(), r.database.Pool, seq, 100000)
		if err != nil {
			t.Fatalf("%s: read the delivery changes after %d: %v", change.name, seq, err)
		}
		applied, ofEvals := 0, 0
		for _, one := range changes {
			switch {
			case one.Kind != delivery.ChangeKindEvalDays:
			case delivery.SettingsApplied(one):
				applied++
			case delivery.SettingsRecorded(one):
			default:
				ofEvals++
			}
		}
		if applied != change.applied {
			t.Errorf("%s: the pass logged %d eval_days changes of no eval, want %d", change.name, applied, change.applied)
		}
		if (ofEvals > 0) != change.rows {
			t.Errorf("%s: the pass logged %d eval_days changes of an eval, and the change moves rows is %t", change.name, ofEvals, change.rows)
		}
		expectTruth(t, change.name, r.storedFigures(t), r.truthFigures(t))
		t.Logf("%s: the pass logged %d eval_days changes of an eval and %d of no eval", change.name, ofEvals, applied)
	}
}

// TestASettingsRewritesFirstPaintsAreTheFoldOfTheRowsItWrote
// (dispatch://INFRA-978/comment/318dcc0c-c1b8-484c-85b4-d427706ab565, point 1): a settings
// rewrite's publication folds the first paint of each cut it marks from the rows it holds of the
// repository it rewrote, as its transaction has written them, and reads there only the rest of each
// cut's rows (rewrittenRows). Over deliverytest's history with an events source beside the GitHub
// one, which holds a posted deploy, so the project's union cut folds the GitHub repository's rows,
// held, with the events repository's, read alone; and over the three-source history with
// acme/omega-app#9 shipped by a run and named by a post, where OMEGA's union cut folds three GitHub
// repositories and its events repository and ALPHA's three GitHub repositories: each production
// rule change is saved and the pass's pages alone run (pageAlone), so no refold follows the commit.
// Then, of each cut whose first paint the commit folded, every stored row of the paint, and every
// day row it folded back to the paint's reach, holds the fold of the rows that stand
// (expectPaintTruth, truthFigures), and a fold of the paint from the rows a transaction reads back
// (foldFirstPaintOf, readFigureGroups) writes no stored figure: the fold of the rows the rewrite
// held is the fold of the stored rows after the commit, field for field and bit for bit, its stamps
// and oldest updated_at among them (expectPaintsFoldTheStoredRows). Red where the publication folds
// a held row as other than a read answers it: an updated_at other than its staging's, samples
// another group sorted, no deploy repository where a union cut's read names one, or a key, cut, day
// or eval DayWindowIn would not read.
func TestASettingsRewritesFirstPaintsAreTheFoldOfTheRowsItWrote(t *testing.T) {
	t.Parallel()
	t.Run("deliverytest's history with an events source", func(t *testing.T) {
		t.Parallel()
		r, deliveries := newSettingsRig(t, walkBatch)
		settings := deliveries.Settings
		putSources(t, r.database.Pool, deliveries.Project, settings.PopulationAuthors, deliveryseed.SourceOf(settings, nil), eventsSource)
		at := slices.IndexFunc(deliveries.PullRequests, func(pr delivery.DeliveryPullRequest) bool {
			return pr.Repo == deliveries.DeployRepo && pr.MergedAt != nil
		})
		if at < 0 {
			t.Fatalf("the history holds no merged pull request of %s", deliveries.DeployRepo)
		}
		named := deliveries.PullRequests[at]
		r.post(t, deliveries.Project, "release-1", named.MergedAt.Add(30*time.Minute), fmt.Sprintf("%s#%d", named.Repo, named.Number))
		r.settle(t)
		original := settings
		for _, step := range []struct {
			name   string
			change func(*delivery.DeliverySettings)
		}{
			{"the production job named as the staging gate's", func(s *delivery.DeliverySettings) {
				s.ProductionJobNames = []string{*original.StagingE2EJobName}
			}},
			{"the production job named back", func(s *delivery.DeliverySettings) { s.ProductionJobNames = original.ProductionJobNames }},
			{"the apply step named", func(s *delivery.DeliverySettings) { s.ProductionApplyStepName = new(settingsApplyStep) }},
			{"the apply step cleared", func(s *delivery.DeliverySettings) { s.ProductionApplyStepName = nil }},
		} {
			step.change(&settings)
			r.putSettings(t, settings, alice)
			r.pageAlone(t)
			r.expectPaintsFoldTheStoredRows(t, step.name)
			r.settle(t)
		}
	})
	t.Run("the three-source history", func(t *testing.T) {
		t.Parallel()
		const omegaRelease = "omega / release"
		r := newRefresherRig(t)
		r.seedSources(t)
		at := func(hour int) time.Time { return sourcesDay.Add(time.Duration(hour) * time.Hour) }
		r.mergeNine(t, at(9))
		r.deployRun(t, omegaApp, 3002, at(12), omegaRelease)
		r.post(t, "OMEGA", "release-9", at(11), omegaApp+"#9")
		r.settle(t)
		widened := ruleOfJob(opsJob)
		widened.ProductionJobNames = []string{opsJob, alphaJob}
		for _, step := range []struct {
			name, project string
			sources       []delivery.SourceInput
		}{
			{"OMEGA's source names run 3002's job alone", "OMEGA", []delivery.SourceInput{deliveryseed.SourceOf(ruleOfJob(omegaRelease), nil), eventsSource}},
			{"OMEGA's source names omegaJob again", "OMEGA", []delivery.SourceInput{deliveryseed.SourceOf(ruleOfJob(omegaJob), nil), eventsSource}},
			{"acme/alpha-ops' source names alphaJob beside opsJob", "ALPHA", []delivery.SourceInput{
				deliveryseed.SourceOf(ruleOfJob(alphaJob), nil), deliveryseed.SourceOf(widened, new(alphaOps)),
			}},
		} {
			putSources(t, r.database.Pool, step.project, []string{"dev-ana"}, step.sources...)
			r.pageAlone(t)
			r.expectPaintsFoldTheStoredRows(t, step.name)
			r.settle(t)
		}
	})
}

// expectPaintsFoldTheStoredRows checks, after a settings rewrite's publication and before any
// refold (pageAlone), each cut whose first paint the publication folded (its mark's ready_through
// set): every stored row of the paint holds the fold of the rows that stand (expectPaintTruth), and
// so does each stored day row it folded back to the paint's reach (paintReached); and a fold of the
// paint from the rows a transaction reads back (foldFirstPaintOf, by readFigureGroups) writes no
// stored figure, so a figure, stamp or oldest updated_at the publication's fold left other than that
// fold's fails it. It fails where the publication folded no first paint, which would make the check
// hold of nothing.
func (r *refresherRig) expectPaintsFoldTheStoredRows(t *testing.T, what string) {
	t.Helper()
	ctx := t.Context()
	painted := map[staleCut]cutMark{}
	for cut, mark := range r.staleMarks(t) {
		if mark.ready != nil {
			painted[cut] = mark
		}
	}
	if len(painted) == 0 {
		t.Fatalf("%s: the rewrite's publication folded no first paint, and the check needs one", what)
	}
	stored := r.storedFigures(t)
	marked := map[time.Time]map[staleCut][]string{}
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin the fold of the stored rows: %v", what, err)
	}
	defer tx.Rollback(ctx)
	for _, cut := range slices.SortedFunc(maps.Keys(painted), compareStaleCuts) {
		mark := painted[cut]
		scope, ok, err := readFigureScope(ctx, tx, r.build, cut.project)
		if err != nil || !ok {
			t.Fatalf("%s: read how far %s's figures are folded (%t): %v", what, cut.project, ok, err)
		}
		entries, err := readEntries(ctx, tx, cut.project, mark.evals)
		if err != nil {
			t.Fatalf("%s: read the evals of %s: %v", what, cut.project, err)
		}
		if _, err := foldFirstPaintOf(ctx, tx, scope, cut, mark, entries); err != nil {
			t.Fatalf("%s: fold the first paint of %s's cut %q from the stored rows: %v", what, cut.project, cut.repo, err)
		}
		if marked[scope.through] == nil {
			marked[scope.through] = map[staleCut][]string{}
		}
		marked[scope.through][cut] = mark.evals
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("%s: commit the fold of the stored rows: %v", what, err)
	}
	truth := r.truthFigures(t)
	for through, cuts := range marked {
		expectPaintTruth(t, what, through, cuts, stored, truth)
		paint := firstPaintOf(through)
		reached := Range{From: paintReach(paint), To: paint.days.From}
		lines := map[string]bool{}
		for _, held := range []map[string]figureRow{truth, stored} {
			for line := range held {
				lines[line] = true
			}
		}
		var wrong []string
		for _, line := range slices.Sorted(maps.Keys(lines)) {
			cut, evalID, day, ranged := figureLineKey(t, line)
			if evals, held := cuts[cut]; ranged || !held || evals != nil && !slices.Contains(evals, evalID) || !dayIn(day, reached) {
				continue
			}
			if row, held := stored[line]; !held || !row.same(truth[line]) {
				wrong = append(wrong, line)
			}
		}
		if len(wrong) > 0 {
			t.Errorf("%s: %d stored day rows the publication folded back to the first paint's reach are not the fold of the rows that stand, first ones:\n\t%s",
				what, len(wrong), strings.Join(wrong[:min(len(wrong), 12)], "\n\t"))
		}
	}
	if written := writtenFigures(stored, r.storedFigures(t)); len(written) > 0 {
		t.Errorf("%s: a fold of the stored rows of the %d first paints the publication folded writes %d stored figures rows, first ones:\n\t%s",
			what, len(painted), len(written), strings.Join(written[:min(len(written), 12)], "\n\t"))
	}
}

// TestARuleChangeOfOneRepositoryLeavesAnotherRepositorysRowsAndAttributionAsTheyStood
// (dispatch://INFRA-978/comment/318dcc0c-c1b8-484c-85b4-d427706ab565, point 2): over the
// three-source history, acme/alpha-app#5 of ALPHA-1 merges at 09:00 and #6, of no issue, at 09:30,
// each shipped by acme/alpha-app's run 1001, and #5 a member of ALPHA's rows of acme/alpha-ops of
// the day too, unshipped there; acme/alpha-ops#7 of ALPHA-1 merges at 11:00, after its run 2001,
// and waits. acme/alpha-ops' rule then names alphaJob beside opsJob, so its run 2002 ships #7, and
// the pass rewrites acme/alpha-ops' rows reading the attribution of its own pull requests alone
// (rewriteSettings, keepOtherPullRequests). Every day row and member of acme/alpha-app, its own
// (deploy_repo) and those of its pull requests in another repository's rows (repo), stands as it
// stood, written by the same transaction, and the attribution of its pull requests reads as it
// read; while ALPHA's member of #7 names 2002, and the stored figures are the fold of the rows. Red
// where the rewrite drops a member of acme/alpha-app's pull requests from the day it writes, or
// moves it.
func TestARuleChangeOfOneRepositoryLeavesAnotherRepositorysRowsAndAttributionAsTheyStood(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	r.seedSources(t)
	ctx, pool := t.Context(), r.database.Pool
	at := func(hour, minute int) time.Time {
		return sourcesDay.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute)
	}
	r.exec(t, "number ALPHA's issues after its first", `update projects set next_number = 2 where key = 'ALPHA'`)
	r.exec(t, "ALPHA's issue", `insert into issues (key, project_key, number, title, status, rank, repo, created_by, created_at)
		values ('ALPHA-1', 'ALPHA', 1, 'Alpha work', 'in_progress', '00000001', $1, '{"kind":"system","id":"sources-test"}', $2)`,
		alphaApp, sourcesDay.AddDate(0, 0, -1))
	for _, pr := range []struct {
		repo   string
		number int
		merged time.Time
		issue  *string
	}{
		{alphaApp, 5, at(9, 0), new("ALPHA-1")},
		{alphaApp, 6, at(9, 30), nil},
		{alphaOps, 7, at(11, 0), new("ALPHA-1")},
	} {
		if err := delivery.UpsertPullRequest(ctx, pool, delivery.DeliveryPullRequest{
			Repo: pr.repo, Number: pr.number, Title: fmt.Sprintf("change %d", pr.number), URL: fmt.Sprintf("https://github.com/%s/pull/%d", pr.repo, pr.number),
			Author: "dev-ana", FirstCommitAt: new(pr.merged.Add(-2 * time.Hour)), CreatedAt: new(pr.merged.Add(-time.Hour)), MergedAt: new(pr.merged),
			IssueKey: pr.issue, Sessions: []string{},
		}); err != nil {
			t.Fatalf("write %s#%d: %v", pr.repo, pr.number, err)
		}
	}
	r.settle(t)
	rowsOf := `select project_key || ' ' || eval_id || ' ' || deploy_repo || ' ' || series || ' ' || repo || ' ' || day::text, xmin::text
		from eval_days where deploy_repo = '` + alphaApp + `' or repo = '` + alphaApp + `'`
	membersOf := `select project_key || ' ' || family || ' ' || deploy_repo || ' ' || row_key, xmin::text
		from eval_day_members where deploy_repo = '` + alphaApp + `' or repo = '` + alphaApp + `'`
	// attributed is the attribution of acme/alpha-app's pull requests, as a day's read reads it.
	attributed := func() attribution {
		t.Helper()
		prs, err := delivery.ReadPullRequestsMergedBefore(ctx, pool, refresherToday.AddDate(0, 0, 1))
		if err != nil {
			t.Fatalf("read the pull requests: %v", err)
		}
		prs = slices.DeleteFunc(prs, func(pr delivery.DeliveryPullRequest) bool { return pr.Repo != alphaApp })
		if len(prs) != 2 {
			t.Fatalf("%s holds %d pull requests, want #5 and #6", alphaApp, len(prs))
		}
		read, err := readAttribution(ctx, r.registry, prs, nil)
		if err != nil {
			t.Fatalf("read the attribution of %s's pull requests: %v", alphaApp, err)
		}
		return read
	}
	rows, members, lists := r.xmins(t, rowsOf), r.xmins(t, membersOf), attributed()
	if n := r.count(t, `select count(*) from eval_day_members where project_key = 'ALPHA' and deploy_repo = $1 and row_key = $2 and shipped_by = ''`,
		alphaOps, PullRequestMember(alphaApp, 5)); n != 1 {
		t.Fatalf("acme/alpha-ops' rows of ALPHA hold %d members of %s#5, unshipped, want one", n, alphaApp)
	}
	if len(rows) == 0 || len(lists.lists) == 0 {
		t.Fatalf("acme/alpha-app holds %d rows and %d attribution lists, and the check needs some of each", len(rows), len(lists.lists))
	}
	widened := ruleOfJob(opsJob)
	widened.ProductionJobNames = []string{opsJob, alphaJob}
	putSources(t, pool, "ALPHA", []string{"dev-ana"}, deliveryseed.SourceOf(ruleOfJob(alphaJob), nil), deliveryseed.SourceOf(widened, new(alphaOps)))
	r.pass(t)
	if n := r.count(t, `select count(*) from eval_day_members where project_key = 'ALPHA' and deploy_repo = $1 and row_key = $2 and shipped_by = $3`,
		alphaOps, PullRequestMember(alphaOps, 7), RunMember(alphaOps, 2002)); n != 1 {
		t.Errorf("ALPHA's member of %s#7 names run 2002 %d times after the change, want once", alphaOps, n)
	}
	written := func(xmin string) string { return "written by " + xmin }
	if differ := sameValues(r.xmins(t, rowsOf), rows, written); len(differ) > 0 {
		t.Errorf("the rows of %s did not stand as they stood, first ones:\n\t%s", alphaApp, strings.Join(differ, "\n\t"))
	}
	if differ := sameValues(r.xmins(t, membersOf), members, written); len(differ) > 0 {
		t.Errorf("the members of %s did not stand as they stood, first ones:\n\t%s", alphaApp, strings.Join(differ, "\n\t"))
	}
	if got := attributed(); !reflect.DeepEqual(got, lists) {
		t.Errorf("the attribution of %s's pull requests reads %v after the change, want %v as before", alphaApp, got.lists, lists.lists)
	}
	expectTruth(t, "once the pass published acme/alpha-ops' new rule", r.storedFigures(t), r.truthFigures(t))
}

// TestASettingsRewriteLogsTheSameEvalDaysChangesAsTheTriggers: a settings rewrite's publication
// sets dispatch.eval_days_log_self = 'on' so the eval_days change triggers skip scanning their
// transition tables, and logs each moved eval's span itself through eval_days_change_log
// (logRewrittenChanges). Against a second fresh database over the exact same history where the
// triggers log every change instead (rewriteLogChangesSelf = false), each production rule and
// deploy card change logs the exact same sorted list of eval_days changes — RunKind, Repo, Ref,
// TOld and TNew to the microsecond, including SettingsRecorded and owner-key fan-out to readers —
// and leaves eval_day_owners holding the exact same rows.
func TestASettingsRewriteLogsTheSameEvalDaysChangesAsTheTriggers(t *testing.T) {
	// Not t.Parallel(): toggles the package-level rewriteLogChangesSelf seam.
	was := rewriteLogChangesSelf
	defer func() { rewriteLogChangesSelf = was }()

	byTriggers, deliveries := newSettingsRig(t, walkBatch)
	bySelf, _ := newSettingsRig(t, walkBatch)

	type evalChange struct {
		runKind, repo, ref string
		hasOld             bool
		oldMicro           int64
		hasNew             bool
		newMicro           int64
	}
	readEvalChanges := func(t *testing.T, r *refresherRig, seq int64) []evalChange {
		t.Helper()
		if _, err := delivery.DrainPending(t.Context(), r.database.Pool); err != nil {
			t.Fatalf("drain the change log's outbox: %v", err)
		}
		changes, err := delivery.ChangesSince(t.Context(), r.database.Pool, seq, 100000)
		if err != nil {
			t.Fatalf("read the delivery changes after %d: %v", seq, err)
		}
		var out []evalChange
		for _, c := range changes {
			if c.Kind != delivery.ChangeKindEvalDays {
				continue
			}
			item := evalChange{runKind: c.RunKind, repo: c.Repo, ref: c.Ref}
			if c.TOld != nil {
				item.hasOld, item.oldMicro = true, c.TOld.UTC().UnixMicro()
			}
			if c.TNew != nil {
				item.hasNew, item.newMicro = true, c.TNew.UTC().UnixMicro()
			}
			out = append(out, item)
		}
		slices.SortFunc(out, func(a, b evalChange) int {
			if c := cmp.Compare(a.runKind, b.runKind); c != 0 {
				return c
			}
			if c := cmp.Compare(a.repo, b.repo); c != 0 {
				return c
			}
			if c := cmp.Compare(a.ref, b.ref); c != 0 {
				return c
			}
			if a.hasOld != b.hasOld {
				if !a.hasOld {
					return -1
				}
				return 1
			}
			if c := cmp.Compare(a.oldMicro, b.oldMicro); c != 0 {
				return c
			}
			if a.hasNew != b.hasNew {
				if !a.hasNew {
					return -1
				}
				return 1
			}
			return cmp.Compare(a.newMicro, b.newMicro)
		})
		return out
	}

	type ownerRow struct {
		owner, repo    string
		sharers, lists []string
	}
	readOwners := func(t *testing.T, r *refresherRig) []ownerRow {
		t.Helper()
		rows, err := r.database.Pool.Query(t.Context(), `
			select owner, repo, sharers, lists from eval_day_owners order by owner
		`)
		if err != nil {
			t.Fatalf("read eval_day_owners: %v", err)
		}
		defer rows.Close()
		var out []ownerRow
		for rows.Next() {
			var one ownerRow
			if err := rows.Scan(&one.owner, &one.repo, &one.sharers, &one.lists); err != nil {
				t.Fatalf("scan eval_day_owners: %v", err)
			}
			out = append(out, one)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read eval_day_owners: %v", err)
		}
		return out
	}

	original := deliveries.Settings
	steps := []struct {
		name   string
		change func(*delivery.DeliverySettings)
	}{
		{"the apply step named", func(s *delivery.DeliverySettings) { s.ProductionApplyStepName = new(settingsApplyStep) }},
		{"the apply step cleared", func(s *delivery.DeliverySettings) { s.ProductionApplyStepName = nil }},
		{"the staging gate renamed to a job no run holds", func(s *delivery.DeliverySettings) { s.StagingE2EJobName = new("staging-e2e / run-v2") }},
		{"the staging gate named back", func(s *delivery.DeliverySettings) { s.StagingE2EJobName = original.StagingE2EJobName }},
	}
	settings := original
	for _, step := range steps {
		step.change(&settings)
		seqTriggers, seqSelf := byTriggers.latestSeq(t), bySelf.latestSeq(t)
		byTriggers.putSettings(t, settings, alice)
		bySelf.putSettings(t, settings, alice)

		rewriteLogChangesSelf = false
		byTriggers.pass(t)
		rewriteLogChangesSelf = true
		bySelf.pass(t)

		want := readEvalChanges(t, byTriggers, seqTriggers)
		got := readEvalChanges(t, bySelf, seqSelf)
		if len(want) <= 1 {
			t.Fatalf("%s: trigger run logged %d eval_days changes, want SettingsRecorded plus moved evals", step.name, len(want))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: self-logged eval_days changes differ from triggers\ngot  (%d): %+v\nwant (%d): %+v", step.name, len(got), got, len(want), want)
		}
		wantOwners, gotOwners := readOwners(t, byTriggers), readOwners(t, bySelf)
		if len(wantOwners) == 0 {
			t.Fatalf("%s: eval_day_owners is empty, want owner keys exercised", step.name)
		}
		if !reflect.DeepEqual(gotOwners, wantOwners) {
			t.Errorf("%s: eval_day_owners differs\ngot:  %+v\nwant: %+v", step.name, gotOwners, wantOwners)
		}
		t.Logf("%s: matched %d eval_days changes and %d eval_day_owners rows", step.name, len(got), len(gotOwners))
	}
}

// TestContainmentAndDaysInPartsMatchOneWorker verifies that parallel execution of containment
// (ProductionAppliesOnly, containmentOfOn, historyOfOn) and days (historyOwnersOn,
// movedDeliveryDaysOn, lostFirstDaysOn) produces bit-for-bit identical output across worker
// counts (1, 2, 4, 8, rewriteWorkers) over a rich deterministic history with multiple projects,
// owner keys, push and non-push runs, shipped and unshipped deploys, multiple deploy cards,
// skipped callers, timestamp ties, and both production-rule and staging-card changes.
func TestContainmentAndDaysInPartsMatchOneWorker(t *testing.T) {
	t.Parallel()
	const (
		repo       = "acme/infra"
		repoMixed  = "Acme/Infra"
		otherRepo  = "acme/other"
		prodA      = "production-apply / apply"
		prodB      = "deploy / production / apply"
		step       = "terraform apply"
		e2eOld     = "staging-e2e / e2e-v1"
		e2eNew     = "staging-e2e / e2e-v2"
		stageApply = "staging-deploy / deploy"
		nRuns      = 350
		nPRs       = 260
		nDays      = 28
	)
	base := time.Date(2025, 4, 1, 0, 0, 0, 0, time.UTC)
	start := base.AddDate(0, 0, 2)
	today := base.AddDate(0, 0, nDays-3)
	push := "push"
	manual := "workflow_dispatch"
	runSuccess := delivery.DeliveryRunConclusionSuccess
	runFailure := delivery.DeliveryRunConclusionFailure
	jobSuccess := delivery.DeliveryJobConclusionSuccess
	jobFailure := delivery.DeliveryJobConclusionFailure
	jobSkipped := delivery.DeliveryJobConclusionSkipped

	runs := make([]delivery.DeliveryRun, nRuns)
	jobs := make(map[int64][]delivery.DeliveryRunJob, nRuns)
	for i := range nRuns {
		// Deterministic non-monotonic order across days, with timestamp ties.
		idx := (i*97 + 13) % nRuns
		id := int64(20_000 + idx)
		dayOffset := idx % nDays
		// Group runs into 2-run buckets on each day so CreatedAt and CompletedAt tie.
		slot := (idx / nDays) / 2
		started := base.AddDate(0, 0, dayOffset).Add(time.Duration(slot) * 2 * time.Hour)
		var created *time.Time
		if idx%9 != 0 {
			c := started.Add(-15 * time.Second)
			if idx%11 == 0 {
				// Re-run started hours after GitHub created it.
				c = started.Add(-3 * time.Hour)
			}
			created = &c
		}
		var ev *string
		switch idx % 5 {
		case 0, 1, 2:
			ev = &push
		case 3:
			ev = &manual
		case 4:
			ev = nil
		}
		rc := &runSuccess
		if idx%13 == 0 {
			rc = &runFailure
		}
		runs[i] = delivery.DeliveryRun{
			Repo:       repo,
			RunID:      id,
			Event:      ev,
			Conclusion: rc,
			StartedAt:  started,
			CreatedAt:  created,
		}
		cStage := started.Add(3 * time.Minute)
		cE2E := started.Add(6 * time.Minute)
		// Quantize completion so distinct runs tie on CompletedAt.
		cProd := base.AddDate(0, 0, dayOffset).Add(time.Duration(slot)*2*time.Hour + 10*time.Minute)
		cProdLate := cProd.Add(4 * time.Minute)
		var rj []delivery.DeliveryRunJob
		if idx%3 != 0 {
			rj = append(rj, delivery.DeliveryRunJob{
				RunID: id, Name: stageApply, Conclusion: &jobSuccess, StartedAt: &started, CompletedAt: &cStage,
			})
		}
		if idx%2 == 0 {
			ec := &jobSuccess
			if idx%8 == 0 {
				ec = &jobFailure
			}
			rj = append(rj, delivery.DeliveryRunJob{
				RunID: id, Name: e2eOld, Conclusion: ec, StartedAt: &cStage, CompletedAt: &cE2E,
			})
		}
		if idx%3 == 1 {
			rj = append(rj, delivery.DeliveryRunJob{
				RunID: id, Name: e2eNew, Conclusion: &jobSuccess, StartedAt: &cStage, CompletedAt: &cE2E,
			})
		}
		switch idx % 7 {
		case 0:
			rj = append(rj, delivery.DeliveryRunJob{
				RunID: id, Name: prodA, Conclusion: &jobSuccess, StartedAt: &cE2E, CompletedAt: &cProd,
				ApplyStep: new(step), ApplyStepConclusion: &jobSuccess,
			})
		case 1:
			// Stood-down apply step: succeeds without step rule, skipped with step rule.
			rj = append(rj, delivery.DeliveryRunJob{
				RunID: id, Name: prodA, Conclusion: &jobSuccess, StartedAt: &cE2E, CompletedAt: &cProd,
				ApplyStep: new(step), ApplyStepConclusion: &jobSkipped,
			})
		case 2:
			// Missing apply step conclusion.
			rj = append(rj, delivery.DeliveryRunJob{
				RunID: id, Name: prodA, Conclusion: &jobSuccess, StartedAt: &cE2E, CompletedAt: &cProd,
				ApplyStep: new(step),
			})
		case 3:
			// Only prodB succeeds.
			rj = append(rj, delivery.DeliveryRunJob{
				RunID: id, Name: prodB, Conclusion: &jobSuccess, StartedAt: &cE2E, CompletedAt: &cProdLate,
			})
		case 4:
			// Skipped caller of prodA.
			rj = append(rj, delivery.DeliveryRunJob{
				RunID: id, Name: "production-apply", Conclusion: &jobSkipped, StartedAt: &cE2E, CompletedAt: &cProd,
			})
		case 5:
			// Failed prodA + skipped nested caller of prodB.
			rj = append(rj,
				delivery.DeliveryRunJob{RunID: id, Name: prodA, Conclusion: &jobFailure, StartedAt: &cE2E, CompletedAt: &cProd},
				delivery.DeliveryRunJob{RunID: id, Name: "deploy / production", Conclusion: &jobSkipped, StartedAt: &cE2E, CompletedAt: &cProd},
			)
		case 6:
			// Both prodA and prodB succeed with ties / distinct completions.
			rj = append(rj,
				delivery.DeliveryRunJob{RunID: id, Name: prodB, Conclusion: &jobSuccess, StartedAt: &cE2E, CompletedAt: &cProd},
				delivery.DeliveryRunJob{RunID: id, Name: prodA, Conclusion: &jobSuccess, StartedAt: &cE2E, CompletedAt: &cProdLate},
			)
		}
		jobs[id] = rj
	}

	prs := make([]delivery.DeliveryPullRequest, nPRs)
	lists := make(map[string]attributionList, nPRs)
	for i := range nPRs {
		prRepo := repo
		switch i % 9 {
		case 0:
			prRepo = repoMixed
		case 1:
			prRepo = otherRepo
		}
		dayOffset := i % (nDays - 1)
		merged := base.AddDate(0, 0, dayOffset).Add(time.Duration(i%6)*time.Hour + 30*time.Minute)
		created := merged.Add(-4 * time.Hour)
		var mergedPtr *time.Time
		if i%17 != 0 {
			mergedPtr = &merged
		}
		prs[i] = delivery.DeliveryPullRequest{
			Repo:      prRepo,
			Number:    i + 1,
			CreatedAt: &created,
			MergedAt:  mergedPtr,
		}
		member := PullRequestMember(prRepo, i+1)
		switch i % 6 {
		case 0:
			lists[member] = attributionList{terminal: "INFRA"}
		case 1:
			lists[member] = attributionList{terminal: "ENG"}
		case 2:
			lists[member] = attributionList{terminal: "OPS"}
		case 3:
			lists[member] = attributionList{terminal: "INFRA", conditions: []string{"INFRA", "ENG"}}
		case 4:
			lists[member] = attributionList{conditions: []string{"ENG", "OPS"}}
		case 5:
			// Unattributed PR -> plain owner key.
		}
	}
	attr := attribution{lists: lists}
	deploys := delivery.RunsWithJobs{Runs: runs, Jobs: jobs}

	baseSettings := delivery.DeliverySettings{
		DeployRepo:          repo,
		ProductionJobNames:  []string{prodA},
		StagingE2EJobName:   new(e2eOld),
		StagingApplyJobName: new(stageApply),
	}
	stepSettings := baseSettings
	stepSettings.ProductionApplyStepName = new(step)
	twoJobsSettings := stepSettings
	twoJobsSettings.ProductionJobNames = []string{prodA, prodB}
	stagingOnlySettings := baseSettings
	stagingOnlySettings.StagingE2EJobName = new(e2eNew)
	dropCardSettings := baseSettings
	dropCardSettings.StagingApplyJobName = nil

	transitions := []struct {
		name       string
		prev, next delivery.DeliverySettings
	}{
		{"apply step added", baseSettings, stepSettings},
		{"second production job added", stepSettings, twoJobsSettings},
		{"staging e2e job changed alone", baseSettings, stagingOnlySettings},
		{"staging apply card removed", baseSettings, dropCardSettings},
	}

	workerCounts := []int{2, 4, 8, rewriteWorkers}

	equalContainment := func(t *testing.T, label string, got, want containment) {
		t.Helper()
		if !maps.Equal(got.applied, want.applied) {
			t.Errorf("%s: applied maps differ (got %d, want %d)", label, len(got.applied), len(want.applied))
		}
		if len(got.containing) != len(want.containing) {
			t.Errorf("%s: containing len = %d, want %d", label, len(got.containing), len(want.containing))
			return
		}
		for i := range want.containing {
			g, w := got.containing[i], want.containing[i]
			if (g == nil) != (w == nil) || (g != nil && *g != *w) {
				t.Errorf("%s: containing[%d] = %+v, want %+v", label, i, g, w)
				break
			}
		}
	}

	equalHistory := func(t *testing.T, label string, got, want repoHistory) {
		t.Helper()
		equalContainment(t, label+".containment", got.containment, want.containment)
		if !reflect.DeepEqual(got.runByID, want.runByID) {
			t.Errorf("%s: runByID differs", label)
		}
		if !reflect.DeepEqual(got.shipped, want.shipped) {
			t.Errorf("%s: shipped differs", label)
		}
		if !reflect.DeepEqual(got.deploysByDay, want.deploysByDay) {
			t.Errorf("%s: deploysByDay differs", label)
		}
		if !reflect.DeepEqual(got.pushesByDay, want.pushesByDay) {
			t.Errorf("%s: pushesByDay differs", label)
		}
	}

	for _, tr := range transitions {
		kept := keptRepo{deploys: true, since: base, rule: tr.next}
		slugs, _ := settingsMoves(tr.prev, tr.next)
		prevCards, nextCards := measures.DeployCards(tr.prev), measures.DeployCards(tr.next)

		// Check ProductionAppliesOnly against ProductionApplies for both prev and next.
		for _, prod := range []delivery.Production{tr.prev.Production(), tr.next.Production()} {
			wantApplies := delivery.ProductionApplies(runs, jobs, prod).Applies
			for _, w := range append([]int{1}, workerCounts...) {
				gotApplies := delivery.ProductionAppliesOnly(runs, jobs, prod, w)
				if !slices.Equal(gotApplies, wantApplies) || (gotApplies == nil) != (wantApplies == nil) {
					t.Errorf("%s: ProductionAppliesOnly(workers=%d) differs from ProductionApplies", tr.name, w)
				}
			}
		}

		wantHist := historyOfOn(kept, deploys, prs, 1)
		wantWas := containmentOfOn(repo, deploys, prs, tr.prev.Production(), 1)
		wantOwners := historyOwnersOn(&wantHist, prs, attr, 1)
		wantMoved := movedDeliveryDaysOn(&wantHist, wantWas, prs, prevCards, nextCards, slugs, start, today, 1)
		if len(wantOwners) < 3 {
			t.Fatalf("%s: expected rich owner keys, got %v", tr.name, wantOwners)
		}
		if len(wantMoved) == 0 {
			t.Fatalf("%s: expected non-empty movedDeliveryDays, got none", tr.name)
		}

		for _, w := range workerCounts {
			label := fmt.Sprintf("%s (workers=%d)", tr.name, w)
			gotHist := historyOfOn(kept, deploys, prs, w)
			equalHistory(t, label+".historyOfOn", gotHist, wantHist)

			gotWas := containmentOfOn(repo, deploys, prs, tr.prev.Production(), w)
			equalContainment(t, label+".containmentOfOn", gotWas, wantWas)

			gotOwners := historyOwnersOn(&gotHist, prs, attr, w)
			if !slices.Equal(gotOwners, wantOwners) {
				t.Errorf("%s: historyOwnersOn = %v, want %v", label, gotOwners, wantOwners)
			}

			gotMoved := movedDeliveryDaysOn(&gotHist, gotWas, prs, prevCards, nextCards, slugs, start, today, w)
			if !slices.Equal(gotMoved, wantMoved) {
				t.Errorf("%s: movedDeliveryDaysOn = %v, want %v", label, gotMoved, wantMoved)
			}
		}
	}

	// Check lostFirstDaysOn across worker counts with multiple candidate days.
	kept := keptRepo{deploys: true, since: base, rule: stepSettings}
	hist := historyOfOn(kept, deploys, prs, 1)
	was := containmentOfOn(repo, deploys, prs, baseSettings.Production(), 1)
	slugs, _ := settingsMoves(baseSettings, stepSettings)
	moved := movedDeliveryDaysOn(&hist, was, prs, measures.DeployCards(baseSettings), measures.DeployCards(stepSettings), slugs, start, today, 1)
	prsByDay := prsByMergeDay(prs)
	allOwners := append([]string{"INFRA", "ENG", "OPS", "EMPTY"}, historyOwnersOn(&hist, prs, attr, 1)...)
	ids := map[string]bool{}
	for _, owner := range allOwners {
		for _, slug := range slugs {
			ids[EvalID(owner, slug)] = true
		}
	}
	dayOf := func(day time.Time) []ProjectDay {
		read := deliveryRead{Day: day, rules: []delivery.DeliverySettings{stepSettings}, days: []DeliveryDay{hist.deliveryDay(day, prs, prsByDay, attr)}}
		rows := make([]ProjectDay, len(allOwners))
		for p, project := range allOwners {
			rows[p] = read.Rows(project)
		}
		return rows
	}
	// Seed firsts across several moved days (with a later today) so lostFirstDays evaluates
	// multiple candidate days in parallel and extends days through today when one is lost.
	candInput := moved[:min(len(moved), 8)]
	lostToday := today.AddDate(0, 0, 5)
	firsts := map[string]map[evalKey]time.Time{}
	for p, owner := range allOwners {
		firsts[owner] = map[evalKey]time.Time{}
		for s, slug := range slugs {
			firsts[owner][evalKey{eval: EvalID(owner, slug), deployRepo: repo}] = candInput[(p+s)%len(candInput)]
		}
	}
	runLost := func(workers int) ([]time.Time, map[walkKey]map[evalKey]time.Time) {
		ref := &refresh{today: lostToday, first: map[walkKey]map[evalKey]time.Time{}}
		for _, owner := range allOwners {
			ref.first[walkKey{family: walkDelivery, project: owner}] = maps.Clone(firsts[owner])
		}
		got := ref.lostFirstDaysOn(slices.Clone(candInput), allOwners, firsts, ids, []string{repo}, dayOf, workers)
		return got, ref.first
	}
	wantLostDays, wantFirst := runLost(1)
	if len(wantLostDays) <= len(candInput) {
		t.Fatalf("lostFirstDays fixture did not trigger a lost first day (input=%d, after=%d)", len(candInput), len(wantLostDays))
	}
	for _, w := range workerCounts {
		gotLostDays, gotFirst := runLost(w)
		if !slices.Equal(gotLostDays, wantLostDays) {
			t.Errorf("lostFirstDaysOn(workers=%d): days = %v, want %v", w, gotLostDays, wantLostDays)
		}
		if !reflect.DeepEqual(gotFirst, wantFirst) {
			t.Errorf("lostFirstDaysOn(workers=%d): r.first differs", w)
		}
	}
}
