package turnon

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/alertrules"
	"github.com/sjawhar/envoy/alerts"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	testCommit     = "0123456789abcdef0123456789abcdef01234567"
	testObject     = "gs://example-marks-on/marks-on"
	testMarkOwner  = "example-mark-owner"
	testLabel      = "example.com/owner-serves"
	testRelease    = "hub-a"
	testPartitions = 2
)

var (
	fanoutJob   = FanoutJob(testRelease)
	rolesJob    = RolesJob(testRelease)
	listenerJob = ListenerJobs(testRelease)[0]
)

var testOwner = Owner{Key: "controller", Project: "example-project", Location: "us-west1", Cluster: "example-cluster", Namespace: "example-namespace", Deployment: "example-owner"}

var testPopulation = Population{Live: 4_000, StartsPerMinute: 3}

// roomFor is a byte limit that holds need outside a 30% free room, the smallest one.
func roomFor(need uint64) int64 {
	return int64((need*10 + 6) / 7)
}

func fanoutTargets() []string {
	return []string{"envoy-fanout-0:8090", "envoy-fanout-1:8090", "envoy-fanout-2:8090"}
}

func target(job, instance string, value float64, labels ...string) Sample {
	sample := Sample{Labels: map[string]string{jobLabel: job, instanceLabel: instance}, Value: value}
	for i := 0; i+1 < len(labels); i += 2 {
		sample.Labels[labels[i]] = labels[i+1]
	}
	return sample
}

func up(job string, instances ...string) []Sample {
	var samples []Sample
	for _, instance := range instances {
		samples = append(samples, target(job, instance, 1))
	}
	return samples
}

