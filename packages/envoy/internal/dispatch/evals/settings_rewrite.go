package evals

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// settings_rewrite.go is the refresher's answer to a change of a deploy repository's rule.
// One pass stages the days of the delivery and CI evals whose rows of that repository
// the change moves, then publishes them with the new rule in one transaction, without
// starting a walk. The rule each repository's stored delivery and CI rows
// stand built under, and the project whose source reads it, are recorded beside them
// (eval_days_rules, migration 20261123020640), and a page compares them with the rules it reads
// (delivery.DeployRules) before it writes a day (syncSettings): field by field, since a settings
// change in the log names no field, and since rows can stand built under other rules than the
// change before the page's cursor implies (a page whose pass read the settings after a later
// change committed).
//
// A change that moves no eval writes nothing and begins no walk. One of a setting no day row reads
// (a workflow path, the population rule's authors and excluded repositories, the roll-up job), or
// one that leaves the production rule and every deploy card following the same names with the same
// step (the order of the production names, a staging job renamed between two names the production
// rule follows), moves no eval by settingsMoves, and the pass reads nothing. A source that names
// another repository, or reads a moved default repository, or a repository's source moved to
// another project, moves which repositories a read chooses among and which project reads each
// one's source key (deploy_repos.go, DeployReposIn; owners.go, sourceKey), a selection the page
// records with the rules: a repository keeps its rows and its rule once no source reads it, so only
// a repository's first rule builds its rows (syncKept). A production job name no run holds moves
// the rule's names but its verdict on no run and no card's part, so the rewrite reads the history
// and, once the delivery walk has written today, builds no day: it builds only the days whose rows
// the change can move (movedDeliveryDays). Until then it builds every day (rewriteSettings says
// why). It stages only the rows and members that moved, and marks only the cuts those rows reach.

// settingsMoves is the delivery and CI evals (by slug) whose day rows of one repository a change of
// its rule from prev to next can move, and the families of eval_day_members it can move, read from
// the code that builds the rows (readDeliveryDays, DeliveryDay.Rows and the measures they call). It
// moves the rows of that repository alone, where it holds a run (rewriteSettings):
//
//   - the production rule (production_job_names, production_apply_step_name): it decides which run
//     is a deploy (ProductionApplies), so containment (the three lead times to production, and the
//     delivery family, whose shipped_by is containment's and whose deploy runs count for the
//     projects of the pull requests they ship), deploy-frequency and deploy-run-success. And each
//     deploy card either settings make, with the CI family: a push run counts for the projects of
//     the deploy it is (attribution.pushRuns), which containment names, so the rule moves which
//     projects count each card's rows and members. The rule reads its names as a set
//     (Production.Job), so their order alone moves nothing.
//   - each deploy card (production-deploy, staging-e2e and staging-deploy, cardParts): the job
//     names it counts a run by and its apply step, and whether the settings make it at all. So the
//     production rule moves production-deploy, a staging job name its card, and a production job
//     name a staging card follows that card too (a name two cards follow counts for the first).
//     The push runs the cards read are every push run on main whatever its jobs, so a card's own
//     parts move no member.
//   - Project, the delivery-on project whose source reads the repository: none. A deploy run that
//     ships no pull request counts under the repository's source key (attribution.deploy,
//     INFRA-978 R12), whose rows are the same whichever project reads them, so a change of project
//     moves only which project reads the key, which the page records with the rule (recordRules).
//   - deploy_repo: none. It names the repository, which a change of the rule keeps.
//   - deploy_workflow_path, pr_checks_workflow_path, population_authors, excluded_repos and
//     pr_checks_rollup_job_name: none. The first four decide what the intake and the reconcile
//     store, each store a change of its own, and no read of a day names them; the roll-up job is
//     read at read time (the Pipeline's failing jobs, pr-ci's items) and by no day row.
func settingsMoves(prev, next delivery.DeliverySettings) (slugs, families []string) {
	moved, family := map[string]bool{}, map[string]bool{}
	before, after := cardParts(prev), cardParts(next)
	production := partOf(prev.ProductionJobNames, prev.ProductionApplyStepName) != partOf(next.ProductionJobNames, next.ProductionApplyStepName)
	if production {
		for _, slug := range leadTimeSlugs {
			moved[slug] = true
		}
		moved[SlugDeployFrequency], moved[SlugDeployRunSuccess], family[KindDelivery] = true, true, true
		for card, slug := range cardSlugs {
			_, was := before[card]
			_, is := after[card]
			if was || is {
				moved[slug], family[KindCI] = true, true
			}
		}
	}
	for card, slug := range cardSlugs {
		was, held := before[card]
		now, holds := after[card]
		if held != holds || was != now {
			moved[slug] = true
		}
	}
	return slices.Sorted(maps.Keys(moved)), slices.Sorted(maps.Keys(family))
}

// rulePart is what a production rule, or a deploy card, counts a run by: the job names it
// follows, sorted and each once, joined by a NUL (no job name holds one), and its apply step.
type rulePart struct {
	names   string
	step    string
	stepped bool
}

// partOf is the rulePart of a rule that follows names and reads the apply step step (nil for
// none).
func partOf(names []string, step *string) rulePart {
	part := rulePart{names: strings.Join(slices.Compact(slices.Sorted(slices.Values(names))), "\x00")}
	if step != nil {
		part.step, part.stepped = *step, true
	}
	return part
}

// cardParts is each deploy card settings make (measures.DeployCards) by its id, with what it counts
// a run by: the names it follows that no card before it follows, which measures.DeployJobsDay
// gives it, and its apply step.
func cardParts(settings delivery.DeliverySettings) map[measures.DeployJobCardID]rulePart {
	parts := map[measures.DeployJobCardID]rulePart{}
	taken := map[string]bool{}
	for _, card := range measures.DeployCards(settings) {
		var names []string
		for _, name := range card.JobNames {
			if !taken[name] {
				names = append(names, name)
			}
		}
		for _, name := range card.JobNames {
			taken[name] = true
		}
		parts[card.CardID] = partOf(names, card.Production.ApplyStep)
	}
	return parts
}

// RecordedRule is the fields of a repository's rule that eval_days_rules records with its stored
// delivery and CI rows, each exactly as stored, as one value: Project, whose source reads the
// repository ("" once none does), which reads the repository's source key and whose read selects
// the repository's rows (DeployReposIn), and the four fields a day row reads, the production
// rule's job names and apply step and the two staging jobs the deploy cards follow. Its fields are
// listed here and in the functions beside it alone: a rule's (RecordedOf), a rule or a source
// with them (on, OnSource), their comparison (same), and the record's scan of them (scanned) and
// write of them (args).
type RecordedRule struct {
	Project                 string
	ProductionJobNames      []string
	ProductionApplyStepName *string
	StagingE2EJobName       *string
	StagingApplyJobName     *string
}

// RecordedOf is the fields of rule eval_days_rules records.
func RecordedOf(rule delivery.DeliverySettings) RecordedRule {
	return RecordedRule{Project: rule.Project, ProductionJobNames: rule.ProductionJobNames, ProductionApplyStepName: rule.ProductionApplyStepName,
		StagingE2EJobName: rule.StagingE2EJobName, StagingApplyJobName: rule.StagingApplyJobName}
}

// on is rule with r's fields in place of its own.
func (r RecordedRule) on(rule delivery.DeliverySettings) delivery.DeliverySettings {
	rule.Project, rule.ProductionJobNames, rule.ProductionApplyStepName = r.Project, r.ProductionJobNames, r.ProductionApplyStepName
	rule.StagingE2EJobName, rule.StagingApplyJobName = r.StagingE2EJobName, r.StagingApplyJobName
	return rule
}

// OnSource is source with r's four fields a day row reads in place of its own: a source names no
// project, which is its project's.
func (r RecordedRule) OnSource(source delivery.SourceRule) delivery.SourceRule {
	source.ProductionJobNames, source.ProductionApplyStepName = r.ProductionJobNames, r.ProductionApplyStepName
	source.StagingE2EJobName, source.StagingApplyJobName = r.StagingE2EJobName, r.StagingApplyJobName
	return source
}

// same reports whether r and o agree on every field, each exactly as stored.
func (r RecordedRule) same(o RecordedRule) bool {
	return slices.Equal(r.ProductionJobNames, o.ProductionJobNames) &&
		sameName(r.ProductionApplyStepName, o.ProductionApplyStepName) && sameName(r.StagingE2EJobName, o.StagingE2EJobName) &&
		sameName(r.StagingApplyJobName, o.StagingApplyJobName) && r.Project == o.Project
}

// scanned is where a scan of the record's columns project_key (coalesced to ""),
// production_job_names, production_apply_step_name, staging_e2e_job_name and
// staging_apply_job_name, in that order, puts them (builtUnderIn).
func (r *RecordedRule) scanned() []any {
	return []any{&r.Project, &r.ProductionJobNames, &r.ProductionApplyStepName, &r.StagingE2EJobName, &r.StagingApplyJobName}
}

// args is r as a write of those columns takes it, in the same order, the job names never null
// (recordRules, recordRule).
func (r RecordedRule) args() []any {
	return []any{r.Project, nonNil(r.ProductionJobNames), r.ProductionApplyStepName, r.StagingE2EJobName, r.StagingApplyJobName}
}

// sameName reports whether two optional names are one.
func sameName(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// builtRule is one repository's row of eval_days_rules: the rule its stored delivery and CI rows
// stand built under (rule.DeployRepo the repository as its rows are keyed, rule.Project the project
// whose source reads it, "" once none does, and the four fields a day row reads), and the start of
// its history the rows are kept from (keptRepo.since), nil where it holds no delivery run and so no
// row.
type builtRule struct {
	rule  delivery.DeliverySettings
	since *time.Time
}

// readBuiltUnder reads the rules the stored delivery and CI rows stand built under (builtUnderIn).
func (s *Store) readBuiltUnder(ctx context.Context) (map[string]builtRule, error) {
	return builtUnderIn(ctx, s.database.Pool)
}

// builtUnderIn reads, in q, the rule each repository's stored delivery and CI rows stand built
// under (eval_days_rules), the fields recorded there alone (RecordedRule), by delivery.RuleKey:
// empty where none is recorded. A rule no source reads any more has no project ("").
func builtUnderIn(ctx context.Context, q delivery.Querier) (map[string]builtRule, error) {
	rows, err := q.Query(ctx, `
		select repo, coalesce(project_key, ''), production_job_names, production_apply_step_name, staging_e2e_job_name,
			staging_apply_job_name, kept_since
		from eval_days_rules
	`)
	if err != nil {
		return nil, fmt.Errorf("read the rules the day rows stand built under: %w", err)
	}
	built := map[string]builtRule{}
	for rows.Next() {
		var one builtRule
		var recorded RecordedRule
		if err := rows.Scan(slices.Concat([]any{&one.rule.DeployRepo}, recorded.scanned(), []any{&one.since})...); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read the rules the day rows stand built under: %w", err)
		}
		one.rule = recorded.on(one.rule)
		built[delivery.RuleKey(one.rule.DeployRepo)] = one
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the rules the day rows stand built under: %w", err)
	}
	return built, nil
}

// keptOf is the repositories built records rows of (those with a start), each with its start and
// its rule, in the byte order of their names: the set the rows stand built for (syncKept).
func keptOf(built map[string]builtRule) []keptRepo {
	var kept []keptRepo
	for _, one := range built {
		if one.since != nil {
			kept = append(kept, keptRepo{since: *one.since, rule: one.rule})
		}
	}
	slices.SortFunc(kept, func(a, b keptRepo) int { return cmp.Compare(a.rule.DeployRepo, b.rule.DeployRepo) })
	return kept
}

// BuiltSettingsIn is, read in q, the rule each of repos' stored delivery and CI rows answer under,
// by delivery.RuleKey: the rule of the source that reads it now (delivery.DeployRules over
// delivery.ListProjectSettings), with each field eval_days_rules records (RecordedRule: the four a
// day row reads and the source's project) as the refresher recorded it with the rows
// (recordRules), and the repository spelled as its rows are keyed; the recorded fields alone where
// no source reads it now; none where neither holds it. Between a save of the settings and the
// refresher's commit that brings the rows to them, a reader of the evals then reads the rows and
// the rule they were built under together, the old one whole, and from that commit on the new one
// whole. Where no pass has recorded the repository's rule (a source the refresher has not reached
// yet), it is the saved one. It reads the settings and the record once, whatever the number of
// repos, and nothing where repos is empty.
func BuiltSettingsIn(ctx context.Context, q delivery.Querier, repos []string) (map[string]delivery.DeliverySettings, error) {
	if len(repos) == 0 {
		return nil, nil
	}
	projects, err := delivery.ListProjectSettings(ctx, q)
	if err != nil {
		return nil, err
	}
	return BuiltSettingsOf(ctx, q, delivery.DeployRules(projects), repos)
}

// BuiltSettingsOf is BuiltSettingsIn over saved, the rules of the sources that read repositories
// now (delivery.DeployRules over the settings the caller already read in q), so a reader that needs
// the settings itself reads them once and answers one state of them: it reads the record alone,
// and nothing where repos is empty.
func BuiltSettingsOf(ctx context.Context, q delivery.Querier, saved []delivery.DeliverySettings, repos []string) (map[string]delivery.DeliverySettings, error) {
	if len(repos) == 0 {
		return nil, nil
	}
	built, err := builtUnderIn(ctx, q)
	if err != nil {
		return nil, err
	}
	answers := make(map[string]delivery.DeliverySettings, len(repos))
	for _, repo := range repos {
		key := delivery.RuleKey(repo)
		at := slices.IndexFunc(saved, func(rule delivery.DeliverySettings) bool { return delivery.RuleKey(rule.DeployRepo) == key })
		recorded, held := built[key]
		switch {
		case held && at >= 0:
			settings := RecordedOf(recorded.rule).on(saved[at])
			settings.DeployRepo = recorded.rule.DeployRepo
			answers[key] = settings
		case held:
			answers[key] = recorded.rule
		case at >= 0:
			answers[key] = saved[at]
		}
	}
	return answers, nil
}

// recordRules records, in q, built as the rules the stored delivery and CI rows stand built under
// (eval_days_rules): one row per repository, each written where a field moved, a rule no source
// reads any more kept with no project (null), with the repository's rows, so a source moved back to
// the repository, or a later source on it with the same rule, finds its rows built. A pass's page
// writes it with its cursors (commitPage). Where it moves a rule a read of the rows answers under
// (BuiltSettingsIn: a field of a recorded rule that moved, its project among them) it logs, in the
// same transaction, that the rules are recorded (logRulesRecorded), as the release before logs a
// record of its settings. A repository's first rule moves no such read, which answers the saved
// rule of a repository with none recorded, and neither does a move of where a repository's rows
// start alone (kept_since, syncKept), as the release before logs no record of the repositories
// kept: a page whose record moves only those logs nothing.
func recordRules(ctx context.Context, q pgx.Tx, built map[string]builtRule) error {
	moved := false
	for _, key := range slices.Sorted(maps.Keys(built)) {
		one := built[key]
		// The statement answers a row only where it wrote one, and whether it moved a field of a rule
		// recorded before it (held is the row as it stood before the statement, none for a first one).
		var ruleMoved bool
		err := q.QueryRow(ctx, `
			with held as (
				select project_key, production_job_names, production_apply_step_name, staging_e2e_job_name, staging_apply_job_name
				from eval_days_rules where repo = $1
			)
			insert into eval_days_rules (repo, project_key, production_job_names, production_apply_step_name,
				staging_e2e_job_name, staging_apply_job_name, kept_since)
			values ($1, nullif($2, ''), $3, $4, $5, $6, $7::date)
			on conflict (repo) do update
			set project_key = excluded.project_key, production_job_names = excluded.production_job_names,
				production_apply_step_name = excluded.production_apply_step_name,
				staging_e2e_job_name = excluded.staging_e2e_job_name, staging_apply_job_name = excluded.staging_apply_job_name,
				kept_since = excluded.kept_since, updated_at = now()
			where (eval_days_rules.project_key, eval_days_rules.production_job_names, eval_days_rules.production_apply_step_name,
					eval_days_rules.staging_e2e_job_name, eval_days_rules.staging_apply_job_name, eval_days_rules.kept_since)
				is distinct from (excluded.project_key, excluded.production_job_names, excluded.production_apply_step_name,
					excluded.staging_e2e_job_name, excluded.staging_apply_job_name, excluded.kept_since)
			returning exists (
				select 1 from held
				where (held.project_key, held.production_job_names, held.production_apply_step_name, held.staging_e2e_job_name,
						held.staging_apply_job_name)
					is distinct from (eval_days_rules.project_key, eval_days_rules.production_job_names,
						eval_days_rules.production_apply_step_name, eval_days_rules.staging_e2e_job_name,
						eval_days_rules.staging_apply_job_name))
		`, slices.Concat([]any{one.rule.DeployRepo}, RecordedOf(one.rule).args(), []any{one.since})...).Scan(&ruleMoved)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("record the rule the day rows of %s stand built under: %w", one.rule.DeployRepo, err)
		}
		moved = moved || ruleMoved
	}
	if !moved {
		return nil
	}
	return logRulesRecorded(ctx, q)
}

