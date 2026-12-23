package topology

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

// fanoutLeadCommit is the commit of fan-out's code, on legion/INFRA-8633, whose size tests, fixed
// settings and writes give every number of INFRA-8633's rows. That line's
// packages/envoy/topology/fixed_infra-8633.go declares fan-out's stores; its listenerwire and
// listenerwire/native, which declare their encoded maxima, are not on this branch, and this package
// imports neither, so each number is copied here with the test or the code that states it.
const fanoutLeadCommit = "ec50ed419ca97b98c21218e7107279fb590353d0"

// fanoutSizesReadAt is when fan-out's size tests ran at fanoutLeadCommit and printed the encoded
// maxima below, or held them as their constants.
var fanoutSizesReadAt = time.Date(2026, 12, 23, 14, 16, 45, 0, time.UTC)

// The names of fan-out's buckets, and of the three streams of other owners that hold fan-out's
// records, as fanoutLeadCommit names them.
const (
	fanoutState    = "envoy_fanout"
	fanoutLiveness = "envoy_fanout_liveness"
	fanoutControl  = "ENVOY_CONTROL"
	fanoutMailbox  = "ENVOY_MAILBOXES"
)

// The times of fan-out's stores and writes at fanoutLeadCommit: the liveness bucket's age (twice
// the five-second renewal), ENVOY_CONTROL's age (fixed_infra-8633.go's controlAge), the period of
// each owner's fence refresh (store.FenceRefreshEvery) and of partition 0's authority pass
// (store.AuthorityPassEvery), and the life of a settled nonce key's purge marker
// (store's nonceMarkerTTL).
const (
	fanoutLivenessTTL       = 10 * time.Second
	fanoutControlRetention  = 48 * time.Hour
	fanoutFenceRefreshEvery = 24 * time.Hour
	fanoutPassEvery         = 30 * time.Second
	fanoutNonceMarkerTTL    = time.Second
)

// fanoutValue is one record's value or body as fan-out's rows count it: its encoded maximum, its
// source, and the size test at fanoutLeadCommit that prints it, or that holds the largest encoding
// equal to it where it prints nothing on a pass; test is empty for a value no test there prints.
type fanoutValue struct {
	bytes        int
	source, test string
}

// The values of fan-out's records. The context state's is delivery spec v63's production bound,
// which carries the resolver's hold fields that the encoding at fanoutLeadCommit does not hold yet.
var (
	fanoutOwner           = fanoutValue{587, "listenerwire.FanoutOwnerMaxBytes, which TestTheLargestFanoutOwnerEncodesWithinItsStatedBytes (listenerwire/fanout_live_test.go) holds the largest owner's encoding equal to, in the phase damaged with its damaged record at its longest; the test passes and prints nothing", "TestTheLargestFanoutOwnerEncodesWithinItsStatedBytes"}
	fanoutCheckpoint      = fanoutValue{1780, `TestTheLargestFanoutCheckpointEncodesWithinItsStatedBytes (listenerwire/fanout_live_test.go) prints "the largest checkpoint encodes to 1780 bytes"`, "TestTheLargestFanoutCheckpointEncodesWithinItsStatedBytes"}
	fanoutNonce           = fanoutValue{74, `TestTheLargestFanoutNonceEncodesWithinItsStatedBytes (listenerwire/fanout_live_test.go) prints "the largest nonce encodes to 74 bytes"`, "TestTheLargestFanoutNonceEncodesWithinItsStatedBytes"}
	fanoutContextState    = fanoutValue{34760, `34,760 B, FanoutContextState's production bound under delivery spec v63 (this issue's architect, Envoy 2026-12-21T19:00Z), which carries the resolver's hold fields; not the 34,605 B that TestTheLargestFanoutContextStateEncodesWithinItsStatedBytes (listenerwire/fanout_live_test.go) at ` + fanoutLeadCommit + ` prints for the prototype code's encoding`, ""}
	fanoutAuthorityState  = fanoutValue{1047552, `TestTheLargestFanoutAuthorityStateEncodesWithinItsStatedBytes (listenerwire/fanout_live_test.go) prints "the largest authority state holds 80572 keys and encodes to 1047552 bytes"`, "TestTheLargestFanoutAuthorityStateEncodesWithinItsStatedBytes"}
	fanoutLivenessValue   = fanoutValue{290, "listenerwire.FanoutLivenessMaxBytes, which TestTheLargestFanoutLivenessEncodesWithinItsStatedBytes (listenerwire/fanout_live_test.go) holds the largest liveness value's encoding equal to; the test passes and prints nothing", "TestTheLargestFanoutLivenessEncodesWithinItsStatedBytes"}
	fanoutFence           = fanoutValue{339, "listenerwire.FanoutFenceMaxBytes, which TestTheLargestFanoutFenceEncodesWithinItsStatedBytes (listenerwire/fanout_live_test.go) holds the largest fence's encoding equal to; the test passes and prints nothing", "TestTheLargestFanoutFenceEncodesWithinItsStatedBytes"}
	fanoutAuthorityRecord = fanoutValue{6194, `TestTheLargestAuthorityRecordAndIndexEncodeBelowTheSourceLimitFloor (listenerwire/catchup_live_test.go) prints "the largest authority record encodes to 6194 bytes"`, "TestTheLargestAuthorityRecordAndIndexEncodeBelowTheSourceLimitFloor"}
	fanoutAuthorityIndex  = fanoutValue{69623, `TestTheLargestAuthorityRecordAndIndexEncodeBelowTheSourceLimitFloor (listenerwire/catchup_live_test.go) prints "the largest authority index, 400 keys of 140 bytes, to 69623"`, "TestTheLargestAuthorityRecordAndIndexEncodeBelowTheSourceLimitFloor"}
	fanoutPass            = fanoutValue{53350, `TestTheLargestAuthorityRecordAndIndexEncodeBelowTheSourceLimitFloor (listenerwire/catchup_live_test.go) prints "pass framing with 256 longest project lines: 53350 bytes"`, "TestTheLargestAuthorityRecordAndIndexEncodeBelowTheSourceLimitFloor"}
	fanoutRetirement      = fanoutValue{2046, `TestTheLargestCatchupContextValuesEncodeWithinTheirStatedBytes (listenerwire/catchup_live_test.go) prints "the largest abandoned creation, sync record and owner's retirement request encode to 57, 50 and 2046 bytes", below the decoder's bound listenerwire.CatchupOwnerRetirementRequestMaxBytes, 23,735`, "TestTheLargestCatchupContextValuesEncodeWithinTheirStatedBytes"}
	fanoutMarkerBody      = fanoutValue{0, "none: a purge marker has no value (store's purgeSettledNoncesLocked)", ""}
	fanoutValidationBody  = fanoutValue{0, "none: a validation record has an empty body (store's storeValidation)", ""}
)

