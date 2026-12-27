package topology

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

const fanoutLeadCommit = "ec50ed419ca97b98c21218e7107279fb590353d0"

var fanoutSizesReadAt = time.Date(2026, 12, 23, 14, 16, 45, 0, time.UTC)

const (
	fanoutState    = FanoutStateBucket
	fanoutLiveness = FanoutLivenessBucket
	fanoutControl  = ControlStream
	fanoutMailbox  = MailboxStream
)

const (
	fanoutLivenessTTL       = 10 * time.Second
	fanoutControlRetention  = controlRetention
	fanoutFenceRefreshEvery = 24 * time.Hour
	fanoutPassEvery         = 30 * time.Second
	fanoutNonceMarkerTTL    = time.Second
)

type fanoutValue struct {
	bytes        int
	source, test string
}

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

const fanoutAuthorityKeyBytes = 140

const fanoutStateBatchHeaderBytes = 429

const fanoutHeaderCounted = "since nats-server v2.15.4 counts a message's header block against max_msg_size (INFRA-8633's architect, Envoy 2026-12-24: f21c7397)"

const (
	fanoutSessionIDBytes  = 1905
	fanoutContextIDBytes  = 64
	fanoutCopyIDBytes     = 64
	fanoutProjectKeyBytes = 10
)

const (
	fanoutContextCap       = 8
	fanoutContextCapSource = "the context cap, which INFRA-7055's architect set at 8 on 2026-12-20 (dispatch://INFRA-8632/comment/ff4d780d-48de-4c81-bc68-4781875f506f; dispatch://INFRA-8633/comment/60cc5c05-877b-4bd6-b77c-b252623614c2) and INFRA-7052's storage table holds, from which ENVOY_MAILBOXES' max_msg_size follows"
)

const (
	fanoutCopyHeaderBytes     = 5323
	fanoutMailboxSubjectBytes = len("notifications.envoy.mailbox.session.") + fanoutSessionIDBytes + 1 + fanoutContextIDBytes
)

func fanoutMailboxRecordBytes() int {
	return StoredRecordBytes(fanoutMailboxSubjectBytes, fanoutCopyHeaderBytes, 0)
}

func fanoutMailboxRecordSource() string {
	return fmt.Sprintf("its subject `notifications.envoy.mailbox.session.<sid>.<ctx>`, at most %d B; a header block of %d B, native.CopyHeaderMaxBytes(%d) at %s, the larger of native.FanoutCopyHeaderMaxBytes(%d), 4,778 + 26 + 65 × %d − 1, and native.RoleCopyHeaderMaxBytes, 4,496, for %s; and nats-server 2.15.3's file-store framing (StoredRecordBytes), as fixed_infra-8633.go's fanoutMailboxMarkerStoredMaxBytes(cap) counts them",
		fanoutMailboxSubjectBytes, fanoutCopyHeaderBytes, fanoutContextCap, fanoutLeadCommit, fanoutContextCap, fanoutContextCap, fanoutContextCapSource)
}

var (
	fanoutSeqMax       = strconv.FormatUint(math.MaxUint64, 10)
	fanoutPartitionMax = strconv.FormatUint(math.MaxUint32-1, 10)
	fanoutBatchID      = strings.Repeat("f", 32)
	fanoutBatchSeqMax  = strconv.Itoa(1000)
	fanoutStreamIDMax  = strings.Repeat("s", 64)
)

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

func fanoutStateBatch() []string {
	return append(fanoutStateEntry(), "Nats-Batch-Commit: 1")
}

func fanoutStateEntry() []string {
	return []string{
		"Nats-Batch-Id: " + fanoutBatchID,
		"Nats-Batch-Sequence: " + fanoutBatchSeqMax,
		"Nats-Expected-Stream: KV_" + fanoutState,
		"Nats-Expected-Last-Subject-Sequence: " + fanoutSeqMax,
		"Nats-Expected-Last-Subject-Sequence-Subject: $KV." + fanoutState + ".owner." + fanoutPartitionMax,
	}
}

func fanoutOwnerKeyBatch() []string {
	return []string{
		"Nats-Batch-Id: " + fanoutBatchID,
		"Nats-Batch-Sequence: " + fanoutBatchSeqMax,
		"Nats-Expected-Stream: KV_" + fanoutState,
		"Nats-Expected-Last-Subject-Sequence: " + fanoutSeqMax,
		"Nats-Batch-Commit: 1",
	}
}

