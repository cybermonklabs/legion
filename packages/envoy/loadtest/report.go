package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const (
	reportFile         = "report.json"
	reportMarkdownFile = "REPORT.md"
)

const reportSchema = 1

type report struct {
	Schema             int                  `json:"schema"`
	Run                reportRun            `json:"run"`
	Notes              []string             `json:"notes"`
	Production         *reportProduction    `json:"production"`
	Measures           []measure            `json:"measures"`
	AnswerSizes        *reportAnswerSizes   `json:"answer_sizes,omitempty"`
	Fleet              *reportFleet         `json:"fleet,omitempty"`
	CPU                *reportCPU           `json:"cpu,omitempty"`
	Layout             *stepLayout          `json:"layout,omitempty"`
	Background         reportBackground     `json:"background"`
	Rollout            *stepRollout         `json:"rollout,omitempty"`
	Minutes            []minuteFailures     `json:"minutes,omitempty"`
	StandIns           *stepStandIns        `json:"stand_ins,omitempty"`
	DisturbedPods      *reportDisturbedPods `json:"disturbed_pods,omitempty"`
	Functions          *pgFunctionsWindow   `json:"database_functions,omitempty"`
	Sizing             *reportSizing        `json:"sizing,omitempty"`
	FixturePreparation *fixturePreparation  `json:"fixture_preparation,omitempty"`
	CopyFill           *copyFillTimes       `json:"copy_fill,omitempty"`
	DBReadings         *reportDBReadings    `json:"db_readings,omitempty"`
	UnservedSeries     *reportUnserved      `json:"unserved_series,omitempty"`
	SharedBurst        *sharedBurstResult   `json:"shared_burst,omitempty"`
	LoadPlan           *reportLoadPlan      `json:"load_plan,omitempty"`
	Closes             *reportCloses        `json:"closes,omitempty"`
	RouteCalls         *reportRouteCalls    `json:"route_calls,omitempty"`
	Refusals           *reportRefusals      `json:"refusals,omitempty"`
	NotServed          []addressNotServed   `json:"not_served,omitempty"`
	Readings           *reportReadings      `json:"readings,omitempty"`
	SearchSlots        *searchSlotReadings  `json:"search_slots,omitempty"`
}

type reportUnserved struct {
	Declared bool             `json:"declared"`
	Series   []unservedSeries `json:"series"`
}

type unservedSeries struct {
	Name    string `json:"name"`
	Without string `json:"without"`
}

var judgedSeries = []unservedSeries{
	{httpDurationMetric, "how long each route's requests took and how many of them failed"},
	{liveDeliveryMetric, "how long an event took from its commit to its delivery, measured in the server"},
	{liveDeliveryBeforeStartMetric, "how many of the server's delivery times start at the event's created_at, not at its commit"},
	{outbox.OldestUnsentMetric, "the age of the oldest unsent event, as the server gives it (a run can read it from the database instead: outbox-watch.jsonl's rows of the Postgres pod)"},
	{outboxRoundTripMetric, "how long one event took from its hand-off to the bus until the stream acknowledged it"},
	{outboxWindowsMetric, "how many of the outbox's sends went as a batch, stopped part way or went one at a time"},
	{poolAcquireMetric, "how long a request waited for a database connection, by pool and by role"},
	{poolWaitingGauge, "how many requests waited for a database connection at once"},
	{poolInUseGauge, "how many connections of each pool were in use"},
	{poolOpenGauge, "how many connections each pool had open"},
	{poolMaxGauge, "how many connections each pool may open"},
	{poolBackendGauge, "how many connections a pod held at Postgres, with those outside its pools"},
	{hubDirtyAgeMetric, "how long a change waited before the live hub began to recompute its view"},
	{hubRecomputeMetric, "how long the live hub took to recompute a view"},
	{githubRequestsMetric, "how many requests the server made to GitHub, and for which caller"},
	{httpQueuedGauge, "how many requests waited for their turn in the server"},
	{httpInFlightGauge, "how many requests the server worked on at once"},
	{httpRefusedCounter, "how many requests the server refused because it was full"},
	{docWriterQueuedGauge, "how many document writes waited for the writer"},
	{settlementsRunningGauge, "how many settlements ran at once"},
	{settlementsWaitingGauge, "how many settlements waited to run"},
	{logDroppedCounter, "how many log lines the server dropped"},
}