// fanoutAuthorityKeyBytes is the longest authority key, <owner>.<repo> at GitHub's longest names,
// which TestTheLargestAuthorityRecordAndIndexEncodeBelowTheSourceLimitFloor prints as "400 keys of
// 140 bytes".
const fanoutAuthorityKeyBytes = 140

// The longest parts of fan-out's subjects at fanoutLeadCommit: a session id
// (native.NativeSessionIDMaxBytes), a context id and a copy id (native.ContextID's and native.CopyID's
// hex SHA-256) and a project key (native.ProjectKeyMaxBytes).
const (
	fanoutSessionIDBytes  = 1905
	fanoutContextIDBytes  = 64
	fanoutCopyIDBytes     = 64
	fanoutProjectKeyBytes = 10
)

// fanoutContextCap is the context cap, the most contexts of one session that a copy's header names,
// and fanoutContextCapSource its source.
const (
	fanoutContextCap       = 8
	fanoutContextCapSource = "the context cap, which INFRA-7055's architect set at 8 on 2026-12-20 (dispatch://INFRA-8632/comment/ff4d780d-48de-4c81-bc68-4781875f506f; dispatch://INFRA-8633/comment/60cc5c05-877b-4bd6-b77c-b252623614c2) and INFRA-7052's storage table holds, from which ENVOY_MAILBOXES' max_msg_size of 93,085 B follows"
)

// fanoutCopyHeaderBytes is native.CopyHeaderMaxBytes(fanoutContextCap) at fanoutLeadCommit, the
// most bytes of the header block of a record on a session mailbox subject: the larger of
// native.FanoutCopyHeaderMaxBytes(8), 4,778 + 26 + 65 × 8 − 1, and native.RoleCopyHeaderMaxBytes,
// 4,496. fanoutMailboxSubjectBytes is the longest session mailbox subject:
// native.SessionMailboxPrefix, a session id, a dot and a context id.
const (
	fanoutCopyHeaderBytes     = 5323
	fanoutMailboxSubjectBytes = len("notifications.envoy.mailbox.session.") + fanoutSessionIDBytes + 1 + fanoutContextIDBytes
)

// fanoutMailboxRecordBytes is the stored bytes of a record with no body on a session mailbox
// subject at fanoutContextCap: a marker's whole record, and a session copy's bytes beyond its body.
func fanoutMailboxRecordBytes() int {
	return recordBytes(fanoutMailboxSubjectBytes, fanoutCopyHeaderBytes, 0)
}

// fanoutMailboxRecordSource is where fanoutMailboxRecordBytes comes from.
func fanoutMailboxRecordSource() string {
	return fmt.Sprintf("its subject `notifications.envoy.mailbox.session.<sid>.<ctx>`, at most %d B; a header block of %d B, native.CopyHeaderMaxBytes(%d) at %s, the larger of native.FanoutCopyHeaderMaxBytes(%d), 4,778 + 26 + 65 × %d − 1, and native.RoleCopyHeaderMaxBytes, 4,496, for %s; and nats-server 2.15.3's file-store framing (recordBytes), as fixed_infra-8633.go's fanoutMailboxMarkerStoredMaxBytes(cap) counts them",
		fanoutMailboxSubjectBytes, fanoutCopyHeaderBytes, fanoutContextCap, fanoutLeadCommit, fanoutContextCap, fanoutContextCap, fanoutContextCapSource)
}