func fanoutConditional(stream, fence string) []string {
	lines := []string{"Nats-Expected-Stream: " + stream, "Nats-Expected-Last-Subject-Sequence: " + fanoutSeqMax}
	if fence != "" {
		lines = append(lines, "Nats-Expected-Last-Subject-Sequence-Subject: "+fence)
	}
	return lines
}

func fanoutRecord(subject string, subjectBytes int, header []string, value fanoutValue) Number {
	names := make([]string, len(header))
	for i, line := range header {
		names[i], _, _ = strings.Cut(line, ":")
	}
	headerBytes := fanoutHeaderBytes(header)
	n := Number{Value: strconv.Itoa(StoredRecordBytes(subjectBytes, headerBytes, value.bytes))}
	source := value.source
	if value.test != "" {
		source += " at " + fanoutLeadCommit
		n.Query = "go -C packages/envoy test -count=1 -tags natslive -v -run '^" + value.test + "$' ./listenerwire/"
		n.EvaluatedAt = fanoutSizesReadAt
	}
	n.Source = fmt.Sprintf("one record in nats-server 2.15.3's file store (StoredRecordBytes): the subject `%s`, at most %d B; a header block of %d B (%s); and a value of %d B, %s",
		subject, subjectBytes, headerBytes, strings.Join(names, ", "), value.bytes, source)
	return n
}

type fanoutTerm struct {
	stream       string
	term         Term
	perPartition *Number
}

const (
	fanoutMaxPartitions   = 256
	fanoutPartitionsBound = "FANOUT_MAX_PARTITIONS, the partition count's upper bound (INFRA-8633's architect, Envoy 2026-12-24: 249b7547; dispatch://INFRA-8633/spec@v96, R2): INFRA-8632 declares 256, and fan-out refuses a count above 256 at its start"
)

func partitionsTimes(perPartition Number, partitions int, bound string) *Number {
	n, err := strconv.Atoi(perPartition.Value)
	if err != nil {
		panic(fmt.Sprintf("topology: the count on one partition %q is no integer", perPartition.Value))
	}
	return &Number{
		Value:       strconv.Itoa(n * partitions),
		Source:      fmt.Sprintf("P = %d%s, × %d on each partition (%s)", partitions, bound, n, perPartition.Source),
		Query:       perPartition.Query,
		EvaluatedAt: perPartition.EvaluatedAt,
	}
}

func fanoutPartitions(perPartition Number) *Number {
	if perPartition.Value == "" {
		return &Number{Owed: fmt.Sprintf("%s; on each of P = %d partitions (%s)", perPartition.Owed, fanoutMaxPartitions, fanoutPartitionsBound)}
	}
	return partitionsTimes(perPartition, fanoutMaxPartitions, " ("+fanoutPartitionsBound+")")
}

func partitioned(stream string, term Term, perPartition Number) fanoutTerm {
	term.Count = fanoutPartitions(perPartition)
	return fanoutTerm{stream: stream, term: term, perPartition: &perPartition}
}

