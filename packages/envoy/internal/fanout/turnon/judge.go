package turnon

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Passed reports whether every check of the report passed.
func (r Report) Passed() bool {
	for _, c := range r.Checks {
		if c.Result != Pass {
			return false
		}
	}
	return true
}

type judge struct {
	r      Reading
	checks []Check
}

func (j *judge) check(name string, problems []string) {
	if len(problems) == 0 {
		j.checks = append(j.checks, Check{Name: name, Result: Pass})
		return
	}
	j.checks = append(j.checks, Check{Name: name, Result: Fail, Detail: strings.Join(problems, "; ")})
}

// Judge is the report r's reads give: each committed input refused, each check the stack fails,
// and every other check passed. A check whose input was refused is left out, since the refusal
// fails the read; the owner checks run only for the owners whose state is on, and the first turn-on's
// checks only where the marks-on object reads absent.
func Judge(r Reading) Report {
	j := &judge{r: r}
	for _, refusal := range r.Inputs.Refused {
		j.check(refusal.Name, []string{refusal.Detail})
	}
	j.storeSettings(native.MarksBucket, r.Marks, topology.SessionMarksFixedSettings())
	j.storeSettings(native.EndsBucket, r.Ends, topology.SessionEndsFixedSettings())
	partitions, partitionsErr := partitionsOf(r.FanoutEnv, r.FanoutEnvErr)
	if !r.Inputs.refused(InputPopulation) && !r.Inputs.refused(InputOwnerServes) {
		live, starts, owners := r.Inputs.Population.Live, r.Inputs.Population.StartsPerMinute, uint64(len(r.Inputs.Owners))
		j.storeRoom(native.MarksBucket, r.Marks, topology.SessionMarksNeedBytes(live, starts), nil)
		j.storeRoom(native.EndsBucket, r.Ends, topology.SessionEndsNeedBytes(live, starts, owners), nil)
		j.storeRoom(native.FanoutBucket, r.Fanout, topology.FanoutMarkTermsBytes(live, starts, owners, partitions), partitionsErr)
	}
	j.endReaders(partitions, partitionsErr)
	j.capture()
	if !r.Inputs.refused(InputHubRelease) {
		targets := j.fanoutTargets()
		j.fanoutSeries(targets, partitions, partitionsErr)
	}
	j.policies()
	if !r.Inputs.refused(InputHostUsers) {
		var problems []string
		for _, user := range r.Inputs.HostUsers {
			problems = append(problems, "the broker stack renders the host user "+strconv.Quote(user))
		}
		j.check(InputHostUsers, problems)
	}
	if !r.Inputs.refused(InputOwnerServesLabel) {
		j.owners()
	}
	j.fanoutDeployment()
	if !r.Inputs.refused(InputHubRelease) {
		j.roles()
		j.listeners()
	}
	j.object()
	if r.Object == ObjectAbsent {
		j.firstTurnOn()
	}
	return Report{
		AppliedCommit: r.Inputs.AppliedCommit,
		Owners:        r.Inputs.Owners.Expected(),
		Checks:        j.checks,
		MarksOnObject: ObjectReport{Name: r.Inputs.MarksOnObject, State: r.Object},
	}
}

// storeSettings checks bucket's settings against fixed, the fixed settings topology declares for
// it: every setting but its byte limit, which storeRoom checks, and its metadata.
func (j *judge) storeSettings(bucket string, read StreamReading, fixed topology.Store) {
	name := "store_settings." + bucket
	if read.Err != nil {
		j.check(name, []string{read.Err.Error()})
		return
	}
	want, got := fixed.Config(), read.Info.Config
	var problems []string
	differ := func(setting string, got, want any) {
		if !reflect.DeepEqual(got, want) {
			problems = append(problems, fmt.Sprintf("%s %v, want %v", setting, got, want))
		}
	}
	differ("subjects", got.Subjects, want.Subjects)
	differ("retention", got.Retention, want.Retention)
	differ("storage", got.Storage, want.Storage)
	differ("num_replicas", got.Replicas, want.Replicas)
	differ("max_msgs_per_subject", got.MaxMsgsPerSubject, want.MaxMsgsPerSubject)
	differ("max_age", got.MaxAge, want.MaxAge)
	differ("max_msg_size", got.MaxMsgSize, want.MaxMsgSize)
	differ("discard", got.Discard, want.Discard)
	differ("deny_delete", got.DenyDelete, want.DenyDelete)
	differ("deny_purge", got.DenyPurge, want.DenyPurge)
	differ("allow_rollup_hdrs", got.AllowRollup, want.AllowRollup)
	differ("allow_direct", got.AllowDirect, want.AllowDirect)
	differ("allow_msg_ttl", got.AllowMsgTTL, want.AllowMsgTTL)
	differ("allow_atomic", read.Info.AllowAtomic, fixed.AllowAtomic)
	j.check(name, problems)
}