// recordRule records, in q, rule as the rule the stored delivery and CI rows of its repository
// (rule.DeployRepo, as recorded) stand built under, its project null where rule names none, its
// start left as it is, and logs in the same transaction that the rules are recorded
// (logRulesRecorded): the rewrite of that repository's change (rewriteSettings) writes it in the
// transaction that publishes the rows it staged under it.
func recordRule(ctx context.Context, q pgx.Tx, rule delivery.DeliverySettings) error {
	if _, err := q.Exec(ctx, `
		update eval_days_rules
		set project_key = nullif($2, ''), production_job_names = $3, production_apply_step_name = $4,
			staging_e2e_job_name = $5, staging_apply_job_name = $6, updated_at = now()
		where repo = $1
	`, append([]any{rule.DeployRepo}, RecordedOf(rule).args()...)...); err != nil {
		return fmt.Errorf("record the rule the day rows of %s stand built under: %w", rule.DeployRepo, err)
	}
	return logRulesRecorded(ctx, q)
}

// logRulesRecorded logs in q one eval_days change of no project that the rules the stored delivery
// and CI rows stand built under are recorded (delivery.SettingsRecorded: Ref
// delivery.SettingsRecordedRef, carrying the rewrite's mark), recorded in the change log's outbox
// as every eval change is (delivery_change_log_pending). The delivery routes and the live hub's
// delivery views answer under the recorded rules (BuiltSettingsIn), so the hub marks every delivery
// view for it and recomputes it at once (delivery.EvalDaysImmediate), whether or not the commit
// moved a day row; it marks no evals view, which names no project of it and is no SettingsApplied.
// Its callers are the rewrite's publication (recordRule, rewriteSettings) and the page's commit
// that records rules whose difference moved no eval (recordRules, commitPage); a save of the same
// values records nothing (syncSettings), and so logs nothing.
func logRulesRecorded(ctx context.Context, q pgx.Tx) error {
	if _, err := q.Exec(ctx, `select delivery_change_log_pending($1, $2, null, $3, null, null)`,
		delivery.ChangeKindEvalDays, delivery.EvalDaysWrittenBySettingsRewrite, delivery.SettingsRecordedRef); err != nil {
		return fmt.Errorf("log that the rules the day rows stand built under are recorded: %w", err)
	}
	return nil
}

// syncSettings brings the stored delivery and CI rows of each source repository to its rule as the
// pass reads it (r.rules) before the page writes a day under them, on every page, so no row is
// written under a rule the rows do not stand built under:
//
//   - where a repository's recorded rule (eval_days_rules, read once a pass) agrees with it on every
//     field recorded there (RecordedRule), nothing;
//   - where they differ, it rewrites that repository's days of the evals the difference moves whose
//     rows it can move (settingsMoves, rewriteSettings), which stages them aside and records the
//     rule in the one transaction that publishes them, or, where the difference moves no eval (the
//     project whose source reads it alone, which reads its source key, or no field a day row
//     reads) or the repository holds no deploy run, has the page record it with its cursors
//     (w.record);
//   - a repository no rule is recorded for is a new source: the page records its rule, and, where it
//     holds a delivery run, builds its rows as a repository whose first runs arrived (syncKept),
//     staged aside and published by the page's commit that records the rule (stageKept); a
//     recorded one no source reads any more keeps its rule, recorded with no project, and its rows
//     (refresh.keptRepos), so a source that reads it again under the same rule rebuilds nothing;
//   - where no rule is recorded for any repository (a database no pass of this release has brought
//     to its rules, or one a bench reset), the rows' rules are unknown, so it has the page record
//     them with its cursors and, in the same transaction, begin a rebuild of every served family
//     (rebuild.go), which verifies every day under the rules it reads aside while the stored rows
//     keep serving, or, where no delivery rows are served yet, begin the delivery walk again, which
//     builds every day under them in the open.
//
// The commit that records the rules says that the rows stand at them (markSettingsApplied), which
// recomputes every evals view, where the record moves what a read chooses (a source repository
// gained, or its project, the one a read selects its rows for and that reads its source key:
// eval_days_rules, DeployReposIn, eval_project_owners), or where none was recorded and the page
// read a change of the settings row, and says nothing otherwise: the rewrite's eval_days changes,
// one of each eval whose rows it moved, recompute the evals views of their projects, and a
// difference that moves no row and no selection moves nothing an evals view reads. A move of a
// source alone moves no repository's rule, so it writes no row of a repository: the page records
// the new selection with its cursors, in the commit that says the rows stand at the settings, from
// which on a read chooses its rows (DeployReposIn). The projects whose rules it moves, each a
// project a rule names before it and not after it or the other way round, are the projects whose
// failure rows the page writes whole against the new selection (w.failureSelection,
// ruleProjectsMoved), read off the rules before and after it once, whichever branch moved them.
func (r *refresh) syncSettings(ctx context.Context, w *pageWork) error {
	if err := r.readBuiltOnce(ctx); err != nil {
		return err
	}
	// The projects whose failure rows the page writes against the selection it moves are read off
	// the rules before and after it, whichever branch below moves them.
	was := ruleProjects(r.builtUnder)
	defer func() { w.failureSelection = ruleProjectsMoved(was, r.builtUnder) }()
	if len(r.rules) == 0 && len(r.builtUnder) == 0 {
		return nil
	}
	if len(r.builtUnder) == 0 {
		served, err := r.servingNext(ctx, walkDelivery, "")
		if err != nil {
			return err
		}
		switch {
		case served == nil:
			w.restart[walkDelivery] = true
		case w.rebuild == "":
			w.rebuild = rebuildSettings
		}
		for key, rule := range r.rules {
			r.builtUnder[key] = builtRule{rule: rule}
		}
		w.record, w.settingsApplied = true, w.settings
		return nil
	}
	kept, err := r.keptRepos(ctx)
	if err != nil {
		return err
	}
	for _, key := range slices.Sorted(maps.Keys(r.rules)) {
		next := r.rules[key]
		recorded, held := r.builtUnder[key]
		if !held {
			r.builtUnder[key], w.record, w.settingsApplied = builtRule{rule: next}, true, true
			continue
		}
		next.DeployRepo = recorded.rule.DeployRepo
		if RecordedOf(recorded.rule).same(RecordedOf(next)) {
			continue
		}
		r.builtUnder[key] = builtRule{rule: next, since: recorded.since}
		// Another project reading the repository moves the selection, which a read of either
		// project's evals answers.
		if recorded.rule.Project != next.Project {
			w.settingsApplied = true
		}
		at := slices.IndexFunc(kept, func(repo keptRepo) bool { return delivery.RuleKey(repo.rule.DeployRepo) == key && repo.deploys })
		slugs, families := settingsMoves(recorded.rule, next)
		if len(slugs) == 0 || at < 0 {
			w.record = true
			continue
		}
		if err := r.rewriteSettings(ctx, recorded.rule, kept[at], slugs, families); err != nil {
			return err
		}
	}
	for key, one := range r.builtUnder {
		if _, current := r.rules[key]; !current && one.rule.Project != "" {
			one.rule.Project = ""
			r.builtUnder[key] = one
			w.record, w.settingsApplied = true, true
		}
	}
	return nil
}

// ruleProjects is the project each of built's rules names ("" for none), by delivery.RuleKey.
func ruleProjects(built map[string]builtRule) map[string]string {
	projects := make(map[string]string, len(built))
	for key, one := range built {
		projects[key] = one.rule.Project
	}
	return projects
}

// ruleProjectsMoved is each project a repository's rule names in was (ruleProjects of the rules
// before a page's syncSettings) and not in built (the rules after it), or the other way round:
// the projects whose source repositories the page gains, loses or moves to another project, and so
// whose failure rows it writes whole against the selection it records (applyFailures). A page
// keeps every rule it read, so each repository of was is one of built.
func ruleProjectsMoved(was map[string]string, built map[string]builtRule) map[string]bool {
	moved := map[string]bool{}
	for key, one := range built {
		if before := was[key]; before != one.rule.Project {
			moved[before], moved[one.rule.Project] = true, true
		}
	}
	delete(moved, "")
	return moved
}

// readBuiltOnce reads the rules the stored delivery and CI rows stand built under
// (refresh.builtUnder) and the repositories they stand built for (refresh.keptUnder), once a pass:
// the first page's syncSettings, or a walk's first read of the kept repositories (keptRepos), which
// keeps those a recorded rule holds.
func (r *refresh) readBuiltOnce(ctx context.Context) error {
	if r.builtRead {
		return nil
	}
	built, err := r.store.readBuiltUnder(ctx)
	if err != nil {
		return err
	}
	r.builtUnder, r.keptUnder, r.builtRead = built, keptOf(built), true
	return nil
}

// syncKept compares the repositories kept now (keptRepos, read once the page has read its changes:
// the repositories that hold a delivery run and a rule, current or recorded, and the events
// repositories that hold a posted deploy) with those the delivery and CI rows stand built for
// (keptUnder, the recorded rules with a start), after syncSettings, so the record exists or the
// page's commit makes it. Where they differ the page records the new set with its cursors
// (w.record, each repository's start on its rule), and, where the stored delivery rows are whole
// through a day (eval_days_serving), builds the days of each repository that differs (w.kept,
// w.keptWas, refresh.writeNamed): a new repository's from its start on, the days between a moved
// one's two starts, and none of a gone one's, whose rows and members go. Those rows and members
// are staged aside before the commit (stageKept) and written by it, set-based over the staging,
// so the commit that records a repository's first rule publishes its rows with it and sends none
// of them. A repository becomes new where its first runs arrive under a rule or a source begins to
// read it under its first rule, and gone where its runs go, or an events repository's posted
// deploys or its source; a repository's source leaving it moves no set, so its rows stay
// (refresh.keptRepos), and a move of a source is a selection alone, recorded with the rules. Those
// are the rows and members a whole walk over the same runs holds, where the change that brought a
// repository's first runs names the days of its runs alone. A crash before the commit leaves the
// record as it was, and what was staged to the cleanup, so the next page finds the same
// difference.
func (r *refresh) syncKept(ctx context.Context, w *pageWork) error {
	if len(r.rules) == 0 && len(r.keptUnder) == 0 {
		return nil
	}
	kept, err := r.keptRepos(ctx)
	if err != nil {
		return err
	}
	if sameKept(kept, r.keptUnder) {
		return nil
	}
	w.kept, w.keptWas, w.record = kept, r.keptUnder, true
	r.keptUnder = kept
	for key, one := range r.builtUnder {
		one.since = nil
		r.builtUnder[key] = one
	}
	for _, repo := range kept {
		key := delivery.RuleKey(repo.rule.DeployRepo)
		one := r.builtUnder[key]
		since := repo.since
		one.rule.DeployRepo, one.since = repo.rule.DeployRepo, &since
		r.builtUnder[key] = one
	}
	return nil
}

// sameKept reports whether a and b, each in the byte order of the names, are the same
// repositories with the same starts.
func sameKept(a, b []keptRepo) bool {
	return slices.EqualFunc(a, b, func(x, y keptRepo) bool { return x.rule.DeployRepo == y.rule.DeployRepo && x.since.Equal(y.since) })
}

// rewriteWorkers is the most goroutines rewriteSettings runs at once, each computing one
// repository's containment under one rule, building one day or folding one stored figure: the
// CPUs the process may use, up to this many. Every open evals view the rewrite moves waits for its
// commit (R14's 2 s), and none is recomputed before it.
const rewriteWorkers = 16

// rewriteWorkerCount is how many goroutines rewriteSettings runs in parallel for its in-memory
// phases: the CPUs the process may use, capped at rewriteWorkers.
func rewriteWorkerCount() int {
	return max(1, min(runtime.GOMAXPROCS(0), rewriteWorkers))
}

// memberParts is how many parts of the days rewriteSettings reads the stored members of, each
// on a connection of its own: a production rule's rewrite reads those of every day of the
// history, which read whole took longer than the build beside it.
const memberParts = 4

// rewriteHistoryReaders is how many statements read the jobs of the history's deploy runs at once,
// each of rewriteRunsPerRead runs, on a connection of its own
// (delivery.ReadDeployHistoryForContainment).
const (
	rewriteHistoryReaders = 4
	rewriteRunsPerRead    = 500
)

// seriesOf is the zero rows of next, and those of prev of a series next holds none of: the
// series either settings make, each once.
func seriesOf(next, prev []DayRow) []DayRow {
	type series struct{ eval, deployRepo, name string }
	held := make(map[series]bool, len(next))
	for _, row := range next {
		held[series{row.EvalID, row.DeployRepo, row.Series}] = true
	}
	for _, row := range prev {
		if one := (series{row.EvalID, row.DeployRepo, row.Series}); !held[one] {
			held[one], next = true, append(next, row)
		}
	}
	return next
}

// rewriteDays is how many days rewriteSettings builds at a time: what it holds at once is a
// chunk's days, their rows and their samples, as many as a pass's batch of the delivery walk
// writes, rather than every day of the history, beside the rows of the evals it rewrites of every
// day built, which it writes once the last chunk is built.
const rewriteDays = walkBatch

// memberKey is a member's identity in eval_day_members, and memberAt where it is counted.
type memberKey struct {
	project, family, deployRepo, rowKey string
}

type memberAt struct {
	day             time.Time
	repo, shippedBy string
}

// readMembers reads every member of projects under families counted under one of deployRepos on
// one of days, by its key, and none where days is empty. eval_day_members_day (project_key,
// family, day) keys its filter of the days. projects (every project and owner key) and days (every
// day of the history a rewrite builds) grow with the history, so each goes in cuts
// (statementChunks), each statement one cut of each: the projects in cuts of at most half of
// statementBytes, all in one where they fit, and the days in cuts of what the rest of a statement
// holds. A member stands on one day, so no two statements read it.
func (s *Store) readMembers(ctx context.Context, projects, families, deployRepos []string, days []time.Time) (map[memberKey]memberAt, error) {
	held := map[memberKey]memberAt{}
	if len(families) == 0 || len(projects) == 0 || len(deployRepos) == 0 || len(days) == 0 {
		return held, nil
	}
	projectBytes := 0
	for i := range projects {
		projectBytes += textBytes(&projects[i])
	}
	// A cut of the projects takes at most reserve bytes, the rest of a statement its other lists:
	// statementChunks closes a cut at statementBytes, counted from statementBytes-reserve.
	reserve := min(projectBytes, statementBytes/2)
	base := paramBytes(4) + reserve
	for _, list := range [][]string{families, deployRepos} {
		for i := range list {
			base += textBytes(&list[i])
		}
	}
	dayBytes := func(*time.Time) int { return 4 + 8 }
	for named := range statementChunks(projects, statementBytes-reserve, textBytes) {
		for dates := range statementChunks(days, base, dayBytes) {
			rows, err := s.database.Pool.Query(ctx, `
				select project_key, family, deploy_repo, row_key, day, repo, shipped_by from eval_day_members
				where project_key = any($1) and family = any($2) and deploy_repo = any($3) and day = any($4::date[])
			`, named, families, deployRepos, dates)
			if err != nil {
				return nil, fmt.Errorf("read the members of %v: %w", families, err)
			}
			var key memberKey
			var at memberAt
			if _, err := pgx.ForEachRow(rows, []any{&key.project, &key.family, &key.deployRepo, &key.rowKey, &at.day, &at.repo, &at.shippedBy}, func() error {
				at.day = measures.Midnight(at.day)
				held[key] = at
				return nil
			}); err != nil {
				return nil, fmt.Errorf("read the members of %v: %w", families, err)
			}
		}
	}
	return held, nil
}

// keepPushRuns drops from stored, the stored members a rewrite read, each of the CI family that is
// no push run on main of the repositories it rewrites (deploys, each repository's deploy runs on
// main): a PR-checks run's, which no day the rewrite builds holds (dayOf builds the push runs
// alone), so it stands as stored rather than going from each day the rewrite writes.
func keepPushRuns(stored map[memberKey]memberAt, deploys map[string]delivery.RunsWithJobs) {
	pushes := map[string]bool{}
	for _, history := range deploys {
		for _, run := range history.Runs {
			if run.Event != nil && *run.Event == "push" {
				pushes[RunMember(run.Repo, run.RunID)] = true
			}
		}
	}
	maps.DeleteFunc(stored, func(key memberKey, _ memberAt) bool {
		return key.family == KindCI && !pushes[key.rowKey]
	})
}

// keepOtherPullRequests drops from stored, the stored members a rewrite of repo read, each of the
// delivery family of another repository: a pull request's, since every deploy run of the family is
// repo's own. No rule of repo ships one (delivery.ContainingRun, by the repository's name without
// case), so where the stored rows are whole the days the rewrite builds leave it out
// (rewriteSettings), and its member stands as stored rather than going from each day the rewrite
// writes.
func keepOtherPullRequests(stored map[memberKey]memberAt, repo string) {
	maps.DeleteFunc(stored, func(key memberKey, at memberAt) bool {
		return key.family == KindDelivery && !strings.EqualFold(at.repo, repo)
	})
}