const (
	fanoutPastDay        = "dispatch://INFRA-8633/artifact/pastday-results-2026-12-23-md@v1"
	fanoutPastDayQueries = "packages/envoy/docs/queries/ at legion/INFRA-8286-pastday's fb8075d211"
	fanoutMeasuredDay    = "the measured day, 2026-12-23 UTC (dispatch://INFRA-8633/spec@v96, R2)"
	fanoutAbsent         = "A = 7,939, the absent population: the sessions seen in the 72 hours before 2026-12-23T23:55Z that no subscribe or refusal line in the 295.25 s before it proves live, the largest over the 1,440 minutes of " + fanoutMeasuredDay + ", none masked; an upper bound (pastday_absent.sql in " + fanoutPastDayQueries + ", " + fanoutPastDay + ")"
	owedPerSession       = "INFRA-7049: c, the contexts of each session, its traffic reading's row T15, which it sets from dispatch://INFRA-8632/artifact/context-cap-reading-md@v1, whose connections per live session (p50 1, p99 1, at most 3) bound the contexts of each session from above"
	owedContexts         = owedPerSession + "; and the live sessions at ten times, the profile's live-sessions axis (dispatch://INFRA-8500/spec#b-h-profiles). The count is 10 × c × (the live sessions + A), with " + fanoutAbsent
	owedTermsN           = "n, the envoy-listener Deployment's pod starts in its busiest 72 hours of the last 30 days, read in production with its query: T, a partition's owner terms, is at most 2 × 2 × n + 1"
	fanoutFenceStores    = "F = 41 copy-fence versions a partition-hour other than refreshes and takeovers: the cap in INFRA-8633's code at 77ea9a2164 on legion/INFRA-8633.stage-b, scan/acquire_retry.go's backoff, at most 20 versions in any hour of each of fan-out's two replicas, plus one renewal an hour from store.Owner.ResolveRetirements; its test TestAFailingAcquisitionStoresCopyFenceVersionsOnlyAsItsBackoffAllows measures 23 versions by two hours (INFRA-7052's architect, Envoy ed000e36, from INFRA-8633's Envoy 05504b14)"
	fanoutBounds         = "INFRA-8633's architect, Envoy 2026-12-24: 513d39db; fan-out's code at 1c65ef18, internal/fanout/"
	fanoutCommitsBound   = "M ≤ 7 checkpoint commits a partition makes in one second, while S ≤ 1,024 a second with no batch split (" + fanoutBounds + ")"
	fanoutRestores       = "at most 3 recovery events in 72 hours across ENVOY_NOTIFICATIONS and the context-record bucket together, storage's assumption (dispatch://INFRA-7052/comment/2dfd7dc7-4b7b-4b35-9375-488b98cf7ec9)"
	owedMarkerParts      = "INFRA-8633: 10 × (R_reg + R_ctx + R_rebuild + R_term + R_gap), the markers stored over 72 hours, each kept 72 hours (native.FanoutCopyTTL), as topology.FanoutPersistedKinds names each count at " + fanoutLeadCommit + ". With " + fanoutRestores + ", R_ctx ≤ 3 × 8 × mailboxes, R_rebuild ≤ 3 × mailboxes and R_gap's restore part ≤ 3 × mailboxes; R_term ≤ (T + 3) × mailboxes, with T ≤ 2 × 2 × n + 1 (" + fanoutBounds + "). Still owed, so the count stays owed: mailboxes, c × (the live sessions + A), with " + fanoutAbsent + ", waiting for c and the live sessions: " + owedPerSession + "; R_reg, and R_gap's retention and repository_withheld parts, which INFRA-8633 owes; and " + owedTermsN
)

const (
	fanoutBatch              = 256
	fanoutCommitsPerSecond   = 7
	fanoutMostRecipients     = 36
	fanoutCopiesOfOneSource  = fanoutMostRecipients * fanoutContextCap
	fanoutNonceKeys          = fanoutBatch * fanoutCopiesOfOneSource
	fanoutDaySeconds         = 86_400
	fanoutFenceStoresPerHour = 41
)

var fanoutDayFamilies = []struct {
	family        string
	copies, bytes int64
}{
	{"agent", 142_682, 270_349_463},
	{"dispatch", 574_786, 1_252_156_273},
	{"github", 650_662, 2_548_095_734},
	{"slack", 16_236, 17_184_700},
}

func fanoutNonces() Number {
	return Number{
		Value: strconv.Itoa(fanoutNonceKeys),
		Source: fmt.Sprintf("Batch × C = %d × %d: a partition holds at most Batch decided sources above its committed checkpoint (decision 30), Batch = %d, the run record's ENVOY_FANOUT_BATCH (scan.DefaultBatch at %s), and one nonce key for each copy of each; C = %d × %d = %d, the most copies of one source: %d, the largest session-recipient count of one message on %s, github's (dispatch's 28, slack's 8, every other family's at most 1), an upper bound, since no live count caps the recipients (pastday_fanout.sql in %s, %s), times %s",
			fanoutBatch, fanoutCopiesOfOneSource, fanoutBatch, fanoutLeadCommit, fanoutMostRecipients, fanoutContextCap, fanoutCopiesOfOneSource, fanoutMostRecipients, fanoutMeasuredDay, fanoutPastDayQueries, fanoutPastDay, fanoutContextCapSource),
	}
}

