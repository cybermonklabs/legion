package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestATargetChangeWritesANewVersionAndCopiesEveryOtherFieldForward: a register write that sets
// the target alone writes version 2, which holds that target and every field version 1 held; a
// write that changes nothing writes no version; and the versions read newest first.
func TestATargetChangeWritesANewVersionAndCopiesEveryOtherFieldForward(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	first, err := r.registry.Register(t.Context(), Registration{
		Project: r.project, Slug: "review-rounds", Caller: alice,
		Name: Set("Review rounds"), Question: Set("How many rounds does a pull request take?"), Unit: Set("rounds"),
		Direction: Set(DirectionLowerBetter), TargetJudges: Set([]string{"rounds.median"}),
		Links:  Set([]Link{{Rel: "describedby", Href: "https://wiki.example/review-rounds", Label: "the rule"}}),
		Series: []SeriesChange{{Series: "rounds", Agg: Set(AggQuantile)}},
	})
	if err != nil {
		t.Fatalf("register the eval: %v", err)
	}
	target := 2.0
	second, err := r.registry.Register(t.Context(), Registration{Project: r.project, Slug: "review-rounds", Caller: implementer, Target: Set(&target)})
	if err != nil {
		t.Fatalf("set the target: %v", err)
	}
	unchanged, err := r.registry.Register(t.Context(), Registration{Project: r.project, Slug: "review-rounds", Caller: alice, Target: Set(&target)})
	if err != nil {
		t.Fatalf("set the same target again: %v", err)
	}
	versions := r.versionsOf(t, first.Definition.EvalID)
	t.Logf("%d versions; v1 %+v; v2 %+v", len(versions), first.Definition, second.Definition)
	if len(versions) != 2 || versions[0].Version != 2 || versions[1].Version != 1 {
		t.Fatalf("the eval holds versions %v, want 2 then 1", versionNumbers(versions))
	}
	if !second.Wrote || unchanged.Wrote || unchanged.Definition.Version != 2 {
		t.Errorf("the target write wrote %v, the repeat wrote %v at version %d; want a version for the change and none for the repeat",
			second.Wrote, unchanged.Wrote, unchanged.Definition.Version)
	}
	v1, v2 := versions[1], versions[0]
	if v1.Target != nil || v2.Target == nil || *v2.Target != 2 {
		t.Errorf("the target is %v at version 1 and %v at version 2, want off then 2", v1.Target, v2.Target)
	}
	copied := v1
	copied.Version, copied.Target, copied.WrittenBy, copied.CreatedAt = v2.Version, v2.Target, v2.WrittenBy, v2.CreatedAt
	copied.SetByPerson = v2.SetByPerson
	if !reflect.DeepEqual(copied, v2) || v2.WrittenVia != ViaRegister || v2.WrittenBy.ID != implementer.ID {
		t.Errorf("version 2 is %+v, want version 1's fields with the target set, written by the implementer through the register write, %+v", v2, copied)
	}
	// Each version records the fields a person's write named, whether or not it moved their
	// value, and carries the record before it forward (Definition.SetByPerson): version 1 named
	// the judges and the links, and version 2 the target beside them.
	if want := []string{"links", "target", "target_judges"}; !slices.Equal(v1.SetByPerson, []string{"links", "target_judges"}) || !slices.Equal(v2.SetByPerson, want) {
		t.Errorf("the versions record %v then %v as set by a person, want %v then %v", v1.SetByPerson, v2.SetByPerson, []string{"links", "target_judges"}, want)
	}
	if v2.Name != "Review rounds" || v2.Unit != "rounds" || v2.Direction != DirectionLowerBetter || len(v2.Links) != 1 ||
		!v2.Links[0].RecordedAt.Equal(v1.Links[0].RecordedAt) || v2.DocBlock != v1.DocBlock || v2.DocBlock == "" {
		t.Errorf("version 2 did not carry version 1's name, unit, direction, link and doc block forward: %+v", v2)
	}
}

// TestATargetLiesInTheRangeItsEvalsUnitHolds: CheckTarget reads a target's range from its eval's
// unit (targetRanges), never from the eval's slug. A row for each bound of each unit that states
// one: deploy-frequency's deploys a day refuse -3 and take 0, deploy-run-success's ratio refuses 7,
// 90 and a share below 0 and takes 0, 1 and its seeded 0.9, and each count, duration and size
// refuses a target below 0 and takes 0 and a large one; a logged eval in a duration's short
// spelling (ms, s, min, h) refuses -1 and takes 0. A unit that states no range, none or a
// logged eval's own (`lines`, `Ratio` spelled otherwise), takes any finite number; no unit takes NaN
// or an infinity; an off target is never refused. Every refusal is EVAL_FIELD_INVALID naming
// target. Every unit of targetRanges has its rows, and every target the catalogue seeds is within
// its range. A target that names its judges lies in the range of each (deliveryJudgeRanges) rather
// than its unit's: deploy-run-success, in ratio, takes 300, 262 and 100 judged by its counts and
// refuses 300 judged by runs.rate, alone or beside runs.concluded; a rate judge takes 0 and 1 and
// refuses a share past 1 or below 0 whatever the unit; a count judge, a sum or a quantile in minutes
// refuses a target below 0 and takes any above; a judge with no range of its own holds the unit's;
// and no judge makes NaN a target. Each refusal of a judged target names the judge or the unit
// whose range it is outside.
func TestATargetLiesInTheRangeItsEvalsUnitHolds(t *testing.T) {
	t.Parallel()
	frequency, success := entryOf(t, SlugDeployFrequency).definition.Unit, entryOf(t, SlugDeployRunSuccess).definition.Unit
	if frequency != unitDeploysPerDay || success != unitRatio {
		t.Fatalf("deploy-frequency is in %q and deploy-run-success in %q, want %q and %q", frequency, success, unitDeploysPerDay, unitRatio)
	}
	rows := []struct {
		unit   string
		target float64
		taken  bool
	}{
		{frequency, -3, false}, {frequency, -0.001, false}, {frequency, 0, true}, {frequency, 2.5, true},
		{success, 7, false}, {success, 90, false}, {success, 1.0001, false}, {success, -0.1, false},
		{success, 0, true}, {success, 1, true}, {success, 0.9, true},
		{"count", -1, false}, {"count", 0, true}, {"count", 10, true},
		{unitIssues, -1, false}, {unitIssues, 0, true}, {unitIssues, 1e6, true},
		{unitDeploys, -1, false}, {unitDeploys, 0, true}, {unitDeploys, 40, true},
		{unitRounds, -0.5, false}, {unitRounds, 0, true}, {unitRounds, 3, true},
		{unitMinutes, -1, false}, {unitMinutes, 0, true}, {unitMinutes, 1e5, true},
		{unitHours, -0.25, false}, {unitHours, 0, true}, {unitHours, 72, true},
		{"seconds", -1, false}, {"seconds", 0, true}, {"seconds", 5, true},
		{"milliseconds", -1, false}, {"milliseconds", 0, true}, {"milliseconds", 250, true},
		{"ms", -1, false}, {"ms", 0, true}, {"s", -1, false}, {"s", 0, true},
		{"min", -1, false}, {"min", 0, true}, {"h", -1, false}, {"h", 0, true},
		{"bytes", -1, false}, {"bytes", 0, true}, {"bytes", 1 << 40, true},
		{"", -3, true}, {"", 1e300, true}, {"lines", -5, true}, {"Ratio", 7, true}, {"usd", -1e9, true},
		{"", math.NaN(), false}, {"", math.Inf(1), false}, {success, math.Inf(-1), false}, {"lines", math.NaN(), false},
	}
	below := map[string]bool{}
	for _, row := range rows {
		target := row.target
		err := CheckTarget(row.unit, &target)
		if row.taken {
			if err != nil {
				t.Errorf("a target of %v in %q is refused %v, want it taken", row.target, row.unit, err)
			}
			continue
		}
		var refused *Error
		if !errors.As(err, &refused) || refused.Code != CodeFieldInvalid || refused.Field != fieldTarget {
			t.Errorf("a target of %v in %q is answered %v, want %s naming %s", row.target, row.unit, err, CodeFieldInvalid, fieldTarget)
			continue
		}
		if bounds, ranged := targetRanges[row.unit]; ranged && row.target < bounds.least {
			below[row.unit] = true
		}
		t.Logf("%v in %q: %s", row.target, row.unit, refused.Message)
	}
	if err := CheckTarget(unitRatio, nil); err != nil {
		t.Errorf("an off target in ratio is refused %v, want it taken", err)
	}
	if err := CheckTarget(unitRatio, nil, "runs.rate"); err != nil {
		t.Errorf("an off target judged by runs.rate is refused %v, want it taken", err)
	}
	for _, unit := range slices.Sorted(maps.Keys(targetRanges)) {
		if !below[unit] {
			t.Errorf("no row refuses a target below the range of %q", unit)
		}
	}
	// names is the judge or the unit a refusal names, "" where the target is taken.
	judged := []struct {
		unit   string
		target float64
		judges []string
		names  string
	}{
		{success, 300, []string{"runs.concluded"}, ""},
		{success, 262, []string{"runs.concluded"}, ""},
		{success, 100, []string{"runs.reached_production", "runs.cancelled"}, ""},
		{success, 300, []string{"runs.rate"}, "runs.rate"},
		{success, 300, []string{"runs.concluded", "runs.rate"}, "runs.rate"},
		{success, 300, []string{"runs.rate", "runs.concluded"}, "runs.rate"},
		{success, 0, []string{"runs.rate"}, ""}, {success, 1, []string{"runs.rate"}, ""}, {success, 0.9, []string{"runs.rate", "runs.concluded"}, ""},
		{success, 1.0001, []string{"runs.rate"}, "runs.rate"}, {success, -0.1, []string{"runs.rate"}, "runs.rate"},
		{success, -1, []string{"runs.concluded"}, "runs.concluded"},
		{unitRatio, 0.3, []string{"per_pr.rate"}, ""}, {unitRatio, 2, []string{"per_deploy.rate"}, "per_deploy.rate"},
		{unitRatio, 1.5, []string{"upper_bound.rate"}, "upper_bound.rate"}, {unitRatio, 12, []string{"per_pr.total"}, ""},
		{frequency, 1.5, []string{"per_deploy.rate"}, "per_deploy.rate"}, {frequency, 250, []string{"deploys.deploys"}, ""},
		{frequency, -3, []string{"deploys.per_day"}, "deploys.per_day"},
		{unitMinutes, 100, []string{"minutes.max", "minutes.median"}, ""}, {unitMinutes, -1, []string{"minutes.n"}, "minutes.n"},
		{unitIssues, -1, []string{"issues.value"}, "issues.value"},
		{success, 7, []string{"runs.mean"}, unitRatio}, {success, 0.5, []string{"runs.mean"}, ""},
		{success, math.NaN(), []string{"runs.concluded"}, "no finite number"},
	}
	for _, row := range judged {
		target := row.target
		err := CheckTarget(row.unit, &target, row.judges...)
		if row.names == "" {
			if err != nil {
				t.Errorf("a target of %v in %q judged by %v is refused %v, want it taken", row.target, row.unit, row.judges, err)
			}
			continue
		}
		var refused *Error
		if !errors.As(err, &refused) || refused.Code != CodeFieldInvalid || refused.Field != fieldTarget || !strings.Contains(refused.Message, row.names) {
			t.Errorf("a target of %v in %q judged by %v is answered %v, want %s naming %s and %s", row.target, row.unit, row.judges, err, CodeFieldInvalid, fieldTarget, row.names)
			continue
		}
		t.Logf("%v in %q judged by %v: %s", row.target, row.unit, row.judges, refused.Message)
	}
	seeded := 0
	for _, entry := range catalogue {
		if entry.definition.Target == nil {
			continue
		}
		seeded++
		if err := CheckTarget(entry.definition.Unit, entry.definition.Target, rangedJudges(entry.definition)...); err != nil {
			t.Errorf("the catalogue seeds %s with a target outside its range in %q judged by %v: %v", entry.definition.Slug, entry.definition.Unit, entry.definition.TargetJudges, err)
		}
	}
	t.Logf("%d targets checked, %d judged, %d seeded targets within their ranges", len(rows), len(judged), seeded)
}