// passingReading is the reading of a stack where every check passes, at a first turn-on with the
// controller's state on.
func passingReading() Reading {
	in := Inputs{
		AppliedCommit:    testCommit,
		Owners:           Owners{{Owner: testOwner, On: true}},
		OwnerServesLabel: testLabel,
		HubRelease:       testRelease,
		Population:       testPopulation,
		MarkOwners:       []string{testMarkOwner},
		MarksOnObject:    testObject,
		Stack:            testStack,
		Rules:            testRules(),
	}
	owners := uint64(len(in.Owners))
	marks := topology.SessionMarksFixedSettings()
	marks.Stream.MaxBytes = roomFor(topology.SessionMarksNeedBytes(testPopulation.Live, testPopulation.StartsPerMinute))
	ends := topology.SessionEndsFixedSettings()
	ends.Stream.MaxBytes = roomFor(topology.SessionEndsNeedBytes(testPopulation.Live, testPopulation.StartsPerMinute, owners))
	fanout := topology.FanoutStateFixedSettings().Config()
	fanout.MaxBytes = roomFor(topology.FanoutMarkTermsBytes(testPopulation.Live, testPopulation.StartsPerMinute, owners, testPartitions))
	notifications := StreamInfo{}
	notifications.Config.Name = notificationsStream
	notifications.Config.Subjects = []string{"notifications.>.wake", native.MarkOwnerPrefix + ">", native.OwnerWakePrefix + "*"}
	r := Reading{
		Inputs:        in,
		Marks:         StreamReading{Info: StreamInfo{Config: *marks.Stream, AllowAtomic: marks.AllowAtomic}},
		Ends:          StreamReading{Info: StreamInfo{Config: *ends.Stream, AllowAtomic: ends.AllowAtomic}},
		Fanout:        StreamReading{Info: StreamInfo{Config: fanout, AllowAtomic: true}},
		Notifications: StreamReading{Info: notifications},
		FanoutEnv: []map[string]string{{
			service.MarksOnObjectSetting: testObject,
			service.OwnerLanesSetting:    "other-owner," + testMarkOwner,
			service.PartitionsSetting:    strconv.Itoa(testPartitions),
		}, {"OTHER": "value"}},
		Series:  map[string]SeriesAnswer{},
		Owners:  []OwnerReading{{Owner: testOwner, Labels: map[string]string{testLabel: "lane-reader.owner-lane.restore-last-intent", "app": "owner"}}},
		Object:  ObjectAbsent,
		Planted: emptyListings(),
	}
	for p := uint32(0); p < testPartitions; p++ {
		r.EndReaders = append(r.EndReaders, ConsumerReading{Partition: p, Info: ConsumerInfo{Config: scan.EndReaderConsumerConfig(p)}})
	}
	r.Series[Selector{Name: "up", Labels: map[string]string{jobLabel: fanoutJob}}.String()] = SeriesAnswer{Samples: up(fanoutJob, fanoutTargets()...)}
	for _, name := range ReplicaSeries() {
		var samples []Sample
		for _, instance := range fanoutTargets() {
			samples = append(samples, target(fanoutJob, instance, 0))
		}
		r.Series[Selector{Name: name, Labels: map[string]string{jobLabel: fanoutJob}}.String()] = SeriesAnswer{Samples: samples}
	}
	for _, name := range PartitionSeries() {
		var samples []Sample
		for p := range testPartitions {
			samples = append(samples, target(fanoutJob, fanoutTargets()[p], 0, partitionLabel, strconv.Itoa(p)))
		}
		r.Series[Selector{Name: name, Labels: map[string]string{jobLabel: fanoutJob}}.String()] = SeriesAnswer{Samples: samples}
	}
	roles := []string{"hub-a-roles-0:9090", "hub-a-roles-1:9090"}
	r.Series[Selector{Name: "up", Labels: map[string]string{jobLabel: rolesJob}}.String()] = SeriesAnswer{Samples: up(rolesJob, roles...)}
	r.Series[Selector{Name: RolesReadySeries, Labels: map[string]string{jobLabel: rolesJob}}.String()] = SeriesAnswer{Samples: up(rolesJob, roles...)}
	r.Series[Selector{Name: RolesLegacySeries}.String()] = SeriesAnswer{Samples: []Sample{target(rolesJob, roles[0], 0), target(rolesJob, roles[1], 0)}}
	listeners := []string{"hub-a-listener-a:9020", "hub-a-listener-b:9020"}
	r.Series[Selector{Name: "up", Labels: map[string]string{jobLabel: listenerJob}}.String()] = SeriesAnswer{Samples: up(listenerJob, listeners...)}
	r.Series[Selector{Name: ListenerPrivateSeries, Labels: map[string]string{jobLabel: listenerJob}}.String()] = SeriesAnswer{Samples: up(listenerJob, listeners...)}
	forms := testForms()
	r.PolicySelectors = map[string]SeriesAnswer{}
	for _, name := range PolicyNames() {
		form := forms[name]
		r.Policies = append(r.Policies, PolicyReading{DisplayName: name, Policies: []Policy{{
			Name: "projects/example-project/alertPolicies/" + name, DisplayName: name, Enabled: true, Severity: "ERROR",
			Conditions: []Condition{form},
			Channels: []Channel{
				{Name: "projects/example-project/notificationChannels/1", Type: "pubsub", Enabled: true},
				{Name: "projects/example-project/notificationChannels/2", Type: "email", Enabled: true, Verification: verificationVerified},
				{Name: "projects/example-project/notificationChannels/3", Type: "webhook_tokenauth", Enabled: true, Verification: verificationUnspecified},
			},
		}}})
		selectors, _ := querySelectors(form.Query)
		for _, s := range selectors {
			r.PolicySelectors[s.withStack(testStack)] = SeriesAnswer{Samples: []Sample{{Labels: map[string]string{"__name__": s.name}, Value: 1}}}
		}
	}
	return r
}

func testRules() alertrules.File {
	file, err := alertrules.Parse(alerts.DeliveryRules)
	if err != nil {
		panic(err)
	}
	return file
}

// testForms are the conditions each policy holds on the passing stack: each mark rule's expression
// rendered for testStack, its for and a 30-second interval (INFRA-9520's spec, the group's interval
// where it sets none), and a target-down query of the test's own.
func testForms() map[string]Condition {
	group, err := testRules().RenderForStack(nil, alertrules.Stack{ProjectID: testStack.ProjectID, Cluster: testStack.Cluster, Namespace: testStack.Namespace, CatchupDeployment: testRelease + "-catchup"})
	if err != nil {
		panic(err)
	}
	up := `up{project_id="example-project",cluster="example-cluster",namespace="example-ns",job="hub-a-fanout"}`
	forms := map[string]Condition{FanoutTargetDownPolicy: {
		Query:              up + " == 0 or (absent_over_time(" + up + "[5m]) and on () (count_over_time(" + up + "[20h]) > 0))",
		Duration:           5 * time.Minute,
		EvaluationInterval: 30 * time.Second,
	}}
	for _, rule := range group.Rules {
		duration, err := time.ParseDuration(rule.For)
		if err != nil {
			panic(err)
		}
		forms[rule.Alert] = Condition{Query: rule.Expr, Duration: duration, EvaluationInterval: 30 * time.Second}
	}
	return forms
}

