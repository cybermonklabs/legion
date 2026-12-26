package deliverydata

import "time"

// AppliedDeliveriesKept is the retention window for delivery effect claims.
const AppliedDeliveriesKept = 7 * 24 * time.Hour

const (
	// CIGapOldestUncommitted identifies work older than its stream's retention.
	CIGapOldestUncommitted = "oldest_uncommitted"
	// CIGapConsumerRecreated identifies a replaced durable consumer.
	CIGapConsumerRecreated = "consumer_recreated"
	// CIGapStreamRecreated identifies a replaced stream epoch.
	CIGapStreamRecreated = "stream_recreated"
	// CIGapRetentionPrefix identifies a missing prefix before the retained stream.
	CIGapRetentionPrefix = "retention_prefix"
	// CIGapRecordedOutside identifies an uncounted gap first observed in storage.
	CIGapRecordedOutside = "recorded_outside_the_intake"
)

// CIPosition is the durable intake position of one stream epoch.
type CIPosition struct {
	Stored                 bool
	Epoch                  int64
	FetchedSeq             uint64
	LastAppliedSeq         uint64
	LastAppliedPublishedAt time.Time
	ConsumerCreated        int64
	BehindSince            time.Time
}

// CIGap is an observed interval of missing CI deliveries.
type CIGap struct {
	Epoch             int64
	FirstSeq, LastSeq uint64
	Count             uint64
	From, To          time.Time
	Reason            string
}

// OwedDelivery is an envelope retained for a later reconcile attempt.
type OwedDelivery struct {
	GUID       string
	Payload    []byte
	Attempts   int64
	ReceivedAt time.Time
}

// ExpiredOwedDelivery identifies an envelope whose replay window expired.
type ExpiredOwedDelivery struct {
	GUID      string
	Subject   string
	Since     time.Time
	LastError string
}

// MergedHeadRun is a check retained for a merged pull request's final head.
type MergedHeadRun struct {
	Key        string
	Name       string
	CheckRunID uint64
	Status     string
	Conclusion string
	URL        string
	AppID      string
	ObservedAt string
}

// MergedHeadRunsWrite holds the columns of changed checks in one merged-head write.
type MergedHeadRunsWrite struct {
	Keys, Names                                   []string
	IDs                                           []int64
	Statuses, Conclusions, URLs, AppIDs, Observed []string
}

// Append adds one changed check to each column in the write.
func (runs *MergedHeadRunsWrite) Append(run MergedHeadRun) {
	runs.Keys, runs.Names, runs.IDs = append(runs.Keys, run.Key), append(runs.Names, run.Name), append(runs.IDs, int64(run.CheckRunID))
	runs.Statuses, runs.Conclusions, runs.URLs = append(runs.Statuses, run.Status), append(runs.Conclusions, run.Conclusion), append(runs.URLs, run.URL)
	runs.AppIDs, runs.Observed = append(runs.AppIDs, run.AppID), append(runs.Observed, run.ObservedAt)
}