// The longest values of fan-out's header lines at fanoutLeadCommit: a sequence, a uint64 in
// decimal; a partition below store.RouterSlot, a uint32 in decimal; a state batch's id
// (internal/id.New, 16 random bytes in hex) and sequence (store's maxBatchMessages, nats-server's
// atomic batch limit of 1,000 messages); and a stream identity (native.StreamIDMaxBytes, 64).
var (
	fanoutSeqMax       = strconv.FormatUint(math.MaxUint64, 10)
	fanoutPartitionMax = strconv.FormatUint(math.MaxUint32-1, 10)
	fanoutBatchID      = strings.Repeat("f", 32)
	fanoutBatchSeqMax  = strconv.Itoa(1000)
	fanoutStreamIDMax  = strings.Repeat("s", 64)
)

// fanoutHeaderBytes is the bytes of a NATS header block of lines, each "Name: value": the version
// line, each line and its CRLF, and the closing CRLF, as kvUpdateHeader counts its one line.
func fanoutHeaderBytes(lines []string) int {
	if len(lines) == 0 {
		return 0
	}
	n := len("NATS/1.0\r\n") + len("\r\n")
	for _, line := range lines {
		n += len(line) + len("\r\n")
	}
	return n
}

// fanoutStateBatch are the header lines of the last value of one of an owner's state batches on
// envoy_fanout (store's commitBatchSequence): the batch's id and sequence, the stream, the owner
// key's revision on its subject, and the commit, which only the batch's last message carries: a
// checkpoint, a re-store's nonce key or a purge marker.
func fanoutStateBatch() []string {
	return append(fanoutStateEntry(), "Nats-Batch-Commit: 1")
}

// fanoutStateEntry are the header lines of a value that an owner's state batch writes before the
// checkpoint, the batch's last message (store's Owner.commitLocked): a context state, an authority
// state or a router's context view, none of which carries the commit.
func fanoutStateEntry() []string {
	return []string{
		"Nats-Batch-Id: " + fanoutBatchID,
		"Nats-Batch-Sequence: " + fanoutBatchSeqMax,
		"Nats-Expected-Stream: KV_" + fanoutState,
		"Nats-Expected-Last-Subject-Sequence: " + fanoutSeqMax,
		"Nats-Expected-Last-Subject-Sequence-Subject: $KV." + fanoutState + ".owner." + fanoutPartitionMax,
	}
}

// fanoutOwnerKeyBatch are the header lines of an owner key as the batch that creates it after its
// partition's checkpoint stores it (store's createOwnerKey): the batch's id and sequence, the
// stream, the last sequence of the key's own subject, which needs no subject line, and the commit.
func fanoutOwnerKeyBatch() []string {
	return []string{
		"Nats-Batch-Id: " + fanoutBatchID,
		"Nats-Batch-Sequence: " + fanoutBatchSeqMax,
		"Nats-Expected-Stream: KV_" + fanoutState,
		"Nats-Expected-Last-Subject-Sequence: " + fanoutSeqMax,
		"Nats-Batch-Commit: 1",
	}
}

// fanoutConditional are the header lines of a write conditional on its subject's last sequence in
// stream (bus.Client.PublishIfLastSubjectSequence), and, where fence is not empty, on that fence
// subject's in place of its own: a fence version's, or a record a fence guards (store's fencedWrite).
func fanoutConditional(stream, fence string) []string {
	lines := []string{"Nats-Expected-Stream: " + stream, "Nats-Expected-Last-Subject-Sequence: " + fanoutSeqMax}
	if fence != "" {
		lines = append(lines, "Nats-Expected-Last-Subject-Sequence-Subject: "+fence)
	}
	return lines
}

// fanoutRecord is the Size of a term: one record of subjectBytes of subject, the header block of
// header and value in nats-server's file store (recordBytes), with the source of each part, and
// the query and time of the size test that printed value where one did.
func fanoutRecord(subject string, subjectBytes int, header []string, value fanoutValue) Number {
	names := make([]string, len(header))
	for i, line := range header {
		names[i], _, _ = strings.Cut(line, ":")
	}
	headerBytes := fanoutHeaderBytes(header)
	n := Number{Value: strconv.Itoa(recordBytes(subjectBytes, headerBytes, value.bytes))}
	source := value.source
	if value.test != "" {
		source += " at " + fanoutLeadCommit
		n.Query = "go -C packages/envoy test -count=1 -tags natslive -v -run '^" + value.test + "$' ./listenerwire/"
		n.EvaluatedAt = fanoutSizesReadAt
	}
	n.Source = fmt.Sprintf("one record in nats-server 2.15.3's file store (recordBytes): the subject `%s`, at most %d B; a header block of %d B (%s); and a value of %d B, %s",
		subject, subjectBytes, headerBytes, strings.Join(names, ", "), value.bytes, source)
	return n
}

// fanoutTerm is one term of fan-out's storage: the stream that holds it, the term, and, for a term
// that grows with the partition count, its count on one partition, an integer, or empty with the
// issue that owes it. Such a term's Count stays owed until INFRA-8633's review selects the count
// (fanoutPartitions); FanoutTermsAt evaluates it at a given count.
type fanoutTerm struct {
	stream       string
	term         Term
	perPartition *Number
}