// storeRoom checks that bucket's byte limit holds need, its terms at the population's figures,
// outside the bucket's 30% free room.
func (j *judge) storeRoom(bucket string, read StreamReading, need uint64, needErr error) {
	name := "store_room." + bucket
	switch {
	case read.Err != nil:
		j.check(name, []string{read.Err.Error()})
		return
	case needErr != nil:
		j.check(name, []string{needErr.Error()})
		return
	}
	limit := read.Info.Config.MaxBytes
	figures := fmt.Sprintf("L = %d, S = %d, O = %d", j.r.Inputs.Population.Live, j.r.Inputs.Population.StartsPerMinute, len(j.r.Inputs.Owners))
	switch {
	case limit <= 0:
		j.check(name, []string{fmt.Sprintf("the bucket has no byte limit (max_bytes %d); its terms need %d bytes at %s outside a 30%% free room", limit, need, figures)})
	case need*10 > uint64(limit)*7:
		j.check(name, []string{fmt.Sprintf("max_bytes %d holds %d bytes outside its 30%% free room; its terms need %d at %s", limit, uint64(limit)*7/10, need, figures)})
	default:
		j.check(name, nil)
	}
}

// partitionsOf is the partition count fan-out's Deployment sets, ENVOY_FANOUT_PARTITIONS, which
// every container that sets it must set alike.
func partitionsOf(env []map[string]string, err error) (uint32, error) {
	if err != nil {
		return 0, fmt.Errorf("fan-out's Deployment could not be read for its partition count: %w", err)
	}
	values := settingValues(env, service.PartitionsSetting)
	if len(values) != 1 {
		return 0, fmt.Errorf("fan-out's Deployment sets %s %d ways, want one: %q", service.PartitionsSetting, len(values), values)
	}
	n, err := strconv.ParseUint(values[0], 10, 32)
	if err != nil || n < 1 || n > listenerwire.FanoutMaxPartitions {
		return 0, fmt.Errorf("fan-out's Deployment sets %s %q, not a whole number from 1 to %d", service.PartitionsSetting, values[0], listenerwire.FanoutMaxPartitions)
	}
	return uint32(n), nil
}

// settingValues are the distinct values the containers of env set name to.
func settingValues(env []map[string]string, name string) []string {
	var values []string
	for _, container := range env {
		if value, ok := container[name]; ok && !slices.Contains(values, value) {
			values = append(values, value)
		}
	}
	return values
}

