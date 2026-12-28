// Package timelinefixture holds the timeline's fixture (Fixture, TimelineIssues), the held refresh
// helpers and the volume fill that the telemetry package's tests run. It is not a test package, so
// that the build tool of the filled volume store (telemetrytest/cmd/timelinevolumestate) runs the
// same fill the tests ran before the store was built ahead of them.
package timelinefixture

// The exported names below are the functions and constants of the same lowercase names, for the
// telemetry package's tests and the volume state's build tool; their bodies are in refresh.go and
// volume.go.

const (
	TimelineRefresh   = timelineRefresh
	TimelineReconcile = timelineReconcile
	CIRefresh         = ciRefresh
	CIDue             = ciDue
	SegmentsRefresh   = segmentsRefresh
	RefreshFailed     = refreshFailed
)

var (
	HoldTimelineRefreshes   = holdTimelineRefreshes
	HoldRefreshes           = holdRefreshes
	RunRefreshable          = runRefreshable
	NeedViews               = needViews
	RefreshView             = refreshView
	StartRefreshable        = startRefreshable
	RefreshTimeline         = refreshTimeline
	RefreshUntilStored      = refreshUntilStored
	BackdateTimelineChanges = backdateTimelineChanges
	StaleIssues             = staleIssues
	MigratedStoreWith       = migratedStoreWith
	Count                   = count
)

const (
	RefreshPeakBound        = refreshPeakBound
	VolumeStoredRows        = volumeStoredRows
	VolumeFixtureLogComment = volumeFixtureLogComment
	RefreshLogSinceMark     = refreshLogSinceMark
	VolumeRootIssues        = volumeRootIssues
	VolumeZNCommentIssues   = volumeZNCommentIssues
	VolumeTLCommentIssues   = volumeTLCommentIssues
	VolumeCommentsPerIssue  = volumeCommentsPerIssue
	VolumeLongIssueEvents   = volumeLongIssueEvents
	VolumeChangedIssues     = volumeChangedIssues
	VolumeProjectEvents     = volumeProjectEvents
	VolumeDispatchRows      = volumeDispatchRows
)

var (
	SeedTimelineVolume             = seedTimelineVolume
	FirstTimelineVolumeRefresh     = firstTimelineVolumeRefresh
	MeasureTimelineVolumeRefreshes = measureTimelineVolumeRefreshes
	LogMemoryAtFailure             = logMemoryAtFailure
	RefreshReads                   = refreshReads
	RefreshPeak                    = refreshPeak
	StoreMemory                    = storeMemory
	FillTimelineVolume             = fillTimelineVolume
	TimelineVolume                 = timelineVolume
	TimelineProjectNoise           = timelineProjectNoise
)