// rewriteSettings rewrites, under repo's rule as the pass reads it (repo.rule, refresh.rules), the
// days of the evals slugs names and the members of families whose rows of repo the change from
// prev, the rule those rows stand built under, can move, as the whole delivery walk under the new
// rule writes them, in one pass that begins no walk. It rewrites repo's rows alone, a kept
// repository (keptRepos) that holds a deploy run, which the production rule and the deploy cards
// judge; every other source repository's rows stand built under their own rules, which the change
// does not move, and so do the events repositories' rows, which time each pull request by the
// project's own posted deploys alone (postedDayAs): a read chooses, among the rows it reads, the
// first deploy to ship a pull request (shippedOnce). A repository that holds no deploy run moves
// with no field of its rule, and its rows and members are left as they are:
//
//   - the serving record (servingNext), which says whether the stored delivery rows are whole
//     through today; then the reads, side by side: every deploy run on main of the repository, of
//     its fields those the parts below read alone, with its jobs of the names either rule judges
//     by and each card the change moves follows under either settings
//     (delivery.ReadDeployHistoryForContainment); the population pull requests, read apart, of
//     the repository alone where the stored rows are whole through today (one of another
//     repository adds nothing to the repository's rows there but its member, which stands as
//     stored: keepOtherPullRequests), of every repository where they are not, and then their
//     attribution lists (readAttributionSideBySide), which no deploy run moves; the stored rows of
//     the moved evals of every project and owner key, by project and day (readSettingsRows); the
//     stored members of the families of the repository, in parts (readMembers, memberParts), none
//     where it builds none, of the CI family the push runs' alone: the days build no PR-checks
//     run, whose project its pull request's issue decides (attribution.check), which no setting
//     moves, so its members stand as stored; the walk's first input day (deliveryInputStart, over
//     every kept repository), each project's first days of each series either settings make
//     (firstDays) and the record of the walks (readWalks);
//   - containment over the repository's history as the deploy repository (historyOf): the new
//     production rule's verdict on each run (delivery.ProductionAppliesOnly, which judges a run by
//     its own jobs alone, and by its jobs of the judged names as by every job, in parts side by
//     side), each pull request's first shipping apply (delivery.ShippingIndex, looked up in parts
//     side by side), and each deploy's shipped set, the pull requests whose first shipping apply it
//     is (Deploys.ShippedBy's rule over every day at once); and, where it builds the days the
//     change can move alone (below), the old rule's verdict and first shipping applies
//     (containmentOf), the new rule's where the rule did not change. Both rules, the per-day run
//     indexes, and the pull requests by merge day run side by side across up to rewriteWorkers
//     goroutines; beside the containment, the days and the build, another goroutine drops from the
//     stored members those no day builds (keepPushRuns, keepOtherPullRequests), so they stand as
//     stored;
//   - the days to build, from the delivery walk's first day through today: those whose rows the
//     change can move (movedDeliveryDays), none for a change that moves no verdict and no card's
//     part, and every day after one of them that was a moved eval's first input day and holds no
//     input of it under the new settings (lostFirstDays); or every day, where the rows may not
//     stand built under prev: no delivery rows are served yet (eval_days_serving), or the delivery
//     walk is to begin or has days left (a family's first walk begins it), and a day it has not
//     reached holds rows of the settings before those its walk began under, which no comparison of
//     prev with the new settings finds;
//   - then, aside from the rows that serve: those days in day order a chunk at a time
//     (rewriteDays), each chunk's days built side by side, each repository's DeliveryDay as
//     readDeliveryDays builds it from those rows and each project's rows of the day
//     (deliveryRead.Rows); then, in day order, each project's day as the walk writes it
//     (writeDelivery, dropUnshipped, zerosFrom and noteBuilt), by the first input days the walk
//     builds by: those the build itself finds, day by day from the first, where it builds every
//     day, and otherwise the store's, which the walk built, but those lostFirstDays drops; with the
//     zero rows of each series from its first input day on where the stored delivery rows are
//     whole through the day (servingNext), and with none where they are not (writeNamed's rule);
//     and of the days written, those holding a row or that can hold a stored row of a moved eval
//     (on or after its first stored first input day), the rows of the evals slugs names and the
//     members of families. A day built that moves a series' first input day earlier adds the days
//     after it up to the old one, of that project alone (firstMoved). Each chunk's rows are
//     compared at once with the stored rows of its days (diffDay), and each whose stored row holds
//     other values or is missing, and each stored row of a moved eval of the repository on a day
//     written that the day no longer holds, are staged (ruleStaging, stageDayRows: in statements
//     of at most statementBytes of parameters, a short transaction a chunk), and no row that
//     stands, by one of ruleStagers transactions side by side (stageDayRowsBeside) beside the
//     builds of the next chunks; once the last chunk is built, the members of families of the
//     repository whose day, repository or shipping run moved, or that are new, and those of the
//     days written that the days no longer hold, are staged, side by side (stageMovedMembers),
//     beside the last rows' stagings, and no other member. No reader reads what is staged: every
//     read answers the old rule's rows, members, figures and rule together;
//   - then one transaction publishes them: it flips the staging, records the rule as the one
//     the repository's rows stand built under (recordRule), the repositories they stand built for
//     left as they are (syncKept's), writes the staged rows and members, set-based over the
//     staging (stagedRowWrites, stagedMemberWrites), marks stale each cut the changed and deleted
//     rows reach, naming the evals those rows moved (markMovedCuts: one mark of a cut stands for
//     every deploy repository of it, the project's union cut, `deploy_repo` `*`, among them),
//     folds the first paints of the marked cuts whose marks name only computed evals
//     (foldMarkedFirstPaints, paintReached) from the rows it holds of the repository, as the
//     transaction has written them, and the rest of each cut's rows read in the transaction
//     (rewrittenRows), and begins a building rebuild again
//     (replaceRebuild). Where the rule moves the repository's source to another project, which
//     moves the reader of its source key, the same transaction marks with them the cuts that move
//     moves rows into or out of and folds their first paints alike (selectionMoves, read before
//     the rule is recorded), as a page's commit does for a move of the source alone
//     (publishMove). The same pass refolds the rest of every marked cut after the commit,
//     beginning with any first paint still owed (refoldStaleCuts); until then a read folds a
//     marked eval's day rows wherever the stored figures it reads are not folded again
//     (builtCut.serves). The refold writes no day row and logs no change.
//     Its eval_days changes are one per eval, as every transaction's are (migration
//     20261117100014), each under the project that reads the eval (an owner key's under each
//     project that reads the key), so the evals views of each project whose rows moved hear of the
//     whole change once, at the publication and at no staging, and each carries the rewrite's mark
//     (MarkSettingsRewrite), so the view is recomputed for them at once. It says no word that the
//     rows stand at the settings (markSettingsApplied): the repository it rewrites is one a read
//     chooses before and after, so no view of a project whose rows did not move hears of it. With
//     no day to build it stages nothing and writes no row, member or figure: the rule recorded and
//     a building rebuild begun again alone.
//
// A day it does not build holds the rows it would build: its inputs, its rows' first days and the
// settings its rows read are what they were built from. It clears no day of eval_days_owed: it
// writes the moved evals of a day alone, and a day owed is owed the rewrite of every eval of its
// families (writeOwed). It records each day it wrote in the pass's report, as the walk does, and
// the first days it moved (noteBuilt), but no day as done (refresh.done): a change of the same
// page that names a day writes that day whole after it. Once it has committed it logs what each of
// its parts took and what it wrote (rewriteTimes).
func (r *refresh) rewriteSettings(ctx context.Context, prev delivery.DeliverySettings, repo keptRepo, slugs, families []string) error {
	var times rewriteTimes
	times.start()
	next := repo.rule
	pool := r.store.database.Pool
	end := r.today.AddDate(0, 0, 1)
	prevCards, cards := measures.DeployCards(prev), measures.DeployCards(next)
	prevProduction, production := prev.Production(), next.Production()
	kept, err := r.keptRepos(ctx)
	if err != nil {
		return err
	}
	name := repo.rule.DeployRepo
	names := []string{name}
	// One read of the runs serves both rules and the cards the change moves, under both settings.
	// ProductionApplies picks a run's production job among its jobs of the rule's own names alone
	// (Production.Job) and judges that job alone (Production.Conclusion): the jobs of other names it
	// is given reach only its unmatched runs, which no day row reads. DeployJobsDay counts each card
	// by its jobs of the names it follows alone. So each rule's verdict on a run read with the jobs
	// of all these names, and each moved card's part of a day (dayOf, movedDeliveryDays), is the one
	// a read of its own names gives.
	//
	// A name that only cards the change leaves follow is not read, and the rewrite keeps what a read
	// of it would build. Of the cards' rows it keeps the moved cards' alone (slugs). Their members
	// are the day's push runs, every push run on main whatever its jobs, each counting for the
	// projects of the deploy it is: a card's jobs move none of them, and the production rule moves
	// which projects count each, so the rewrite keeps them where families names the CI family
	// (settingsMoves). A card's jobs move only the values of its own rows, never which rows a day
	// holds, since DeployJobsDay gives every card a part of each day with a push run; so each
	// project's day holds the rows the walk's does, which the first days noteBuilt moves, the days
	// written and their zero rows read. The production rule's names, unlike those, are read
	// whatever slugs names (the two rules name one set where it did not move): its verdicts decide
	// which projects a deploy counts for (attribution.deploy) and which lead times a day keeps
	// (dropUnshipped), and so which rows each project's day holds.
	followed := slices.DeleteFunc(slices.Concat(prevCards, cards), func(card measures.DeployJobCard) bool {
		return !slices.Contains(slugs, cardSlugs[card.CardID])
	})
	judged := slices.Compact(slices.Sorted(slices.Values(slices.Concat(prevProduction.JudgedJobNames(), production.JudgedJobNames(),
		measures.DeployCardJobNames(followed)))))

	// served is the first day the stored delivery rows are not whole through (servingNext). Where
	// they are whole through today (whole), every day the rewrite builds holds the zero rows of each
	// series from its first input day on (computed, below), and then a pull request of another
	// repository adds to the repository's rows its member alone: no deploy of the repository ships
	// it under any rule (delivery.ContainingRun), so it is a sample of none of its lead times, and a
	// row of a lead time it alone stands in counts none (n 0), which is the day's zero row from the
	// series' first input day on and which dropUnshipped drops before it, and which moves no first
	// input day (noteBuilt, firstMoved). So the rewrite leaves those pull requests out of the days
	// it builds, reads the attribution of the repository's own alone, and keeps their members as
	// they stand (keepOtherPullRequests); where the rows are not whole, it builds every pull request
	// of a day, as the walk does.
	served, err := r.servingNext(ctx, walkDelivery, "")
	if err != nil {
		return err
	}
	whole := served != nil && r.today.Before(*served)
	var deploys map[string]delivery.RunsWithJobs
	var prs []delivery.DeliveryPullRequest
	var attribute attribution
	var input *time.Time
	var walks map[walkKey]walkState
	// owners is the delivery family's owners (refresh.owners), and the owner keys the rewritten
	// history counts rows for that the store holds none of yet, added below once it is attributed.
	owners := slices.Clone(r.owners)
	var firsts map[string]map[evalKey]time.Time
	var storedByDay map[projectDay][]DayRow
	// memberDays is every day a stored member of the repository rewritten can stand on: from the
	// start of its history (keptRepo.since, before which none is kept) through today.
	var memberDays []time.Time
	for day := repo.since; !day.After(r.today); day = day.AddDate(0, 0, 1) {
		memberDays = append(memberDays, day)
	}
	parts := min(memberParts, len(memberDays))
	partTimes := make([]time.Duration, parts)
	// The reads side by side, each on a connection of its own. The pull requests are read apart
	// from the deploy runs, so their attribution, which reads them alone, is read beside the deploy
	// runs and their jobs, the slowest read (delivery.ReadDeployHistoryForContainment, which reads
	// the jobs by the runs' ids and not by a subselect over every run of the repository, and of each
	// run the columns the rewrite reads alone): of the repository's own pull requests where the rows
	// are whole, of every one where they are not. The stored rows of the moved evals are read of
	// every day (readSettingsRows), which the days the rewrite writes are among, whichever it finds
	// to build, and the stored members of every day they can stand on, in parts of the days
	// (readMembers): a member stands on one day, so no two parts read it, and one stored on a day
	// the rewrite does not build is read and left alone. Only the refresher writes the
	// computation's rows and members, one pass at a time (RefresherLease), so what it reads here is
	// what its transaction then writes over, as a span's write reads it (compareSpan), and what the
	// publication's first paints fold of the rows it does not write (rewrittenRows).
	reads := []func(context.Context) error{
		func(ctx context.Context) (err error) {
			began := time.Now()
			deploys, times.deployRunsRead, err = delivery.ReadDeployHistoryForContainment(ctx, pool, names, judged, rewriteHistoryReaders, rewriteRunsPerRead)
			times.deploysRead = time.Since(began)
			return err
		},
		func(ctx context.Context) (err error) {
			began := time.Now()
			if prs, err = delivery.ReadPullRequestsMergedBefore(ctx, pool, end); err != nil {
				return err
			}
			if whole {
				prs = slices.DeleteFunc(prs, func(pr delivery.DeliveryPullRequest) bool { return !strings.EqualFold(pr.Repo, name) })
			}
			times.pullRequestsRead = time.Since(began)
			attribute, err = readAttributionSideBySide(ctx, r.store, prs)
			times.attributionRead = time.Since(began) - times.pullRequestsRead
			return err
		},
		func(ctx context.Context) (err error) {
			began := time.Now()
			storedByDay, err = r.store.readSettingsRows(ctx, owners, slugs, names)
			times.rowsRead = time.Since(began)
			return err
		},
		func(ctx context.Context) (err error) {
			input, err = r.store.deliveryInputStart(ctx, kept)
			return err
		},
		func(ctx context.Context) (err error) {
			// Each series either settings make: one the new settings unmake (a deploy card) holds
			// rows the rewrite deletes from its first day on (lostFirstDays).
			began := time.Now()
			zeros := make(map[string][]DayRow, len(owners))
			rules := keptRules(kept)
			// The rules before the change: the rewritten repository's under prev.
			prevRules := slices.Clone(rules)
			if at := slices.IndexFunc(prevRules, func(rule delivery.DeliverySettings) bool {
				return delivery.RuleKey(rule.DeployRepo) == delivery.RuleKey(name)
			}); at >= 0 {
				prevRules[at] = prev
			}
			for _, project := range owners {
				zeros[project] = seriesOf(ZeroDeliveryDay(project, r.today, rules).Rows, ZeroDeliveryDay(project, r.today, prevRules).Rows)
			}
			firsts, err = r.store.firstDays(ctx, zeros, nil)
			times.firstDaysRead = time.Since(began)
			return err
		},
		func(ctx context.Context) (err error) {
			walks, err = r.store.readWalks(ctx)
			return err
		},
	}
	stored := map[memberKey]memberAt{}
	var gathering sync.Mutex
	for i := range parts {
		part := memberDays[i*len(memberDays)/parts : (i+1)*len(memberDays)/parts]
		reads = append(reads, func(ctx context.Context) error {
			began := time.Now()
			held, err := r.store.readMembers(ctx, owners, families, names, part)
			if err != nil {
				return err
			}
			partTimes[i] = time.Since(began)
			gathering.Lock()
			defer gathering.Unlock()
			maps.Copy(stored, held)
			return nil
		})
	}
	if err := store.ReadSideBySide(ctx, reads...); err != nil {
		return fmt.Errorf("read the delivery history for a settings change: %w", err)
	}
	times.reads = times.lap()
	if parts > 0 {
		times.membersRead = slices.Max(partTimes)
	}
	// The stored members no day builds are dropped from stored beside the containment, the days and
	// the build, so they stand as stored: of the CI family each that is no push run on main of the
	// repository (keepPushRuns), which reads the history's runs alone, and of the delivery family,
	// where the days leave the other repositories' pull requests out (whole), theirs
	// (keepOtherPullRequests). Nothing reads stored again until the members are staged below.
	var keeping sync.WaitGroup
	if keepPushes, keepOthers := slices.Contains(families, KindCI), whole && slices.Contains(families, KindDelivery); keepPushes || keepOthers {
		keeping.Go(func() {
			began := time.Now()
			if keepPushes {
				keepPushRuns(stored, deploys)
			}
			if keepOthers {
				keepOtherPullRequests(stored, name)
			}
			times.pushMembers = time.Since(began)
		})
	}
	defer keeping.Wait()
	earliest := map[evalKey]time.Time{}
	for _, first := range firsts {
		// An eval id names its project, so no two projects' entries share a key.
		maps.Copy(earliest, first)
	}
	ids := map[string]bool{}
	for _, project := range owners {
		for _, slug := range slugs {
			ids[EvalID(project, slug)] = true
		}
	}
	// heldFrom is the first day each project can hold a stored row of a moved eval of the
	// repository on: the earliest first input day the store holds of one (every row of a series
	// lies on or after it). A day built from it on is written though it builds no row, so its stale
	// rows go.
	heldFrom := map[string]time.Time{}
	for project, first := range firsts {
		for key, since := range first {
			if from, held := heldFrom[project]; ids[key.eval] && key.deployRepo == name && (!held || since.Before(from)) {
				heldFrom[project] = since
			}
		}
	}
	start := earliestOf(input, earliest)
	walk, found := walks[walkKey{family: walkDelivery}]
	// The days the change can move alone are built where the stored delivery rows are whole and the
	// delivery walk has written today (no walk begun again rebuilds them), and they need the old
	// rule's verdict beside the new one's. A change of the rule's project alone moves no row: a
	// deploy that ships no pull request counts under the repository's source key, whichever project
	// reads it (attribution.deploy).
	movedOnly := start != nil && served != nil && found && walk.next != nil && walk.next.After(r.today)
	// The first input days the rows are built by are the whole walk's. Where every day is built,
	// they are those the build itself finds, day by day from the first (noteBuilt): a series of the
	// repository begins on the first day it holds input under the new rule, whatever rows the store
	// held of it, and every other repository's series keeps its own. Where the days the change can
	// move are built alone, the walk has written today, and the store's first days are the ones it
	// built (refresh.firstOf), but a first input day the change leaves with no input (lost, below).
	for _, project := range owners {
		first := firsts[project]
		if !movedOnly {
			first = maps.Clone(first)
			if first == nil {
				first = map[evalKey]time.Time{}
			}
			maps.DeleteFunc(first, func(key evalKey, _ time.Time) bool { return key.deployRepo == name })
		}
		r.first[walkKey{family: walkDelivery, project: project}] = first
	}
	// Those first input days are the rewrite's own, and hold none of a repository it does not
	// rewrite where it builds every day: once it ends, a later write of the pass builds by the
	// store's (storedFirst), which hold the rewrite's from its commit on, so each owner's goes
	// from the pass's (r.first), the owner keys the history adds below among them. A day written
	// by the pass's own first days, emptied here, would leave out the zero rows of every series
	// of a repository the rewrite did not build, and its write would delete them (R12).
	defer func() {
		for _, project := range owners {
			delete(r.first, walkKey{family: walkDelivery, project: project})
		}
	}()
	// computed reports whether the stored delivery rows are whole through day (servingNext): a day
	// they are not holds the rows with input alone, as any write outside the walk leaves it
	// (writeNamed).
	computed := func(day time.Time) bool {
		return served != nil && day.Before(*served)
	}
	// The old rule is the new one where its names (in their order) and its step are the same, as
	// for a staging job renamed, and containmentOf reads the settings' production rule alone, so
	// its verdict is the one history holds.
	sameRule := slices.Equal(prev.ProductionJobNames, next.ProductionJobNames) && sameName(prev.ProductionApplyStepName, next.ProductionApplyStepName)
	workers := rewriteWorkerCount()
	var prsByDay map[time.Time][]int
	var history repoHistory
	var was containment
	// The history's containment under each rule, its per-day run indexes, and the pull requests
	// by merge day, each in parts side by side.
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(workers)
	group.Go(func() error {
		if err := groupCtx.Err(); err != nil {
			return err
		}
		prsByDay = prsByMergeDay(prs)
		return nil
	})
	group.Go(func() error {
		if err := groupCtx.Err(); err != nil {
			return err
		}
		history = historyOfOn(repo, deploys[name], prs, workers)
		return nil
	})
	if movedOnly && !sameRule {
		group.Go(func() error {
			if err := groupCtx.Err(); err != nil {
				return err
			}
			was = containmentOfOn(name, deploys[name], prs, prevProduction, workers)
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return err
	}
	times.containment = times.lap()
	// The owner keys the history counts rows for are found beside the days the change can move,
	// which read none of them, each in parts side by side.
	var keys []string
	var finding sync.WaitGroup
	finding.Go(func() { keys = historyOwnersOn(&history, prs, attribute, workers) })
	var days []time.Time
	if movedOnly {
		if sameRule {
			was = history.containment
		}
		days = movedDeliveryDaysOn(&history, was, prs, prevCards, cards, slugs, *start, r.today, workers)
	} else if start != nil {
		for day := *start; !day.After(r.today); day = day.AddDate(0, 0, 1) {
			days = append(days, day)
		}
	}
	finding.Wait()
	for _, owner := range keys {
		if slices.Contains(owners, owner) {
			continue
		}
		owners = append(owners, owner)
		r.first[walkKey{family: walkDelivery, project: owner}] = map[evalKey]time.Time{}
		for _, slug := range slugs {
			ids[EvalID(owner, slug)] = true
		}
	}
	r.noteOwners(owners)
	// dayOf is each project's rows of day: the repository's DeliveryDay of it, as readDeliveryDays
	// builds it, from the history's rows under the new rule (repoHistory.deliveryDay).
	dayOf := func(day time.Time) []ProjectDay {
		read := deliveryRead{Day: day, rules: []delivery.DeliverySettings{next}, days: []DeliveryDay{history.deliveryDay(day, prs, prsByDay, attribute)}}
		rows := make([]ProjectDay, len(owners))
		for p, project := range owners {
			rows[p] = read.Rows(project)
		}
		return rows
	}
	if movedOnly {
		began := time.Now()
		days = r.lostFirstDays(days, owners, firsts, ids, names, dayOf)
		times.lost = time.Since(began)
	}
	times.days = times.lap()

	members := map[memberKey]memberAt{}
	// written is each project's day whose members the rewrite writes.
	written := map[projectDay]bool{}
	// zeros is each project's zero rows of a day of no input under the new settings
	// (ZeroDeliveryDay), of today: a day's are the same rows on that day (zeroRowsOn).
	zeros := map[string][]DayRow{}
	// moved is the eval and repository of each day row the rewrite changed or deleted, by the
	// project or owner key that held it. All deploy repositories of a cut share one stale mark.
	moved := map[string]map[evalRepo]bool{}
	note := func(row *DayRow) {
		if moved[row.ProjectKey] == nil {
			moved[row.ProjectKey] = map[evalRepo]bool{}
		}
		moved[row.ProjectKey][evalRepo{eval: row.EvalID, repo: row.Repo}] = true
	}
	// rewritten is what the publication leaves of the stored rows of the moved evals of the
	// repository, which its first paints fold: each day the rewrite rewrote, by key, and the moment
	// the staging of each day's rows gave them (stageDayRowsBeside's).
	rewritten := &rewrittenRows{deployRepo: name, slugs: slugs, stored: storedByDay, rewrote: map[projectDay]rewrittenDay{}}

	// Each chunk of days is built, compared with the stored rows of its days (diffDay) and handed to
	// one of ruleStagers goroutines that stage what moved aside, side by side, each in a short
	// transaction of its own under the rule's staging (ruleStaging, stageDayRowsBeside), beside the
	// builds of the next chunks, while the rows the old rule built keep serving beside the rule they
	// stand recorded under. Once the last chunk is built, the members are staged, side by side,
	// beside the last rows' stagings; then one short transaction publishes them all with the new
	// rule (below).
	staging := &ruleStaging{build: r.build}
	sendRows, waitRows, stagingCtx := staging.stageDayRowsBeside(ctx, r.store)
	type dayWrite struct{ changed, gone []DayRow }
	builtDays, builtRows, sent := len(days), 0, 0
	buildErr := func() error {
		// pending is the days left to build, in day order; reached is, of each day a moved first
		// day reaches that is no other day to build, the projects whose series it begins.
		pending, scheduled := slices.Clone(days), make(map[time.Time]bool, len(days))
		for _, day := range days {
			scheduled[day] = true
		}
		reached := map[time.Time]map[string]bool{}
		for len(pending) > 0 {
			chunk := pending[:min(rewriteDays, len(pending))]
			pending = pending[len(chunk):]
			// The chunk's days built side by side.
			built := make([][]ProjectDay, len(chunk))
			group, groupCtx := errgroup.WithContext(ctx)
			group.SetLimit(min(runtime.GOMAXPROCS(0), rewriteWorkers))
			chunkBegan := time.Now()
			for index, day := range chunk {
				group.Go(func() error {
					if err := groupCtx.Err(); err != nil {
						return err
					}
					built[index] = dayOf(day)
					return nil
				})
			}
			if err := group.Wait(); err != nil {
				return err
			}
			times.buildDays += time.Since(chunkBegan)

			// The chunk's days the walk writes, in day order, as it moves each eval's first input
			// day. A day of a project that builds no row and can hold a stored row of a moved eval
			// (heldFrom) is written all the same, so its stale rows and members go. A day a moved
			// first day reaches is built once the day that moved it is, and can be after a later
			// moved day: its inputs being what they were, it moves no first day, and so no row of
			// a day after it.
			var added []time.Time
			var write dayWrite
			for index, day := range chunk {
				only := reached[day]
				for p, project := range owners {
					if only != nil && !only[project] {
						continue
					}
					own := built[index][p]
					first := r.first[walkKey{family: walkDelivery, project: project}]
					own.Rows = dropUnshipped(own.Rows, first, day)
					if movedOnly {
						reach := firstMoved(own.Rows, first, ids, day, r.today)
						for one := reach.first; !reach.first.IsZero() && !one.After(reach.last); one = one.AddDate(0, 0, 1) {
							if !scheduled[one] {
								scheduled[one], reached[one] = true, map[string]bool{}
								added = append(added, one)
							}
							if reached[one] != nil {
								reached[one][project] = true
							}
						}
					}
					full := own
					if computed(day) && begunBy(first, day) {
						if zeros[project] == nil {
							zeros[project] = ZeroDeliveryDay(project, r.today, []delivery.DeliverySettings{next}).Rows
						}
						full = own.WithZeros(zeroRowsOn(zerosFrom(zeros[project], first, day), day))
					}
					if from, held := heldFrom[project]; len(full.Rows) == 0 && (!held || day.Before(from)) {
						continue
					}
					var rows []DayRow
					for _, row := range full.Rows {
						if ids[row.EvalID] {
							rows = append(rows, row)
						}
					}
					diffBegan := time.Now()
					changed, gone := diffDay(storedByDay[projectDay{project: project, day: day}], rows)
					times.diff += time.Since(diffBegan)
					builtRows += len(rows)
					for i := range changed {
						note(&changed[i])
					}
					for i := range gone {
						note(&gone[i])
					}
					write.changed, write.gone = append(write.changed, changed...), append(write.gone, gone...)
					if len(changed)+len(gone) > 0 {
						rewritten.rewrote[projectDay{project: project, day: measures.Midnight(day)}] = rewrittenDay{changed: changed, gone: gone}
					}
					if only == nil {
						written[projectDay{project: project, day: day}] = true
						for _, member := range full.Members {
							if slices.Contains(families, member.Family) {
								key := memberKey{project: project, family: member.Family, deployRepo: member.DeployRepo, rowKey: member.RowKey}
								members[key] = memberAt{day: day, repo: member.Repo, shippedBy: member.ShippedBy}
							}
						}
					}
					r.noteBuilt(walkDelivery, project, day, own.Rows)
					r.report.days[builtDay{family: walkDelivery, project: project, day: day}] = true
				}
			}
			if len(write.changed)+len(write.gone) > 0 {
				sent += len(write.changed)
				if err := sendRows(write.changed, write.gone); err != nil {
					return err
				}
			}
			if len(added) > 0 {
				builtDays += len(added)
				pending = slices.SortedFunc(slices.Values(slices.Concat(pending, added)), time.Time.Compare)
			}
		}
		return nil
	}()
	times.build = times.lap()
	// The members are staged beside the last rows' stagings, on their context (stagingCtx), which
	// the first failed row staging ends and waitRows ends once the members are staged: once a row
	// staging has failed, the build's next send answers its error, no member staging begins, and
	// one already running stops at its next statement or transaction.
	var memberErr error
	if buildErr == nil {
		keeping.Wait()
		began := time.Now()
		memberErr = staging.stageMovedMembers(stagingCtx, r.store, stored, members, written)
		times.stagedMembers, times.membersDiff = time.Since(began), staging.membersDiff
	}
	staged, span, stageErr := waitRows()
	times.stagedRows = span
	if stageErr != nil {
		return stageErr
	}
	if buildErr != nil {
		return buildErr
	}
	if memberErr != nil {
		return memberErr
	}
	rewritten.stagedAt(staged)
	times.staging = times.lap()

	// The publication: one transaction that flips the staging, records the new rule beside
	// the rows it built, writes them and the members, set-based over the staging, marks stale the
	// cuts whose rows moved and folds the first paints of those whose marks name only computed
	// evals.
	began := time.Now()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the publication of a settings change's rewrite: %w", err)
	}
	defer tx.Rollback(ctx)
	// Each statement planned for the arrays it is sent: a connection's cached statement can turn
	// generic after its fifth run.
	if _, err := tx.Exec(ctx, `set local plan_cache_mode = force_custom_plan`); err != nil {
		return fmt.Errorf("plan the publication of a settings change's rewrite: %w", err)
	}
	if err := MarkSettingsRewrite(ctx, tx); err != nil {
		return err
	}
	before, err := readRewriteCounts(ctx, tx)
	if err != nil {
		return err
	}
	if err := staging.flip(ctx, tx); err != nil {
		return err
	}
	// A rewrite that also moves the repository's source to another project moves the reader of its
	// source key, read before the rule is recorded, and its commit marks the cuts that moves
	// (selectionMoves), as a page's commit marks those of a move of the sources alone.
	var owned *selectionRead
	if prev.Project != next.Project {
		read, err := readSelection(ctx, tx)
		if err != nil {
			return err
		}
		owned = &read
	}
	// The rule is recorded before any row is written: the project it names reads the repository's
	// source key (eval_project_owners), so the rewrite's change logging (logRewrittenChanges) and
	// the marks below mark their cuts for the project the new rule names. It is the rules' place in
	// the eval tables' lock order too (defaults.go), before eval_days, where the boot's rename pass
	// locks them (store's repoRenameLines), so the two wait for each other in turn.
	if err := recordRule(ctx, tx, next); err != nil {
		return err
	}
	times.bookkeeping = times.lap()
	// The staged rows' writes log no eval_days change of their own (dispatch.eval_days_log_self,
	// migration 20261203144039): the rewrite logs each moved eval's span itself once they are
	// written (logRewrittenChanges), from the rows it holds. The setting is turned off again at once,
	// so every later write of the transaction logs its changes through the triggers as before.
	if rewriteLogChangesSelf {
		if _, err := tx.Exec(ctx, `select set_config('dispatch.eval_days_log_self', 'on', true)`); err != nil {
			return fmt.Errorf("mark a settings rewrite to log its own eval_days changes: %w", err)
		}
	}
	if err := staging.writeRows(ctx, tx); err != nil {
		return err
	}
	if rewriteLogChangesSelf {
		if _, err := tx.Exec(ctx, `select set_config('dispatch.eval_days_log_self', 'off', true)`); err != nil {
			return fmt.Errorf("end a settings rewrite's logging of its own eval_days changes: %w", err)
		}
		if err := logRewrittenChanges(ctx, tx, rewritten); err != nil {
			return err
		}
	}
	if err := staging.writeMembers(ctx, tx); err != nil {
		return err
	}
	times.published = times.lap()
	// The marks of the source's move, where the rule moves it, are written with the rewrite's own in
	// one batch of the marks in their key order (markMovedCuts), and their first paints folded in one
	// fold, under the selection that stands once the rule is recorded.
	var published *movePublished
	var sourced map[staleCut][]string
	if owned != nil {
		move, marks, err := selectionMoves(ctx, tx, r.projects, nil, nil, nil, *owned, nil)
		if err != nil {
			return err
		}
		published, sourced = &move, marks
	}
	scopeOf := figureScopeReader(ctx, tx, r.build)
	marks, err := markMovedCuts(ctx, tx, scopeOf, moved, sourced)
	if err != nil {
		return err
	}
	times.cutsMarked, times.markCuts = len(marks), times.lap()
	// The rewrite folds its first paints on as many goroutines as it builds days on: the views that
	// wait for its commit wait for its fold, and no view reads beside it what the fold takes CPUs
	// from. It folds the rows it holds of the repository rather than read back in the transaction
	// what it has just written (rewrittenRows), and reads there only the rest of each cut's rows.
	paintCtx := withFoldWorkers(withFigureTimes(ctx, &times.figures), rewriteWorkers)
	if times.paints, err = foldMarkedFirstPaints(paintCtx, tx, scopeOf, marks, paintReached, rewritten.groups); err != nil {
		return err
	}
	times.paints.took = times.lap()
	if published != nil {
		published.paints = times.paints
	}
	// A rebuild that is building may have staged rows the new settings move: it begins again,
	// under them (rebuild.go).
	if err := replaceRebuild(ctx, tx, "", "", nil); err != nil {
		return err
	}
	after, err := readRewriteCounts(ctx, tx)
	if err != nil {
		return err
	}
	times.bookkeeping += times.lap()
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the publication of a settings change's rewrite: %w", err)
	}
	times.commit = times.lap()
	times.publication = time.Since(began)
	if published != nil {
		published.log("the deploy sources", began, time.Now())
	}
	r.store.drainChanges(ctx)
	times.drain = times.lap()
	times.log(after.minus(before), builtDays, builtRows, sent)
	return nil
}