// endReaders checks each partition's end-reader durable against scan.EndReaderConsumerConfig.
func (j *judge) endReaders(partitions uint32, partitionsErr error) {
	const name = "end_readers"
	if partitionsErr != nil {
		j.check(name, []string{partitionsErr.Error()})
		return
	}
	replicas := topology.SessionEndsFixedSettings().Stream.Replicas
	if j.r.Ends.Err == nil {
		replicas = j.r.Ends.Info.Config.Replicas
	}
	var problems []string
	for p := range partitions {
		durable := scan.ReaderDurable(native.EndsBucket, p)
		i := slices.IndexFunc(j.r.EndReaders, func(c ConsumerReading) bool { return c.Partition == p })
		if i < 0 {
			problems = append(problems, fmt.Sprintf("p%d: %s was not read", p, durable))
			continue
		}
		read := j.r.EndReaders[i]
		if read.Err != nil {
			problems = append(problems, fmt.Sprintf("p%d: %s: %v", p, durable, read.Err))
			continue
		}
		want, got := scan.EndReaderConsumerConfig(p), read.Info.Config
		filters := got.FilterSubjects
		if got.FilterSubject != "" {
			filters = append([]string{got.FilterSubject}, filters...)
		}
		var faults []string
		if !slices.Equal(filters, []string{want.FilterSubject}) {
			faults = append(faults, fmt.Sprintf("filters %q, want %s", filters, want.FilterSubject))
		}
		if got.DeliverPolicy != want.DeliverPolicy {
			faults = append(faults, fmt.Sprintf("deliver policy %s, want %s", got.DeliverPolicy, want.DeliverPolicy))
		}
		if got.AckPolicy != jetstream.AckNonePolicy {
			faults = append(faults, fmt.Sprintf("ack policy %s, want %s", got.AckPolicy, jetstream.AckNonePolicy))
		}
		if got.InactiveThreshold != 0 {
			faults = append(faults, fmt.Sprintf("inactive threshold %s, want none", got.InactiveThreshold))
		}
		if got.Replicas != 0 && got.Replicas != replicas {
			faults = append(faults, fmt.Sprintf("%d replicas, want the stream's %d", got.Replicas, replicas))
		}
		if len(faults) > 0 {
			problems = append(problems, fmt.Sprintf("p%d: %s: %s", p, durable, strings.Join(faults, ", ")))
		}
	}
	j.check(name, problems)
}

// capture checks that ENVOY_NOTIFICATIONS captures both mark families.
func (j *judge) capture() {
	const name = "notifications_capture"
	if j.r.Notifications.Err != nil {
		j.check(name, []string{j.r.Notifications.Err.Error()})
		return
	}
	var problems []string
	for _, family := range []string{native.MarkOwnerPrefix + ">", native.OwnerWakePrefix + ">"} {
		if !slices.ContainsFunc(j.r.Notifications.Info.Config.Subjects, func(subject string) bool { return subjectCovers(subject, family) }) {
			problems = append(problems, fmt.Sprintf("%s captures no subject that holds %s: its subjects are %q", notificationsStream, family, j.r.Notifications.Info.Config.Subjects))
		}
	}
	j.check(name, problems)
}

// subjectCovers reports whether every subject filter matches also matches subject.
func subjectCovers(subject, filter string) bool {
	have, want := strings.Split(subject, "."), strings.Split(filter, ".")
	for i, token := range have {
		switch {
		case token == ">":
			return i < len(want)
		case i >= len(want):
			return false
		case token == "*":
			if want[i] == ">" {
				return false
			}
		case token != want[i]:
			return false
		}
	}
	return len(have) == len(want)
}

func (j *judge) answer(name, job string) SeriesAnswer {
	labels := map[string]string{}
	if job != "" {
		labels[jobLabel] = job
	}
	answer, ok := j.r.Series[Selector{Name: name, Labels: labels}.String()]
	if !ok {
		return SeriesAnswer{Err: fmt.Errorf("%s was not read", Selector{Name: name, Labels: labels})}
	}
	return answer
}

// targetsOf are the instances job's up lists, and a problem for each that does not read 1.
func (j *judge) targetsOf(job string) ([]string, []string, error) {
	answer := j.answer("up", job)
	if answer.Err != nil {
		return nil, nil, answer.Err
	}
	var targets, down []string
	for _, s := range answer.Samples {
		instance := s.Labels[instanceLabel]
		targets = append(targets, instance)
		if s.Value != 1 {
			down = append(down, fmt.Sprintf("the %s target %s reads up %v", job, instance, s.Value))
		}
	}
	slices.Sort(targets)
	return targets, down, nil
}

// fanoutTargets checks that up lists fan-out's targets, each reading 1, and returns them.
func (j *judge) fanoutTargets() []string {
	job := FanoutJob(j.r.Inputs.HubRelease)
	targets, down, err := j.targetsOf(job)
	switch {
	case err != nil:
		j.check("fanout_targets", []string{err.Error()})
	case len(targets) == 0:
		j.check("fanout_targets", []string{"up lists no " + job + " target"})
	default:
		j.check("fanout_targets", down)
	}
	return targets
}