// TestEveryDeliveryJudgeHasATargetRange checks the observable bounds of every statistic
// a Delivery judge can name: rates are shares from 0 to 1, and every other statistic
// is nonnegative. Use an unbounded unit so a missing judge range cannot pass by fallback.
func TestEveryDeliveryJudgeHasATargetRange(t *testing.T) {
	t.Parallel()
	rates := []string{"per_deploy.rate", "per_pr.rate", "runs.rate", "upper_bound.rate"}
	taken := map[string]bool{}
	for _, slug := range slices.Sorted(maps.Keys(deliveryJudges)) {
		for _, judge := range deliveryJudges[slug] {
			taken[judge] = true
			below, edge, above := -1.0, 1.0, 2.0
			if err := CheckTarget("", &below, judge); err == nil {
				t.Errorf("%s accepted a negative target for %s", slug, judge)
			}
			if err := CheckTarget("", &edge, judge); err != nil {
				t.Errorf("%s refused a target of 1 for %s: %v", slug, judge, err)
			}
			if err := CheckTarget("", &above, judge); (err != nil) != slices.Contains(rates, judge) {
				t.Errorf("%s judged by %s at 2: %v; only a rate must refuse it", slug, judge, err)
			}
		}
	}
	for _, rate := range rates {
		if !taken[rate] {
			t.Errorf("the rate %s is no judge a delivery eval takes", rate)
		}
	}
	t.Logf("%d delivery judges in %d evals, each with its range; %d of them rates", len(taken), len(deliveryJudges), len(rates))
}

// TestARegisterWriteOfATargetItsUnitCannotHoldIsRefused: the register write judges the target of
// the version it leaves by the version's unit, or by the judges a delivery eval's target names
// (CheckTarget, rangedJudges), and a refused write stores nothing. On the seeded evals, whose
// targets name the catalogue's judges, -3 deploys a day and a share of 7 are refused
// EVAL_FIELD_INVALID naming target and the judge each carries forward (deploys.per_day, runs.rate),
// and a share of 1 is taken. deploy-run-success, in ratio, refuses 300 judged by runs.rate, alone or
// beside runs.concluded, naming runs.rate, and takes 300 judged by runs.concluded, a count, which it
// stores as its next version; a write of the judges alone that would leave that 300 judged by
// runs.rate, or by no judge and so in ratio, is refused naming the judge or the unit, and the 300
// judged by runs.concluded stands. A logged eval in `lines` takes a target of 5; a change of its
// unit to ratio, which would carry that target forward, is refused naming target and ratio; and the
// same change with a target of 0.5 is taken.
func TestARegisterWriteOfATargetItsUnitCannotHoldIsRefused(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.registry.Ensure(ctx, r.project); err != nil {
		t.Fatalf("seed %s: %v", r.project, err)
	}
	versions := func() int {
		return r.count(t, `select count(*) from eval_versions where project_key = $1`, r.project)
	}
	// names is the judge or the unit whose range the refusal names.
	refuse := func(what string, change Registration, names string) {
		t.Helper()
		change.Project, change.Caller = r.project, alice
		before := versions()
		_, err := r.registry.Register(ctx, change)
		var refused *Error
		if !errors.As(err, &refused) || refused.Code != CodeFieldInvalid || refused.Field != fieldTarget || !strings.Contains(refused.Message, names) {
			t.Errorf("%s: answered %v, want %s naming %s and %s", what, err, CodeFieldInvalid, fieldTarget, names)
		}
		if after := versions(); after != before {
			t.Errorf("%s: the refused write stored %d versions", what, after-before)
		}
	}
	take := func(what string, change Registration) Registered {
		t.Helper()
		change.Project, change.Caller = r.project, alice
		registered, err := r.registry.Register(ctx, change)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return registered
	}
	below, past, whole, lines, half, runs := -3.0, 7.0, 1.0, 5.0, 0.5, 300.0
	refuse("-3 deploys a day", Registration{Slug: SlugDeployFrequency, Target: Set(&below)}, "deploys.per_day")
	refuse("a share of 7", Registration{Slug: SlugDeployRunSuccess, Target: Set(&past)}, "runs.rate")
	if registered := take("a share of 1", Registration{Slug: SlugDeployRunSuccess, Target: Set(&whole)}); registered.Definition.Target == nil || *registered.Definition.Target != 1 {
		t.Errorf("a share of 1 left the target %v, want 1", registered.Definition.Target)
	}
	concluded, rate := []string{"runs.concluded"}, []string{"runs.rate"}
	refuse("300 judged by runs.rate", Registration{Slug: SlugDeployRunSuccess, Target: Set(&runs), TargetJudges: Set(rate)}, "runs.rate")
	refuse("300 judged by runs.concluded and runs.rate", Registration{Slug: SlugDeployRunSuccess, Target: Set(&runs), TargetJudges: Set([]string{"runs.concluded", "runs.rate"})}, "runs.rate")
	counted := take("300 judged by runs.concluded", Registration{Slug: SlugDeployRunSuccess, Target: Set(&runs), TargetJudges: Set(concluded)})
	standing := func(what string) {
		t.Helper()
		newest := r.versionsOf(t, counted.Definition.EvalID)[0]
		if !counted.Wrote || newest.Version != counted.Definition.Version || newest.Target == nil || *newest.Target != runs || !slices.Equal(newest.TargetJudges, concluded) {
			t.Errorf("%s: the write of 300 judged by runs.concluded wrote %t at version %d, and the newest version is %d with target %s judged by %v; want %d with 300 judged by %v",
				what, counted.Wrote, counted.Definition.Version, newest.Version, showValue(newest.Target), newest.TargetJudges, counted.Definition.Version, concluded)
		}
	}
	standing("once stored")
	refuse("a write of runs.rate alone on 300 judged by runs.concluded", Registration{Slug: SlugDeployRunSuccess, TargetJudges: Set(rate)}, "runs.rate")
	refuse("a write that clears the judges of 300 judged by runs.concluded", Registration{Slug: SlugDeployRunSuccess, TargetJudges: Set([]string{})}, unitRatio)
	standing("after the refused judge writes")
	take("a logged eval in lines with a target of 5", Registration{Slug: "diff-size", Unit: Set("lines"), Target: Set(&lines),
		Series: []SeriesChange{{Series: "lines", Agg: Set(AggQuantile)}}})
	refuse("a unit change that carries 5 into ratio", Registration{Slug: "diff-size", Unit: Set(unitRatio)}, unitRatio)
	if registered := take("ratio with a target of 0.5", Registration{Slug: "diff-size", Unit: Set(unitRatio), Target: Set(&half)}); registered.Definition.Unit != unitRatio ||
		registered.Definition.Target == nil || *registered.Definition.Target != half {
		t.Errorf("the unit and target write left %q and %v, want ratio and 0.5", registered.Definition.Unit, registered.Definition.Target)
	}
}