// fanoutPartitions is the Count of a term of perPartition on each partition.
func fanoutPartitions(perPartition Number) *Number {
	each := perPartition.Value + " (" + perPartition.Source + ")"
	if perPartition.Value == "" {
		each = "a count owed by " + perPartition.Owed
	}
	return &Number{Owed: "INFRA-8633: the partition count its review selects, times " + each + " on each partition"}
}

// partitioned is the term of stream that holds perPartition records on each partition.
func partitioned(stream string, term Term, perPartition Number) fanoutTerm {
	term.Count = fanoutPartitions(perPartition)
	return fanoutTerm{stream: stream, term: term, perPartition: &perPartition}
}

// The inputs no source holds yet, each owed by the issue whose read gives it.
const (
	owedQueries      = "packages/envoy/docs/queries/ at legion/INFRA-8286's bbff7b91b0905f120b388960ed3dbe06fca76966"
	owedInputsRule   = "dispatch://INFRA-8633/comment/b478bbd3-12e8-48cd-b4fc-6d417d4a230b; this issue's architect, Envoy 2026-12-23T14:22Z"
	owedMeasuredDay  = "over the measured day, the one day every input reads: INFRA-7049's own day, a complete UTC day among its seven that its flags do not exclude, with the 72 hours before it covered and no native session running in it or in those 72 hours; each kept-copy dead letter of a sender notice is taken out (" + owedInputsRule + ")"
	owedAbsent       = "INFRA-8286: A, the absent population, the sessions absent within the 72-hour absence bound (protocol.AbsenceLimit), from R10's registration and relay-socket records over the measured day and the 72 hours before it: a session is present at a minute where it has an accepted registration within SessionLiveWindow (300 s) before that minute, or an open relay socket, and where those records leave a span unproven, a read of the session registry repeated over that span stands in, with updated_at as the last registration (" + owedInputsRule + ")"
	owedPerSession   = "INFRA-7049: c, the contexts of each session, its traffic reading's row T15, which it sets from dispatch://INFRA-8632/artifact/context-cap-reading-md@v1, whose connections per live session (p50 1, p99 1, at most 3) bound the contexts of each session from above"
	owedContexts     = owedAbsent + "; " + owedPerSession + "; and the live sessions at ten times, the profile's live-sessions axis (dispatch://INFRA-8500/spec#b-h-profiles). The count is 10 × c × (the live sessions + A)"
	owedCopies       = "INFRA-8286: the largest session-recipient count of a source in κ_f, the subject-family histogram of session recipients, a part still to be added to recipients.sql in " + owedQueries + ", read " + owedMeasuredDay + "; that count times " + fanoutContextCapSource + ", is C, the most copies of one source. A partition holds at most Batch decided sources above its committed checkpoint (decision 30), Batch = 256, the run record's ENVOY_FANOUT_BATCH (scan.DefaultBatch at " + fanoutLeadCommit + "), so its live nonce keys are at most Batch × C"
	owedMarkers      = "INFRA-8633: M, the largest number of checkpoint commits a partition makes in one second, which the deciding run's report measures at each tested count; and C, owed by " + owedCopies + ". Each purge leaves a marker that lives nonceMarkerTTL, 1 second, so a partition's markers are at most M × Batch × C"
	owedFamilyCopies = "INFRA-8286: κ_f, each subject family's copies to session recipients a second, recipients.sql's answer in " + owedQueries + " for session recipients only, " + owedMeasuredDay
	owedFamilyBytes  = "INFRA-8286: β_f, each subject family's body bytes copied to session recipients a second, weighted by session recipient, fanout_bytes.sql's answer in " + owedQueries + " over the same day, the same dead letters taken out (" + owedInputsRule + ")"
	owedTermsN       = "n, the envoy-listener Deployment's pod starts in its busiest 72 hours of the last 30 days, read in production with its query: T, a partition's owner terms, is at most 2 × 2 × n + 1"
	owedFenceStores  = "and F, the largest count of a partition's copy-fence stores other than refreshes and takeovers in one run, divided by that run's length in hours, which the deciding run's report measures at each tested count"
)