// fanoutSeries checks component 7's series: each replica series from every fan-out target, and
// each partition series for every partition below the count.
func (j *judge) fanoutSeries(targets []string, partitions uint32, partitionsErr error) {
	job := FanoutJob(j.r.Inputs.HubRelease)
	for _, name := range ReplicaSeries() {
		answer := j.answer(name, job)
		if answer.Err != nil {
			j.check("series."+name, []string{answer.Err.Error()})
			continue
		}
		var problems []string
		for _, instance := range targets {
			if !slices.ContainsFunc(answer.Samples, func(s Sample) bool { return s.Labels[instanceLabel] == instance }) {
				problems = append(problems, "the "+job+" target "+instance+" exports no "+name)
			}
		}
		if len(targets) == 0 {
			problems = append(problems, "no "+job+" target to export it")
		}
		j.check("series."+name, problems)
	}
	for _, name := range PartitionSeries() {
		answer := j.answer(name, job)
		switch {
		case answer.Err != nil:
			j.check("series."+name, []string{answer.Err.Error()})
			continue
		case partitionsErr != nil:
			j.check("series."+name, []string{partitionsErr.Error()})
			continue
		}
		var problems []string
		for p := range partitions {
			token := listenerwire.PartitionToken(p)
			if !slices.ContainsFunc(answer.Samples, func(s Sample) bool { return s.Labels[partitionLabel] == token }) {
				problems = append(problems, fmt.Sprintf("no %s target exports %s for partition %d", job, name, p))
			}
		}
		j.check("series."+name, problems)
	}
}

// policies checks each policy PolicyNames gives: present, enabled, valid, of severity ERROR, with
// channels each enabled and, where its type is verified, VERIFIED, and with exactly one PromQL
// condition, whose query, duration and evaluation interval are the declared form (policyForms) and
// each of whose selectors answers a series within the stack. Without the stack or the hub release,
// which a refusal leaves out, the condition is left unjudged.
func (j *judge) policies() {
	in := j.r.Inputs
	judgeForm := !in.refused(InputStack) && !in.refused(InputHubRelease)
	forms, formsErr := policyForms(in)
	for _, displayName := range PolicyNames() {
		name := "policy." + displayName
		i := slices.IndexFunc(j.r.Policies, func(p PolicyReading) bool { return p.DisplayName == displayName })
		if i < 0 {
			j.check(name, []string{"the policy was not read"})
			continue
		}
		read := j.r.Policies[i]
		if read.Err != nil {
			j.check(name, []string{read.Err.Error()})
			continue
		}
		if len(read.Policies) == 0 {
			j.check(name, []string{"no alert policy has the display name " + strconv.Quote(displayName)})
			continue
		}
		var problems []string
		for _, p := range read.Policies {
			if !p.Enabled {
				problems = append(problems, p.Name+" is disabled")
			}
			if p.Validity != "" {
				problems = append(problems, p.Name+" has a validity error: "+p.Validity)
			}
			if p.Severity != policySeverity {
				problems = append(problems, fmt.Sprintf("%s has the severity %q, want %s", p.Name, p.Severity, policySeverity))
			}
			if judgeForm {
				problems = append(problems, j.condition(p, forms[displayName], formsErr)...)
			}
			if len(p.Channels) == 0 {
				problems = append(problems, p.Name+" has no notification channel")
			}
			for _, c := range p.Channels {
				if !c.Enabled {
					problems = append(problems, p.Name+"'s channel "+c.Name+" is disabled")
				}
				if c.Verification != "" && c.Verification != verificationVerified && c.Verification != verificationUnspecified {
					problems = append(problems, fmt.Sprintf("%s's channel %s (%s) answers %s, want %s", p.Name, c.Name, c.Type, c.Verification, verificationVerified))
				}
			}
		}
		j.check(name, problems)
	}
}