// TestTwoRegisterWritesAtOnceLandAsTheNextTwoVersions: two register writes of one eval, on two
// connections at once, both succeed, as versions 2 and 3, and version 3 holds both writes'
// fields. The test holds the eval's lock until both writes wait for it.
func TestTwoRegisterWritesAtOnceLandAsTheNextTwoVersions(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	first, err := r.registry.Register(t.Context(), Registration{Project: r.project, Slug: "queue-depth", Caller: alice, Name: Set("Queue depth")})
	if err != nil {
		t.Fatalf("register the eval: %v", err)
	}
	holder, err := r.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer holder.Rollback(t.Context())
	if err := lockEval(t.Context(), holder, first.Definition.EvalID); err != nil {
		t.Fatalf("hold the eval's lock: %v", err)
	}
	target := 10.0
	changes := []Registration{
		{Project: r.project, Slug: "queue-depth", Caller: alice, Target: Set(&target)},
		{Project: r.project, Slug: "queue-depth", Caller: alice, Unit: Set("issues")},
	}
	answers := make(chan error, len(changes))
	for _, change := range changes {
		go func() {
			_, err := r.registry.Register(t.Context(), change)
			answers <- err
		}()
	}
	storetest.WaitForLockWaiters(t, holder, 2)
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatalf("release the eval's lock: %v", err)
	}
	for range changes {
		if err := testwait.Receive(t, "a register write's answer once the eval's lock is let go", answers); err != nil {
			t.Errorf("a register write: %v", err)
		}
	}
	versions := r.versionsOf(t, first.Definition.EvalID)
	if len(versions) != 3 || versions[0].Version != 3 || versions[1].Version != 2 || versions[0].Target == nil {
		t.Fatalf("the eval holds versions %v, want 3, 2 and 1, the newest with a target", versionNumbers(versions))
	}
	t.Logf("versions %v; newest target %v, unit %q", versionNumbers(versions), *versions[0].Target, versions[0].Unit)
	if newest := versions[0]; newest.Target == nil || *newest.Target != 10 || newest.Unit != "issues" || newest.Name != "Queue depth" {
		t.Errorf("version 3 is %+v, want both writes' target and unit and version 1's name", newest)
	}
}

// TestDocTextReplacesTheSectionsMethodAndNamesTheNewBlock: a register write's doc_text becomes
// the method block of the eval's section of evals-md, and the version it writes names that
// block; a second doc_text replaces the block, whose id the next version names, and the first
// block and its text are gone, under the one heading of the eval.
func TestDocTextReplacesTheSectionsMethodAndNamesTheNewBlock(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	firstText := "Counts each pull request's review rounds.\n\n- A round is one review that requests changes."
	first, err := r.registry.Register(t.Context(), Registration{Project: r.project, Slug: "rework", Caller: alice, DocText: Set(firstText)})
	if err != nil {
		t.Fatalf("register the eval with its method: %v", err)
	}
	text, blocks := r.document(t)
	if !hasBlock(blocks, first.Definition.DocBlock) || !strings.Contains(text, "A round is one review that requests changes.") {
		t.Fatalf("doc_block %q names no block of evals-md holding the method, which reads:\n%s", first.Definition.DocBlock, text)
	}
	secondText := "Counts the rounds after the first review.\n\n:::callout{title=\"Why\"}\nThe first review always happens.\n:::"
	second, err := r.registry.Register(t.Context(), Registration{Project: r.project, Slug: "rework", Caller: alice, DocText: Set(secondText)})
	if err != nil {
		t.Fatalf("replace the method: %v", err)
	}
	text, blocks = r.document(t)
	t.Logf("doc_block %s then %s; evals-md reads:\n%s", first.Definition.DocBlock, second.Definition.DocBlock, text)
	if second.Definition.Version != 2 || second.Definition.DocBlock == first.Definition.DocBlock {
		t.Errorf("the second method wrote version %d naming block %s, want version 2 naming a new block", second.Definition.Version, second.Definition.DocBlock)
	}
	if !hasBlock(blocks, second.Definition.DocBlock) || hasBlock(blocks, first.Definition.DocBlock) {
		t.Errorf("evals-md holds the new block %v and the old one %v, want the new alone",
			hasBlock(blocks, second.Definition.DocBlock), hasBlock(blocks, first.Definition.DocBlock))
	}
	if strings.Contains(text, "requests changes") || !strings.Contains(text, "rounds after the first review") || !strings.Contains(text, "always happens") {
		t.Errorf("evals-md does not hold the second method in place of the first:\n%s", text)
	}
	if n := headings(text, "rework"); n != 1 {
		t.Errorf("evals-md holds %d headings of rework, want 1", n)
	}
}

// TestARegisterWriteOfTheMethodTheSectionHoldsWritesNothing: a register write whose doc_text is the
// method the eval's section of evals-md holds, as it was sent or with white space around it,
// writes no version of the eval, keeps its method block and writes no version of evals-md; a
// doc_text that differs writes the next version, naming a new block.
func TestARegisterWriteOfTheMethodTheSectionHoldsWritesNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	method := "Counts the rounds after the first review.\n\n:::callout{title=\"Why\"}\nThe first review always happens.\n:::"
	register := func(text string) Registered {
		t.Helper()
		registered, err := r.registry.Register(t.Context(), Registration{Project: r.project, Slug: "rework", Caller: alice, DocText: Set(text)})
		if err != nil {
			t.Fatalf("register the method %q: %v", text, err)
		}
		return registered
	}
	first := register(method)
	documentVersions := func() int {
		return r.count(t, `select count(*) from artifact_versions where artifact_id = $1::uuid`, r.documentID(t, r.project))
	}
	before := documentVersions()
	for _, again := range []string{method, "\n" + method + "\n\n"} {
		repeat := register(again)
		if repeat.Wrote || repeat.Definition.Version != first.Definition.Version || repeat.Definition.DocBlock != first.Definition.DocBlock {
			t.Errorf("the method sent again (%q) wrote %t, standing at version %d naming %s; want nothing written, version %d naming %s",
				again, repeat.Wrote, repeat.Definition.Version, repeat.Definition.DocBlock, first.Definition.Version, first.Definition.DocBlock)
		}
	}
	if after := documentVersions(); after != before {
		t.Errorf("evals-md went from %d versions to %d on the method sent again, want none written", before, after)
	}
	changed := register("Counts every review round.")
	if !changed.Wrote || changed.Definition.Version != first.Definition.Version+1 || changed.Definition.DocBlock == first.Definition.DocBlock {
		t.Errorf("a new method wrote %t at version %d naming %s, want version %d naming a new block",
			changed.Wrote, changed.Definition.Version, changed.Definition.DocBlock, first.Definition.Version+1)
	}
	t.Logf("method sent three times: versions %d, %d; evals-md versions %d before the repeats, %d after the change",
		first.Definition.Version, changed.Definition.Version, before, documentVersions())
}

// TestARegisterWriteThatChangesASeriesAloneWritesAVersion: a register write that changes one
// series of an eval and no field of its definition stores the series' next version, holding the
// change, answers that it wrote, and logs one eval_versions change of the eval, pending in the
// change log's outbox or drained into the log; the same write
// again stores nothing, answers so, and logs nothing.
func TestARegisterWriteThatChangesASeriesAloneWritesAVersion(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	minutes := []SeriesChange{{Series: "minutes", Agg: Set(AggQuantile)}}
	if _, err := r.registry.Register(t.Context(), Registration{Project: r.project, Slug: "review-time", Caller: alice, Name: Set("Review time"), Series: minutes}); err != nil {
		t.Fatalf("register the eval: %v", err)
	}
	evalID := EvalID(r.project, "review-time")
	versionChanges := func(heads [2]int) int {
		return r.count(t, `
			select (select count(*) from delivery_changes_pending where id > $1 and kind = 'eval_versions' and repo = $3 and ref = $4)
			     + (select count(*) from delivery_changes where seq > $2 and kind = 'eval_versions' and repo = $3 and ref = $4)`,
			heads[0], heads[1], r.project, evalID)
	}
	for _, write := range []struct {
		what    string
		wrote   bool
		changes int
	}{{"unit set", true, 1}, {"unit set again", false, 0}} {
		heads := r.changeHeads(t)
		registered, err := r.registry.Register(t.Context(), Registration{Project: r.project, Slug: "review-time", Caller: alice,
			Series: []SeriesChange{{Series: "minutes", Unit: Set("minutes")}}})
		if err != nil {
			t.Fatalf("%s: %v", write.what, err)
		}
		logged := versionChanges(heads)
		if registered.Wrote != write.wrote || logged != write.changes || registered.Definition.Version != 1 {
			t.Errorf("%s answered wrote %t and logged %d eval_versions changes, the definition at version %d; want wrote %t, %d changes, version 1",
				write.what, registered.Wrote, logged, registered.Definition.Version, write.wrote, write.changes)
		}
		_, series := r.currentOf(t, "review-time")
		stored := series["minutes"]
		versions := r.count(t, `select count(*) from eval_series where eval_id = $1 and series = 'minutes'`, evalID)
		if stored.Version != 2 || stored.Unit != "minutes" || stored.Agg != AggQuantile || versions != 2 {
			t.Errorf("%s left minutes at version %d of %d stored, unit %q and agg %s; want version 2 of 2, unit minutes, agg %s",
				write.what, stored.Version, versions, stored.Unit, stored.Agg, AggQuantile)
		}
		t.Logf("%s: wrote %t, the series at version %d, %d eval_versions changes", write.what, registered.Wrote, stored.Version, logged)
	}
}