func emptyListings() []PlantedListing {
	listings := []PlantedListing{{Stream: marksStream, Filter: "$KV." + native.MarksBucket + "." + native.MarkRecordKeyPrefix + ">"}}
	for _, key := range []string{native.WakeKeyKey, native.MarkCopyKeyPrefix + ">", native.MarkHeldKeyPrefix + ">", native.MarksRepairKey, native.MarksRepairKeyPrefix + ">", native.AnsweredKeyPrefix + ">"} {
		listings = append(listings, PlantedListing{Stream: fanoutStream, Filter: "$KV." + native.FanoutBucket + "." + key})
	}
	return listings
}

func (r *Reading) answer(name, job string, samples ...Sample) {
	labels := map[string]string{}
	if job != "" {
		labels[jobLabel] = job
	}
	r.Series[Selector{Name: name, Labels: labels}.String()] = SeriesAnswer{Samples: samples}
}

func (r *Reading) plant(filter string, keys ...string) {
	for i := range r.Planted {
		if r.Planted[i].Filter == filter {
			r.Planted[i].Keys = append(r.Planted[i].Keys, keys...)
			return
		}
	}
	panic("no listing of " + filter)
}

func checkOf(report Report, name string) (Check, bool) {
	i := slices.IndexFunc(report.Checks, func(c Check) bool { return c.Name == name })
	if i < 0 {
		return Check{}, false
	}
	return report.Checks[i], true
}

func failedChecks(report Report) []string {
	var failed []string
	for _, c := range report.Checks {
		if c.Result != Pass {
			failed = append(failed, c.Name+": "+c.Detail)
		}
	}
	return failed
}

func fanoutKey(key string) string { return "$KV." + native.FanoutBucket + "." + key }

