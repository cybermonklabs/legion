package topology

import "github.com/sjawhar/envoy/listenerwire/native"

// The counts of the mark core's kinds in FanoutStateBucket, for L sessions live when the 216-hour
// window W opens, S session starts a minute, O owners and the M standing marks.
const (
	// FanoutPerMarkRecord is R = M + D (MarkRecordsMaxCount): one markcopy.<sid> copy of each
	// mark.<sid> record.
	FanoutPerMarkRecord FanoutCount = "R = M + D: a markcopy.<sid> copy of each mark.<sid> record (MarkRecordsMaxCount)"
	// FanoutPerMarkTombstone is T = L + M + (W + 5,760) × S (MarkTombstonesMaxCount): the
	// markcopy.<sid> tombstones, each kept 96 hours from its record's deletion.
	FanoutPerMarkTombstone FanoutCount = "T = L + M + (W + 5,760) × S: markcopy.<sid> tombstones (MarkTombstonesMaxCount)"
	// FanoutPerMarkHeld is R + T: a markheld.<sid> key for each mark record and each tombstone.
	FanoutPerMarkHeld FanoutCount = "R + T: a markheld.<sid> key for each mark record and tombstone"
	// FanoutPerAnsweredEndKey is 2 × O × D for each of the end keys' two forms, EndKeysMaxCount:
	// two answered keys for each end key of the form, since a new identity can start each end key's
	// keep again once, so 2 × EndKeysMaxCount over the owner's and the operator's forms.
	FanoutPerAnsweredEndKey FanoutCount = "2 × O × D for each end-key form: two answered keys for each end key of the form (EndKeysMaxCount)"
	// FanoutPerMarkPurgeMarker is P: one purge marker for each key of its row that fan-out purges,
	// each kept its one-second Nats-TTL, P the most keys of that row purged in one second.
	FanoutPerMarkPurgeMarker FanoutCount = "P: purge markers of the row's purged keys within their one-second Nats-TTL"
)