// TestARegisterWriteOfAComputedEvalNamingItsComputationIsRefused: a computed eval's definition is
// its code (R5). A register write of deploy frequency that names a field of its computation, each
// in a write of its own beside a target, is refused EVAL_FIELD_COMPUTED naming that field as the
// body spells it, and stores nothing: no version and no series version. One write of every field
// a person sets on it is stored, each field read back from the store: its target, inclusiveness
// and judges, the owner role, person, issue, links and state, and its method; and the min_n of
// pr-ci's job series, the one series min_n is taken on
// (TestAMinNIsTakenOnlyOnTheSeriesAReadRanksBy). A logged eval takes every field, each read back.
func TestARegisterWriteOfAComputedEvalNamingItsComputationIsRefused(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.registry.Ensure(ctx, r.project); err != nil {
		t.Fatalf("seed %s: %v", r.project, err)
	}
	evalID := EvalID(r.project, SlugDeployFrequency)
	target, minN := 9.0, 4
	deploys := measures.SeriesDeploys
	link := []Link{{Rel: "via", Href: "https://ci.example/deploys"}}
	stored := func() (int, int) {
		return r.count(t, `select count(*) from eval_versions where eval_id = $1`, evalID),
			r.count(t, `select count(*) from eval_series where eval_id = $1`, evalID)
	}
	for _, test := range []struct {
		field  string
		change Registration
	}{
		{"name", Registration{Name: Set("Deploys")}},
		{"question", Registration{Question: Set("How many deploys a day?")}},
		{"number_rule", Registration{NumberRule: Set("Count the deploys.")}},
		{"decision", Registration{Decision: Set("Whether to deploy more often.")}},
		{"failure_modes", Registration{FailureModes: Set([]FailureMode{{Mode: "A mode.", Guard: "A guard."}})}},
		{"unit", Registration{Unit: Set("deploys a day")}},
		{"direction", Registration{Direction: Set(DirectionLowerBetter)}},
		{"kind", Registration{Kind: Set(KindExperiment)}},
		{"source", Registration{Source: Set(SourceLogged)}},
		{"series[0].unit", Registration{Series: []SeriesChange{{Series: deploys, Unit: Set("runs")}}}},
		{"series[0].role", Registration{Series: []SeriesChange{{Series: deploys, Role: Set(RoleControl)}}}},
		{"series[0].is_primary", Registration{Series: []SeriesChange{{Series: deploys, IsPrimary: Set(false)}}}},
		{"series[0].listed", Registration{Series: []SeriesChange{{Series: deploys, Listed: Set(false)}}}},
		{"series[0].agg", Registration{Series: []SeriesChange{{Series: deploys, Agg: Set(AggMax)}}}},
		{"series[0].links", Registration{Series: []SeriesChange{{Series: deploys, Links: Set(link)}}}},
		{"series[1].series", Registration{Series: []SeriesChange{{Series: deploys, MinN: Set(&minN)}, {Series: "invented", MinN: Set(&minN)}}}},
	} {
		t.Run(test.field, func(t *testing.T) {
			change := test.change
			change.Project, change.Slug, change.Caller, change.Target = r.project, SlugDeployFrequency, alice, Set(&target)
			versions, series := stored()
			_, err := r.registry.Register(ctx, change)
			var refused *Error
			if !errors.As(err, &refused) || refused.Code != CodeFieldComputed || refused.Field != test.field {
				t.Fatalf("the write naming %s was answered %v (%+v), want %s naming %s", test.field, err, refused, CodeFieldComputed, test.field)
			}
			if afterVersions, afterSeries := stored(); afterVersions != versions || afterSeries != series {
				t.Errorf("the refused write moved %s from %d versions and %d series versions to %d and %d", evalID, versions, series, afterVersions, afterSeries)
			}
			t.Logf("refused %s: %s", refused.Field, refused.Message)
		})
	}

	person, err := r.registry.Register(ctx, Registration{
		Project: r.project, Slug: SlugDeployFrequency, Caller: alice,
		Target: Set(&target), TargetInclusive: Set(true), TargetJudges: Set([]string{deploys + ".per_day"}),
		OwnerRole: Set("implementer"), Person: Set("alice"), IssueKey: Set("EVAL-1"), Links: Set(link),
		State: Set(StateStopped), DocText: Set("Alice's method: count the deploys."),
	})
	if err != nil {
		t.Fatalf("a write of the fields a person sets on %s: %v", evalID, err)
	}
	definition, _ := r.currentOf(t, SlugDeployFrequency)
	if !person.Wrote || definition.Version != person.Definition.Version || definition.Target == nil || *definition.Target != target || !definition.TargetInclusive ||
		!slices.Equal(definition.TargetJudges, []string{deploys + ".per_day"}) || definition.OwnerRole != "implementer" || definition.Person != "alice" ||
		definition.IssueKey != "EVAL-1" || len(definition.Links) != 1 || definition.Links[0].Href != link[0].Href || definition.State != StateStopped {
		t.Errorf("the write of a person's fields left %+v, want alice's target, inclusiveness, judges, owner role, person, issue, link and state", definition)
	}
	if method, found, err := r.registry.Method(ctx, r.project, definition.DocBlock); err != nil || !found || method != "Alice's method: count the deploys." {
		t.Errorf("the write of a person's method left the method %q (found %t, %v), want alice's", method, found, err)
	}
	ranked, err := r.registry.Register(ctx, Registration{Project: r.project, Slug: SlugPRCI, Caller: alice,
		Series: []SeriesChange{{Series: SeriesJobs, MinN: Set(&minN)}}})
	if err != nil {
		t.Fatalf("a write of the min_n of %s's job series: %v", SlugPRCI, err)
	}
	if jobs := ranked.Series[slices.IndexFunc(ranked.Series, func(one Series) bool { return one.Series == SeriesJobs })]; jobs.MinN == nil || *jobs.MinN != minN {
		t.Errorf("the write of %s's job series' min_n left min_n %s, want %d", SlugPRCI, showMinN(jobs.MinN), minN)
	}

	if _, err := r.registry.Register(ctx, Registration{
		Project: r.project, Slug: "review-load", Caller: alice, Name: Set("Review load"), Question: Set("How many reviews wait?"),
		NumberRule: Set("Count the open reviews."), Decision: Set("Whether to add a reviewer."), Unit: Set("reviews"),
		FailureModes: Set([]FailureMode{{Mode: "A mode.", Guard: "A guard."}}),
		Direction:    Set(DirectionLowerBetter), Kind: Set(KindCI), Source: Set(SourceLogged),
		Series: []SeriesChange{{Series: "reviews", Unit: Set("reviews"), Role: Set(RoleControl), IsPrimary: Set(false), Agg: Set(AggMax), Listed: Set(false), Links: Set(link)}},
	}); err != nil {
		t.Fatalf("a logged eval's register write of every field: %v", err)
	}
	logged, series := r.currentOf(t, "review-load")
	want := Computation{
		Name: "Review load", Question: "How many reviews wait?", NumberRule: "Count the open reviews.", Decision: "Whether to add a reviewer.",
		FailureModes: []FailureMode{{Mode: "A mode.", Guard: "A guard."}}, Unit: "reviews", Direction: DirectionLowerBetter, Kind: KindCI, Source: SourceLogged,
	}
	if !logged.Computation.same(want) {
		t.Errorf("the logged eval's write of every field of its computation left %+v, want %+v", logged.Computation, want)
	}
	reviews := series["reviews"]
	if reviews.Unit != "reviews" || reviews.Role != RoleControl || reviews.IsPrimary || reviews.Listed || reviews.Agg != AggMax ||
		len(reviews.Links) != 1 || reviews.Links[0].Href != link[0].Href {
		t.Errorf("the logged eval's write of every field of its series left %+v, want an unlisted control series of reviews, folded by max, with its link", reviews)
	}
}