// rewriteLogChangesSelf tells rewriteSettings' publication to set dispatch.eval_days_log_self = 'on'
// so eval_days' change triggers skip scanning their transition tables, and to log each moved eval's
// span itself through eval_days_change_log (logRewrittenChanges). Always true in production; a test
// sets it to false to compare self-logged changes against trigger-logged changes on the exact same
// rewrite.
var rewriteLogChangesSelf = true

// logRewrittenChanges logs, in tx, one eval_days change span per (project_key, eval_id) that
// rewritten moved (changed or deleted rows in rewritten.rewrote), through eval_days_change_log,
// in the order the change triggers log them (order by project_key, eval_id). It leaves out any
// non-owner project deleted since the rewrite's reads, matching stagedRowWrites' filter so no
// change is logged for a row that was not written or deleted.
func logRewrittenChanges(ctx context.Context, tx pgx.Tx, rewritten *rewrittenRows) error {
	type spanKey struct{ project, eval string }
	spans := map[spanKey]daySpan{}
	add := func(day time.Time, rows []DayRow) {
		for i := range rows {
			k := spanKey{project: rows[i].ProjectKey, eval: rows[i].EvalID}
			s, ok := spans[k]
			if !ok {
				spans[k] = daySpan{first: day, last: day}
				continue
			}
			if day.Before(s.first) {
				s.first = day
			}
			if day.After(s.last) {
				s.last = day
			}
			spans[k] = s
		}
	}
	for at, day := range rewritten.rewrote {
		add(at.day, day.changed)
		add(at.day, day.gone)
	}
	if len(spans) == 0 {
		return nil
	}
	projects := make([]string, 0, len(spans))
	evalIDs := make([]string, 0, len(spans))
	firstDays := make([]time.Time, 0, len(spans))
	lastDays := make([]time.Time, 0, len(spans))
	for k, s := range spans {
		projects, evalIDs = append(projects, k.project), append(evalIDs, k.eval)
		firstDays, lastDays = append(firstDays, s.first), append(lastDays, s.last)
	}
	if _, err := tx.Exec(ctx, `
		select eval_days_change_log(moved.project_key, moved.eval_id, moved.first_day, moved.last_day)
		from (
			select g.project_key, g.eval_id, g.first_day, g.last_day
			from unnest($1::text[], $2::text[], $3::date[], $4::date[]) as g(project_key, eval_id, first_day, last_day)
			where starts_with(g.project_key, '`+ownerPrefix+`') or g.project_key in (select key from projects)
			order by g.project_key, g.eval_id
		) moved
	`, projects, evalIDs, firstDays, lastDays); err != nil {
		return fmt.Errorf("log the eval_days changes of a settings change's rewrite: %w", err)
	}
	return nil
}