// fanoutTerms are every term of fan-out's storage at fanoutLeadCommit, by stream: INFRA-8633's two
// rows, envoy_fanout and envoy_fanout_liveness, then fan-out's parts of ENVOY_CONTROL,
// ENVOY_NOTIFICATIONS and ENVOY_MAILBOXES, which those streams' owners' rows take. They are the
// kinds of fixed_infra-8633.go's FanoutPersistedKinds at fanoutLeadCommit, with the session copies
// of ENVOY_MAILBOXES' session-copy part, catch-up's part of ENVOY_CONTROL and each bucket's hold
// barrier.
func fanoutTerms() []fanoutTerm {
	stateKV := "KV_" + fanoutState
	livenessKV := "KV_" + fanoutLiveness
	state := func(key string) string { return "$KV." + fanoutState + "." + key }
	batch, entry, ownerKey := fanoutStateBatch(), fanoutStateEntry(), fanoutOwnerKeyBatch()
	purge := append(fanoutStateBatch(), "KV-Operation: PURGE", "Nats-Rollup: sub", "Nats-TTL: "+fanoutNonceMarkerTTL.String())
	witnessed := append(fanoutStateBatch(), "Envoy-Checkpoint-Stored-Seq: "+fanoutSeqMax, "Envoy-Checkpoint-Stream-Id: "+fanoutStreamIDMax)
	contextBytes := len(state("context."+fanoutPartitionMax+".")) + fanoutSessionIDBytes + 1 + fanoutContextIDBytes
	routingBytes := len(state("routing.router.")) + fanoutSessionIDBytes + 1 + fanoutContextIDBytes
	nonceBytes := len(state("nonce."+fanoutPartitionMax+".")) + fanoutCopyIDBytes
	one := func(source string) *Number { return &Number{Value: "1", Source: source} }
	router := "the read-once layout's one router slot (store.RouterSlot); the scanning layout writes none, so 1 bounds either layout until the review selects one"
	copyFence := "notifications.envoy.fanout.owner."
	partitionZeroFence := copyFence + "0"
	controlFence := "notifications.envoy.control.fanout.fence.0"
	controlPass := "notifications.envoy.control.fanout.pass"
	pass := "notifications.envoy.authority.pass"
	index := "notifications.envoy.authority.index"
	authorityRecord := "notifications.envoy.authority.repository."
	retire := "notifications.envoy.retire."
	validation := "Envoy-Authority-Validation: " + fanoutSeqMax
	refreshes := int((notificationRetention + fanoutFenceRefreshEvery - 1) / fanoutFenceRefreshEvery)
	controlRefreshes := int((fanoutControlRetention + fanoutFenceRefreshEvery - 1) / fanoutFenceRefreshEvery)
	passRate := Rate{
		Number: Number{Value: "1/" + strconv.Itoa(int(fanoutPassEvery/time.Second)), Source: "partition 0's authority writer stores one pass each store.AuthorityPassEvery, " + fanoutPassEvery.String() + ", whatever the load, so at ten times as today"},
		Basis:  TenTimes,
	}
	return []fanoutTerm{
		partitioned(stateKV, Term{
			What:    "owner keys `owner.<partition>`",
			Size:    fanoutRecord(state("owner.<partition>"), len(state("owner."+fanoutPartitionMax)), ownerKey, fanoutOwner),
			History: oneRecordPerKey(),
		}, Number{Value: "1", Source: "store.OwnerKey: one owner key for each partition; its writes are the state batch that creates it and kv Update's revision-conditioned write, whose 71-byte header (kvUpdateHeader) is the smaller"}),
		partitioned(stateKV, Term{
			What:    "checkpoints `checkpoint.<partition>`",
			Size:    fanoutRecord(state("checkpoint.<partition>"), len(state("checkpoint."+fanoutPartitionMax)), witnessed, fanoutCheckpoint),
			History: oneRecordPerKey(),
		}, Number{Value: "1", Source: "store.CheckpointKey: one checkpoint for each partition, written in each state batch, a takeover's witnessed write carrying Envoy-Checkpoint-Stored-Seq and Envoy-Checkpoint-Stream-Id"}),
		partitioned(stateKV, Term{
			What:    "authority states `authority.<partition>.<project>`",
			Size:    fanoutRecord(state("authority.<partition>.<project>"), len(state("authority."+fanoutPartitionMax+"."))+fanoutProjectKeyBytes, entry, fanoutAuthorityState),
			History: oneRecordPerKey(),
		}, Number{
			Value:       "25",
			Source:      "N, the authority writer's projects: dispatch projects listed 25 projects (dispatch://INFRA-8633/comment/1418e289-26f1-4f7e-98ed-f935def6bd29, input 7), one state for each on each partition; it stands until fan-out's production instance names its project list (f-instance)",
			Query:       "dispatch projects",
			EvaluatedAt: time.Date(2026, 12, 20, 1, 51, 39, 0, time.UTC),
		}),
		{stream: stateKV, term: Term{
			What:    "context states `context.<partition>.<sid>.<ctx>`",
			Size:    fanoutRecord(state("context.<partition>.<sid>.<ctx>"), contextBytes, entry, fanoutContextState),
			Count:   &Number{Owed: owedContexts},
			History: oneRecordPerKey(),
		}},
		partitioned(stateKV, Term{
			What:    "nonce keys `nonce.<partition>.<copy id>`",
			Size:    fanoutRecord(state("nonce.<partition>.<copy id>"), nonceBytes, batch, fanoutNonce),
			History: oneRecordPerKey(),
		}, Number{Owed: owedCopies}),
		partitioned(stateKV, Term{
			What:    "purge markers of settled nonce keys",
			Size:    fanoutRecord(state("nonce.<partition>.<copy id>"), nonceBytes, purge, fanoutMarkerBody),
			History: oneRecordPerKey(),
		}, Number{Owed: owedMarkers}),
		{stream: stateKV, term: Term{
			What:    "the router's owner key owner.router",
			Size:    fanoutRecord(state("owner.router"), len(state("owner.router")), ownerKey, fanoutOwner),
			Count:   one(router),
			History: oneRecordPerKey(),
		}},
		{stream: stateKV, term: Term{
			What:    "the router's checkpoint checkpoint.router",
			Size:    fanoutRecord(state("checkpoint.router"), len(state("checkpoint.router")), witnessed, fanoutCheckpoint),
			Count:   one(router),
			History: oneRecordPerKey(),
		}},
		{stream: stateKV, term: Term{
			What:    "the router's context views `routing.router.<sid>.<ctx>`",
			Size:    fanoutRecord(state("routing.router.<sid>.<ctx>"), routingBytes, entry, fanoutContextState),
			Count:   &Number{Owed: "INFRA-8633: the layout its review selects; in the read-once layout one view for each context the router applies, " + owedContexts},
			History: oneRecordPerKey(),
		}},
		{stream: stateKV, term: holdBarrier(fanoutState)},

		partitioned(livenessKV, Term{
			What:    "liveness keys `<partition>`",
			Size:    fanoutRecord("$KV."+fanoutLiveness+".<partition>", len("$KV."+fanoutLiveness+"."+fanoutPartitionMax), []string{"Nats-Expected-Last-Subject-Sequence: " + fanoutSeqMax}, fanoutLivenessValue),
			History: oneRecordPerKey(),
		}, Number{Value: "1", Source: "store.LivenessKey: one key for each partition owner, renewed every 5 s by kv Update conditional on its revision, gone " + fanoutLivenessTTL.String() + " after its last write"}),
		{stream: livenessKV, term: Term{
			What:    "the router's liveness key router",
			Size:    fanoutRecord("$KV."+fanoutLiveness+".router", len("$KV."+fanoutLiveness+".router"), []string{"Nats-Expected-Last-Subject-Sequence: " + fanoutSeqMax}, fanoutLivenessValue),
			Count:   one(router),
			History: oneRecordPerKey(),
		}},
		{stream: livenessKV, term: holdBarrier(fanoutLiveness)},

		{stream: fanoutControl, term: Term{
			What:  "partition 0's control-fence versions",
			Size:  fanoutRecord(controlFence, len(controlFence), fanoutConditional(fanoutControl, ""), fanoutFence),
			Count: &Number{Owed: fmt.Sprintf("INFRA-8633: %s, over ENVOY_CONTROL's busiest %s, %s. Each version stays until ENVOY_CONTROL's age, since no write deletes one: %d daily refreshes (store.FenceRefreshEvery), T and F × 48 h", owedTermsN, fanoutControlRetention, owedFenceStores, controlRefreshes)},
		}},
		{stream: fanoutControl, term: Term{
			What: "partition 0's pass copies",
			Size: fanoutRecord(controlPass, len(controlPass), fanoutConditional(fanoutControl, controlFence), fanoutPass),
			Rate: &passRate,
			Hold: &Number{Value: strconv.Itoa(int(fanoutControlRetention / time.Second)), Source: "ENVOY_CONTROL's age, " + fanoutControlRetention.String() + ", which alone removes a message (fixed_infra-8633.go's ControlFixedSettings)"},
		}},
		{stream: fanoutControl, term: Term{
			What:  "validation records on the pass-copy subject",
			Size:  fanoutRecord(controlPass, len(controlPass), append(fanoutConditional(fanoutControl, ""), validation), fanoutValidationBody),
			Count: &Number{Owed: "INFRA-8633: V, one for each owner term of partition 0 and each identity change of either store, ENVOY_CONTROL or ENVOY_NOTIFICATIONS, taken in place, since Forget clears every tip (this issue's architect, Envoy 2026-12-21T10:12Z), over 48 hours: " + owedTermsN + ", and the deciding run's restores"},
		}},
		{stream: fanoutControl, term: Term{
			What:  "catch-up's records",
			Size:  Number{Owed: "INFRA-8632: catch-up's part, 512 × ((1,160 + 2,400) × 48 + 40 × n + 40) B with n the restores of ENVOY_CONTROL in 48 hours (INFRA-8632's architect, dispatch://INFRA-7180/comment/d9b46de1-a83d-4cd6-8cd5-6a6ee94d3359), which this table does not split into a record size and a count"},
			Count: &Number{Owed: "INFRA-8632: n, the restores of ENVOY_CONTROL in 48 hours, which catch-up's part takes"},
		}},

		partitioned(Stream, Term{
			What: "copy-fence versions `notifications.envoy.fanout.owner.<partition>`",
			Size: fanoutRecord(copyFence+"<partition>", len(copyFence+fanoutPartitionMax), fanoutConditional(Stream, ""), fanoutFence),
		}, Number{Owed: fmt.Sprintf("INFRA-8633: %s, %s. Each version stays until ENVOY_NOTIFICATIONS' age, since no write deletes one (decision 29): %d daily refreshes (store.FenceRefreshEvery), T and F × 72 h", owedTermsN, owedFenceStores, refreshes)}),
		{stream: Stream, term: Term{
			What:  "the router's copy-fence versions notifications.envoy.fanout.owner.router",
			Size:  fanoutRecord(copyFence+"router", len(copyFence+"router"), fanoutConditional(Stream, ""), fanoutFence),
			Count: &Number{Owed: fmt.Sprintf("INFRA-8633: the layout its review selects; in the read-once layout the router slot's %d daily refreshes, T and F × 72 h, counted as a partition's: %s, %s", refreshes, owedTermsN, owedFenceStores)},
		}},
		{stream: Stream, term: Term{
			What: "partition 0's pass records",
			Size: fanoutRecord(pass, len(pass), fanoutConditional(Stream, partitionZeroFence), fanoutPass),
			Rate: &passRate,
			Hold: &Number{Value: strconv.Itoa(int(notificationRetention / time.Second)), Source: "ENVOY_NOTIFICATIONS' age, " + notificationRetention.String() + " (notificationRetention); a takeover's repair copy is one of these records and adds none"},
		}},
		{stream: Stream, term: Term{
			What:  "repository authority records",
			Size:  fanoutRecord(authorityRecord+"<owner>.<repo>", len(authorityRecord)+fanoutAuthorityKeyBytes, fanoutConditional(Stream, partitionZeroFence), fanoutAuthorityRecord),
			Count: &Number{Owed: "INFRA-8633: R_auth, the keys' records stored over 72 hours: one for each change of a key's sets and one for each key with a set in force each 24 hours (protocol.AuthorityRewriteInterval), from the keys' count and their sets' rate of change, read in production"},
		}},
		{stream: Stream, term: Term{
			What:  "authority indexes",
			Size:  fanoutRecord(index, len(index), fanoutConditional(Stream, partitionZeroFence), fanoutAuthorityIndex),
			Count: &Number{Owed: "INFRA-8633: the indexes stored over 72 hours, one in each pass after a key's record changed, each 24-hour rewrite and each owner term of partition 0: the keys' sets' rate of change, read in production, and " + owedTermsN},
		}},
		{stream: Stream, term: Term{
			What:  "validation records on the authority subjects and the pass subject",
			Size:  fanoutRecord(authorityRecord+"<owner>.<repo>", len(authorityRecord)+fanoutAuthorityKeyBytes, append(fanoutConditional(Stream, ""), validation), fanoutValidationBody),
			Count: &Number{Owed: "INFRA-8633: K + 1 for each owner term of partition 0 and each writer hold that gives ENVOY_NOTIFICATIONS a new identity over 72 hours, K the key subjects proved or written in that term: " + owedTermsN + ", and the deciding run's restores"},
		}},
		{stream: Stream, term: Term{
			What:  "owners' retirement requests `notifications.envoy.retire.<partition>`",
			Size:  fanoutRecord(retire+"<partition>", len(retire+fanoutPartitionMax), fanoutConditional(Stream, copyFence+fanoutPartitionMax), fanoutRetirement),
			Count: &Number{Owed: owedAbsent + ", whose sessions' contexts each take one request once absent past the 72-hour bound, and one more each hour no retirement lands while the session stays absent; and " + owedPerSession},
		}},

		partitioned(fanoutMailbox, Term{
			What: "mailbox-fence versions `notifications.envoy.mailbox.fence.<partition>`",
			Size: fanoutRecord("notifications.envoy.mailbox.fence.<partition>", len("notifications.envoy.mailbox.fence."+fanoutPartitionMax), fanoutConditional(fanoutMailbox, ""), fanoutFence),
		}, Number{Value: "2", Source: "one version, and two while its owner replaces it, since the owner deletes the older version (store's install)"}),
		{stream: fanoutMailbox, term: Term{
			What:  "session copies `notifications.envoy.mailbox.session.<sid>.<ctx>`",
			Size:  Number{Owed: fmt.Sprintf("%s; a copy's bytes beyond its body are %d B: %s", owedFamilyBytes, fanoutMailboxRecordBytes(), fanoutMailboxRecordSource())},
			Count: &Number{Owed: fmt.Sprintf("%s; %s. The part is 10 × 259,200 × c × Σ_f (β_f + κ_f × %d), each copy kept 72 hours (native.FanoutCopyTTL)", owedFamilyCopies, owedPerSession, fanoutMailboxRecordBytes())},
		}},
		{stream: fanoutMailbox, term: Term{
			What: "mailbox markers `notifications.envoy.mailbox.session.<sid>.<ctx>`",
			Size: Number{
				Value:       strconv.Itoa(fanoutMailboxRecordBytes()),
				Source:      "one record in nats-server 2.15.3's file store (recordBytes) with no body, since a marker has none: " + fanoutMailboxRecordSource() + "; TestEveryPersistedFanoutKindHasACapacityTerm (topology/fixed_infra-8633_live_test.go) holds fanoutMailboxMarkerStoredMaxBytes(8) equal to 6,843 + 65 × 8 at " + fanoutLeadCommit + "; the test passes and prints nothing",
				Query:       "go -C packages/envoy test -count=1 -tags natslive -v -run '^TestEveryPersistedFanoutKindHasACapacityTerm$' ./topology/",
				EvaluatedAt: fanoutSizesReadAt,
			},
			Count: &Number{Owed: "INFRA-8633: 10 × (R_reg + R_ctx + R_rebuild + R_term + R_gap), the markers stored over 72 hours, each kept 72 hours (native.FanoutCopyTTL), as topology.FanoutPersistedKinds names each count at " + fanoutLeadCommit},
		}},
	}
}