func unservedSeriesOf(w windowSeries) *reportUnserved {
	if w.Served == nil {
		return nil
	}
	out := &reportUnserved{Declared: w.Served.Declared, Series: []unservedSeries{}}
	for _, s := range judgedSeries {
		kept := slices.ContainsFunc(processPrefixes, func(p string) bool { return strings.HasPrefix(s.Name, p) })
		if w.Served.lacks(s.Name) && (w.Served.Declared || kept) {
			out.Series = append(out.Series, s)
		}
	}
	return out
}

func renderUnservedSeriesMarkdown(b *strings.Builder, u *reportUnserved) {
	if u == nil {
		return
	}
	fmt.Fprint(b, "\n## Series this build lacks\n\n")
	if len(u.Series) == 0 {
		fmt.Fprintln(b, "None: a Dispatch process serves each series that the judge reads.")
		return
	}
	state := "not served"
	if u.Declared {
		fmt.Fprint(b, "The judge reads these series, and no Dispatch process served them in the whole step. A series that was served and had no sample is not listed.\n\n")
	} else {
		state = "no line in any scrape"
		fmt.Fprintf(b, "The judge reads these series, and no scrape of a Dispatch process holds a line of them. The scrapes kept no # TYPE lines, so a series here may be served and have had no sample, and of the names outside %s* they tell nothing.\n\n", strings.Join(processPrefixes, "* and "))
	}
	fmt.Fprintln(b, "| series | in the scrapes | what cannot be told without it |")
	fmt.Fprintln(b, "| --- | --- | --- |")
	for _, s := range u.Series {
		fmt.Fprintf(b, "| `%s` | %s | %s |\n", s.Name, state, s.Without)
	}
}

type reportCPU struct {
	Source   string `json:"source"`
	File     string `json:"file"`
	Instance string `json:"instance"`
	Metric   string `json:"metric"`
	Judges   string `json:"judges"`
}

type reportFleet struct {
	Peers         []fleetPeer `json:"peers"`
	MissingImages []string    `json:"missing_images"`
}

type fleetPeer struct {
	Build             string    `json:"build"`
	SchemaVersion     int       `json:"schema_version"`
	SchemaCreatable   int       `json:"schema_creatable"`
	OwnerLockProtocol int       `json:"owner_lock_protocol"`
	FileStore         bool      `json:"file_store"`
	EmbedderIdentity  string    `json:"embedder_identity"`
	FirstHeartbeat    time.Time `json:"first_heartbeat"`
	LastHeartbeat     time.Time `json:"last_heartbeat"`
	ImageDigest       string    `json:"image_digest"`
}

type reportRun struct {
	RunID                 string                     `json:"run_id"`
	ServerImageDigest     string                     `json:"server_image_digest"`
	ServerCommit          string                     `json:"server_commit"`
	ServerCommitUnread    string                     `json:"server_commit_unread,omitempty"`
	HarnessCommit         string                     `json:"harness_commit"`
	HarnessImageRef       string                     `json:"harness_image_ref"`
	HarnessIdentityUnread string                     `json:"harness_identity_unread,omitempty"`
	ListsS                *float64                   `json:"lists_s,omitempty"`
	PostgresVersion       string                     `json:"postgres_version"`
	DumpServerVersion     string                     `json:"dump_server_version,omitempty"`
	CopyServerVersion     string                     `json:"copy_server_version,omitempty"`
	MixSHA256             string                     `json:"mix_sha256"`
	MixMode               string                     `json:"mix_mode"`
	CreateProject         string                     `json:"create_project"`
	CreatesByProject      map[string]int64           `json:"creates_by_project"`
	MixChanges            []string                   `json:"mix_changes"`
	OneProject            *mixOneProject             `json:"one_project,omitempty"`
	SearchHeader          mixSearchHeader            `json:"search_header,omitzero"`
	ListDraws             *reportListDraws           `json:"list_draws,omitempty"`
	Callers               *mixCallers                `json:"callers,omitempty"`
	Uploads               *mixUploadCounts           `json:"uploads,omitempty"`
	WriteKinds            map[string][]mixWriteKind  `json:"write_kinds,omitempty"`
	Differences           *mixDifferences            `json:"differences,omitempty"`
	CopyRecordSHA256      string                     `json:"copy_record_sha256"`
	Multiples             reportMultiples            `json:"multiples"`
	FamiliesVersion       int                        `json:"families_version"`
	Window                reportWindow               `json:"window"`
	NamedChanges          []heldChange               `json:"named_changes,omitempty"`
	Schedule              *mixScheduleRecord         `json:"schedule,omitempty"`
	TopUp                 *mixTopUpRecord            `json:"top_up,omitempty"`
	Search                *searchRecord              `json:"search_text,omitempty"`
	GraphQLPricing        *githubfake.GraphQLPricing `json:"graphql_pricing,omitempty"`
	SetAside              *setAsideSummary           `json:"set_aside,omitempty"`
	ItemsFile             *mixItemsSource            `json:"items_file,omitempty"`
	ItemDraws             []routeItemDraw            `json:"item_draws,omitempty"`
	SizedReads            []sizedReadDraw            `json:"sized_reads,omitempty"`
}