// evalRepo is a written row's eval and repository, without its deploy repository.
type evalRepo struct {
	eval, repo string
}

// rewrittenRows is what a rewrite of a settings change (rewriteSettings) leaves of the stored rows
// of the evals it rewrites (slugs) of the repository it rewrites (deployRepo), as its publication's
// transaction holds them once it has written them: the rows it read of every project and owner key
// and every day (stored, readSettingsRows), less each it deleted and with each it wrote in its
// place (rewrote, by key and day), each at the moment its staging gave it (stagedAt). Only the
// refresher writes the computation's rows, one pass at a time (RefresherLease), so no other row of
// them stands. The publication's first paints fold them from memory (groups) rather than read back
// in the transaction the rows it has just written, and read there only the rest of each cut's
// rows. keys and published hold what that transaction answered of each project (keysOf,
// publishes), read once.
type rewrittenRows struct {
	deployRepo string
	slugs      []string
	stored     map[projectDay][]DayRow
	rewrote    map[projectDay]rewrittenDay
	keys       map[string][]readKey
	published  map[[2]string]bool
}

// rewrittenDay is what a rewrite wrote of one key's rows of a day (changed) and deleted (gone).
type rewrittenDay struct {
	changed, gone []DayRow
}

// readKey is a key a project's read of its rows reads (eval_project_owners): the project's own or
// an owner key, and whether the project reads its rows through the repository (viaAsRead).
type readKey struct {
	owner string
	via   bool
}

// stagedAt sets each row the rewrite wrote as the publication writes it and a read answers it
// (stagedRowWrites, scanDay): its day the UTC midnight, each of its times to the microsecond
// Postgres keeps, in UTC, and its updated_at the moment its day's rows were staged at (staged,
// ruleStaging.stageDayRows).
func (w *rewrittenRows) stagedAt(staged map[time.Time]time.Time) {
	for at, day := range w.rewrote {
		for i := range day.changed {
			row := &day.changed[i]
			row.Day = measures.Midnight(row.Day)
			row.LastAt, row.LastRecordedAt = storedMoment(row.LastAt), storedMoment(row.LastRecordedAt)
			row.UpdatedAt = staged[at.day]
		}
	}
}

// storedMoment is at as Postgres keeps it, to the microsecond, in UTC: nil where at is.
func storedMoment(at *time.Time) *time.Time {
	if at == nil {
		return nil
	}
	kept := at.Truncate(time.Microsecond).UTC()
	return &kept
}

// rowsOf is key's rows (a project's or an owner key's) of day once the publication has written
// them: the stored ones less each the rewrite wrote or deleted, and each it wrote.
func (w *rewrittenRows) rowsOf(key string, day time.Time) []DayRow {
	at := projectDay{project: key, day: day}
	stored, rewrote := w.stored[at], w.rewrote[at]
	if len(rewrote.changed)+len(rewrote.gone) == 0 {
		return stored
	}
	type rowKey struct{ eval, deployRepo, series, repo string }
	replaced := make(map[rowKey]bool, len(rewrote.changed)+len(rewrote.gone))
	for _, rows := range [][]DayRow{rewrote.changed, rewrote.gone} {
		for i := range rows {
			replaced[rowKey{rows[i].EvalID, rows[i].DeployRepo, rows[i].Series, rows[i].Repo}] = true
		}
	}
	rows := make([]DayRow, 0, len(stored)+len(rewrote.changed))
	for i := range stored {
		if !replaced[rowKey{stored[i].EvalID, stored[i].DeployRepo, stored[i].Series, stored[i].Repo}] {
			rows = append(rows, stored[i])
		}
	}
	return append(rows, rewrote.changed...)
}

// groups is readFigureGroups over the rows that stand once the publication has written the
// rewrite's (foldMarkedFirstPaints' figureGroupReader): of each eval of the rewrite's slugs keyed by
// the deploy repository, where the cut folds the repository rewritten, that repository's rows from
// memory (windowRows), and those of the cut's other deploy repositories (a union cut's) read as
// DayWindowIn reads the cut's; of every other eval of the cut, the rows DayWindowIn reads. So the
// transaction reads none of the rows it has written.
func (w *rewrittenRows) groups(ctx context.Context, q delivery.Querier, scope figureScope, entries map[string]Entry, evalIDs []string,
	cut figureCut, r Range) (map[string]*figureGroup, error) {
	groups := map[string]*figureGroup{}
	var read, held []Entry
	for _, evalID := range evalIDs {
		entry, ok := entries[evalID]
		switch keyed := ok && KeyedByDeployRepo(entry.Definition); {
		case !ok || keyed != (cut.deployRepo != ""):
		case keyed && slices.Contains(w.slugs, entry.Definition.Slug):
			held = append(held, entry)
		default:
			read = append(read, entry)
		}
	}
	if len(read)+len(held) == 0 || !r.From.Before(r.To) {
		return groups, nil
	}
	deployRepos, err := scope.cutRepos(ctx, q, cut)
	if err != nil {
		return nil, err
	}
	if !deployRepos.hasRepo(scope.project, w.deployRepo) {
		read, held = append(read, held...), nil
	}
	times := figureTimesIn(ctx)
	var rows []WindowRow
	// readRows appends the rows DayWindowIn reads of entries over deployRepos, each named by the
	// deploy repository named where it is not "".
	readRows := func(entries []Entry, deployRepos *DeployRepos, named string) error {
		got, err := DayWindowIn(ctx, q, []string{scope.project}, entries, deployRepos, cut.repos(), r, nil)
		if err != nil {
			return err
		}
		if times != nil {
			times.reads++
			times.rows += len(got)
		}
		if named != "" {
			for i := range got {
				got[i].deployRepo = named
			}
		}
		rows = append(rows, got...)
		return nil
	}
	if len(read) > 0 {
		if err := readRows(read, deployRepos, ""); err != nil {
			return nil, err
		}
	}
	if len(held) > 0 {
		// The cut's other deploy repositories, a union cut's, are read as the cut's read reads them.
		// A read of one of them alone names no deploy repository of its rows, where the cut's read of
		// several names each (sortWindowRows orders a day's rows by it), so its rows are named by
		// it; and it reads the last write of no row, which only a read of several reads, and which
		// no row of the computation's holds.
		multiDeploy := deployRepos.several(scope.project)
		others := deployRepos.without(w.deployRepo)
		if kept := others.Of(scope.project); len(kept) > 0 {
			named := ""
			if multiDeploy && !others.several(scope.project) {
				named = kept[0]
			}
			if err := readRows(held, others, named); err != nil {
				return nil, err
			}
		}
		built, err := w.windowRows(ctx, q, scope.project, held, multiDeploy, cut, r)
		if err != nil {
			return nil, err
		}
		if times != nil {
			times.held += len(built)
		}
		rows = append(rows, built...)
	}
	byEval := map[string][]WindowRow{}
	for _, row := range rows {
		byEval[row.EvalID] = append(byEval[row.EvalID], row)
	}
	for evalID, held := range byEval {
		entry := entries[evalID]
		groups[evalID] = newFigureGroup(entry, foldKeyOf(entry), held)
	}
	return groups, nil
}

// windowRows is DayWindowIn's answer, restated in Go over the rows the rewrite holds of the
// repository it rewrote (rowsOf): project's listed rows of that deploy repository of the evals of
// entries over the days of r, its own and each owner key's it reads (keysOf), of cut's repository,
// or of none for its own cut (repoCut: a row of the repository, or a row of the project's own
// stored under legionfacts.DefaultRepo where it publishes the repository as its default), each as
// DayWindowIn answers it: under the project's eval id of its slug (asReader, evalIDAs), its
// via_repository as the project reads it (viaAsRead), its samples and sample keys only of a series
// whose fold reads them (readsSamples), its last write only of a `last` series of a read that
// folds several deploy repositories (multiDeploy), its counts nil where it holds none, the key and
// the repository it is stored under, and its deploy repository where multiDeploy. Each row's
// samples and sample keys are its own copy, as a read's are: a group sorts them in place
// (newFigureGroup), and another group may fold the same row.
func (w *rewrittenRows) windowRows(ctx context.Context, q delivery.Querier, project string, entries []Entry, multiDeploy bool,
	cut figureCut, r Range) ([]WindowRow, error) {
	keys, err := w.keysOf(ctx, q, project)
	if err != nil {
		return nil, err
	}
	type evalSeries struct{ eval, series string }
	read, sampled, last := map[string]bool{}, map[evalSeries]bool{}, map[evalSeries]bool{}
	for _, entry := range entries {
		read[entry.Definition.EvalID] = true
		for _, series := range entry.Series {
			pair := evalSeries{eval: entry.Definition.EvalID, series: series.Series}
			sampled[pair] = sampled[pair] || readsSamples(entry.Definition, series)
			last[pair] = last[pair] || multiDeploy && series.Agg == AggLast
		}
	}
	var rows []WindowRow
	from, to := measures.Midnight(r.From), measures.Midnight(r.To)
	for _, key := range keys {
		for day := from; day.Before(to); day = day.AddDate(0, 0, 1) {
			for _, row := range w.rowsOf(key.owner, day) {
				evalID := asReader(key.owner, project, row.EvalID)
				if !row.Listed || row.DeployRepo != w.deployRepo || !read[evalID] {
					continue
				}
				if in, err := w.inCut(ctx, q, project, key.owner, row.Repo, cut.repo); err != nil || !in {
					if err != nil {
						return nil, err
					}
					continue
				}
				pair := evalSeries{eval: evalID, series: row.Series}
				one := WindowRow{Range: RangeWindow, EvalID: evalID, Part: row.DayPart, UpdatedAt: row.UpdatedAt, owner: key.owner}
				part := &one.Part
				part.Samples, part.LastRecordedAt, part.LastReading = nil, nil, ""
				if sampled[pair] {
					part.Samples, one.sampleKeys = slices.Clone(row.Samples), slices.Clone(row.sampleKeys)
				}
				if last[pair] {
					part.LastRecordedAt, part.LastReading = row.LastRecordedAt, row.LastReading
				}
				if part.Counts = maps.Clone(part.Counts); len(part.Counts) == 0 {
					part.Counts = nil
				}
				if !key.via {
					part.ViaRepository = 0
				}
				if cut.repo != "" {
					one.repo = row.Repo
				}
				if multiDeploy {
					one.deployRepo = row.DeployRepo
				}
				rows = append(rows, one)
			}
		}
	}
	return rows, nil
}

// inCut reports whether a row of repo, stored under owner, is one of project's cut of cutRepo as a
// read of it reads (DayWindowIn's repoCut): a row of the project's own rows ("") for its own cut;
// for a repository's, a row of it, or a row of the project's own stored under
// legionfacts.DefaultRepo where the project publishes cutRepo as its default.
func (w *rewrittenRows) inCut(ctx context.Context, q delivery.Querier, project, owner, repo, cutRepo string) (bool, error) {
	switch {
	case cutRepo == "" || repo == cutRepo:
		return repo == cutRepo, nil
	case repo != legionfacts.DefaultRepo || owner != project:
		return false, nil
	}
	return w.publishes(ctx, q, project, cutRepo)
}

// keysOf is the keys project's read of its rows reads in q (eval_project_owners), each as often as
// the view names it, read once a project in the publication's transaction, which has recorded the
// rule and written the rows by then: so a source key's reader and a key the rewrite first wrote
// stand as a read after the commit reads them.
func (w *rewrittenRows) keysOf(ctx context.Context, q delivery.Querier, project string) ([]readKey, error) {
	if keys, read := w.keys[project]; read {
		return keys, nil
	}
	rows, err := q.Query(ctx, `select owner, via from eval_project_owners where project_key = $1 order by owner collate "C"`, project)
	if err != nil {
		return nil, fmt.Errorf("read the keys %s reads: %w", project, err)
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (readKey, error) {
		var key readKey
		err := row.Scan(&key.owner, &key.via)
		return key, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the keys %s reads: %w", project, err)
	}
	if w.keys == nil {
		w.keys = map[string][]readKey{}
	}
	w.keys[project] = keys
	return keys, nil
}

// publishes reports whether project publishes repo as its default (eval_project_repos), read once
// a project and repository in q.
func (w *rewrittenRows) publishes(ctx context.Context, q delivery.Querier, project, repo string) (bool, error) {
	at := [2]string{project, repo}
	if held, read := w.published[at]; read {
		return held, nil
	}
	var held bool
	if err := q.QueryRow(ctx, `select exists (select 1 from eval_project_repos where project_key = $1 and repo = $2)`, project, repo).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether %s publishes %s as its default: %w", project, repo, err)
	}
	if w.published == nil {
		w.published = map[[2]string]bool{}
	}
	w.published[at] = held
	return held, nil
}