// TestALinkWhoseHrefIsNoHTTPURLIsRefused: a link's href is an absolute http or https URL (R9),
// since R9 has a page draw the link for a person to click. Any other scheme, javascript:, data:,
// mailto:, urn:, and javascript: and ftp: with a host, is refused LINK_HREF_NOT_HTTP, and an href
// with no scheme or no host LINK_HREF_NOT_ABSOLUTE, on every link a write takes: a reading's,
// naming its row and its link, and an eval's and a series', naming the field. A refused write
// stores nothing; an https URL written in capitals is one, and is stored.
func TestALinkWhoseHrefIsNoHTTPURLIsRefused(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := t.Context()
	stored := func() (int, int) {
		return r.count(t, `select count(*) from eval_readings`), r.count(t, `select count(*) from eval_versions`)
	}
	for index, test := range []struct{ href, code string }{
		{"javascript:alert(1)", CodeLinkHrefNotHTTP},
		{"javascript://ci.example/%0Aalert(1)", CodeLinkHrefNotHTTP},
		{"data:text/html;base64,PHNjcmlwdD5hbGVydCgxKTwvc2NyaXB0Pg==", CodeLinkHrefNotHTTP},
		{"mailto:alice@example.com", CodeLinkHrefNotHTTP},
		{"urn:isbn:0451450523", CodeLinkHrefNotHTTP},
		{"ftp://files.example/report.csv", CodeLinkHrefNotHTTP},
		{"/runs/1", CodeLinkHrefNotAbsolute},
		{"//ci.example/runs/1", CodeLinkHrefNotAbsolute},
		{"https:///runs/1", CodeLinkHrefNotAbsolute},
	} {
		readings, versions := stored()
		_, err := r.registry.WriteReadings(ctx, Batch{Project: r.project, Slug: "accuracy", Caller: alice, BuiltBy: testBuild, Rows: []json.RawMessage{
			good(t), row(t, map[string]any{"series": "score", "row_kind": "run", "value": 1, "measured_at": at(3, 10, 0),
				"links": []any{map[string]any{"rel": "via", "href": test.href}}}),
		}})
		var refused *Error
		if !errors.As(err, &refused) || refused.Code != test.code || len(refused.Rows) != 1 ||
			refused.Rows[0] != (RowError{Index: 1, Code: test.code, Field: "links[0].href", Message: refused.Rows[0].Message}) {
			t.Errorf("%d: a reading linking %q was answered %v (%+v), want %s naming row 1's links[0].href", index, test.href, err, refused, test.code)
		}
		links := []Link{{Rel: "via", Href: test.href}}
		for _, write := range []struct {
			field  string
			change Registration
		}{
			{"links[0].href", Registration{Links: Set(links)}},
			{"series[0].links[0].href", Registration{Series: []SeriesChange{{Series: "score", Links: Set(links)}}}},
		} {
			change := write.change
			change.Project, change.Slug, change.Caller = r.project, "accuracy", alice
			_, err := r.registry.Register(ctx, change)
			if !errors.As(err, &refused) || refused.Code != test.code || refused.Field != write.field {
				t.Errorf("%d: a register write linking %q in %s was answered %v (%+v), want %s naming %s", index, test.href, write.field, err, refused, test.code, write.field)
			}
		}
		if afterReadings, afterVersions := stored(); afterReadings != readings || afterVersions != versions {
			t.Errorf("%d: the refused writes linking %q moved the readings from %d to %d and the versions from %d to %d",
				index, test.href, readings, afterReadings, versions, afterVersions)
		}
	}
	written := r.write(t, "accuracy", alice, row(t, map[string]any{"series": "score", "row_kind": "run", "value": 1, "measured_at": at(3, 10, 0),
		"links": []any{map[string]any{"rel": "via", "href": "HTTPS://CI.EXAMPLE/runs/1"}}}))
	if links := written.Readings[0].Links; len(links) != 1 || links[0].Href != "HTTPS://CI.EXAMPLE/runs/1" {
		t.Errorf("a reading linking an https URL in capitals stored the links %+v, want it as written", links)
	}
}

// TestAMinNIsTakenOnlyOnTheSeriesAReadRanksBy: min_n is the fewest timed results a job needs
// before it is ranked among pr-ci's slowest jobs (R5), and no other read ranks a series by it. A
// register write of a min_n on any other series, of a computed eval or of a logged one, is refused
// EVAL_FIELD_INVALID naming that series' min_n, and stores nothing; the one of pr-ci's job series
// is stored and read back.
func TestAMinNIsTakenOnlyOnTheSeriesAReadRanksBy(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.registry.Ensure(ctx, r.project); err != nil {
		t.Fatalf("seed %s: %v", r.project, err)
	}
	if _, err := r.registry.Register(ctx, Registration{Project: r.project, Slug: "review-time", Caller: alice, Name: Set("Review time"),
		Series: []SeriesChange{{Series: "minutes"}}}); err != nil {
		t.Fatalf("register review-time: %v", err)
	}
	minN := 4
	for _, test := range []struct {
		slug   string
		series []SeriesChange
		field  string
	}{
		{SlugDeployFrequency, []SeriesChange{{Series: measures.SeriesDeploys, MinN: Set(&minN)}}, "series[0].min_n"},
		{SlugMergeToProduction, []SeriesChange{{Series: measures.SeriesMinutes, MinN: Set[*int](nil)}}, "series[0].min_n"},
		{SlugPRCI, []SeriesChange{{Series: SeriesJobs, MinN: Set(&minN)}, {Series: measures.SeriesMinutes, MinN: Set(&minN)}}, "series[1].min_n"},
		{"review-time", []SeriesChange{{Series: "minutes", MinN: Set(&minN)}}, "series[0].min_n"},
		{"review-time", []SeriesChange{{Series: "minutes", MinN: Set[*int](nil)}}, "series[0].min_n"},
	} {
		evalID := EvalID(r.project, test.slug)
		before := r.count(t, `select count(*) from eval_series where eval_id = $1`, evalID)
		_, err := r.registry.Register(ctx, Registration{Project: r.project, Slug: test.slug, Caller: alice, Series: test.series})
		var refused *Error
		if !errors.As(err, &refused) || refused.Code != CodeFieldInvalid || refused.Field != test.field {
			t.Errorf("a min_n on %s's %s was answered %v (%+v), want %s naming %s", test.slug, test.field, err, refused, CodeFieldInvalid, test.field)
			continue
		}
		if after := r.count(t, `select count(*) from eval_series where eval_id = $1`, evalID); after != before {
			t.Errorf("the refused min_n on %s moved its series versions from %d to %d", test.slug, before, after)
		}
		t.Logf("refused %s on %s: %s", refused.Field, test.slug, refused.Message)
	}
	ranked, err := r.registry.Register(ctx, Registration{Project: r.project, Slug: SlugPRCI, Caller: alice,
		Series: []SeriesChange{{Series: SeriesJobs, MinN: Set(&minN)}}})
	if err != nil {
		t.Fatalf("a min_n on pr-ci's job series: %v", err)
	}
	_, stored := r.currentOf(t, SlugPRCI)
	jobs := stored[SeriesJobs]
	if !ranked.Wrote || jobs.MinN == nil || *jobs.MinN != minN {
		t.Errorf("a min_n of %d on pr-ci's job series wrote %t and left min_n %s, want it stored", minN, ranked.Wrote, showMinN(jobs.MinN))
	}
}

// TestARegisterWriteMakesNoEvalComputed: a computed eval is the catalogue's, which the seed
// writes; a register write that names a computed source, the catalogue's own or any other, of an
// eval a reading registered or of one it registers, is refused EVAL_FIELD_INVALID naming source,
// and stores nothing, so no logged eval is made computed and left reading "no data" for good. A
// write of source logged is taken.
func TestARegisterWriteMakesNoEvalComputed(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := t.Context()
	r.write(t, "build-minutes", alice, row(t, map[string]any{"series": "minutes", "row_kind": "run", "value": 4, "measured_at": at(4, 9, 0)}))
	for _, test := range []struct{ slug, source string }{
		{"build-minutes", SourceFoldDeployFrequency},
		{"build-minutes", "computed:evals.Invented"},
		{"new-computed", SourceFoldTiming},
	} {
		evalID := EvalID(r.project, test.slug)
		before := r.count(t, `select count(*) from eval_versions where eval_id = $1`, evalID)
		_, err := r.registry.Register(ctx, Registration{Project: r.project, Slug: test.slug, Caller: alice, Source: Set(test.source)})
		var refused *Error
		if !errors.As(err, &refused) || refused.Code != CodeFieldInvalid || refused.Field != "source" {
			t.Errorf("source %s on %s was answered %v (%+v), want %s naming source", test.source, test.slug, err, refused, CodeFieldInvalid)
			continue
		}
		if after := r.count(t, `select count(*) from eval_versions where eval_id = $1`, evalID); after != before {
			t.Errorf("the refused source on %s moved its versions from %d to %d", test.slug, before, after)
		}
		t.Logf("refused source %s on %s: %s", test.source, test.slug, refused.Message)
	}
	if _, err := r.registry.Register(ctx, Registration{Project: r.project, Slug: "build-minutes", Caller: alice, Source: Set(SourceLogged)}); err != nil {
		t.Errorf("source logged on a logged eval: %v", err)
	}
	if definition, _ := r.currentOf(t, "build-minutes"); definition.Computed() {
		t.Errorf("build-minutes reads source %s, want it logged", definition.Source)
	}
}