// condition checks p's conditions against form, the declared one: one PromQL condition, its query,
// duration and evaluation interval those of form, each of its selectors answering a series.
func (j *judge) condition(p Policy, form Condition, formErr error) []string {
	if len(p.Conditions) != 1 || p.Conditions[0].Query == "" {
		kinds := 0
		for _, c := range p.Conditions {
			if c.Query != "" {
				kinds++
			}
		}
		return []string{fmt.Sprintf("%s has %d conditions, %d of them PromQL, want one PromQL condition", p.Name, len(p.Conditions), kinds)}
	}
	c := p.Conditions[0]
	var problems []string
	switch {
	case formErr != nil:
		problems = append(problems, fmt.Sprintf("%s's declared form cannot be rendered: %v", p.Name, formErr))
	default:
		if c.Query != form.Query {
			problems = append(problems, fmt.Sprintf("%s's query is %q, want the declared %q", p.Name, c.Query, form.Query))
		}
		if c.Duration != form.Duration {
			problems = append(problems, fmt.Sprintf("%s's duration is %s, want the declared %s", p.Name, c.Duration, form.Duration))
		}
		if c.EvaluationInterval != form.EvaluationInterval {
			problems = append(problems, fmt.Sprintf("%s's evaluation interval is %s, want the declared %s", p.Name, c.EvaluationInterval, form.EvaluationInterval))
		}
	}
	selectors, err := querySelectors(c.Query)
	if err != nil {
		return append(problems, fmt.Sprintf("%s's query does not parse: %v", p.Name, err))
	}
	for _, s := range selectors {
		query := s.withStack(j.r.Inputs.Stack)
		answer, ok := j.r.PolicySelectors[query]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("%s's selector %s was not read", p.Name, query))
		case answer.Err != nil:
			problems = append(problems, fmt.Sprintf("%s's selector %s could not be read: %v", p.Name, query, answer.Err))
		case len(answer.Samples) == 0:
			problems = append(problems, fmt.Sprintf("%s's selector %s answers no series within the stack", p.Name, query))
		}
	}
	return problems
}

// policySeverity is every policy's severity, as envoy-cluster/ declares it.
const policySeverity = "ERROR"

// policyInterval is each policy's evaluation interval: the interval of the rule group
// envoy_delivery, which sets none, so INFRA-9520's 30 seconds.
const policyInterval = 30 * time.Second

// targetDownDuration is envoy-fanout-target-down's duration as envoy-cluster/ declares it.
const targetDownDuration = 300 * time.Second

// policyForms are the declared form of each policy PolicyNames gives (INFRA-9520's declared form):
// for each rule the owner marks answers, its expression rendered for the stack, its for, 0 where
// it sets none, and policyInterval; for envoy-fanout-target-down, its query over fan-out's up
// within the stack, targetDownDuration and policyInterval.
func policyForms(in Inputs) (map[string]Condition, error) {
	group, err := in.Rules.RenderForStack(nil, in.Stack.alertrules(in.HubRelease))
	if err != nil {
		return nil, err
	}
	forms := map[string]Condition{}
	for _, rule := range group.Rules {
		if rule.Annotations["owner"] != "marks" {
			continue
		}
		duration, err := time.ParseDuration(rule.For)
		if err != nil {
			return nil, fmt.Errorf("the rule %s's for %q: %w", rule.Alert, rule.For, err)
		}
		forms[rule.Alert] = Condition{Query: rule.Expr, Duration: duration, EvaluationInterval: policyInterval}
	}
	forms[FanoutTargetDownPolicy] = Condition{
		Query:              targetDownQuery(in.Stack, in.HubRelease),
		Duration:           targetDownDuration,
		EvaluationInterval: policyInterval,
	}
	return forms, nil
}

// targetDownQuery is envoy-fanout-target-down's query: T == 0, or T absent for 5 minutes where it
// was written in the 20 hours before, T being up of fan-out's job within the stack.
func targetDownQuery(stack Stack, release string) string {
	t := fmt.Sprintf(`up{project_id=%q,cluster=%q,namespace=%q,job=%q}`, stack.ProjectID, stack.Cluster, stack.Namespace, FanoutJob(release))
	return t + " == 0 or (absent_over_time(" + t + "[5m]) and on () (count_over_time(" + t + "[20h]) > 0))"
}