// fanoutRowTerms are fanoutTerms' terms of stream, in their order.
func fanoutRowTerms(stream string) []Term {
	var terms []Term
	for _, f := range fanoutTerms() {
		if f.stream == stream {
			terms = append(terms, f.term)
		}
	}
	return terms
}

// FanoutTermsAt is each term of INFRA-8633's rows, and of fan-out's parts of ENVOY_CONTROL,
// ENVOY_NOTIFICATIONS and ENVOY_MAILBOXES, by stream, with the count of each term that grows with
// the partition count evaluated at partitions: that many times its count on one partition, or owed
// still where that is. The rows' own counts of such terms stay owed until INFRA-8633's review
// selects the count, and this states them at each count its search can select.
func FanoutTermsAt(partitions int) map[string][]Term {
	terms := map[string][]Term{}
	for _, f := range fanoutTerms() {
		term := f.term
		if each := f.perPartition; each != nil && each.Value != "" {
			n, err := strconv.Atoi(each.Value)
			if err != nil {
				panic(fmt.Sprintf("topology: the count on one partition of %s is %q, no integer", term.What, each.Value))
			}
			term.Count = &Number{
				Value:       strconv.Itoa(n * partitions),
				Source:      fmt.Sprintf("P = %d, × %d on each partition (%s)", partitions, n, each.Source),
				Query:       each.Query,
				EvaluatedAt: each.EvaluatedAt,
			}
		}
		terms[f.stream] = append(terms[f.stream], term)
	}
	return terms
}