// fanoutMarkPersistedKinds is the mark core's kinds in FanoutStateBucket: each row counts the terms
// FanoutMarkTermsBytes holds for its form, and a row whose keys fan-out removes also counts their
// purge markers, which FanoutMarkTermsBytes leaves out: envoy_fanout denies STREAM.MSG.DELETE, so
// fan-out removes such a key by a purge, which leaves a marker that its one-second Nats-TTL removes.
func fanoutMarkPersistedKinds() []FanoutPersistedKind {
	return []FanoutPersistedKind{
		{
			Store: FanoutStateBucket, Form: native.MarkCopyKeyPrefix + "<sid>", Count: FanoutPerMarkRecord, MaxBytes: native.MarkCopyMaxBytes,
			Counts: map[string]FanoutCount{"copy": FanoutPerMarkRecord, "tombstone": FanoutPerMarkTombstone, "purge marker": FanoutPerMarkPurgeMarker},
			Source: "native.MarkCopy at native.MarkCopyMaxBytes (V), measured by TestMarkRecordMaxBytesIsTheLargestVector; a copy of each mark.<sid> record, R = MarkRecordsMaxCount, and each tombstone, a value of at most V too, T = MarkTombstonesMaxCount, measured by TestMarkRecordsMaxCountVectors and TestTombstonesMaxCountVectors; a tombstone goes at its keep, and a key that holds only pending once its view ends, by a purge that leaves a marker with no value that its one-second Nats-TTL removes, at most P; L and S, INFRA-7049's figures, and P, the most of these keys fan-out purges in one second, are unmeasured",
		},
		{
			Store: FanoutStateBucket, Form: native.MarkHeldKeyPrefix + "<sid>", Count: FanoutPerMarkHeld, MaxBytes: native.MarkHeldMaxBytes,
			Counts: map[string]FanoutCount{"markheld key": FanoutPerMarkHeld, "purge marker": FanoutPerMarkPurgeMarker},
			Source: "native.MarkHeld at native.MarkHeldMaxBytes, measured by TestMarkRecordMaxBytesIsTheLargestVector; at most one for each mark record and tombstone, R + T, measured by TestMarkRecordsMaxCountVectors and TestTombstonesMaxCountVectors; each removed by a purge that leaves a marker with no value that its one-second Nats-TTL removes, at most P; L and S, INFRA-7049's figures, and P, the most of these keys fan-out purges in one second, are unmeasured",
		},
		{
			Store: FanoutStateBucket, Form: native.AnsweredKeyPrefix + "<owner>.<sid>", Count: FanoutPerAnsweredEndKey, MaxBytes: native.EndAnsweredMaxBytes,
			Counts: map[string]FanoutCount{"answered key": FanoutPerAnsweredEndKey, "purge marker": FanoutPerMarkPurgeMarker},
			Source: "native.EndAnswered at native.EndAnsweredMaxBytes, measured by TestMarkRecordMaxBytesIsTheLargestVector; fan-out's answer to an owner's end key end.<owner>.<sid>, O × D of them, twice, since a new identity can start each end key's keep again once, EndKeysMaxCount, measured by TestEndKeysMaxCountVectors; each removed by a purge that leaves a marker with no value that its one-second Nats-TTL removes, at most P; L and S, INFRA-7049's figures, and P, the most of these keys fan-out purges in one second, are unmeasured, and O is the owner count the stack's owner-serves file names",
		},
		{
			Store: FanoutStateBucket, Form: native.AnsweredKeyPrefix + "<owner>.<sid>" + native.EndOperatorSuffix, Count: FanoutPerAnsweredEndKey, MaxBytes: native.EndAnsweredMaxBytes,
			Counts: map[string]FanoutCount{"answered key": FanoutPerAnsweredEndKey, "purge marker": FanoutPerMarkPurgeMarker},
			Source: "native.EndAnswered at native.EndAnsweredMaxBytes, measured by TestMarkRecordMaxBytesIsTheLargestVector; fan-out's answer to an operator's end key end.<owner>.<sid>.op, O × D of them, twice, since a new identity can start each end key's keep again once, EndKeysMaxCount, measured by TestEndKeysMaxCountVectors; each removed by a purge that leaves a marker with no value that its one-second Nats-TTL removes, at most P; L and S, INFRA-7049's figures, and P, the most of these keys fan-out purges in one second, are unmeasured, and O is the owner count the stack's owner-serves file names",
		},
		{
			Store: FanoutStateBucket, Form: native.MarksRepairKeyPrefix + "<partition>", Count: FanoutPerPartition, MaxBytes: native.MarksRepairPartitionMaxBytes,
			Source: "native.MarksRepairPartition at native.MarksRepairPartitionMaxBytes, measured by TestMarkRecordMaxBytesIsTheLargestVector; one repair report for each partition",
		},
		{
			Store: FanoutStateBucket, Form: native.MarksRepairKey, Count: FanoutOne, MaxBytes: native.MarksRepairMaxBytes,
			Source: "native.MarksRepair at native.MarksRepairMaxBytes, measured by TestMarkRecordMaxBytesIsTheLargestVector; one in all",
		},
		{
			Store: FanoutStateBucket, Form: native.MarksIdentityKey, Count: FanoutOne, MaxBytes: native.IdentityRecordMaxBytes,
			Source: "native.IdentityRecord at native.IdentityRecordMaxBytes, measured by TestMarkRecordMaxBytesIsTheLargestVector; one in all",
		},
		{
			Store: FanoutStateBucket, Form: native.EndsIdentityKey, Count: FanoutOne, MaxBytes: native.IdentityRecordMaxBytes,
			Source: "native.IdentityRecord at native.IdentityRecordMaxBytes, measured by TestMarkRecordMaxBytesIsTheLargestVector; one in all",
		},
		{
			Store: FanoutStateBucket, Form: native.MarksReconciledKey, Count: FanoutOne, MaxBytes: native.MarksReconciledMaxBytes,
			Source: "native.MarksReconciled at native.MarksReconciledMaxBytes, measured by TestMarkRecordMaxBytesIsTheLargestVector; one in all",
		},
		{
			Store: FanoutStateBucket, Form: native.WakeKeyKey, Count: FanoutOne, MaxBytes: native.WakeKeyValueMaxBytes,
			Source: "native.WakeKeyValue at native.WakeKeyValueMaxBytes, measured by TestMarkRecordMaxBytesIsTheLargestVector; one in all",
		},
	}
}