// TestAListingChangeOfALoggedSeriesMovesItsStoredDayRows: a logged series registered unlisted keeps
// its readings' day rows unlisted, and a register write that lists it lists every day row it
// holds, the project's and a repository's, in its own transaction, so a window that spans the
// change folds every day of it, not only those written after; unlisting it again unlists them all.
func TestAListingChangeOfALoggedSeriesMovesItsStoredDayRows(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := t.Context()
	slug := "queue-depth"
	evalID := EvalID(r.project, slug)
	list := func(listed bool) {
		t.Helper()
		if _, err := r.registry.Register(ctx, Registration{Project: r.project, Slug: slug, Caller: alice, Name: Set("Queue depth"),
			Series: []SeriesChange{{Series: "depth", Listed: Set(listed)}}}); err != nil {
			t.Fatalf("list depth %t: %v", listed, err)
		}
	}
	reading := func(key string, day int) json.RawMessage {
		return row(t, map[string]any{"series": "depth", "row_kind": "queue", "row_key": key, "value": float64(day), "measured_at": at(day, 9, 0),
			"attributes": map[string]any{"repo": "acme/web"}})
	}
	list(false)
	r.write(t, slug, alice, reading("a", 4), reading("b", 5))
	if rows, listed := r.count(t, `select count(*) from eval_days where eval_id = $1`, evalID),
		r.count(t, `select count(*) from eval_days where eval_id = $1 and listed`, evalID); rows < 4 || listed != 0 {
		t.Fatalf("an unlisted series' readings left %d day rows with %d listed, want at least 4 (the 4th and 5th, project and repository) and none listed", rows, listed)
	}
	list(true)
	r.write(t, slug, alice, reading("c", 6))
	window := Range{From: at(4, 0, 0), To: at(7, 0, 0)}
	for _, repos := range [][]string{nil, {"acme/web"}} {
		days, err := DayWindowIn(ctx, r.database.Pool, []string{r.project}, r.entries(t, evalID), "", repos, window, nil)
		if err != nil {
			t.Fatalf("read the window of %v: %v", repos, err)
		}
		t.Logf("the window of %v reads %v", repos, dayLabels(days))
		if len(days) != 3 {
			t.Errorf("the window of %v, which spans the listing, reads %v, want the rows of the 4th, 5th and 6th", repos, dayLabels(days))
		}
	}
	list(false)
	if listed := r.count(t, `select count(*) from eval_days where eval_id = $1 and listed`, evalID); listed != 0 {
		t.Errorf("%d day rows of depth are listed after it was unlisted, want none", listed)
	}
}

// TestAListedSeriesIsReadAtOnceAndFoldedAgainInBatches: over a logged eval's history built whole,
// EVAL's review-latency (seedLoggedQuantile: readings of minutes on the three days before today, of
// the project and of acme/web), whose series depth, registered unlisted, holds readings ten to
// eight days before today, of the project and of acme/web too, a register write lists depth. The
// write folds the first paint of each cut it marks, naming the eval (markMovedKey), into a staging
// in its own transaction, under choice C's form 3, and merges the staging into the stored figures
// once it has committed (Store.Register). Right after it, before any pass of the refresher, every
// read of a first paint of either cut states the eval from the stored figures, the fold of the day
// rows that stand, and the eval list's read of each cut over the week from depth's first day,
// which no row of minutes reaches and no first paint reads, states depth's values from the day rows
// (builtCut.serves), its cut marked stale naming the eval. One pass, in batches of two end days,
// then folds the eval's stored figures again under its new fold key: each of its transactions wrote
// the stored ranges of a first paint alone or of two end days at most, no mark is left, every one of
// those reads states the same values from the stored figures, and the stored figures are the fold
// of the rows that stand. Red where the register write marks no cut (k2's control, markMovedKey
// left out of Store.Register): the week reads as holding no data of depth from stored figures that
// fold none of it until the pass, whose read of the change the listing logs (relistDays) then folds
// every day of the eval in one transaction; and where that read folds the days the refold of a mark
// folds again (leaveToRefolds): it folds them in one transaction too.
func TestAListedSeriesIsReadAtOnceAndFoldedAgainInBatches(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx := t.Context()
	r.seedLoggedQuantile(t)
	const slug = "review-latency"
	evalID := EvalID(r.project, slug)
	list := func(listed bool) {
		t.Helper()
		if _, err := r.registry.Register(ctx, Registration{Project: r.project, Slug: slug, Caller: alice, BuiltBy: r.build,
			Series: []SeriesChange{{Series: "depth", Listed: Set(listed)}}}); err != nil {
			t.Fatalf("list depth %t: %v", listed, err)
		}
	}
	list(false)
	var rows []json.RawMessage
	for index, value := range []float64{4, 9, 6, 2, 7, 5} {
		fields := map[string]any{"series": "depth", "row_kind": "queue", "row_key": fmt.Sprint(index), "value": value,
			"measured_at": refresherToday.AddDate(0, 0, -10+index%3).Add(time.Duration(index+1) * time.Hour)}
		if index%2 == 0 {
			fields["attributes"] = map[string]any{"repo": "acme/web"}
		}
		rows = append(rows, row(t, fields))
	}
	if _, err := r.registry.WriteReadings(ctx, Batch{Project: r.project, Slug: slug, Rows: rows, Caller: alice, BuiltBy: r.build}); err != nil {
		t.Fatalf("log depth's readings: %v", err)
	}
	r.settle(t)
	through := r.figuresFolded(t)[r.project]
	week := paintRead{name: "the week from depth's first day", window: rangeOf(7, refresherToday.AddDate(0, 0, -3))}
	reads := append(firstPaintReads(through), week)
	ranges := make([]Range, 0, 2*len(reads))
	for _, read := range reads {
		ranges = append(ranges, read.window)
		if read.compare != nil {
			ranges = append(ranges, *read.compare)
		}
	}
	// answers is each read's statement of the eval, by cut and read, and checks each is the fold of
	// its day rows, stated from the stored figures where stored answers true of the read, and that
	// the week states depth's values.
	answers := func(what string, stored func(paintRead) bool) map[string]string {
		t.Helper()
		answered := map[string]string{}
		for _, repos := range [][]string{nil, {"acme/web"}} {
			state := r.readListState(t, r.project, repos, ranges...)
			for _, read := range reads {
				stated, folded, fromFigures := state.values(t, read.window, read.compare)
				if stated[evalID] != folded[evalID] {
					t.Errorf("%s: the read of %v over %s states %s's values in %d bytes that differ from the fold of its day rows' %d at byte %d",
						what, repos, read.name, evalID, len(stated[evalID]), len(folded[evalID]), firstDiffering(stated[evalID], folded[evalID]))
				}
				if want := stored(read); fromFigures[evalID] != want {
					t.Errorf("%s: the read of %v over %s states %s from the stored figures %t, want %t", what, repos, read.name, evalID, fromFigures[evalID], want)
				}
				answered[fmt.Sprintf("%v %s", repos, read.name)] = stated[evalID]
			}
			var values []SeriesValues
			if err := json.Unmarshal([]byte(answered[fmt.Sprintf("%v %s", repos, week.name)]), &values); err != nil {
				t.Fatalf("%s: decode the values of %s over the week: %v", what, evalID, err)
			}
			if !slices.ContainsFunc(values, func(one SeriesValues) bool {
				return one.Series.Series == "depth" && slices.ContainsFunc(slices.Collect(maps.Values(one.Window)), func(value *float64) bool { return value != nil })
			}) {
				t.Errorf("%s: the read of %v over %s states %s with no value of depth: %s", what, repos, week.name, evalID, answered[fmt.Sprintf("%v %s", repos, week.name)])
			}
		}
		return answered
	}
	before := r.storedFigures(t)
	list(true)
	// Right after the write, a first paint is read from the stored figures, the week, no first
	// paint, from its day rows.
	listed := answers("right after the register write that lists depth", func(read paintRead) bool { return read.name != week.name })
	r.batch = 2
	r.pass(t)
	paint := firstPaintOf(through)
	for xmin, byCut := range endsWritten(t, before, r.storedFigures(t)) {
		for cut, days := range byCut {
			painted := true
			for day := range days {
				painted = painted && paint.holds(day)
			}
			if !painted && len(days) > r.batch {
				t.Errorf("the pass after the listing wrote, in transaction %s, the stored ranges of %s's cut %q ending on %d end days (%s), neither its first paint's nor a batch's %d at most",
					xmin, cut.project, cut.repo, len(days), endDaysText(days), r.batch)
			}
		}
	}
	if marks := r.staleMarks(t); len(marks) != 0 {
		t.Errorf("the pass after the listing left the cuts %v marked, want its refold done", marks)
	}
	folded := answers("after the pass", func(paintRead) bool { return true })
	for _, read := range slices.Sorted(maps.Keys(listed)) {
		if folded[read] != listed[read] {
			t.Errorf("the read of %s states %s in %d bytes after the pass that differ at byte %d from the %d it stated before", read, evalID, len(folded[read]), firstDiffering(folded[read], listed[read]), len(listed[read]))
		}
	}
	expectTruth(t, "after the pass after the listing", r.storedFigures(t), r.truthFigures(t))
}

// registerMergeFailed is the message of the line a register write logs where the merge of its
// staged first paints fails after its commit (Store.Register).
const registerMergeFailed = "dispatch: a register write committed, and the merge of the first paints it staged failed; the refresher's next pass merges them"