// Each fault of marks-v-production (2) fails the check that names it, and a report with a failed
// check never passes; the same planted keys with the marks-on object present pass.
func TestJudgeFailsEachFault(t *testing.T) {
	t.Parallel()
	if report := Judge(passingReading()); !report.Passed() || len(report.Checks) == 0 {
		t.Fatalf("the passing stack's report passed %t with checks %v; failed: %v", report.Passed(), report.Checks, failedChecks(report))
	}
	type row struct {
		name   string
		fault  func(r *Reading)
		check  string
		detail string
	}
	rows := []row{
		{"a listener replica reading 0", func(r *Reading) {
			r.answer(ListenerPrivateSeries, listenerJob, target(listenerJob, "hub-a-listener-a:9020", 1), target(listenerJob, "hub-a-listener-b:9020", 0))
		}, "listener_mark_families_private", "hub-a-listener-b:9020"},
		{"a listener replica that exports no such series", func(r *Reading) {
			r.answer(ListenerPrivateSeries, listenerJob, target(listenerJob, "hub-a-listener-b:9020", 1))
		}, "listener_mark_families_private", "hub-a-listener-a:9020"},
		{"a store setting below the terms", func(r *Reading) {
			r.Marks.Info.Config.MaxMsgSize--
		}, "store_settings.envoy_session_marks", "max_msg_size"},
		{"allow_direct off on envoy_session_ends", func(r *Reading) {
			r.Ends.Info.Config.AllowDirect = false
		}, "store_settings.envoy_session_ends", "allow_direct"},
		{"a bucket whose limit holds its need with no free room", func(r *Reading) {
			r.Ends.Info.Config.MaxBytes = int64(topology.SessionEndsNeedBytes(testPopulation.Live, testPopulation.StartsPerMinute, 1))
		}, "store_room.envoy_session_ends", ""},
		{"a bucket whose limit holds its values at the terms but not their keys and header blocks", func(r *Reading) {
			records := topology.MarkRecordsMaxCount(testPopulation.Live, testPopulation.StartsPerMinute)
			held := records + topology.MarkTombstonesMaxCount(testPopulation.Live, testPopulation.StartsPerMinute)
			values := records*native.MarkRecordMaxBytes + held*native.HeldMaxBytes + native.FanoutIdentityRecordMaxBytes + 3*native.IdentityRecordMaxBytes
			r.Marks.Info.Config.MaxBytes = roomFor(values)
		}, "store_room.envoy_session_marks", ""},
		{"envoy_fanout's limit below its mark terms", func(r *Reading) {
			r.Fanout.Info.Config.MaxBytes = int64(topology.FanoutMarkTermsBytes(testPopulation.Live, testPopulation.StartsPerMinute, 1, testPartitions))
		}, "store_room.envoy_fanout", ""},
		{"a mark bucket with no byte limit", func(r *Reading) {
			r.Marks.Info.Config.MaxBytes = -1
		}, "store_room.envoy_session_marks", ""},
		{"a missing partition end-reader durable", func(r *Reading) {
			r.EndReaders[1] = ConsumerReading{Partition: 1, Err: fmt.Errorf("read: %w", ErrMissing)}
		}, "end_readers", "p1"},
		{"an end-reader durable with another filter", func(r *Reading) {
			r.EndReaders[0].Info.Config.FilterSubject = "$KV." + native.EndsBucket + ".>"
		}, "end_readers", "p0"},
		{"an end-reader durable with an ack policy other than none", func(r *Reading) {
			r.EndReaders[0].Info.Config.AckPolicy = jetstream.AckExplicitPolicy
		}, "end_readers", "p0"},
		{"an end-reader durable whose deliver policy is not all", func(r *Reading) {
			r.EndReaders[1].Info.Config.DeliverPolicy = jetstream.DeliverNewPolicy
		}, "end_readers", "p1"},
		{"an end-reader durable with an inactive threshold", func(r *Reading) {
			r.EndReaders[1].Info.Config.InactiveThreshold = time.Hour
		}, "end_readers", "p1"},
		{"an end-reader durable whose replicas differ from the stream's", func(r *Reading) {
			r.EndReaders[0].Info.Config.Replicas = 1
		}, "end_readers", "p0"},
		{"ENVOY_NOTIFICATIONS without the marks' capture", func(r *Reading) {
			r.Notifications.Info.Config.Subjects = []string{native.OwnerWakePrefix + ">"}
		}, "notifications_capture", native.MarkOwnerPrefix + ">"},
		{"ENVOY_NOTIFICATIONS without the owner lanes' capture", func(r *Reading) {
			r.Notifications.Info.Config.Subjects = []string{native.MarkOwnerPrefix + ">", native.OwnerWakePrefix + testMarkOwner}
		}, "notifications_capture", native.OwnerWakePrefix + ">"},
		{"a fan-out target that does not answer up", func(r *Reading) {
			r.answer("up", fanoutJob, target(fanoutJob, fanoutTargets()[0], 1), target(fanoutJob, fanoutTargets()[1], 0), target(fanoutJob, fanoutTargets()[2], 1))
		}, "fanout_targets", fanoutTargets()[1]},
		{"no fan-out target", func(r *Reading) {
			r.answer("up", fanoutJob)
		}, "fanout_targets", ""},
		{"a missing policy", func(r *Reading) {
			r.Policies[2].Policies = nil
		}, "policy.envoy_marks_reconcile_held", ""},
		{"a disabled policy", func(r *Reading) {
			r.Policies[0].Policies[0].Enabled = false
		}, "policy.envoy_marks_copy_unhandled_hour", ""},
		{"a policy with a validity error", func(r *Reading) {
			r.Policies[5].Policies[0].Validity = "the condition's query does not parse"
		}, "policy." + FanoutTargetDownPolicy, "does not parse"},
		{"a policy with no channel", func(r *Reading) {
			r.Policies[1].Policies[0].Channels = nil
		}, "policy.envoy_marks_restored_untouched", ""},
		{"a policy whose channel is disabled", func(r *Reading) {
			r.Policies[3].Policies[0].Channels[0].Enabled = false
		}, "policy.envoy_marks_guard_failing", "notificationChannels/1"},
		{"a policy whose channel is unverified", func(r *Reading) {
			r.Policies[4].Policies[0].Channels[1].Verification = "UNVERIFIED"
		}, "policy.envoy_marks_fanout_lag", "notificationChannels/2"},
		{"a policy with two conditions", func(r *Reading) {
			p := &r.Policies[0].Policies[0]
			p.Conditions = append(p.Conditions, p.Conditions[0])
		}, "policy.envoy_marks_copy_unhandled_hour", "2 conditions"},
		{"a policy whose one condition is not PromQL", func(r *Reading) {
			r.Policies[1].Policies[0].Conditions = []Condition{{}}
		}, "policy.envoy_marks_restored_untouched", "PromQL"},
		{"a policy whose query differs from the rule's", func(r *Reading) {
			r.Policies[2].Policies[0].Conditions[0].Query += " > 1"
		}, "policy.envoy_marks_reconcile_held", "query"},
		{"a policy whose duration differs from the rule's for", func(r *Reading) {
			r.Policies[3].Policies[0].Conditions[0].Duration += time.Minute
		}, "policy.envoy_marks_guard_failing", "duration"},
		{"a policy whose evaluation interval differs", func(r *Reading) {
			r.Policies[4].Policies[0].Conditions[0].EvaluationInterval = time.Minute
		}, "policy.envoy_marks_fanout_lag", "evaluation interval"},
		{"a policy whose selector answers no series", func(r *Reading) {
			selectors, _ := querySelectors(r.Policies[0].Policies[0].Conditions[0].Query)
			r.PolicySelectors[selectors[0].withStack(testStack)] = SeriesAnswer{}
		}, "policy.envoy_marks_copy_unhandled_hour", "no series"},
		{"a policy whose selector's read fails", func(r *Reading) {
			selectors, _ := querySelectors(r.Policies[3].Policies[0].Conditions[0].Query)
			r.PolicySelectors[selectors[0].withStack(testStack)] = SeriesAnswer{Err: errors.New("query answered 400")}
		}, "policy.envoy_marks_guard_failing", "400"},
		{"a policy whose query does not parse", func(r *Reading) {
			r.Policies[5].Policies[0].Conditions[0].Query = `up{job="hub-a-fanout"`
		}, "policy." + FanoutTargetDownPolicy, "does not parse"},
		{"a policy of another severity", func(r *Reading) {
			r.Policies[2].Policies[0].Severity = "WARNING"
		}, "policy.envoy_marks_reconcile_held", "severity"},
		{"the target-down policy with another query", func(r *Reading) {
			c := &r.Policies[5].Policies[0].Conditions[0]
			c.Query = `up{project_id="example-project",cluster="example-cluster",namespace="example-ns",job="hub-a-fanout"} == 0`
		}, "policy." + FanoutTargetDownPolicy, "query"},
		{"the target-down policy with another duration", func(r *Reading) {
			r.Policies[5].Policies[0].Conditions[0].Duration = 0
		}, "policy." + FanoutTargetDownPolicy, "duration"},
		{"the target-down policy disabled", func(r *Reading) {
			r.Policies[5].Policies[0].Enabled = false
		}, "policy." + FanoutTargetDownPolicy, "disabled"},
		{"a policy that cannot be read", func(r *Reading) {
			r.Policies[4] = PolicyReading{DisplayName: r.Policies[4].DisplayName, Err: errors.New("403 PERMISSION_DENIED")}
		}, "policy.envoy_marks_fanout_lag", "PERMISSION_DENIED"},
		{"an owner without the label", func(r *Reading) {
			delete(r.Owners[0].Labels, testLabel)
		}, "owner.controller", testLabel},
		{"an owner whose label holds two names", func(r *Reading) {
			r.Owners[0].Labels[testLabel] = "restore-last-intent.lane-reader"
		}, "owner.controller", "owner-lane"},
		{"an owner labelled under another key alone", func(r *Reading) {
			r.Owners[0].Labels = map[string]string{"example.org/owner-serves": "restore-last-intent.lane-reader.owner-lane"}
		}, "owner.controller", testLabel},
		{"an owner whose Deployment cannot be read", func(r *Reading) {
			r.Owners[0] = OwnerReading{Owner: testOwner, Err: errors.New("the cluster answers no endpoint")}
		}, "owner.controller", "no endpoint"},
		{"a rendered host user", func(r *Reading) {
			r.Inputs.HostUsers = []string{"agent-host-7"}
		}, "host_users", "agent-host-7"},
		{"an ENVOY_MARKS_ON_OBJECT naming another object", func(r *Reading) {
			r.FanoutEnv[0][service.MarksOnObjectSetting] = "gs://example-marks-on/other"
		}, "fanout_marks_on_object", "gs://example-marks-on/other"},
		{"a fan-out Deployment with no ENVOY_MARKS_ON_OBJECT", func(r *Reading) {
			delete(r.FanoutEnv[0], service.MarksOnObjectSetting)
		}, "fanout_marks_on_object", ""},
		{"an ENVOY_FANOUT_OWNER_LANES that leaves out an owner of --mark-owners", func(r *Reading) {
			r.Inputs.MarkOwners = []string{testMarkOwner, "second-owner"}
		}, "fanout_owner_lanes", "second-owner"},
		{"a fan-out Deployment that cannot be read", func(r *Reading) {
			r.FanoutEnv, r.FanoutEnvErr = nil, errors.New("403 Forbidden")
		}, "fanout_marks_on_object", "403"},
		{"a role service replica at 0", func(r *Reading) {
			r.answer(RolesReadySeries, rolesJob, target(rolesJob, "hub-a-roles-0:9090", 0), target(rolesJob, "hub-a-roles-1:9090", 1))
		}, "roles_marks_reader_ready", "hub-a-roles-0:9090"},
		{"an older role service replica with no such series", func(r *Reading) {
			r.answer(RolesReadySeries, rolesJob, target(rolesJob, "hub-a-roles-0:9090", 1))
		}, "roles_marks_reader_ready", "hub-a-roles-1:9090"},
		{"one role on the legacy path", func(r *Reading) {
			r.answer(RolesLegacySeries, "", target(rolesJob, "hub-a-roles-0:9090", 1), target(rolesJob, "hub-a-roles-1:9090", 0))
		}, "roles_legacy_path_roles", "hub-a-roles-0:9090"},
		{"no series of the legacy path's roles", func(r *Reading) {
			r.answer(RolesLegacySeries, "")
		}, "roles_legacy_path_roles", ""},
		{"a marks-on object read that errors", func(r *Reading) {
			r.Object, r.ObjectErr = ObjectUnreadable, errors.New("googleapi: Error 403: forbidden")
		}, "object_read", "403"},
		{"a mark bucket only in another account", func(r *Reading) {
			r.Ends = StreamReading{Err: fmt.Errorf("STREAM.INFO %s: %w", endsStream, ErrMissing)}
		}, "first_turn_on_account", native.EndsBucket},
		{"a mark.<sid> record planted in envoy_session_marks", func(r *Reading) {
			r.plant("$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+">", "$KV."+native.MarksBucket+".mark.ses_planted")
		}, "planted_keys", "mark.ses_planted"},
		{"a listing of envoy_fanout that fails", func(r *Reading) {
			r.Planted[3].Err = errors.New("the stream moved while its subjects were listed")
		}, "planted_keys", "moved"},
	}
	for _, key := range []string{native.WakeKeyKey, native.MarkCopyKeyPrefix + "ses_planted", native.MarkHeldKeyPrefix + "ses_planted", native.MarksRepairKey, native.MarksRepairKeyPrefix + "1", native.AnsweredKeyPrefix + testMarkOwner + ".ses_planted"} {
		filter := fanoutKey(key)
		if i := strings.LastIndexByte(key, '.'); i >= 0 {
			filter = fanoutKey(key[:i+1] + ">")
		}
		if key == native.AnsweredKeyPrefix+testMarkOwner+".ses_planted" {
			filter = fanoutKey(native.AnsweredKeyPrefix + ">")
		}
		rows = append(rows, row{"a " + key + " key planted in envoy_fanout", func(r *Reading) { r.plant(filter, fanoutKey(key)) }, "planted_keys", key})
	}
	for _, name := range ReplicaSeries() {
		rows = append(rows, row{"a fan-out target missing " + name, func(r *Reading) {
			samples := r.Series[Selector{Name: name, Labels: map[string]string{jobLabel: fanoutJob}}.String()].Samples
			r.answer(name, fanoutJob, samples[:2]...)
		}, "series." + name, fanoutTargets()[2]})
	}
	for _, name := range PartitionSeries() {
		rows = append(rows, row{"a partition missing " + name, func(r *Reading) {
			samples := r.Series[Selector{Name: name, Labels: map[string]string{jobLabel: fanoutJob}}.String()].Samples
			r.answer(name, fanoutJob, samples[:1]...)
		}, "series." + name, "partition 1"})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := passingReading()
			row.fault(&r)
			report := Judge(r)
			if report.Passed() {
				t.Errorf("the report passed: %+v", report.Checks)
			}
			c, ok := checkOf(report, row.check)
			if !ok || c.Result != Fail {
				t.Fatalf("check %s is %+v (found %t), want failed; failed: %v", row.check, c, ok, failedChecks(report))
			}
			if !strings.Contains(c.Detail, row.detail) {
				t.Errorf("check %s's detail %q does not name %q", row.check, c.Detail, row.detail)
			}
		})
	}

	t.Run("the planted keys with the marks-on object present", func(t *testing.T) {
		r := passingReading()
		r.Object = ObjectPresent
		r.plant("$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+">", "$KV."+native.MarksBucket+".mark.ses_planted")
		r.plant(fanoutKey(native.WakeKeyKey), fanoutKey(native.WakeKeyKey))
		r.plant(fanoutKey(native.MarkCopyKeyPrefix+">"), fanoutKey(native.MarkCopyKeyPrefix+"ses_planted"))
		report := Judge(r)
		if !report.Passed() {
			t.Errorf("the report failed: %v", failedChecks(report))
		}
		if report.MarksOnObject != (ObjectReport{Name: testObject, State: ObjectPresent}) {
			t.Errorf("marks_on_object is %+v, want %s present", report.MarksOnObject, testObject)
		}
	})

	t.Run("the marks-on object's state and name", func(t *testing.T) {
		r := passingReading()
		r.Object, r.ObjectErr = ObjectUnreadable, errors.New("503")
		report := Judge(r)
		if report.MarksOnObject != (ObjectReport{Name: testObject, State: ObjectUnreadable}) {
			t.Errorf("marks_on_object is %+v, want %s unreadable", report.MarksOnObject, testObject)
		}
		if report.AppliedCommit != testCommit || !slices.Equal(report.Owners, []Owner{testOwner}) {
			t.Errorf("the report names commit %s and owners %+v, want %s and the controller", report.AppliedCommit, report.Owners, testCommit)
		}
	})

	t.Run("each refused input fails its check", func(t *testing.T) {
		for _, name := range []string{InputOwnerServes, InputOwnerServesLabel, InputHubRelease, InputPopulation, InputHostUsers, InputMarkOwners, InputMarksOnObject} {
			r := passingReading()
			r.Inputs.Refused = []Refusal{{Name: name, Detail: "given at commit 89abcdef, not the applied one"}}
			report := Judge(r)
			if c, ok := checkOf(report, name); report.Passed() || !ok || c.Result != Fail || !strings.Contains(c.Detail, "89abcdef") {
				t.Errorf("a refused %s: passed %t, check %+v (found %t)", name, report.Passed(), c, ok)
			}
		}
	})

	t.Run("a report with a failed check never passes", func(t *testing.T) {
		report := Report{Checks: []Check{{Name: "a", Result: Pass}, {Name: "b", Result: Fail}}}
		if report.Passed() {
			t.Errorf("a report with a failed check passed")
		}
		if (Report{Checks: []Check{{Name: "a", Result: Pass}}}).Passed() != true {
			t.Errorf("a report whose every check passed did not pass")
		}
	})
}

// With the controller's state off, the read runs every check that needs no owner, passes with
// owners empty, and runs no owner check.
func TestJudgePassesAnOffStackWithNoOwners(t *testing.T) {
	t.Parallel()
	r := passingReading()
	r.Inputs.Owners = Owners{{Owner: testOwner, On: false}}
	r.Owners = nil
	report := Judge(r)
	if !report.Passed() {
		t.Errorf("the off stack failed: %v", failedChecks(report))
	}
	if report.Owners == nil || len(report.Owners) != 0 {
		t.Errorf("owners is %#v, want empty", report.Owners)
	}
	for _, c := range report.Checks {
		if strings.HasPrefix(c.Name, "owner.") {
			t.Errorf("an owner check ran: %+v", c)
		}
	}
	for _, name := range []string{"store_room.envoy_session_ends", "store_settings.envoy_session_marks", "end_readers", "planted_keys", "fanout_owner_lanes"} {
		if c, ok := checkOf(report, name); !ok || c.Result != Pass {
			t.Errorf("the owner-free check %s is %+v (found %t), want passed", name, c, ok)
		}
	}
}
