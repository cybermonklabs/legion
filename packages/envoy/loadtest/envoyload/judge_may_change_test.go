package envoyload

import (
	"slices"
	"strings"
)

type mayChangeValue struct{ in, path, how, why string }

var valuesThatMayChange = []mayChangeValue{
	{"h-v-job", "/job/uid", howChanged, "The worker cluster gives its Job a uid of its own, and the Job's record holds the manager's."},
	{"h-v-job", "job /metadata/uid", howChanged, "The manager gives its Job a uid of its own, and the record holds the worker cluster's."},
	{"h-v-job", "/builds/*/binary_sha256", howChanged, "Only the machine that built a binary hashes it. The commit or digest beside it is held to the run file."},
	{"h-v-job", "/harness/loadgen_sha256", howChanged, "Only the machine that built the driver hashes it. The harness commit beside it is held to the Job."},
	{"h-v-job", "/harness/go_version", howChanged, "The harness commit pins the toolchain, and the commit is held to the Job."},
	{"h-v-job", "/harness/prometheus/archive_sha256", howChanged, "The driver refuses each archive but the one that the harness commit pins, and the commit is held to the Job."},
	{"h-v-job", "/harness/prometheus/version", howTogether, "The harness commit pins the version, and the commit is held to the Job. The two places are held to each other."},
	{"h-v-job", "/evaluator/prometheus_version", howTogether, "The harness commit pins the version, and the commit is held to the Job. The two places are held to each other."},
	{"h-v-job", "/cluster/config_sha256", howChanged, "The servers' configuration names ports and folders of the pod that nothing else records."},
	{"h-v-job", "/phases/*/load/lag", howFilled, "The scheduler alone knows when an action was due. One that began too late to count is in not_started, which is held."},
	{"h-v-job", "/phases/*/load/waited/bound", howChanged, "How many actions waited for a free worker. One that never began is in not_started, which is held."},
	{"h-v-job", "/phases/*/load/waited/turn", howChanged, "How many actions waited for the one before them. One that never began is in not_started, which is held."},
	{"h-v-job", "/phases/*/recipient_transcripts/*/ReplySubject", howChanged, "The listener's random address for one answer. Its inbox is held to the session."},
	{"h-v-job", "/phases/*/recipient_transcripts/*/ReplySubject", howTogether, "The listener's random address for one answer. Its inbox is held to the session."},
	{"h-v-job", "/phases/*/recipient_transcripts/*/StreamID", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{"h-v-job", "/phases/*/registration_transcripts/*/ConsumerStart", howChanged, "The listener's own answer. What the consumer then delivered is in the frames, which are held."},
	{"h-v-job", "/phases/*/session_stops/*/delete/took_ms", howChanged, "One millisecond more. A time longer than the stop itself fails."},
	{"h-v-job", "/phases/*/stored_messages/*/SenderSession", howFilled, "Who sent a message. No count of R3 and no clause depends on it."},
	{"h-v-job", "/processes/postgres/tree_processes", howChanged, "How many processes Postgres had at one sample. It is held to more than the postmaster alone."},
	{"h-v-job", "run file /settle/bound", howChanged, "The longest time that a phase may take to settle. Each settle is held to it, and one inside a bound is inside a longer one."},
	{"h-v-job", "/phases/*/registration_transcripts/*/SessionID", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{"h-v-job", "/phases/*/session_stops/*/session_id", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{"h-v-job", "/recipient_changes/follows/follow/session_id", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{"h-v-job", "/recipient_changes/follows/stop/session_id", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{"h-v-job", "/phases/*/registration_transcripts/*/ClientInstanceID", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{"h-v-job", "/phases/*/registration_transcripts/*/DeliveryEpoch", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{"h-v-job", "/phases/*/session_stops/*/client_instance_id", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{"h-v-job", "/phases/*/recipient_transcripts/*/Subject", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{"h-v-job", "/phases/*/registration_transcripts/*/Topics/*", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{"h-v-job", "/phases/*/stored_messages/*/Subject", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
	{"h-v-job", "/recipient_changes/follows/follow/topics/*", howTogether, "A new name in each of its places. They are held to each other, and a new name in all of them states the same facts."},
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
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /programs/*/machine_id", howTogether, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /session_assignment/*/machine_id", howTogether, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /programs/*/mode", howEmptied, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
	{"runs/controls/h-v-job-no-such-digest.yaml", "run file /programs/*/mode", howRemoved, "The build failed before the run used this setting, so the record holds nothing that rests on it."},
}

func (r *shortRun) mayChange(check, input string, c valueChange, excused map[mayChangeValue]bool) bool {
	return !slices.ContainsFunc(strings.Split(c.path, " = "), func(place string) bool {
		i := slices.IndexFunc(valuesThatMayChange, func(v mayChangeValue) bool {
			return v.path == input+place && v.how == c.how && (v.in == check || v.in == r.file)
		})
		if i >= 0 {
			excused[valuesThatMayChange[i]] = true
		}
		return i < 0
	})
}