// TestARegisterWriteWhoseMergeFailsAfterItsCommitAnswersWhatItWrote: over the logged history
// (seedLoggedQuantile), built whole, a second session holds eval_range_figures and
// eval_day_figures in share mode, which blocks every write of a stored figure and no read, and a
// register write folds review-latency by its largest value, which moves its fold key: its
// transaction stages the first paint of each cut it marks and writes no stored figure, so it
// commits, and the merge of its staging after the commit (mergeStagedPaint) waits for the hold
// (pg_blocking_pids), whereupon the write's context is cancelled, so the merge fails. The write
// answers what it wrote and no error, since it committed; it logs one ERROR line naming the eval
// and the staging; and every mark it wrote still points at that staging (painted), which a read
// lays over the stored figures. Once the hold is let go, the refresher's passes merge the staging
// before their pages (mergeStagedPaints) and refold the cuts, and leave no mark and the stored
// figures the fold of the rows that stand. Not parallel: it reads the default logger's records.
// Red where the write answers the error of the merge after its commit.
func TestARegisterWriteWhoseMergeFailsAfterItsCommitAnswersWhatItWrote(t *testing.T) {
	r := newRefresherRig(t)
	pool := r.database.Pool
	r.seedLoggedQuantile(t)
	r.settle(t)
	evalID := EvalID(r.project, "review-latency")
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	holder, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the hold of the stored figures: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), `lock table eval_range_figures, eval_day_figures in share mode`); err != nil {
		t.Fatalf("hold the stored figures: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	type answer struct {
		registered Registered
		err        error
	}
	answered := make(chan answer, 1)
	go func() {
		registered, err := r.registry.Register(ctx, Registration{Project: r.project, Slug: "review-latency", Caller: alice, BuiltBy: r.build,
			Series: []SeriesChange{{Series: "minutes", SeriesComputationChange: SeriesComputationChange{Agg: Set(AggMax)}}}})
		answered <- answer{registered, err}
	}()
	waiter := testwait.Until(t, "the merge after the register write's commit to wait for the hold", func() (uint32, bool) {
		select {
		case got := <-answered:
			t.Fatalf("the register write answered %+v (%v) with no write of a stored figure waiting for the hold, and the check needs the merge after its commit held",
				got.registered, got.err)
		default:
		}
		var waiter uint32
		if err := holder.QueryRow(t.Context(), `
			select coalesce((select pid from pg_locks where not granted and pg_backend_pid() = any(pg_blocking_pids(pid)) limit 1), 0)
		`).Scan(&waiter); err != nil {
			t.Fatalf("read the waits for the hold: %v", err)
		}
		return waiter, waiter != 0
	})
	cancel()
	got := testwait.Receive(t, "the register write's answer", answered)
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("let go of the stored figures: %v", err)
	}
	if got.err != nil || !got.registered.Wrote {
		t.Fatalf("the register write whose merge after its commit was cancelled while backend %d waited answered %+v (%v), want what it wrote and no error: it committed",
			waiter, got.registered, got.err)
	}
	var marks, painted, stagings int
	var staging int64
	if err := pool.QueryRow(t.Context(), `
		select count(*), count(painted), count(distinct painted), coalesce(min(painted), 0) from eval_figure_cuts_stale where project_key = $1
	`, r.project).Scan(&marks, &painted, &stagings, &staging); err != nil {
		t.Fatalf("read the marks the register write left: %v", err)
	}
	if marks == 0 || painted != marks || stagings != 1 {
		t.Fatalf("the register write left %d marks of %s, %d of them pointing at %d stagings, and the check needs every mark it wrote to point at its one staging",
			marks, r.project, painted, stagings)
	}
	var lines []slog.Record
	for _, record := range recorder.Records() {
		if record.Message == registerMergeFailed {
			lines = append(lines, record)
		}
	}
	if len(lines) != 1 || lines[0].Level != slog.LevelError {
		t.Fatalf("the register write's merge failed and it logged %d lines %q, want one at ERROR", len(lines), registerMergeFailed)
	}
	attrs := map[string]slog.Value{}
	lines[0].Attrs(func(attr slog.Attr) bool {
		attrs[attr.Key] = attr.Value
		return true
	})
	if logged, ok := attrs["staging"]; !ok || logged.Kind() != slog.KindInt64 || logged.Int64() != staging {
		t.Errorf("the line of the failed merge names the staging %v, want %d", logged, staging)
	}
	if logged, ok := attrs["eval"]; !ok || logged.String() != evalID {
		t.Errorf("the line of the failed merge names the eval %v, want %s", logged, evalID)
	}
	if _, ok := attrs["error"]; !ok {
		t.Errorf("the line of the failed merge holds no error")
	}
	r.settle(t)
	if left := r.staleMarks(t); len(left) != 0 {
		t.Errorf("the passes after the failed merge left the cuts %v marked, want the staging merged and the cuts refolded", left)
	}
	expectTruth(t, "once the refresher settled after the failed merge", r.storedFigures(t), r.truthFigures(t))
	t.Logf("backend %d waited for the hold; the write answered version %d; the staging %d of %d marks stood for the next pass", waiter, got.registered.Definition.Version, staging, marks)
}

// TestEveryFieldAPersonSetsIsRecordedAsSetByOne: the seed fills a field of the catalogue only
// where no version records a person setting it, so a field a person may set that the write does
// not record would be a write the next seed could undo, which is the defect this record closes
// (R5). Every field of a register write that is a person's to set, each Field of Registration
// and of SeriesChange outside the computation, is named by personFields, and setting it alone
// records its own body name alone. A field added to either, missed or misnamed fails here.
func TestEveryFieldAPersonSetsIsRecordedAsSetByOne(t *testing.T) {
	t.Parallel()
	for _, change := range []struct {
		what     string
		value    reflect.Value
		recorded func(value reflect.Value) []string
	}{
		{"a register write", reflect.New(reflect.TypeFor[Registration]()).Elem(),
			func(value reflect.Value) []string { return value.Interface().(Registration).personFields() }},
		{"a series of one", reflect.New(reflect.TypeFor[SeriesChange]()).Elem(),
			func(value reflect.Value) []string { return value.Interface().(SeriesChange).personFields() }},
	} {
		counted := 0
		for index := range change.value.NumField() {
			field := change.value.Type().Field(index)
			// Every field a person sets is a Field[T]; the computation's are in the embedded
			// change of their own (ComputationChange, SeriesComputationChange), which the
			// catalogue states on a computed eval and no seed reads a record of.
			if field.Anonymous || field.Type.Kind() != reflect.Struct {
				continue
			}
			if _, isField := field.Type.FieldByName("Set"); !isField {
				continue
			}
			one := reflect.New(change.value.Type()).Elem()
			one.Field(index).FieldByName("Set").SetBool(true)
			want := snakeCase(field.Name)
			recorded := change.recorded(one)
			if !slices.Equal(recorded, []string{want}) {
				t.Errorf("%s setting %s alone records %v as set by a person, want [%q]", change.what, field.Name, recorded, want)
				continue
			}
			counted++
			t.Logf("%s setting %s alone records %q", change.what, field.Name, recorded[0])
		}
		if recorded := change.recorded(change.value); len(recorded) != 0 {
			t.Errorf("%s that sets nothing records %v as set by a person, want none", change.what, recorded)
		}
		if counted == 0 {
			t.Errorf("%s holds no field a person sets, so the comparison compares nothing", change.what)
		}
	}
}

// snakeCase turns a Go field name of words (TargetJudges, MinN) into the body's snake_case name
// (target_judges, min_n).
func snakeCase(name string) string {
	var out strings.Builder
	for index, r := range name {
		if index > 0 && r >= 'A' && r <= 'Z' {
			out.WriteByte('_')
		}
		if r >= 'A' && r <= 'Z' {
			r += 'a' - 'A'
		}
		out.WriteRune(r)
	}
	return out.String()
}