func (r reportRun) harnessIdentityNote() string {
	if r.HarnessIdentityUnread == "" {
		return ""
	}
	return " " + r.HarnessIdentityUnread + "."
}

type reportMultiples struct {
	Corpus  int     `json:"corpus"`
	Rate    float64 `json:"rate"`
	Share   float64 `json:"share,omitempty"`
	Session float64 `json:"session"`
}

type reportListDraws struct {
	Routes  []string             `json:"routes"`
	Largest []reportProjectShare `json:"largest"`
}

type reportProjectShare struct {
	Project string  `json:"project"`
	Issues  int     `json:"issues"`
	Share   float64 `json:"share"`
}

type reportWindow struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

type measureState string

const (
	measurePass       measureState = "pass"
	measureFail       measureState = "fail"
	measureUnmeasured measureState = "unmeasured"
)

type measureComparison string

const (
	compareAtMost  measureComparison = "<="
	compareAtLeast measureComparison = ">="
	compareEqual   measureComparison = "="
	compareWithin  measureComparison = "within 5% of"
)

type measureValueKind string

const (
	valueInterpolated measureValueKind = "interpolated"
)

const (
	unitSeconds         = "s"
	unitRatio           = "ratio"
	unitCount           = "count"
	unitGiB             = "GiB"
	unitMiB             = "MiB"
	unitWritesPerSecond = "writes/s"
	unitBytesPerSecond  = "bytes/s"
)

const (
	measureErrorsAll5xx          = "errors.all.5xx_rate"
	measureLiveP99Format         = "live.%s.p99"
	measureLiveUnstamped         = "live.unstamped"
	measureLastScrapeAfterWindow = "metrics.last_scrape_after_window"
	measureLiveBeforeStartFormat = "live.%s.before_start"
	measureOutboxBeforeWindow    = "outbox.oldest_unsent.before_window"
	measureOutboxBeforeWindowMax = "outbox.oldest_unsent.before_window.max"
	measureDBCPUP95              = "db.cpu.p95_1m"
	measureDBCPUMax              = "db.cpu.max_1m"
	measurePodsRestarts          = "pods.restarts"
	measureDBLockWaits           = "db.lock_waits"
	measureDBConnectionsMax      = "db.connections.max"
	measureEffectsLost           = "effects.lost"
	measureEffectsDoubled        = "effects.doubled"
	measureEffectsGaps           = "effects.number_gaps"
	measureEffectsCycles         = "effects.cross_project_cycles"
	measureEffectsOrder          = "effects.out_of_order"
	measureEffectsMissed         = "effects.missed_frames"
	measureFamilyIDFormat        = "family.%s.%s.%s"
	measureRouteIDFormat         = "route.%s %s.%s"
	measureProbeIDFormat         = "probe.%s.leaks"
	measureAgreementFormat       = "series.agreement.%s.p95"
)

type measure struct {
	ID         string            `json:"id"`
	Value      *float64          `json:"value"`
	ValueKind  measureValueKind  `json:"value_kind,omitempty"`
	Unit       string            `json:"unit"`
	Limit      *float64          `json:"limit,omitempty"`
	Comparison measureComparison `json:"comparison,omitempty"`
	Gated      bool              `json:"gated"`
	State      measureState      `json:"state"`
	Basis      *measureBasis     `json:"basis,omitempty"`
	Reason     string            `json:"reason,omitempty"`
}

type measureBasis struct {
	AtOrBelow int64 `json:"at_or_below"`
	Total     int64 `json:"total"`
}

const (
	exitAllPass    = 0
	exitFailed     = 1
	exitUnmeasured = 2
)

func reportExit(measures []measure) (int, []string) {
	var failed, unmeasured []string
	for _, m := range measures {
		if !m.Gated {
			continue
		}
		switch m.State {
		case measurePass:
		case measureFail:
			failed = append(failed, m.ID)
		default:
			unmeasured = append(unmeasured, m.ID)
		}
	}
	switch {
	case len(failed) > 0:
		return exitFailed, failed
	case len(unmeasured) > 0:
		return exitUnmeasured, unmeasured
	}
	return exitAllPass, nil
}