// markMovedCuts marks stale the cuts that fold the rows a settings rewrite changed or deleted,
// where those projects' figures are folded (scopeOf). An owner key has no figures of its own:
// its rows reach each project that reads the key under the selection that stands once the rule is
// recorded (readersOf: the published defaults' readers of a plain or listed key, and the project
// whose source reads a repository of its source key, sourceKey), under that project's eval id
// (asReader). Resolve repositories to cuts once per project (cutsOfRepos): one mark of a cut stands
// for every deploy repository of it, so a row of a repository among the project's deploy
// repositories marks the project's union cut of it (`deploy_repo` `*`, unionDeployRepo) with its
// own. The marks of also, a move of the repository's source to another project that the same
// transaction publishes (selectionMoves), join them, and all are written together in the eval
// tables' lock order (markStaleCuts).
func markMovedCuts(ctx context.Context, tx pgx.Tx, scopeOf func(string) (*figureScope, error), moved map[string]map[evalRepo]bool, also map[staleCut][]string) (map[staleCut]cutMark, error) {
	var owners []string
	for key := range moved {
		if isOwner(key) {
			owners = append(owners, key)
		}
	}
	slices.Sort(owners)
	readers, err := readersOf(ctx, tx, owners)
	if err != nil {
		return nil, err
	}
	for _, owner := range owners {
		for _, project := range readers[owner] {
			if moved[project] == nil {
				moved[project] = map[evalRepo]bool{}
			}
			for row := range moved[owner] {
				// Only the project's own rows under this repository fold into its default's cut.
				if row.repo != legionfacts.DefaultRepo {
					moved[project][evalRepo{eval: asReader(owner, project, row.eval), repo: row.repo}] = true
				}
			}
		}
		delete(moved, owner)
	}
	marks := map[staleCut][]string{}
	for _, project := range slices.Sorted(maps.Keys(moved)) {
		scope, err := scopeOf(project)
		if err != nil {
			return nil, err
		}
		if scope == nil {
			continue
		}
		repos := map[string]bool{}
		for row := range moved[project] {
			repos[row.repo] = true
		}
		cuts, err := cutsOfRepos(ctx, tx, project, slices.Sorted(maps.Keys(repos)))
		if err != nil {
			return nil, err
		}
		for row := range moved[project] {
			if repo, held := cuts[row.repo]; held {
				cut := staleCut{project: project, repo: repo}
				marks[cut] = append(marks[cut], row.eval)
			}
		}
	}
	for cut, ids := range also {
		marks[cut] = append(marks[cut], ids...)
	}
	for cut, ids := range marks {
		slices.Sort(ids)
		marks[cut] = slices.Compact(ids)
	}
	return markStaleCuts(ctx, tx, marks)
}