// TestAVersionPastItsBoundIsRefusedNamingItsLargestField: a version of an eval's definition, or of
// one of its series, takes at most MaxVersionBytes as JSON, judged once the fields a write leaves
// out are copied forward, and a write that would store a larger one is refused
// EVAL_VERSION_TOO_LARGE naming the version's largest field, its message within errorTextBytes,
// and stores nothing:
//   - a register write whose question alone passes the bound, naming question;
//   - two register writes each within it, a question and then a decision of about half the bound
//     each: the first is stored, and the second, whose version would hold both, is refused naming
//     decision, its largest field;
//   - a register write whose second series carries a unit, or links, past the bound, naming
//     series[1].unit or series[1].links, and storing neither series;
//   - a readings write whose second row would register its series under a unit past the bound,
//     refused at that row naming unit; the same rows with a short unit are stored;
//   - a first reading of a slug no eval holds by a session whose actor, which the eval's first
//     version records as its writer, passes the bound, naming actor.
func TestAVersionPastItsBoundIsRefusedNamingItsLargestField(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := t.Context()
	const slug = "wordy"
	text := func(bytes int) string { return strings.Repeat("w", bytes) }
	stored := func() [3]int {
		pattern := r.project + "/" + slug + "%"
		return [3]int{
			r.count(t, `select count(*) from eval_versions where eval_id like $1`, pattern),
			r.count(t, `select count(*) from eval_series where eval_id like $1`, pattern),
			r.count(t, `select count(*) from eval_readings where eval_id like $1`, pattern),
		}
	}
	// check fails unless err refuses the write CodeVersionTooLarge naming field, at the row of
	// index where it is a readings write's row (-1 for a refusal of the whole write).
	check := func(what string, err error, field string, index int) {
		t.Helper()
		var refusal *Error
		if !errors.As(err, &refusal) || refusal.Code != CodeVersionTooLarge {
			t.Errorf("%s was answered %v, want %s", what, err, CodeVersionTooLarge)
			return
		}
		named, message := refusal.Field, refusal.Message
		if index >= 0 {
			if len(refusal.Rows) != 1 || refusal.Rows[0].Index != index || refusal.Rows[0].Code != CodeVersionTooLarge {
				t.Errorf("%s was refused for the rows %+v, want row %d alone, %s", what, refusal.Rows, index, CodeVersionTooLarge)
				return
			}
			named, message = refusal.Rows[0].Field, refusal.Rows[0].Message
		}
		if named != field || len(message) > errorTextBytes || !strings.Contains(message, fmt.Sprint(MaxVersionBytes)) {
			t.Errorf("%s was refused naming %q: %s; want %s named, and the bound, within %d bytes", what, named, message, field, errorTextBytes)
		}
		t.Logf("%s: %s %s: %s", what, CodeVersionTooLarge, named, message)
	}
	register := func(change Registration) error {
		change.Project, change.Slug, change.Caller = r.project, slug, alice
		_, err := r.registry.Register(ctx, change)
		return err
	}

	none := stored()
	check("a question of the bound's bytes", register(Registration{ComputationChange: ComputationChange{Question: Set(text(MaxVersionBytes))}}), "question", -1)
	if after := stored(); after != none {
		t.Errorf("the refused register write left %v versions, series and readings, want %v", after, none)
	}
	if err := register(Registration{ComputationChange: ComputationChange{Question: Set(text(MaxVersionBytes / 2))}}); err != nil {
		t.Fatalf("a question of half the bound: %v", err)
	}
	held := stored()
	check("a decision of half the bound beside the question copied forward",
		register(Registration{ComputationChange: ComputationChange{Decision: Set(text(MaxVersionBytes/2 + 100))}}), "decision", -1)
	links := make([]Link, 400)
	for index := range links {
		links[index] = Link{Rel: "via", Href: fmt.Sprintf("https://ci.example/runs/%d", index), Label: fmt.Sprintf("run %d", index)}
	}
	for _, write := range []struct {
		field  string
		series SeriesChange
	}{
		{"series[1].unit", SeriesChange{Series: "minutes", SeriesComputationChange: SeriesComputationChange{Unit: Set(text(MaxVersionBytes))}}},
		{"series[1].links", SeriesChange{Series: "minutes", SeriesComputationChange: SeriesComputationChange{Links: Set(links)}}},
	} {
		check("a series whose "+write.field+" passes the bound", register(Registration{Series: []SeriesChange{{Series: "count"}, write.series}}), write.field, -1)
	}
	rows := func(unit string) []json.RawMessage {
		return []json.RawMessage{
			row(t, map[string]any{"series": "count", "row_kind": "run", "value": 1, "measured_at": at(3, 9, 0)}),
			row(t, map[string]any{"series": "minutes", "row_kind": "run", "value": 1, "unit": unit, "measured_at": at(3, 10, 0)}),
		}
	}
	_, err := r.registry.WriteReadings(ctx, Batch{Project: r.project, Slug: slug, Caller: alice, BuiltBy: testBuild, Rows: rows(text(MaxVersionBytes))})
	check("a reading registering its series under a unit of the bound's bytes", err, "unit", 1)
	writer := model.Actor{Kind: "session", ID: "session-wordy", Origin: &model.ActorOrigin{Cwd: "/" + text(MaxVersionBytes)}}
	_, err = r.registry.WriteReadings(ctx, Batch{Project: r.project, Slug: slug + "-writer", Caller: writer, BuiltBy: testBuild, Rows: []json.RawMessage{good(t)}})
	check("a first reading by a session whose actor passes the bound", err, "actor", -1)
	if after := stored(); after != held {
		t.Errorf("the refused writes left %v versions, series and readings, want %v", after, held)
	}
	if written := r.write(t, slug, alice, rows("minutes")...); len(written.Readings) != 2 {
		t.Errorf("the rows with a short unit stored %d readings, want 2", len(written.Readings))
	}
	if _, series := r.currentOf(t, slug); len(series) != 2 {
		t.Errorf("the rows with a short unit registered %d series, want 2", len(series))
	}
}

// TestARegisterWriteNamingASeriesTwiceIsRefused: a register write naming one series twice is
// refused EVAL_SERIES_INVALID naming the second entry's series field, and stores nothing: no
// version of the eval and no version of any series. Before, each entry stored a version, relisted
// the series' day rows and logged a change row in the one transaction that held the eval's lock.
func TestARegisterWriteNamingASeriesTwiceIsRefused(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := t.Context()
	const slug = "repeated-series"
	evalID := EvalID(r.project, slug)
	if _, err := r.registry.Register(ctx, Registration{Project: r.project, Slug: slug, Caller: alice,
		Series: []SeriesChange{{Series: "minutes", Unit: Set("minutes")}}}); err != nil {
		t.Fatalf("register %s: %v", slug, err)
	}
	stored := func() [2]int {
		return [2]int{
			r.count(t, `select count(*) from eval_versions where eval_id = $1`, evalID),
			r.count(t, `select count(*) from eval_series where eval_id = $1`, evalID),
		}
	}
	before := stored()
	_, err := r.registry.Register(ctx, Registration{Project: r.project, Slug: slug, Caller: alice, Series: []SeriesChange{
		{Series: "minutes", Listed: Set(false)},
		{Series: "other", Unit: Set("count")},
		{Series: "minutes", Listed: Set(true)},
	}})
	var refused *Error
	if !errors.As(err, &refused) || refused.Code != CodeSeriesInvalid || refused.Field != "series[2].series" {
		t.Fatalf("naming minutes twice was answered %v (%+v), want %s naming series[2].series", err, refused, CodeSeriesInvalid)
	}
	if after := stored(); after != before {
		t.Errorf("the refused write moved %s from %v versions and series to %v", evalID, before, after)
	}
	t.Logf("refused %s on %s: %s", refused.Code, refused.Field, refused.Message)
}

// TestADocBlockThatNamesNoBlockIsRefused: a register write setting doc_block to an empty string or
// an id no block of the project's evals-md holds is refused EVAL_FIELD_INVALID naming doc_block,
// and stores nothing: on a project with no evals-md yet, on a logged eval, and on a seeded
// computed eval. Setting doc_block to a block evals-md holds is stored, and the next seed keeps
// it rather than writing a new section (R5). Before, a missing doc_block was accepted and the
// next seed replaced it.
func TestADocBlockThatNamesNoBlockIsRefused(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := t.Context()
	check := func(what, slug, block string) {
		t.Helper()
		evalID := EvalID(r.project, slug)
		before := r.count(t, `select count(*) from eval_versions where eval_id = $1`, evalID)
		_, err := r.registry.Register(ctx, Registration{Project: r.project, Slug: slug, Caller: alice, DocBlock: Set(block)})
		var refused *Error
		if !errors.As(err, &refused) || refused.Code != CodeFieldInvalid || refused.Field != "doc_block" {
			t.Fatalf("%s was answered %v (%+v), want %s naming doc_block", what, err, refused, CodeFieldInvalid)
		}
		if after := r.count(t, `select count(*) from eval_versions where eval_id = $1`, evalID); after != before {
			t.Errorf("%s moved %s from %d versions to %d", what, evalID, before, after)
		}
		t.Logf("%s: refused %s on %s: %s", what, refused.Code, refused.Field, refused.Message)
	}
	check("a doc_block on a project with no evals-md", "no-doc", "missing-block")
	if _, err := r.registry.Ensure(ctx, r.project); err != nil {
		t.Fatalf("seed %s: %v", r.project, err)
	}
	check("an empty doc_block on a seeded eval", SlugDeployFrequency, "")
	check("a missing doc_block on a seeded eval", SlugDeployFrequency, "no-such-block")
	check("a missing doc_block on a new logged eval", "logged-eval", "no-such-block")
	other, _ := r.currentOf(t, SlugPRCI)
	stored, err := r.registry.Register(ctx, Registration{Project: r.project, Slug: SlugDeployFrequency, Caller: alice, DocBlock: Set(other.DocBlock)})
	if err != nil {
		t.Fatalf("set doc_block to a block evals-md holds: %v", err)
	}
	if !stored.Wrote || stored.Definition.DocBlock != other.DocBlock {
		t.Fatalf("setting doc_block to %s left %+v", other.DocBlock, stored.Definition)
	}
	seeded, err := r.registry.Ensure(ctx, r.project)
	if err != nil {
		t.Fatalf("seed %s after doc_block: %v", r.project, err)
	}
	after, _ := r.currentOf(t, SlugDeployFrequency)
	if seeded.Versions != 0 || after.DocBlock != other.DocBlock {
		t.Errorf("the next seed wrote %+v and left doc_block %q, want nothing written and %q kept", seeded, after.DocBlock, other.DocBlock)
	}
}

func versionNumbers(versions []Definition) []int {
	numbers := make([]int, len(versions))
	for index, version := range versions {
		numbers[index] = version.Version
	}
	return numbers
}

// versionsOf is every version of evalID, newest first: one page of EvalVersionsIn, in a snapshot of
// its own, that holds them all, failing the test where the eval holds more than the page or none.
func (r rig) versionsOf(t *testing.T, evalID string) []Definition {
	t.Helper()
	tx, err := r.registry.BeginSnapshot(t.Context())
	if err != nil {
		t.Fatalf("begin the read of the versions of %s: %v", evalID, err)
	}
	defer tx.Rollback(t.Context())
	_, versions, found, err := EvalVersionsIn(t.Context(), tx, evalID, 200, 0)
	if err != nil || !found || versions.Total != len(versions.Items) {
		t.Fatalf("read the versions of %s: found %t, %d of %d, %v", evalID, found, len(versions.Items), versions.Total, err)
	}
	return versions.Items
}