// owners checks each expected owner's Deployment's owner-serves label, the key --owner-serves-label
// gives, on the cluster its entry names.
func (j *judge) owners() {
	key := j.r.Inputs.OwnerServesLabel
	for _, owner := range j.r.Inputs.Owners.Expected() {
		name := "owner." + owner.Key
		i := slices.IndexFunc(j.r.Owners, func(o OwnerReading) bool { return o.Owner == owner })
		if i < 0 {
			j.check(name, []string{"the owner's Deployment was not read"})
			continue
		}
		read := j.r.Owners[i]
		if read.Err != nil {
			j.check(name, []string{read.Err.Error()})
			continue
		}
		label, ok := read.Labels[key]
		if !ok {
			j.check(name, []string{fmt.Sprintf("the Deployment %s/%s on %s/%s/%s has no label %s", owner.Namespace, owner.Deployment, owner.Project, owner.Location, owner.Cluster, key)})
			continue
		}
		served := strings.Split(label, ".")
		var problems []string
		for _, rule := range OwnerServesRules() {
			if !slices.Contains(served, rule) {
				problems = append(problems, fmt.Sprintf("the Deployment %s/%s on %s/%s/%s declares %s %q, which leaves out %s", owner.Namespace, owner.Deployment, owner.Project, owner.Location, owner.Cluster, key, label, rule))
			}
		}
		j.check(name, problems)
	}
}

// fanoutDeployment checks fan-out's Deployment's ENVOY_MARKS_ON_OBJECT against --marks-on-object
// and its ENVOY_FANOUT_OWNER_LANES against --mark-owners.
func (j *judge) fanoutDeployment() {
	in := j.r.Inputs
	if !in.refused(InputMarksOnObject) {
		const name = "fanout_marks_on_object"
		values := settingValues(j.r.FanoutEnv, service.MarksOnObjectSetting)
		switch {
		case j.r.FanoutEnvErr != nil:
			j.check(name, []string{"fan-out's Deployment could not be read: " + j.r.FanoutEnvErr.Error()})
		case len(values) == 0:
			j.check(name, []string{"fan-out's Deployment sets no " + service.MarksOnObjectSetting})
		default:
			var problems []string
			for _, value := range values {
				if value != in.MarksOnObject {
					problems = append(problems, fmt.Sprintf("fan-out's Deployment sets %s %q, want %q", service.MarksOnObjectSetting, value, in.MarksOnObject))
				}
			}
			j.check(name, problems)
		}
	}
	if !in.refused(InputMarkOwners) {
		const name = "fanout_owner_lanes"
		if j.r.FanoutEnvErr != nil {
			j.check(name, []string{"fan-out's Deployment could not be read: " + j.r.FanoutEnvErr.Error()})
			return
		}
		values := settingValues(j.r.FanoutEnv, service.OwnerLanesSetting)
		if len(values) == 0 {
			values = []string{""}
		}
		var problems []string
		for _, value := range values {
			lanes := strings.Split(value, ",")
			for i := range lanes {
				lanes[i] = strings.TrimSpace(lanes[i])
			}
			for _, owner := range in.MarkOwners {
				if !slices.Contains(lanes, owner) {
					problems = append(problems, fmt.Sprintf("fan-out's Deployment sets %s %q, which leaves out the owner %s", service.OwnerLanesSetting, value, owner))
				}
			}
		}
		j.check(name, problems)
	}
}

// targetsRead checks that every target job's up lists reads series as want, a target with no such
// series failing.
func (j *judge) targetsRead(job, series string, want float64) []string {
	targets, down, err := j.targetsOf(job)
	if err != nil {
		return []string{err.Error()}
	}
	answer := j.answer(series, job)
	if answer.Err != nil {
		return []string{answer.Err.Error()}
	}
	problems := down
	for _, instance := range targets {
		i := slices.IndexFunc(answer.Samples, func(s Sample) bool { return s.Labels[instanceLabel] == instance })
		switch {
		case i < 0:
			problems = append(problems, fmt.Sprintf("the %s target %s exports no %s", job, instance, series))
		case answer.Samples[i].Value != want:
			problems = append(problems, fmt.Sprintf("the %s target %s reads %s %v, want %v", job, instance, series, answer.Samples[i].Value, want))
		}
	}
	return problems
}