func fanoutPurgeMarkers() Number {
	return Number{
		Value:  strconv.Itoa(fanoutCommitsPerSecond * fanoutNonceKeys),
		Source: fmt.Sprintf("M × Batch × C = %d × %d, a partition's markers, since each purge leaves a marker that lives nonceMarkerTTL, 1 second: %s; and %s", fanoutCommitsPerSecond, fanoutNonceKeys, fanoutCommitsBound, fanoutNonces().Source),
	}
}

// fanoutSessionCopies is a session copy's stored size and Σ_f κ_f. The size is the mean, not the
// largest, since β_f weighs each body by its recipients: that mean times the copies is the
// session-copy part of fan-out's bound on ENVOY_MAILBOXES.
func fanoutSessionCopies() (size Number, copies string) {
	var n, bytes int64
	var families []string
	for _, f := range fanoutDayFamilies {
		n += f.copies
		bytes += f.bytes
		families = append(families, fmt.Sprintf("%s %d copies, %d B", f.family, f.copies, f.bytes))
	}
	day := fmt.Sprintf("session copies and data bytes times session recipients over %s: %s, every other family none, and the dead letters to a sender, sender_notice, taken out as dispatch://INFRA-8633/spec@v96, R2, \"The sender-notice term of that part\", rules; upper bounds, since no live count caps the recipients (pastday_fanout.sql in %s, %s)",
		fanoutMeasuredDay, strings.Join(families, "; "), fanoutPastDayQueries, fanoutPastDay)
	record := int64(fanoutMailboxRecordBytes())
	size = Number{
		Value: big.NewRat(bytes+n*record, n).RatString(),
		Source: fmt.Sprintf("the mean stored session copy, (Σ_f β_f + Σ_f κ_f × %d) ÷ Σ_f κ_f = (%d + %d × %d) ÷ %d B, from the %s; a copy's bytes beyond its body are %d B: %s",
			record, bytes, n, record, n, day, record, fanoutMailboxRecordSource()),
	}
	return size, fmt.Sprintf("Σ_f κ_f = %d ÷ %d session copies a second, the %s", n, fanoutDaySeconds, day)
}