// markSettingsApplied logs, in tx, that the day rows stand at the delivery settings once tx
// commits: one eval_days change of no eval (delivery.SettingsApplied), carrying the settings
// rewrite's mark, recorded in the change log's outbox as every eval change is
// (delivery_change_log_pending, migration 20261117100001). The refresher logs it in the page's
// commit (commitPage) that records a set of source repositories other than the one recorded with
// the rows, or the first record of the rules (syncSettings), never in a rewrite of one repository's
// rows (rewriteSettings). The Delivery page's live hub recomputes every evals view for it, at once:
// a read of any project's evals chooses among the repositories recorded with the rows
// (DeployReposIn), so a view is recomputed when the repositories and the rows both stand, and not
// at the change of the settings row, whose recompute would answer the new settings over rows the
// old ones built. A change that moves rows and not the repositories logs none: its rewrite's
// eval_days changes wake the views of the projects whose rows moved, and no other view's answer
// moves.
func markSettingsApplied(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select delivery_change_log_pending($1, $2, null, null, null, null)`,
		delivery.ChangeKindEvalDays, delivery.EvalDaysWrittenBySettingsRewrite); err != nil {
		return fmt.Errorf("log that the day rows stand at the delivery settings: %w", err)
	}
	return nil
}

// rewriteTimes is how long each part of one rewrite of a delivery settings change took
// (rewriteSettings), read off a stopwatch it starts as it begins, so every moment of the rewrite
// falls in exactly one part, in the order it runs them, and how long some overlapping or inner
// parts took of their own:
//
//   - reads, the serving record and then, side by side, the history's deploy runs and their jobs
//     (deploysRead, of which the runs alone deployRunsRead), its pull requests (pullRequestsRead)
//     and then their attribution (attributionRead), each project's first days (firstDaysRead), the
//     stored rows of the moved evals (rowsRead), the stored members, read in parts (membersRead,
//     the slowest part's), the walk's first input day and the walks' records: the wall time of the
//     slowest;
//   - containment, each repository's containment under each rule;
//   - days, the owner keys the history adds and the days to build (movedDeliveryDays, and
//     lostFirstDays of its own, lost);
//   - build, the days built chunk by chunk (buildDays, the chunks' days built side by side) and
//     compared with the stored rows of their days (diff), handing moved chunks to the row stagers
//     beside the builds of the next chunks;
//   - staging, what the staging of the rows and members took past the build, on the write's path;
//   - bookkeeping, the publication's transaction begun and marked, the staging flipped, the
//     selection read where the source's project moved, the rule recorded, and then a building
//     rebuild begun again and the two reads of what the transaction wrote
//     (rewriteCountsStatement);
//   - published, the staged rows and members written in it (stagedRowWrites, stagedMemberWrites)
//     and the moved evals' changes logged (logRewrittenChanges);
//   - markCuts, the cuts the moved rows reach found, with those a move of the source moves where
//     the rule moves it (selectionMoves), and marked stale (markMovedCuts);
//   - paints, the marked cuts' first paints folded, with the reads of the day rows they folded and
//     the rows they folded of those the rewrite holds (figures, rewrittenRows);
//   - commit, and drain, the change log's outbox moved into the log once it has committed;
//
// beside those sequential laps, pushMembers is dropping the stored members no day builds
// (keepPushRuns and keepOtherPullRequests), which overlaps containment, days and build; stagedRows
// is the wall span of the row stagings (earliest start to latest end), which overlaps build and
// staging; stagedMembers is the wall time of staging the moved members, which runs beside the last
// rows' stagings within staging, and membersDiff its part finding them in memory
// (stagedMembersOf); and publication is how long the publication's transaction was open, from its
// begin to its commit.
type rewriteTimes struct {
	stopwatch
	reads, containment, days, build            time.Duration
	deploysRead, deployRunsRead                time.Duration
	pullRequestsRead, attributionRead          time.Duration
	firstDaysRead, rowsRead, lost, pushMembers time.Duration
	membersRead, buildDays, diff, stagedRows   time.Duration
	stagedMembers, membersDiff, staging        time.Duration
	bookkeeping, published                     time.Duration
	markCuts                                   time.Duration
	cutsMarked                                 int
	paints                                     markedPaints
	figures                                    figureTimes
	commit, drain, publication                 time.Duration
}

// log logs the rewrite's parts in the order it ran them, each followed by the reads or overlapping
// parts that belong to it (push_members_ms overlaps containment, days and build; staged_rows_ms
// overlaps build and staging; staged_members_ms runs within staging beside the last rows'
// stagings, and staged_members_diff_ms within it), then how long its publication was open, what
// that wrote, how many days it built and how many day rows it built and staged: the line a
// measurement of a settings write's way to the open pages reads.
func (t *rewriteTimes) log(wrote rewriteCounts, days, built, sent int) {
	slog.Info("dispatch: the eval day-row refresher rewrote what a delivery settings change moved",
		"reads_ms", t.reads.Milliseconds(), "deploys_read_ms", t.deploysRead.Milliseconds(), "deploy_runs_read_ms", t.deployRunsRead.Milliseconds(),
		"pull_requests_read_ms", t.pullRequestsRead.Milliseconds(), "attribution_read_ms", t.attributionRead.Milliseconds(),
		"first_days_read_ms", t.firstDaysRead.Milliseconds(), "rows_read_ms", t.rowsRead.Milliseconds(),
		"containment_ms", t.containment.Milliseconds(), "push_members_ms", t.pushMembers.Milliseconds(),
		"days_ms", t.days.Milliseconds(), "lost_ms", t.lost.Milliseconds(),
		"members_read_ms", t.membersRead.Milliseconds(),
		"build_ms", t.build.Milliseconds(), "build_days_ms", t.buildDays.Milliseconds(), "diff_ms", t.diff.Milliseconds(),
		"staged_rows_ms", t.stagedRows.Milliseconds(), "staged_members_ms", t.stagedMembers.Milliseconds(),
		"staged_members_diff_ms", t.membersDiff.Milliseconds(),
		"staging_ms", t.staging.Milliseconds(),
		"published_ms", t.published.Milliseconds(),
		"mark_cuts_ms", t.markCuts.Milliseconds(), "cuts_marked", t.cutsMarked,
		"first_paint_ms", t.paints.took.Milliseconds(), "first_paints", t.paints.folded,
		"first_paint_reads", t.figures.reads, "first_paint_rows", t.figures.rows, "first_paint_held_rows", t.figures.held,
		"bookkeeping_ms", t.bookkeeping.Milliseconds(),
		"commit_ms", t.commit.Milliseconds(), "drain_ms", t.drain.Milliseconds(), "total_ms", t.total().Milliseconds(),
		"publication_ms", t.publication.Milliseconds(),
		"days_built", days, "day_rows_built", built, "day_rows_staged", sent, "day_rows_written", wrote.dayRows,
		"day_rows_deleted", wrote.dayRowsGone, "members_written", wrote.members, "evals_moved", wrote.evals,
		"figures_written", wrote.figures)
}

// rewriteCounts is what a rewrite's transaction has written so far (rewriteCountsStatement): the
// day rows it inserted or updated and those it deleted, the members and the stored figures it
// wrote or deleted, and the evals its eval_days changes name.
type rewriteCounts struct {
	dayRows, dayRowsGone, members, figures, evals int64
}

// minus is what c holds beyond before.
func (c rewriteCounts) minus(before rewriteCounts) rewriteCounts {
	return rewriteCounts{
		dayRows: c.dayRows - before.dayRows, dayRowsGone: c.dayRowsGone - before.dayRowsGone, members: c.members - before.members,
		figures: c.figures - before.figures, evals: c.evals - before.evals,
	}
}

// readRewriteCounts reads, in tx, what tx has written so far (rewriteCountsStatement).
func readRewriteCounts(ctx context.Context, tx pgx.Tx) (rewriteCounts, error) {
	var c rewriteCounts
	if err := tx.QueryRow(ctx, rewriteCountsStatement).Scan(&c.dayRows, &c.dayRowsGone, &c.members, &c.figures, &c.evals); err != nil {
		return rewriteCounts{}, fmt.Errorf("read what the rewrite of a settings change wrote: %w", err)
	}
	return c, nil
}

// rewriteCountsStatement reads what the transaction it runs in has written so far: the day rows it
// inserted or updated and those it deleted, the members and the stored figures it inserted,
// updated or deleted, from the transaction's own statistics (pg_stat_get_xact_tuples_inserted,
// _updated and _deleted, which count each row a statement wrote, and no row an upsert's `where`
// left as it stood), and how many evals its eval_days changes name (dispatch.eval_days_pending,
// migration 20261117100014). The statistics also hold what earlier transactions of the connection
// wrote that its backend has not reported yet, which it does between transactions, so the rewrite
// reads them at its transaction's start and at its end and logs the difference.
const rewriteCountsStatement = `
	select pg_stat_get_xact_tuples_inserted('eval_days'::regclass) + pg_stat_get_xact_tuples_updated('eval_days'::regclass),
		pg_stat_get_xact_tuples_deleted('eval_days'::regclass),
		pg_stat_get_xact_tuples_inserted('eval_day_members'::regclass) + pg_stat_get_xact_tuples_updated('eval_day_members'::regclass)
			+ pg_stat_get_xact_tuples_deleted('eval_day_members'::regclass),
		pg_stat_get_xact_tuples_inserted('eval_range_figures'::regclass) + pg_stat_get_xact_tuples_updated('eval_range_figures'::regclass)
			+ pg_stat_get_xact_tuples_deleted('eval_range_figures'::regclass)
			+ pg_stat_get_xact_tuples_inserted('eval_day_figures'::regclass) + pg_stat_get_xact_tuples_updated('eval_day_figures'::regclass)
			+ pg_stat_get_xact_tuples_deleted('eval_day_figures'::regclass),
		(select count(*) from jsonb_object_keys(coalesce(nullif(current_setting('dispatch.eval_days_pending', true), ''), '{}')::jsonb))
`

// MarkSettingsRewrite marks tx as the refresher's rewrite of a delivery settings change, including
// a rewrite of a project's failure rows, before its first write of a day row. It sets the
// transaction-local setting dispatch.eval_days_cause to
// delivery.EvalDaysWrittenBySettingsRewrite, which eval_days_change_log records as the run_kind of
// each eval_days change the transaction logs (migration 20261117100014). The Delivery page's live
// hub recomputes an evals view at once for those changes, as for a rebuild's and a publishing of
// the defaults' (delivery.EvalDaysImmediate): the rewrite's day rows arrive together, in one
// transaction, with no burst left for the quiet to gather, while the page has waited for the pass
// since the settings change. MarkRebuild sets the same setting to a rebuild's cause; no other
// writer of day rows sets it.
func MarkSettingsRewrite(ctx context.Context, tx pgx.Tx) error {
	return markCause(ctx, tx, delivery.EvalDaysWrittenBySettingsRewrite, "the rewrite of a settings change")
}

// movedDeliveryDays is, in day order, each day from start through today whose rows of the evals
// slugs names a change of the delivery settings can move, where the production rule's verdict on
// the repository's history goes from was to that of h (containmentOf, historyOf) and the deploy
// cards from before to after. A repository's rows of a day are built from the pull requests
// merged that day, each with its first shipping apply, the deploy runs started that day, each with
// whether it reached production and the pull requests it ships first, and the push runs started
// that day with the jobs the cards follow (rewriteSettings' dayOf), and from each eval's first
// input day (dropUnshipped, zerosFrom). So:
//
//   - the start day of each deploy run whose apply moved: one under one rule and none under the
//     other, or another (its creation or its completion);
//   - for each pull request whose first shipping apply moved, its merge day, whose lead times and
//     member time it to its deploy, and the start day of each of the two applies' runs, whose
//     shipped sets, and so whose with_prs and projects, it moves;
//   - where slugs names a deploy card, each day whose push runs the two settings' cards build that
//     card's part of otherwise (measures.DeployJobsDay): every day with a push run, where the
//     card is made or unmade.
//
// Every other day builds the rows it holds from its inputs, its evals' first days and what it
// reads of the settings, which are what its rows were built from, but a day after a moved one that
// moves a series' first input day earlier (noteBuilt), up to the old first day: such a day holds
// the series' zero row, and a lead time's row that counts no deployed pull request, from the new
// first day on (zerosFrom, dropUnshipped). Which series a moved day begins earlier is known once
// it is built, so rewriteSettings adds those days as it builds (firstMoved), and a series that
// begins on no moved day adds none.
func movedDeliveryDays(h *repoHistory, was containment, prs []delivery.DeliveryPullRequest,
	before, after []measures.DeployJobCard, slugs []string, start, today time.Time) []time.Time {
	return movedDeliveryDaysOn(h, was, prs, before, after, slugs, start, today, rewriteWorkerCount())
}

// movedDeliveryDaysOn is movedDeliveryDays across up to workers goroutines: the applied maps, the
// pull-request slice, and the push-run days are each checked in disjoint parts whose moved-day
// sets are merged and sorted at the end, so the answer is identical for every workers >= 1.
func movedDeliveryDaysOn(h *repoHistory, was containment, prs []delivery.DeliveryPullRequest,
	before, after []measures.DeployJobCard, slugs []string, start, today time.Time, workers int) []time.Time {
	workers = max(1, workers)
	var cards []measures.DeployJobCardID
	for _, slug := range slugs {
		if card, ok := CardOf(slug); ok {
			cards = append(cards, card)
		}
	}
	inWindow := func(day time.Time) bool {
		return !day.Before(start) && !day.After(today)
	}
	started := func(runID int64) time.Time { return measures.Midnight(h.runByID[runID].StartedAt) }
	if workers == 1 {
		moved := map[time.Time]bool{}
		note := func(day time.Time) {
			if inWindow(day) {
				moved[day] = true
			}
		}
		for id, apply := range h.applied {
			if old, held := was.applied[id]; !held || old != apply {
				note(started(id))
			}
		}
		for id := range was.applied {
			if _, held := h.applied[id]; !held {
				note(started(id))
			}
		}
		for i := range prs {
			now, then := h.containing[i], was.containing[i]
			if now == nil && then == nil || now != nil && then != nil && *now == *then {
				continue
			}
			// Either apply ships the pull request, which has merged.
			note(measures.Midnight(*prs[i].MergedAt))
			for _, apply := range []*delivery.Apply{now, then} {
				if apply != nil {
					note(started(apply.RunID))
				}
			}
		}
		if len(cards) > 0 {
			for day, pushes := range h.pushesByDay {
				if !inWindow(day) || moved[day] {
					continue
				}
				old, built := measures.DeployJobsDay(day, pushes, h.jobs, before), measures.DeployJobsDay(day, pushes, h.jobs, after)
				if slices.ContainsFunc(cards, func(card measures.DeployJobCardID) bool { return !reflect.DeepEqual(old[card], built[card]) }) {
					moved[day] = true
				}
			}
		}
		return slices.SortedFunc(maps.Keys(moved), time.Time.Compare)
	}

	prParts := min(workers, len(prs))
	sets := make([]map[time.Time]bool, 2+prParts)
	var wg sync.WaitGroup
	wg.Go(func() {
		local := map[time.Time]bool{}
		for id, apply := range h.applied {
			if old, held := was.applied[id]; !held || old != apply {
				if day := started(id); inWindow(day) {
					local[day] = true
				}
			}
		}
		sets[0] = local
	})
	wg.Go(func() {
		local := map[time.Time]bool{}
		for id := range was.applied {
			if _, held := h.applied[id]; !held {
				if day := started(id); inWindow(day) {
					local[day] = true
				}
			}
		}
		sets[1] = local
	})
	for p := range prParts {
		lo, hi := p*len(prs)/prParts, (p+1)*len(prs)/prParts
		wg.Go(func() {
			local := map[time.Time]bool{}
			for i := lo; i < hi; i++ {
				now, then := h.containing[i], was.containing[i]
				if now == nil && then == nil || now != nil && then != nil && *now == *then {
					continue
				}
				if day := measures.Midnight(*prs[i].MergedAt); inWindow(day) {
					local[day] = true
				}
				if now != nil {
					if day := started(now.RunID); inWindow(day) {
						local[day] = true
					}
				}
				if then != nil {
					if day := started(then.RunID); inWindow(day) {
						local[day] = true
					}
				}
			}
			sets[2+p] = local
		})
	}
	wg.Wait()
	moved := map[time.Time]bool{}
	for _, set := range sets {
		maps.Copy(moved, set)
	}
	if len(cards) > 0 {
		pushDays := make([]time.Time, 0, len(h.pushesByDay))
		for day := range h.pushesByDay {
			if inWindow(day) && !moved[day] {
				pushDays = append(pushDays, day)
			}
		}
		if pushParts := min(workers, len(pushDays)); pushParts > 0 {
			pushSets := make([]map[time.Time]bool, pushParts)
			var nextDay atomic.Int64
			for p := range pushParts {
				wg.Go(func() {
					local := map[time.Time]bool{}
					for {
						idx := int(nextDay.Add(1) - 1)
						if idx >= len(pushDays) {
							break
						}
						day := pushDays[idx]
						pushes := h.pushesByDay[day]
						old, built := measures.DeployJobsDay(day, pushes, h.jobs, before), measures.DeployJobsDay(day, pushes, h.jobs, after)
						if slices.ContainsFunc(cards, func(card measures.DeployJobCardID) bool { return !reflect.DeepEqual(old[card], built[card]) }) {
							local[day] = true
						}
					}
					pushSets[p] = local
				})
			}
			wg.Wait()
			for _, set := range pushSets {
				maps.Copy(moved, set)
			}
		}
	}
	return slices.SortedFunc(maps.Keys(moved), time.Time.Compare)
}

// firstMoved is the days a built day of a project moves to write besides itself: for each of
// rows, the project's rows of day as the walk keeps them (dropUnshipped), that is an
// all-repositories row of a moved eval (ids) whose series' first input day, of the pass's first
// days (first, before noteBuilt moves it), is after day or none, every day after day up to the day
// before that first day, or through today where it has none. Those days' inputs did not move, and
// they hold the series' zero rows and its unshipped lead times from day on.
func firstMoved(rows []DayRow, first map[evalKey]time.Time, ids map[string]bool, day, today time.Time) daySpan {
	var reach daySpan
	for i := range rows {
		if rows[i].Repo != "" || !ids[rows[i].EvalID] {
			continue
		}
		last := today
		if since, held := first[keyOf(rows[i])]; held {
			if !day.Before(since) {
				continue
			}
			last = since.AddDate(0, 0, -1)
		}
		if last.After(day) {
			reach = reach.widen(day.AddDate(0, 0, 1)).widen(last)
		}
	}
	return reach
}

// lostFirstDays is days, the days a change of the delivery settings can move (movedDeliveryDays),
// with every day after the first of them that was a series' first input day and holds no input of
// it under the new settings, through today. firsts is each project's stored first input days,
// which the delivery walk built (the walk has written today), r.first holding the same; ids
// the moved evals and names the repositories rewritten; dayOf builds each project's rows of a day
// under the new settings. Such a day is one the change can move, and building it alone would keep
// the series' zero rows from it on, or a lead time that ships no pull request (dropUnshipped), where
// a whole walk under the new settings begins the series at its next day with input and holds no
// row of it before. So the series' first input day is dropped from r.first, where each day built
// moves it again (noteBuilt), and every day from the lost one on is built, its stale rows deleted
// with the rest of the days written.
func (r *refresh) lostFirstDays(days []time.Time, owners []string, firsts map[string]map[evalKey]time.Time, ids map[string]bool, names []string,
	dayOf func(time.Time) []ProjectDay) []time.Time {
	return r.lostFirstDaysOn(days, owners, firsts, ids, names, dayOf, rewriteWorkerCount())
}

// lostFirstDaysOn is lostFirstDays building candidate days across up to workers goroutines, then
// mutating r.first in deterministic day order after all candidate builds complete.
func (r *refresh) lostFirstDaysOn(days []time.Time, owners []string, firsts map[string]map[evalKey]time.Time, ids map[string]bool, names []string,
	dayOf func(time.Time) []ProjectDay, workers int) []time.Time {
	building := make(map[time.Time]bool, len(days))
	for _, day := range days {
		building[day] = true
	}
	type candidate struct {
		project int
		key     evalKey
	}
	candidates := map[time.Time][]candidate{}
	for p, project := range owners {
		for key, since := range firsts[project] {
			if ids[key.eval] && slices.Contains(names, key.deployRepo) && building[since] {
				candidates[since] = append(candidates[since], candidate{project: p, key: key})
			}
		}
	}
	if len(candidates) == 0 {
		return days
	}
	candDays := slices.SortedFunc(maps.Keys(candidates), time.Time.Compare)
	builtByDay := make([][]ProjectDay, len(candDays))
	parts := min(max(1, workers), len(candDays))
	if parts <= 1 {
		for i, day := range candDays {
			builtByDay[i] = dayOf(day)
		}
	} else {
		var next atomic.Int64
		var wg sync.WaitGroup
		for range parts {
			wg.Go(func() {
				for {
					i := int(next.Add(1) - 1)
					if i >= len(candDays) {
						return
					}
					builtByDay[i] = dayOf(candDays[i])
				}
			})
		}
		wg.Wait()
	}
	var lost *time.Time
	for i, day := range candDays {
		built := builtByDay[i]
		byProject := map[int]map[evalKey]bool{}
		for _, one := range candidates[day] {
			have, ok := byProject[one.project]
			if !ok {
				have = inputKeys(built[one.project].Rows)
				byProject[one.project] = have
			}
			if !have[one.key] {
				delete(r.first[walkKey{family: walkDelivery, project: owners[one.project]}], one.key)
				if lost == nil || day.Before(*lost) {
					d := day
					lost = &d
				}
			}
		}
	}
	if lost == nil {
		return days
	}
	for day := *lost; !day.After(r.today); day = day.AddDate(0, 0, 1) {
		if !building[day] {
			days = append(days, day)
		}
	}
	slices.SortFunc(days, time.Time.Compare)
	return days
}

// containment is a production rule's verdict on one repository's history as the deploy
// repository: the apply of each deploy run that reached production, by its run id, and each pull
// request's first shipping apply, by its index among the history's pull requests, nil for none.
type containment struct {
	applied    map[int64]delivery.Apply
	containing []*delivery.Apply
}

// containmentOf is containment over repo's deploy runs and their jobs, deploys, as the deploy
// repository, of prs, the population pull requests a rewrite builds (rewriteSettings), under
// production.
func containmentOf(repo string, deploys delivery.RunsWithJobs, prs []delivery.DeliveryPullRequest, production delivery.Production) containment {
	return containmentOfOn(repo, deploys, prs, production, rewriteWorkerCount())
}

// containmentOfOn is containmentOf across up to workers goroutines: applies are judged in parallel
// (delivery.ProductionAppliesOnly), applied and the shipping index are built side by side, and
// pull-request containment lookups are split into contiguous chunks.
func containmentOfOn(repo string, deploys delivery.RunsWithJobs, prs []delivery.DeliveryPullRequest, production delivery.Production, workers int) containment {
	workers = max(1, workers)
	applies := delivery.ProductionAppliesOnly(deploys.Runs, deploys.Jobs, production, workers)
	judged := containment{
		applied:    make(map[int64]delivery.Apply, len(applies)),
		containing: make([]*delivery.Apply, len(prs)),
	}
	var shipping delivery.ShippingIndex
	if workers > 1 && len(applies) > 0 {
		var wg sync.WaitGroup
		wg.Go(func() {
			for _, apply := range applies {
				judged.applied[apply.RunID] = apply
			}
		})
		shipping = delivery.NewShippingIndex(applies)
		wg.Wait()
	} else {
		for _, apply := range applies {
			judged.applied[apply.RunID] = apply
		}
		shipping = delivery.NewShippingIndex(applies)
	}
	parts := min(workers, len(prs))
	if parts <= 1 {
		for i := range prs {
			judged.containing[i] = shipping.Containing(prs[i], repo)
		}
		return judged
	}
	var wg sync.WaitGroup
	for p := range parts {
		lo, hi := p*len(prs)/parts, (p+1)*len(prs)/parts
		wg.Go(func() {
			for i := lo; i < hi; i++ {
				judged.containing[i] = shipping.Containing(prs[i], repo)
			}
		})
	}
	wg.Wait()
	return judged
}

// repoHistory is containment over one repository's whole history as the deploy repository
// (historyOf): the production rule's verdict on its runs and its pull requests (containment), the
// deploy cards of its rule, the start of its history, its deploy runs by id, the pull requests each
// apply ships first, and its deploy runs and push runs on main by the day they started, with their
// jobs.
type repoHistory struct {
	containment
	repo                      string
	cards                     []measures.DeployJobCard
	since                     time.Time
	runByID                   map[int64]delivery.DeliveryRun
	shipped                   map[int64][]*delivery.DeliveryPullRequest
	deploysByDay, pushesByDay map[time.Time][]delivery.DeliveryRun
	jobs                      map[int64][]delivery.DeliveryRunJob
}

// historyOf is containmentOf over repo's deploy runs and their jobs, deploys, as the deploy
// repository, of prs, the population pull requests a rewrite builds (every one, or repo's own
// where the stored rows are whole: rewriteSettings), under its rule's production rule, with what a
// day's rows read of the history beside it: its deploy runs by id, the pull requests each apply
// ships first, and its deploy runs and push runs on main by the day they started, with their jobs.
func historyOf(repo keptRepo, deploys delivery.RunsWithJobs, prs []delivery.DeliveryPullRequest) repoHistory {
	return historyOfOn(repo, deploys, prs, rewriteWorkerCount())
}

// historyOfOn is historyOf across up to workers goroutines: runByID and the per-day deploy/push
// slices depend only on deploys.Runs and are built beside containmentOfOn, with each day's slices
// carved from one pre-sized backing array so appending grows no slice.
func historyOfOn(repo keptRepo, deploys delivery.RunsWithJobs, prs []delivery.DeliveryPullRequest, workers int) repoHistory {
	workers = max(1, workers)
	h := repoHistory{
		repo:    repo.rule.DeployRepo,
		cards:   measures.DeployCards(repo.rule),
		since:   repo.since,
		shipped: map[int64][]*delivery.DeliveryPullRequest{},
		jobs:    deploys.Jobs,
	}
	buildRunByID := func() map[int64]delivery.DeliveryRun {
		byID := make(map[int64]delivery.DeliveryRun, len(deploys.Runs))
		for _, run := range deploys.Runs {
			byID[run.RunID] = run
		}
		return byID
	}
	if workers == 1 {
		h.containment = containmentOfOn(repo.rule.DeployRepo, deploys, prs, repo.rule.Production(), 1)
		h.runByID = buildRunByID()
		h.deploysByDay, h.pushesByDay = groupDeploysByDay(deploys.Runs)
	} else {
		var wg sync.WaitGroup
		wg.Go(func() {
			h.runByID = buildRunByID()
		})
		wg.Go(func() {
			h.deploysByDay, h.pushesByDay = groupDeploysByDay(deploys.Runs)
		})
		h.containment = containmentOfOn(repo.rule.DeployRepo, deploys, prs, repo.rule.Production(), workers)
		wg.Wait()
	}
	totalShipped := 0
	for _, apply := range h.containing {
		if apply != nil {
			totalShipped++
		}
	}
	if totalShipped > 0 {
		counts := make(map[int64]int, len(h.applied))
		for _, apply := range h.containing {
			if apply != nil {
				counts[apply.RunID]++
			}
		}
		h.shipped = make(map[int64][]*delivery.DeliveryPullRequest, len(counts))
		backing := make([]*delivery.DeliveryPullRequest, totalShipped)
		offset := 0
		for runID, n := range counts {
			h.shipped[runID] = backing[offset : offset : offset+n]
			offset += n
		}
		for i, apply := range h.containing {
			if apply != nil {
				h.shipped[apply.RunID] = append(h.shipped[apply.RunID], &prs[i])
			}
		}
	}
	return h
}

// groupDeploysByDay groups runs by the UTC day they started (and push runs into pushesByDay),
// keeping runs' order within each day and backing each map's slices with one flat allocation.
func groupDeploysByDay(runs []delivery.DeliveryRun) (deploysByDay, pushesByDay map[time.Time][]delivery.DeliveryRun) {
	deploysByDay = map[time.Time][]delivery.DeliveryRun{}
	pushesByDay = map[time.Time][]delivery.DeliveryRun{}
	if len(runs) == 0 {
		return deploysByDay, pushesByDay
	}
	dayIdx := make([]int, len(runs))
	dayOf := map[time.Time]int{}
	var dayList []time.Time
	var deployCounts, pushCounts []int
	totalPushes := 0
	var lastDay, lastDayNext time.Time
	lastIdx := -1
	for i := range runs {
		started := runs[i].StartedAt
		var idx int
		if lastIdx >= 0 && !started.Before(lastDay) && started.Before(lastDayNext) {
			idx = lastIdx
		} else {
			day := measures.Midnight(started)
			var ok bool
			if idx, ok = dayOf[day]; !ok {
				idx = len(dayList)
				dayOf[day] = idx
				dayList = append(dayList, day)
				deployCounts = append(deployCounts, 0)
				pushCounts = append(pushCounts, 0)
			}
			lastDay = day
			lastDayNext = day.AddDate(0, 0, 1)
			lastIdx = idx
		}
		dayIdx[i] = idx
		deployCounts[idx]++
		if runs[i].Event != nil && *runs[i].Event == "push" {
			pushCounts[idx]++
			totalPushes++
		}
	}
	allDeploys := make([]delivery.DeliveryRun, len(runs))
	deploySlices := make([][]delivery.DeliveryRun, len(dayList))
	offset := 0
	for idx, n := range deployCounts {
		deploySlices[idx] = allDeploys[offset : offset : offset+n]
		offset += n
	}
	var pushSlices [][]delivery.DeliveryRun
	if totalPushes > 0 {
		allPushes := make([]delivery.DeliveryRun, totalPushes)
		pushSlices = make([][]delivery.DeliveryRun, len(dayList))
		offset = 0
		for idx, n := range pushCounts {
			if n > 0 {
				pushSlices[idx] = allPushes[offset : offset : offset+n]
				offset += n
			}
		}
	}
	for i := range runs {
		idx := dayIdx[i]
		deploySlices[idx] = append(deploySlices[idx], runs[i])
		if runs[i].Event != nil && *runs[i].Event == "push" {
			pushSlices[idx] = append(pushSlices[idx], runs[i])
		}
	}
	for idx, day := range dayList {
		deploysByDay[day] = deploySlices[idx]
		if pushSlices != nil && len(pushSlices[idx]) > 0 {
			pushesByDay[day] = pushSlices[idx]
		}
	}
	return deploysByDay, pushesByDay
}

// prsByMergeDay is the index in prs of each pull request merged on each UTC day, by the day.
func prsByMergeDay(prs []delivery.DeliveryPullRequest) map[time.Time][]int {
	byDay := map[time.Time][]int{}
	for i := range prs {
		if prs[i].MergedAt != nil {
			day := measures.Midnight(*prs[i].MergedAt)
			byDay[day] = append(byDay[day], i)
		}
	}
	return byDay
}

// deliveryDay is the repository's DeliveryDay of day under its rule, as readDeliveryDays builds it,
// from the history's rows: of prs, the population pull requests the rewrite builds, those merged on
// the day (byDay, prsByMergeDay), each shipped by its first shipping apply; the deploy runs started
// on the day, each with whether it reached production and the pull requests it ships first, one
// that ships none counted under the repository's source key (attribution.deploy); and the push
// runs on main started on the day with the jobs the rule's cards follow; each attributed by
// attribute. It holds no PR-checks run, which the history does not hold.
func (h *repoHistory) deliveryDay(day time.Time, prs []delivery.DeliveryPullRequest, byDay map[time.Time][]int, attribute attribution) DeliveryDay {
	one := DeliveryDay{Day: day, deployRepo: h.repo, since: h.since, cards: h.cards}
	for _, i := range byDay[day] {
		// A partial row, whose opening is not known yet, as readDeliveryDays leaves it out.
		if prs[i].CreatedAt != nil {
			one.prs = append(one.prs, attribute.pullRequest(prs[i], h.containing[i], h.runByID))
		}
	}
	for _, run := range h.deploysByDay[day] {
		_, reached := h.applied[run.RunID]
		one.deploys = append(one.deploys, attribute.deploy(run, reached, h.shipped[run.RunID]))
	}
	one.pushes, one.pushJobs = attribute.pushRuns(h.pushesByDay[day], one.deploys), h.jobs
	return one
}

// historyOwners is every owner key (OwnerKey) the rewritten history h counts a row for under the
// settings it was built by, in key order: each pull request's whose attribution list is not
// constant or has no terminal (attribution.of), each deploy run's (attribution.deploy, the
// repository's source key of one that ships no pull request among them) and the
// push runs on main of the repository that are no deploy run of their day (attribution.pushRuns).
// A day the rewrite builds builds their rows as it builds a project's.
func historyOwners(h *repoHistory, prs []delivery.DeliveryPullRequest, attribute attribution) []string {
	return historyOwnersOn(h, prs, attribute, rewriteWorkerCount())
}

// historyOwnersOn is historyOwners across up to workers goroutines: pull requests and deploy days
// are split into disjoint chunks, each reading attribute.deployProjects directly (avoiding the
// unused RunMember/ships allocations of attribute.deploy) and deduplicating empty-shipped source
// keys per repo.
func historyOwnersOn(h *repoHistory, prs []delivery.DeliveryPullRequest, attribute attribution, workers int) []string {
	workers = max(1, workers)
	if workers == 1 {
		owners := map[string]bool{}
		for i := range prs {
			if counts := attribute.of(prs[i]); isOwner(counts.project) {
				owners[counts.project] = true
			}
		}
		emptyRepos := map[string]bool{}
		lastEmptyRepo := ""
		hasEmptyRepo := false
		for _, runs := range h.deploysByDay {
			for _, run := range runs {
				shipped := h.shipped[run.RunID]
				if len(shipped) == 0 {
					if !hasEmptyRepo || run.Repo != lastEmptyRepo {
						emptyRepos[run.Repo] = true
						lastEmptyRepo = run.Repo
						hasEmptyRepo = true
					}
					continue
				}
				for _, counts := range attribute.deployProjects(run.Repo, shipped) {
					if isOwner(counts.project) {
						owners[counts.project] = true
					}
				}
			}
		}
		for repo := range emptyRepos {
			if key := sourceKey(repo); isOwner(key) {
				owners[key] = true
			}
		}
		if len(h.pushesByDay) > 0 {
			owners[OwnerKey(h.repo, nil, nil)] = true
		}
		return slices.Sorted(maps.Keys(owners))
	}
	deployDays := slices.Collect(maps.Keys(h.deploysByDay))
	prParts := min(workers, len(prs))
	dayParts := min(workers, len(deployDays))
	sets := make([]map[string]bool, prParts+dayParts)
	var wg sync.WaitGroup
	for p := range prParts {
		lo, hi := p*len(prs)/prParts, (p+1)*len(prs)/prParts
		wg.Go(func() {
			local := map[string]bool{}
			for i := lo; i < hi; i++ {
				if counts := attribute.of(prs[i]); isOwner(counts.project) {
					local[counts.project] = true
				}
			}
			sets[p] = local
		})
	}
	for p := range dayParts {
		lo, hi := p*len(deployDays)/dayParts, (p+1)*len(deployDays)/dayParts
		wg.Go(func() {
			local := map[string]bool{}
			emptyRepos := map[string]bool{}
			lastEmptyRepo := ""
			hasEmptyRepo := false
			for _, day := range deployDays[lo:hi] {
				for _, run := range h.deploysByDay[day] {
					shipped := h.shipped[run.RunID]
					if len(shipped) == 0 {
						if !hasEmptyRepo || run.Repo != lastEmptyRepo {
							emptyRepos[run.Repo] = true
							lastEmptyRepo = run.Repo
							hasEmptyRepo = true
						}
						continue
					}
					for _, counts := range attribute.deployProjects(run.Repo, shipped) {
						if isOwner(counts.project) {
							local[counts.project] = true
						}
					}
				}
			}
			for repo := range emptyRepos {
				if key := sourceKey(repo); isOwner(key) {
					local[key] = true
				}
			}
			sets[prParts+p] = local
		})
	}
	wg.Wait()
	owners := map[string]bool{}
	for _, set := range sets {
		maps.Copy(owners, set)
	}
	if len(h.pushesByDay) > 0 {
		owners[OwnerKey(h.repo, nil, nil)] = true
	}
	return slices.Sorted(maps.Keys(owners))
}

// attributionParts is how many parts readAttributionSideBySide cuts a history's pull requests
// into, each read on a connection of its own.
const attributionParts = 8

// readAttributionSideBySide is readAttribution of prs, the population pull requests of the
// history a rewrite builds (rewriteSettings), which holds no PR-checks run: prs cut into
// attributionParts parts of about one size, each part's attribution read side by side with the
// others', and their lists together. A pull request's list is made of its own candidates or its
// own issue alone (readAttribution), so a part's lists are the lists one read of every pull
// request answers of that part's.
func readAttributionSideBySide(ctx context.Context, s *Store, prs []delivery.DeliveryPullRequest) (attribution, error) {
	parts := min(attributionParts, len(prs))
	if parts < 2 {
		return readAttribution(ctx, s, prs, nil)
	}
	read := make([]attribution, parts)
	reads := make([]func(context.Context) error, parts)
	for i := range parts {
		part := prs[i*len(prs)/parts : (i+1)*len(prs)/parts]
		reads[i] = func(ctx context.Context) (err error) {
			read[i], err = readAttribution(ctx, s, part, nil)
			return err
		}
	}
	if err := store.ReadSideBySide(ctx, reads...); err != nil {
		return attribution{}, err
	}
	lists := make(map[string]attributionList, len(prs))
	for _, one := range read {
		maps.Copy(lists, one.lists)
	}
	return attribution{lists: lists}, nil
}

// settingsRowParts is how many parts of its pairs of project and eval readSettingsRows reads side
// by side, each on a connection of its own.
const settingsRowParts = 4

// readSettingsRows reads the computation's stored rows of the evals slugs names of each of
// projects (every project and owner key the rewrite builds), of the deploy repositories
// deployRepos, of every day, by project and day: every row a rewrite of a settings change can
// write over or delete (rewriteSettings), which compares them with the rows it builds of each day
// (diffDay). Each pair of a project and an eval is one range of eval_days' primary key (a lateral
// read of each, so no plan reads the table whole), the pairs dealt in turn into settingsRowParts
// parts read side by side, each in statements of at most statementBytes (statementChunks): the
// projects grow with the owner keys.
func (s *Store) readSettingsRows(ctx context.Context, projects, slugs, deployRepos []string) (map[projectDay][]DayRow, error) {
	type pair struct{ project, evalID string }
	if len(projects) == 0 || len(slugs) == 0 || len(deployRepos) == 0 {
		return nil, nil
	}
	parts := make([][]pair, min(settingsRowParts, len(projects)*len(slugs)))
	index := 0
	for _, project := range projects {
		for _, slug := range slugs {
			parts[index%len(parts)] = append(parts[index%len(parts)], pair{project: project, evalID: EvalID(project, slug)})
			index++
		}
	}
	base := paramBytes(3, writerComputation)
	for i := range deployRepos {
		base += textBytes(&deployRepos[i])
	}
	size := func(one *pair) int { return 2*4 + len(one.project) + len(one.evalID) }
	read := make([][]DayRow, len(parts))
	reads := make([]func(context.Context) error, len(parts))
	for i, part := range parts {
		reads[i] = func(ctx context.Context) error {
			for chunk := range statementChunks(part, base, size) {
				named, evalIDs := make([]string, len(chunk)), make([]string, len(chunk))
				for j, one := range chunk {
					named[j], evalIDs[j] = one.project, one.evalID
				}
				rows, err := s.database.Pool.Query(ctx, `
					select d.* from unnest($1::text[], $2::text[]) as given(project_key, eval_id)
					cross join lateral (
						select `+dayColumns+` from eval_days
						where project_key = given.project_key and eval_id = given.eval_id and writer = $3 and deploy_repo = any($4)
						offset 0
					) d
				`, named, evalIDs, writerComputation, deployRepos)
				if err != nil {
					return fmt.Errorf("read the stored rows a settings change can move: %w", err)
				}
				if read[i], err = pgx.AppendRows(read[i], rows, func(row pgx.CollectableRow) (DayRow, error) { return scanDay(row) }); err != nil {
					return fmt.Errorf("read the stored rows a settings change can move: %w", err)
				}
			}
			return nil
		}
	}
	if err := store.ReadSideBySide(ctx, reads...); err != nil {
		return nil, err
	}
	byDay := map[projectDay][]DayRow{}
	for _, part := range read {
		for _, row := range part {
			at := projectDay{project: row.ProjectKey, day: measures.Midnight(row.Day)}
			byDay[at] = append(byDay[at], row)
		}
	}
	return byDay, nil
}

// diffDay is what built, the rows of the moved evals one project's day builds, moves of stored,
// the stored rows of the same project, evals and day (readSettingsRows), each by its key: each
// built row whose stored row holds other values or is missing (changed), and each stored row no
// built row holds (gone). It is diffDayRows over one day, by a key that is no string.
func diffDay(stored, built []DayRow) (changed, gone []DayRow) {
	type key struct{ eval, deployRepo, series, repo string }
	held := make(map[key]*DayRow, len(stored))
	for i := range stored {
		held[key{stored[i].EvalID, stored[i].DeployRepo, stored[i].Series, stored[i].Repo}] = &stored[i]
	}
	for i := range built {
		at := key{built[i].EvalID, built[i].DeployRepo, built[i].Series, built[i].Repo}
		was, found := held[at]
		delete(held, at)
		if !found || !sameDayValues(&built[i], was) {
			changed = append(changed, built[i])
		}
	}
	for _, row := range held {
		gone = append(gone, *row)
	}
	return changed, gone
}

// zeroRowsOn is zeros, zero rows of a day of no input (ZeroDeliveryDay), on day: each the same
// row with day as its day, which is all a zero row holds of its day. The rows share their counts,
// which nothing that writes or compares a row moves.
func zeroRowsOn(zeros []DayRow, day time.Time) []DayRow {
	day = measures.Midnight(day)
	on := make([]DayRow, len(zeros))
	for i, zero := range zeros {
		on[i] = zero
		on[i].Day = day
	}
	return on
}

// movedMembers is, in the byte order of their keys, each member of built that moved from where
// stored holds it (on another day, under another repository or shipping run, or not at all), and
// each member stored on a day written (by project) that built does not hold. A member whose row
// stands is in neither: a production rule's change moves the shipping run of some pull requests
// and the projects of some deploys, and leaves most of a history's members where they are. Its
// two passes run side by side, each on memberDiffShards goroutines (movedMembersOn).
func movedMembers(stored, built map[memberKey]memberAt, written map[projectDay]bool) (moved, gone []memberKey) {
	return movedMembersOn(stored, built, written, memberDiffShards())
}

// memberDiffShards is how many goroutines each pass of movedMembers runs on: half of the CPUs the
// process may use, so that its two passes together use them all, and one where it may use fewer
// than four. On one goroutine a pass spends almost all its time looking up each key of one map in
// the other, and a rule change's rewrite spent 118-133 ms of its 141-166 ms of member staging
// finding the members (stagedMembersOf) after its build, at ten times the stated rate.
func memberDiffShards() int {
	return max(1, runtime.GOMAXPROCS(0)/2)
}

// movedMembersOn is movedMembers with each pass on shards goroutines, which share out the members
// by the day they stand on (the day built or stored holds): each goroutine ranges the whole map
// and looks up only the keys of its own days. Each reads stored, built and written alone, which
// no goroutine writes while they run, so the answer is the same on any number of shards.
func movedMembersOn(stored, built map[memberKey]memberAt, written map[projectDay]bool, shards int) (moved, gone []memberKey) {
	shardOf := func(at memberAt) int {
		return int(uint64(at.day.Unix()/(24*60*60)) % uint64(shards))
	}
	movedOf, goneOf := make([][]memberKey, shards), make([][]memberKey, shards)
	var passes sync.WaitGroup
	for shard := range shards {
		passes.Go(func() {
			for key, at := range built {
				if shardOf(at) != shard {
					continue
				}
				if held, found := stored[key]; !found || !held.day.Equal(at.day) || held.repo != at.repo || held.shippedBy != at.shippedBy {
					movedOf[shard] = append(movedOf[shard], key)
				}
			}
		})
		passes.Go(func() {
			for key, at := range stored {
				if shardOf(at) != shard {
					continue
				}
				if _, kept := built[key]; !kept && written[projectDay{project: key.project, day: at.day}] {
					goneOf[shard] = append(goneOf[shard], key)
				}
			}
		})
	}
	passes.Wait()
	moved, gone = slices.Concat(movedOf...), slices.Concat(goneOf...)
	slices.SortFunc(moved, compareMemberKeys)
	slices.SortFunc(gone, compareMemberKeys)
	return moved, gone
}

// stagedMembersOf is movedMembers staged, as writeMovedMembers writes them: each that moved an op
// `u` member at the place built holds it, from the day stored holds it on (none where it holds
// none), and each that goes an op `d` member from the day it stands on.
func stagedMembersOf(stored, built map[memberKey]memberAt, written map[projectDay]bool) []stagedMember {
	moved, gone := movedMembers(stored, built, written)
	members := make([]stagedMember, 0, len(moved)+len(gone))
	for _, key := range moved {
		at := built[key]
		one := stagedMember{op: "u", key: key, at: &at}
		if was, found := stored[key]; found {
			one.from = &was.day
		}
		members = append(members, one)
	}
	for _, key := range gone {
		members = append(members, stagedMember{op: "d", key: key, from: new(stored[key].day)})
	}
	return members
}

// writeMovedMembers writes, in tx, the members built that moved from where stored holds them
// (movedMembers): each upserted, and each that goes deleted on the day it stands on alone. The
// members go in the byte order of their keys, in statements of at most statementBytes of
// parameters each (statementChunks), as the day rows do (writeDayRows): a repository's first runs
// bring a member of every pull request merged since.
func writeMovedMembers(ctx context.Context, tx pgx.Tx, stored, built map[memberKey]memberAt, written map[projectDay]bool) error {
	moved, gone := movedMembers(stored, built, written)
	movedBytes := func(key *memberKey) int {
		at := built[*key]
		return 7*4 + len(key.project) + len(key.family) + len(key.deployRepo) + len(key.rowKey) + 8 + len(at.repo) + len(at.shippedBy)
	}
	for chunk := range statementChunks(moved, paramBytes(7), movedBytes) {
		count := len(chunk)
		projects, families, deployRepos, keys := make([]string, count), make([]string, count), make([]string, count), make([]string, count)
		repos, shippedBy, days := make([]string, count), make([]string, count), make([]time.Time, count)
		for i, key := range chunk {
			at := built[key]
			projects[i], families[i], deployRepos[i], keys[i] = key.project, key.family, key.deployRepo, key.rowKey
			days[i], repos[i], shippedBy[i] = at.day, at.repo, at.shippedBy
		}
		if _, err := tx.Exec(ctx, upsertMembersStatement, projects, families, deployRepos, keys, days, repos, shippedBy); err != nil {
			return fmt.Errorf("record the %d members that moved: %w", len(moved), err)
		}
	}
	goneBytes := func(key *memberKey) int {
		return 5*4 + len(key.project) + len(key.family) + len(key.deployRepo) + len(key.rowKey) + 8
	}
	for chunk := range statementChunks(gone, paramBytes(5), goneBytes) {
		count := len(chunk)
		projects, families, deployRepos, keys := make([]string, count), make([]string, count), make([]string, count), make([]string, count)
		days := make([]time.Time, count)
		for i, key := range chunk {
			projects[i], families[i], deployRepos[i], keys[i], days[i] = key.project, key.family, key.deployRepo, key.rowKey, stored[key].day
		}
		if _, err := tx.Exec(ctx, `
			delete from eval_day_members m
			using unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::date[]) as gone(project_key, family, deploy_repo, row_key, day)
			where m.project_key = gone.project_key and m.family = gone.family and m.deploy_repo = gone.deploy_repo
				and m.row_key = gone.row_key and m.day = gone.day
		`, projects, families, deployRepos, keys, days); err != nil {
			return fmt.Errorf("delete the %d members their days no longer hold: %w", len(gone), err)
		}
	}
	return nil
}

// compareMemberKeys orders members by the bytes of their keys: project, family, deploy repository
// and row key.
func compareMemberKeys(a, b memberKey) int {
	return cmp.Or(strings.Compare(a.project, b.project), strings.Compare(a.family, b.family),
		strings.Compare(a.deployRepo, b.deployRepo), strings.Compare(a.rowKey, b.rowKey))
}