// roles checks the role service's readiness for marks on every replica up lists, and that no role
// is on the legacy path.
func (j *judge) roles() {
	job := RolesJob(j.r.Inputs.HubRelease)
	problems := j.targetsRead(job, RolesReadySeries, 1)
	if targets, _, err := j.targetsOf(job); err == nil && len(targets) == 0 {
		problems = append(problems, "up lists no "+job+" target")
	}
	j.check("roles_marks_reader_ready", problems)
	answer := j.answer(RolesLegacySeries, "")
	switch {
	case answer.Err != nil:
		j.check("roles_legacy_path_roles", []string{answer.Err.Error()})
	case len(answer.Samples) == 0:
		j.check("roles_legacy_path_roles", []string{"no target exports " + RolesLegacySeries})
	default:
		var legacy []string
		for _, s := range answer.Samples {
			if s.Value != 0 {
				legacy = append(legacy, fmt.Sprintf("the %s target %s reads %s %v, want 0", s.Labels[jobLabel], s.Labels[instanceLabel], RolesLegacySeries, s.Value))
			}
		}
		j.check("roles_legacy_path_roles", legacy)
	}
}

// listeners checks each listener replica up lists reads its private mark families as 1.
func (j *judge) listeners() {
	var problems []string
	listed := 0
	jobs := ListenerJobs(j.r.Inputs.HubRelease)
	for _, job := range jobs {
		problems = append(problems, j.targetsRead(job, ListenerPrivateSeries, 1)...)
		if targets, _, err := j.targetsOf(job); err == nil {
			listed += len(targets)
		}
	}
	if listed == 0 {
		problems = append(problems, fmt.Sprintf("up lists no target of %q", jobs))
	}
	j.check("listener_mark_families_private", problems)
}

// object checks that the marks-on object's read answered present or absent.
func (j *judge) object() {
	switch j.r.Object {
	case ObjectAbsent, ObjectPresent:
		j.check("object_read", nil)
	default:
		detail := "the read answered no state"
		if j.r.ObjectErr != nil {
			detail = j.r.ObjectErr.Error()
		}
		j.check("object_read", []string{fmt.Sprintf("%s is unreadable: %s", j.r.Inputs.MarksOnObject, detail)})
	}
}

// firstTurnOn checks a first turn-on's refusals: both mark buckets reached through the Store
// account's imports, and no planted key or record, naming each one found.
func (j *judge) firstTurnOn() {
	var outside []string
	for _, read := range []struct {
		bucket string
		read   StreamReading
	}{{native.MarksBucket, j.r.Marks}, {native.EndsBucket, j.r.Ends}} {
		switch {
		case errors.Is(read.read.Err, ErrMissing):
			outside = append(outside, read.bucket+" reads as missing through the Store account's imports: "+read.read.Err.Error())
		case read.read.Err != nil:
			outside = append(outside, read.bucket+" could not be read through the Store account's imports: "+read.read.Err.Error())
		}
	}
	j.check("first_turn_on_account", outside)
	var planted []string
	for _, listing := range plantedListings() {
		i := slices.IndexFunc(j.r.Planted, func(p PlantedListing) bool { return p.Stream == listing.Stream && p.Filter == listing.Filter })
		if i < 0 {
			planted = append(planted, fmt.Sprintf("%s under %s was not listed", listing.Stream, listing.Filter))
			continue
		}
		read := j.r.Planted[i]
		if read.Err != nil {
			planted = append(planted, fmt.Sprintf("%s under %s could not be listed: %v", listing.Stream, listing.Filter, read.Err))
			continue
		}
		bucket := strings.TrimPrefix(listing.Stream, "KV_")
		for _, subject := range read.Keys {
			planted = append(planted, fmt.Sprintf("%s holds %s", bucket, strings.TrimPrefix(subject, "$KV."+bucket+".")))
		}
	}
	j.check("planted_keys", planted)
}

// plantedListings are the listings of a first turn-on's planted-key check: mark.* records of
// envoy_session_marks, and each mark-family key of envoy_fanout.
func plantedListings() []PlantedListing {
	listings := []PlantedListing{{Stream: marksStream, Filter: "$KV." + native.MarksBucket + "." + native.MarkRecordKeyPrefix + ">"}}
	for _, key := range []string{native.WakeKeyKey, native.MarkCopyKeyPrefix + ">", native.MarkHeldKeyPrefix + ">", native.MarksRepairKey, native.MarksRepairKeyPrefix + ">", native.AnsweredKeyPrefix + ">"} {
		listings = append(listings, PlantedListing{Stream: fanoutStream, Filter: "$KV." + native.FanoutBucket + "." + key})
	}
	return listings
}
