package envoyload

import (
	"slices"
	"strings"
)

// everyRun is where a value may change in the record of each run that carried a load. The run file of a
// control, or a check, names the records of its own alone.
const everyRun = ""

type mayChangeValue struct{ in, path, how, why string }

var valuesThatMayChange = []mayChangeValue{
	{everyRun, "/job/uid", howChanged, "The worker cluster gives its Job a uid of its own, and the Job's record holds the manager's."},
	{everyRun, "job /metadata/uid", howChanged, "The manager gives its Job a uid of its own, and the record holds the worker cluster's."},
	{everyRun, "/builds/*/binary_sha256", howChanged, "Only the machine that built a binary hashes it. The commit or digest beside it is held to the run file."},
	{everyRun, "/harness/loadgen_sha256", howChanged, "Only the machine that built the driver hashes it. The harness commit beside it is held to the Job."},
	{everyRun, "/harness/go_version", howChanged, "The harness commit pins the toolchain, and the commit is held to the Job."},
	{everyRun, "/harness/prometheus/archive_sha256", howChanged, "The driver refuses each archive but the one that the harness commit pins, and the commit is held to the Job."},
	{everyRun, "/harness/prometheus/version", howTogether, "The harness commit pins the version, and the commit is held to the Job. The two places are held to each other."},
	{everyRun, "/evaluator/prometheus_version", howTogether, "The harness commit pins the version, and the commit is held to the Job. The two places are held to each other."},
	{everyRun, "/cluster/config_sha256", howChanged, "The servers' configuration names ports and folders of the pod that nothing else records."},
	{everyRun, "/phases/*/load/waited/bound", howChanged, "How many actions waited for a free worker. One that never began is in not_started, which is held."},
	{everyRun, "/phases/*/load/waited/turn", howChanged, "How many actions waited for the one before them. One that never began is in not_started, which is held."},
	{everyRun, "/phases/*/load/waited/turn", howEmptied, "How many actions waited for the one before them. One that never began is in not_started, which is held."},
	{everyRun, "/phases/*/recipient_transcripts/*/ReplySubject", howChanged, "The NATS client makes a new inbox for each answer, and nothing else names it."},
	{everyRun, "/phases/*/service_consumers/consumers/*/samples", howChanged, "A drain reads its consumer until nothing waits there and stores the last of those reads alone. The count is held to at least the stored reads."},
	{everyRun, "/phases/*/stream_reads/stand_in/bytes", howChanged, "A stand-in reads messages that no session follows. The record holds how many there are of each subject, and not their sizes. No total holds a stand-in's bytes."},
	{everyRun, "run file /settle/bound", howChanged, "This record holds no loss and each of its phases settled inside the bound, so a longer bound decides nothing here. TestALossJudgedWithALongerSettleDoesNotPass judges a record with a loss."},
	{everyRun, "/phases/*/load/lag/{}/max_ms", howChanged, "How late the scheduler began a session's start or end (churn) or a service's fetch. No request of it is stored with the time at which it was due. The lags of messages and webhooks are worked out again from their requests."},
	{everyRun, "/phases/*/load/lag/{}/max_ms", howTogether, "How late the scheduler began a session's start or end (churn) or a service's fetch. No request of it is stored with the time at which it was due. The lags of messages and webhooks are worked out again from their requests."},
	{everyRun, "/phases/*/load/lag/{}/p50_ms", howTogether, "How late the scheduler began a session's start or end (churn) or a service's fetch. No request of it is stored with the time at which it was due. The lags of messages and webhooks are worked out again from their requests."},
	{everyRun, "/phases/*/load/lag/{}/p99_ms", howTogether, "How late the scheduler began a session's start or end (churn) or a service's fetch. No request of it is stored with the time at which it was due. The lags of messages and webhooks are worked out again from their requests."},
	{everyRun, "/phases/*/tcp_counters/start/tcp/{}", howChanged, "The kernel's own count for the pod's network, which nothing else reads. A counter that falls is held, and so is a setting that differs between the two reads."},
	{everyRun, "/phases/*/tcp_counters/start/tcp/{}", howEmptied, "The kernel's own count for the pod's network, which nothing else reads. A counter that falls is held, and so is a setting that differs between the two reads."},
	{everyRun, "/phases/*/tcp_counters/start/tcp/{}", howTogether, "The kernel's own count for the pod's network, which nothing else reads. A counter that falls is held, and so is a setting that differs between the two reads."},
	{everyRun, "/phases/*/tcp_counters/start/tcp_ext/{}", howChanged, "The kernel's own count for the pod's network, which nothing else reads. A counter that falls is held, and so is a setting that differs between the two reads."},
	{everyRun, "/phases/*/tcp_counters/start/tcp_ext/{}", howEmptied, "The kernel's own count for the pod's network, which nothing else reads. A counter that falls is held, and so is a setting that differs between the two reads."},
	{everyRun, "/phases/*/tcp_counters/start/tcp_ext/{}", howTogether, "The kernel's own count for the pod's network, which nothing else reads. A counter that falls is held, and so is a setting that differs between the two reads."},
	{everyRun, "/phases/*/tcp_counters/end/tcp/{}", howChanged, "The kernel's own count for the pod's network, which nothing else reads. A counter that falls is held, and so is a setting that differs between the two reads."},
	{everyRun, "/phases/*/tcp_counters/end/tcp/{}", howTogether, "The kernel's own count for the pod's network, which nothing else reads. A counter that falls is held, and so is a setting that differs between the two reads."},
	{everyRun, "/phases/*/tcp_counters/end/tcp_ext/{}", howChanged, "The kernel's own count for the pod's network, which nothing else reads. A counter that falls is held, and so is a setting that differs between the two reads."},
	{everyRun, "/phases/*/tcp_counters/end/tcp_ext/{}", howTogether, "The kernel's own count for the pod's network, which nothing else reads. A counter that falls is held, and so is a setting that differs between the two reads."},
	{everyRun, "/phases/*/recipient_transcripts/*/EventID", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{everyRun, "/phases/*/stored_messages/*/EventID", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{everyRun, "/recipient_changes/follows/unfollow/session_id", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{everyRun, "/recipient_changes/follows/unfollow/topics/*", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{everyRun, "/phases/*/registration_transcripts/*/SessionID", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{everyRun, "/phases/*/session_stops/*/session_id", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{everyRun, "/recipient_changes/follows/follow/session_id", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{everyRun, "/recipient_changes/follows/stop/session_id", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{everyRun, "/phases/*/registration_transcripts/*/ClientInstanceID", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{everyRun, "/phases/*/registration_transcripts/*/DeliveryEpoch", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{everyRun, "/phases/*/session_stops/*/client_instance_id", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{everyRun, "/phases/*/registration_transcripts/*/Topics/*", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{everyRun, "/recipient_changes/follows/follow/topics/*", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/duration", howChanged, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/name", howChanged, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/ramp", howChanged, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/ramp", howEmptied, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/ramp", howRemoved, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/scale", howChanged, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /seed", howChanged, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /programs/*/generations/*/inbox_prefix", howChanged, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /programs/*/generations/*/instance_id", howChanged, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /programs/*/generations/*/instance_id", howTogether, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /programs/*/generations/*/nats_user", howChanged, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /programs/*/generations/*/nats_user", howTogether, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/axes", howRemoved, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/axes/live_sessions", howChanged, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/axes/live_sessions", howRemoved, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/axes/live_sessions", howTogether, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/axes/question_map_per_s", howChanged, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/axes/question_map_per_s", howEmptied, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/axes/question_map_per_s", howRemoved, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/axes/question_map_per_s", howTogether, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/axes/registrations_per_s", howChanged, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/axes/registrations_per_s", howRemoved, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/axes/registrations_per_s", howTogether, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/axes/roles_held", howChanged, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/axes/roles_held", howRemoved, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/axes/roles_held", howTogether, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/axes/session_starts_and_ends_per_min", howChanged, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/axes/session_starts_and_ends_per_min", howRemoved, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /phases/*/axes/session_starts_and_ends_per_min", howTogether, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /programs/*/machine_id", howTogether, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /session_assignment/*/machine_id", howTogether, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /programs/*/mode", howEmptied, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /programs/*/mode", howRemoved, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
}

func (r *shortRun) mayChange(check, input string, c valueChange, excused map[mayChangeValue]bool) bool {
	return !slices.ContainsFunc(strings.Split(c.path, " = "), func(place string) bool {
		i := slices.IndexFunc(valuesThatMayChange, func(v mayChangeValue) bool {
			return v.path == input+place && v.how == c.how && (v.in == everyRun && r.whole.LoadSections != nil || v.in == check || v.in == r.file)
		})
		if i >= 0 {
			excused[valuesThatMayChange[i]] = true
		}
		return i < 0
	})
}