func fanoutMailboxFences() fanoutTerm {
	return partitioned(fanoutMailbox, Term{
		What: "mailbox-fence versions `notifications.envoy.mailbox.fence.<partition>`",
		Size: fanoutRecord("notifications.envoy.mailbox.fence.<partition>", len("notifications.envoy.mailbox.fence."+fanoutPartitionMax), fanoutConditional(fanoutMailbox, ""), fanoutFence),
	}, Number{Value: "2", Source: "one version, and two while its owner replaces it, since the owner deletes the older version (store's install)"})
}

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
	copySize, copies := fanoutSessionCopies()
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
		}, fanoutNonces()),
		partitioned(stateKV, Term{
			What:    "purge markers of settled nonce keys",
			Size:    fanoutRecord(state("nonce.<partition>.<copy id>"), nonceBytes, purge, fanoutMarkerBody),
			History: oneRecordPerKey(),
		}, fanoutPurgeMarkers()),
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
			Count: &Number{Owed: fmt.Sprintf("INFRA-8633: %s, over ENVOY_CONTROL's busiest %s. Each version stays until ENVOY_CONTROL's age, since no write deletes one: %d daily refreshes (store.FenceRefreshEvery), T and F × 48 h = %d, with %s", owedTermsN, fanoutControlRetention, controlRefreshes, fanoutFenceStoresPerHour*int(fanoutControlRetention/time.Hour), fanoutFenceStores)},
		}},
		{stream: fanoutControl, term: Term{
			What: "partition 0's pass copies",
			Size: fanoutRecord(controlPass, len(controlPass), fanoutConditional(fanoutControl, controlFence), fanoutPass),
			Rate: &passRate,
			Hold: &Number{Value: strconv.Itoa(int(fanoutControlRetention / time.Second)), Source: "ENVOY_CONTROL's age, " + fanoutControlRetention.String() + ", which alone removes a message (its row's MaxAge)"},
		}},
		{stream: fanoutControl, term: Term{
			What:  "validation records on the pass-copy subject",
			Size:  fanoutRecord(controlPass, len(controlPass), append(fanoutConditional(fanoutControl, ""), validation), fanoutValidationBody),
			Count: &Number{Owed: "INFRA-8633: V, one for each owner term of partition 0 and each identity change of either store, ENVOY_CONTROL or ENVOY_NOTIFICATIONS, taken in place, since Forget clears every tip (this issue's architect, Envoy 2026-12-21T10:12Z), over 48 hours: " + owedTermsN + ", and the deciding run's restores"},
		}},
		{stream: fanoutControl, term: Term{
			What:  "catch-up's witness and confirmation records",
			Size:  Number{Value: strconv.Itoa(catchupRecordBytes), Source: catchupSource + ": each record at most 512 B stored, headers included, with no Nats-TTL"},
			Count: &Number{Owed: "INFRA-8632: catch-up's bound, (1,160 + 2,400) × 48 + 40 × n_restores records in 48 hours, 512 × that many bytes, 87,552,000 B at n_restores = 3, an input to the row and not a cap, the 24-hour store and its \"+ 40\" term gone; INFRA-8632 states its value in its own pull request (Decision 71), with n_restores the restores of ENVOY_CONTROL in 48 hours (dispatch://INFRA-7052/comment/b1addf6e-d4d2-485d-81e1-a1fc252258df)"},
		}},

		partitioned(Stream, Term{
			What: "copy-fence versions `notifications.envoy.fanout.owner.<partition>`",
			Size: fanoutRecord(copyFence+"<partition>", len(copyFence+fanoutPartitionMax), fanoutConditional(Stream, ""), fanoutFence),
		}, Number{Owed: fmt.Sprintf("INFRA-8633: %s. Each version stays until ENVOY_NOTIFICATIONS' age, since no write deletes one (decision 29): %d daily refreshes (store.FenceRefreshEvery), T and F × 72 h = %d, with %s", owedTermsN, refreshes, fanoutFenceStoresPerHour*int(notificationRetention/time.Hour), fanoutFenceStores)}),
		{stream: Stream, term: Term{
			What:  "the router's copy-fence versions notifications.envoy.fanout.owner.router",
			Size:  fanoutRecord(copyFence+"router", len(copyFence+"router"), fanoutConditional(Stream, ""), fanoutFence),
			Count: &Number{Owed: fmt.Sprintf("INFRA-8633: the layout its review selects; in the read-once layout the router slot's %d daily refreshes, T and F × 72 h = %d, counted as a partition's: %s, with %s", refreshes, fanoutFenceStoresPerHour*int(notificationRetention/time.Hour), owedTermsN, fanoutFenceStores)},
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
			Count: &Number{Owed: owedPerSession + "; with " + fanoutAbsent + ": the contexts of A's sessions each take one request once absent past the 72-hour bound, and one more each hour no retirement lands while the session stays absent"},
		}},

		fanoutMailboxFences(),
		{stream: fanoutMailbox, term: Term{
			What:  "session copies `notifications.envoy.mailbox.session.<sid>.<ctx>`",
			Size:  copySize,
			Count: &Number{Owed: fmt.Sprintf("%s. The count is 10 × 259,200 × c × Σ_f κ_f, each copy kept 72 hours (native.FanoutCopyTTL), with %s", owedPerSession, copies)},
		}},
		{stream: fanoutMailbox, term: Term{
			What: "mailbox markers `notifications.envoy.mailbox.session.<sid>.<ctx>`",
			Size: Number{
				Value:       strconv.Itoa(fanoutMailboxRecordBytes()),
				Source:      "one record in nats-server 2.15.3's file store (StoredRecordBytes) with no body, since a marker has none: " + fanoutMailboxRecordSource() + "; TestEveryPersistedFanoutKindHasACapacityTerm (topology/fixed_infra-8633_live_test.go) holds fanoutMailboxMarkerStoredMaxBytes(8) equal to 6,843 + 65 × 8 at " + fanoutLeadCommit + "; the test passes and prints nothing",
				Query:       "go -C packages/envoy test -count=1 -tags natslive -v -run '^TestEveryPersistedFanoutKindHasACapacityTerm$' ./topology/",
				EvaluatedAt: fanoutSizesReadAt,
			},
			Count: &Number{Owed: owedMarkerParts},
		}},
	}
}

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
// still where that is. The rows' own counts of such terms are at the bound of 256 partitions, and
// this states them at each count fan-out can run. ENVOY_MAILBOXES' row takes the fences alone of
// fan-out's part: it counts the unread session copies and markers at INFRA-8632's estimate, not at
// this bound.
func FanoutTermsAt(partitions int) map[string][]Term {
	terms := map[string][]Term{}
	for _, f := range fanoutTerms() {
		term := f.term
		if each := f.perPartition; each != nil && each.Value != "" {
			term.Count = partitionsTimes(*each, partitions, "")
		}
		terms[f.stream] = append(terms[f.stream], term)
	}
	return terms
}