func renderFleetMarkdown(b *strings.Builder, f *reportFleet) {
	if f == nil {
		return
	}
	fmt.Fprint(b, "\n## Fleet peers\n\n")
	fmt.Fprintln(b, "| build | image digest | schema version | schema creatable | owner lock protocol | file store | embedder | first heartbeat | last heartbeat |")
	fmt.Fprintln(b, "| --- | --- | --- | --- | --- | --- | --- | --- | --- |")
	for _, p := range f.Peers {
		digest := p.ImageDigest
		if digest == "" {
			digest = "—"
		}
		fmt.Fprintf(b, "| %s | %s | %d | %d | %d | %t | %s | %s | %s |\n",
			p.Build, digest, p.SchemaVersion, p.SchemaCreatable, p.OwnerLockProtocol, p.FileStore,
			p.EmbedderIdentity, p.FirstHeartbeat.UTC().Format(time.RFC3339), p.LastHeartbeat.UTC().Format(time.RFC3339))
	}
	if len(f.MissingImages) > 0 {
		fmt.Fprintf(b, "\nBuilds -images did not name (empty digest): %s.\n", strings.Join(f.MissingImages, ", "))
	}
}

func renderGraphQLPricingMarkdown(b *strings.Builder, p *githubfake.GraphQLPricing) {
	if p == nil {
		return
	}
	fmt.Fprint(b, "\n## GraphQL pricing\n\n")
	if p.TableSHA256 == "" {
		fmt.Fprint(b, "Unrecorded: no GraphQL cost table was loaded.\n\n")
	} else {
		fmt.Fprintf(b, "Cost table SHA-256 `%s`.\n\n", p.TableSHA256)
	}
	fmt.Fprintf(b, "Priced requests in the window, by kind: %s.\n", pricedRequestsText(p.Priced))
	if len(p.Unpriced) > 0 {
		by := "Unpriced requests in the window"
		if p.Formula != "" {
			by = "Requests in the window the table does not price, charged by GitHub's published formula"
		}
		fmt.Fprintf(b, "\n%s, by fingerprint: %s.\n", by, pricedRequestsText(p.Unpriced))
	}
}

func pricedRequestsText(counts map[string]int) string {
	if len(counts) == 0 {
		return "none"
	}
	keys := sortedKeys(counts)
	parts := make([]string, len(keys))
	for i, key := range keys {
		parts[i] = fmt.Sprintf("`%s` %d", key, counts[key])
	}
	return strings.Join(parts, ", ")
}

type scheduleOverMinute struct {
	Source    string    `json:"source"`
	Minute    int       `json:"minute"`
	At        time.Time `json:"at,omitempty"`
	Scheduled int64     `json:"scheduled"`
	Sent      int64     `json:"sent"`
	Share     float64   `json:"share"`
}

func scheduleOverMinutes(replay *mixScheduleRecord, neighbour *neighbourFile) []scheduleOverMinute {
	var out []scheduleOverMinute
	add := func(source string, minute int, at time.Time, scheduled, sent int64) {
		if scheduled > 0 && float64(sent)/float64(scheduled) > 1.05 {
			out = append(out, scheduleOverMinute{Source: source, Minute: minute, At: at, Scheduled: scheduled, Sent: sent, Share: float64(sent) / float64(scheduled)})
		}
	}
	if replay != nil {
		for _, m := range replay.Minutes {
			add("replay", m.Minute, m.At, m.Offered, m.Sent)
		}
	}
	if neighbour != nil {
		for _, m := range neighbour.ScheduleMinutes {
			add("neighbour", m.Minute, neighbour.WindowStart.Add(time.Duration(m.Minute-neighbour.StartMinute)*time.Minute), m.Scheduled, m.Sent)
		}
	}
	return out
}

func (m scheduleOverMinute) text() string {
	return fmt.Sprintf("%s minute %d sent %d of %d scheduled, share %.3f, above 1.05", m.Source, m.Minute, m.Sent, m.Scheduled, m.Share)
}

func renderScheduleOverMarkdown(b *strings.Builder, minutes []scheduleOverMinute) {
	if len(minutes) == 0 {
		return
	}
	b.WriteString("\nMinutes above 105% of their schedule affect dry-run completeness alone, not a run's verdict.\n\n")
	b.WriteString("| Source | Minute | At | Scheduled | Sent | Share |\n| --- | ---: | --- | ---: | ---: | ---: |\n")
	for _, m := range minutes {
		fmt.Fprintf(b, "| %s | %d | %s | %d | %d | %.3f |\n", m.Source, m.Minute, stampUTC(m.At), m.Scheduled, m.Sent, m.Share)
	}
}