// fanoutSizingSource is the rule of INFRA-8633's rows.
const fanoutSizingSource = "dispatch://INFRA-8633/artifact/plan-md, task f-caprows, over dispatch://INFRA-7052/spec#b-storage-bytes (R1): each term's largest record × its count at ten times × its history, ÷ 0.7, rounded up to a MiB, and the 64 MiB floor while a number of it is owed"

// rowsINFRA8633 are INFRA-8633's rows: fan-out's state and liveness buckets, with the settings
// fixed_infra-8633.go at fanoutLeadCommit declares. Each byte limit stays the 64 MiB floor while a
// number of its input is owed: the partition count, which INFRA-8633's review selects, and each
// input below. ENVOY_CONTROL's row is INFRA-7052's, with its recovery record and scrub (this
// issue's architect, Envoy 2026-12-21T19:55Z), so fan-out's part of it is terms alone.
func rowsINFRA8633() []Store {
	return []Store{
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:       fanoutState,
				History:      1,
				MaxValueSize: int32(fanoutAuthorityState.bytes),
				MaxBytes:     floorMaxBytes,
				Storage:      nats.FileStorage,
				Replicas:     3,
			},
			AllowAtomic: true,
			AllowMsgTTL: true,
			Owner:       "INFRA-8633",
			Writer:      "fan-out's partition owners and, in the read-once layout, its router (internal/fanout/store at " + fanoutLeadCommit + ")",
			WriteRule:   "each partition's owner.<partition>, checkpoint.<partition>, authority.<partition>.<project>, context.<partition>.<sid>.<ctx> and nonce.<partition>.<copy id>, and the router's owner.router, checkpoint.router and routing.router.<sid>.<ctx>, each written in an atomic state batch conditional on the owner key's revision; a settled nonce key leaves by a purge marker with a 1-second Nats-TTL",
			BackedUp:    true,
			Source:      "packages/envoy/topology/fixed_infra-8633.go at " + fanoutLeadCommit + ", FanoutStateFixedSettings: one history, no age, max_value_size the authority state's encoded maximum, the largest value, atomic batch publishes and per-message TTLs; backed up, since fan-out relies on the restore procedure after a restore of the bucket (this issue's architect, Envoy 2026-12-21T19:55Z); the byte limit is Sizing's floor while a number of it is owed",
			Sizing:      &Sizing{Terms: fanoutRowTerms("KV_" + fanoutState), Source: fanoutSizingSource},
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:       fanoutLiveness,
				History:      1,
				TTL:          fanoutLivenessTTL,
				MaxValueSize: int32(fanoutLivenessValue.bytes),
				MaxBytes:     floorMaxBytes,
				Storage:      nats.FileStorage,
				Replicas:     3,
			},
			Owner:     "INFRA-8633",
			Writer:    "fan-out's partition owners and, in the read-once layout, its router (internal/fanout/store at " + fanoutLeadCommit + ")",
			WriteRule: "one key for each partition, <partition>, and the router's, router, each renewed every 5 seconds by a write conditional on its revision and gone 10 seconds after its last write",
			Source:    "packages/envoy/topology/fixed_infra-8633.go at " + fanoutLeadCommit + ", FanoutLivenessFixedSettings: one history, a 10-second age and max_value_size the liveness value's encoded maximum; not backed up (this issue's architect, Envoy 2026-12-21T19:55Z); the byte limit is Sizing's floor while a number of it is owed",
			Sizing:    &Sizing{Terms: fanoutRowTerms("KV_" + fanoutLiveness), Source: fanoutSizingSource},
		},
	}
}