const fanoutSizingSource = "dispatch://INFRA-8633/artifact/plan-md, task f-caprows, over dispatch://INFRA-7052/spec#b-storage-bytes (R1): each term's largest record × its count at ten times × its history, ÷ 0.5, rounded up to a MiB, and the 64 MiB floor while a number of it is owed"

func rowsINFRA8633() []Store {
	return []Store{
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:       fanoutState,
				History:      1,
				MaxValueSize: int32(fanoutAuthorityState.bytes + fanoutStateBatchHeaderBytes + RequestInfoHeaderMaxBytes),
				MaxBytes:     floorMaxBytes,
				Storage:      nats.FileStorage,
				Replicas:     Replicas,
			},
			AllowAtomic: true,
			AllowMsgTTL: true,
			Owner:       "INFRA-8633",
			Writer:      "fan-out's partition owners and, in the read-once layout, its router (internal/fanout/store at " + fanoutLeadCommit + ")",
			WriteRule:   "each partition's owner.<partition>, checkpoint.<partition>, authority.<partition>.<project>, context.<partition>.<sid>.<ctx> and nonce.<partition>.<copy id>, and the router's owner.router, checkpoint.router and routing.router.<sid>.<ctx>, each written in an atomic state batch conditional on the owner key's revision; a settled nonce key leaves by a purge marker with a 1-second Nats-TTL",
			BackedUp:    true,
			Source:      "FanoutStateFixedSettings (packages/envoy/topology/fixed_infra-8633.go): one history, no age, max_value_size the largest authority state's encoded maximum plus the largest state-batch header (FanoutStateBatchHeader), " + strconv.Itoa(fanoutStateBatchHeaderBytes) + " bytes including a checkpoint's witness, and the header its import adds (RequestInfoHeaderMaxBytes), " + fanoutHeaderCounted + ", atomic batch publishes and per-message TTLs; backed up, since fan-out relies on the restore procedure after a restore of the bucket; the byte limit is Sizing's floor while a number of it is owed",
			Sizing:      &Sizing{Terms: fanoutRowTerms("KV_" + fanoutState), Source: fanoutSizingSource},
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:       fanoutLiveness,
				History:      1,
				TTL:          fanoutLivenessTTL,
				MaxValueSize: int32(fanoutLivenessValue.bytes + kvUpdateHeader + RequestInfoHeaderMaxBytes),
				MaxBytes:     floorMaxBytes,
				Storage:      nats.FileStorage,
				Replicas:     Replicas,
			},
			Owner:     "INFRA-8633",
			Writer:    "fan-out's partition owners and, in the read-once layout, its router (internal/fanout/store at " + fanoutLeadCommit + ")",
			WriteRule: "one key for each partition, <partition>, and the router's, router, each renewed every 5 seconds by a write conditional on its revision and gone 10 seconds after its last write",
			Source:    "packages/envoy/topology/fixed_infra-8633.go at " + fanoutLeadCommit + ", FanoutLivenessFixedSettings: one history, a 10-second age and max_value_size the liveness value's encoded maximum plus kv Update's " + strconv.Itoa(kvUpdateHeader) + "-byte expected-sequence header (kvUpdateHeader) and the header its import adds (RequestInfoHeaderMaxBytes), " + fanoutHeaderCounted + "; not backed up (this issue's architect, Envoy 2026-12-21T19:55Z); the byte limit is Sizing's floor while a number of it is owed",
			Sizing:    &Sizing{Terms: fanoutRowTerms("KV_" + fanoutLiveness), Source: fanoutSizingSource},
		},
	}
}
