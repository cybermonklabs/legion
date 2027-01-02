// Package podview reads what the Agents page shows of a session that runs in a pod: the pod's
// state and its CPU, memory and disk against its limits from Google Cloud Managed Service for
// Prometheus, the session's model spend and the time of its last model call from BigQuery, and the
// address of the pod's logs in Cloud Logging. Each source is one the deployment already writes;
// this package only reads them, with the server's own Google credential.
package podview

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	defaultMonitoringAPI = "https://monitoring.googleapis.com"
	defaultBigQueryAPI   = "https://bigquery.googleapis.com"
	// Scope is the OAuth scope the reader's credential asks for: reading series and running
	// BigQuery jobs both fall under it, and IAM bounds what the credential may do.
	Scope = "https://www.googleapis.com/auth/cloud-platform"

	// SeriesTTL is how long one read of a pod's series serves. Cloud Monitoring samples the
	// Kubernetes system metrics once a minute, so a younger read could show nothing newer.
	SeriesTTL = time.Minute
	// TurnsTTL is the minimum interval between deployment-wide last-turn scans. The gateway's
	// calls reach BigQuery in loads about ten minutes apart.
	TurnsTTL = 5 * time.Minute
	// SpendTTL is the minimum interval between deployment-wide spend scans. The spend view is
	// refreshed hourly, and each scan reads about 100 GB whatever its session filter.
	SpendTTL = time.Hour
	// TurnsLookback bounds the read of the gateway's calls to their newest partitions: a session
	// whose last model call is older reads as none in that time.
	TurnsLookback = 7 * 24 * time.Hour
	// SeriesTimeout bounds one request's read of the pods' series, and one refresh of their bindings.
	SeriesTimeout = 30 * time.Second

	// restartWindow is how recently a container must have restarted for its pod to read as
	// restarting.
	restartWindow = "15m"
	// endWindow is how recently a pod must have been evicted, or a container of it killed for
	// memory and restarted, for the pod to read so.
	endWindow = "1h"
	// rateWindow is the window of the CPU rate: five samples of the system metric.
	rateWindow  = "5m"
	guestWindow = "4m59s"
	guestMinute = "59s"

	bigQueryTimeout       = 15 * time.Minute
	optionalSeriesTimeout = 10 * time.Second
	// askedFor is how long a session one request named stays in the background reads.
	askedFor = 24 * time.Hour
)

// tableName is a BigQuery table's full name as a setting writes it, project.dataset.table, which
// the queries quote whole between backticks.
var tableName = regexp.MustCompile(`^[a-z][a-z0-9-]{4,61}[a-z0-9]\.[A-Za-z0-9_]+\.[A-Za-z0-9_$-]+$`)

// projectID is a Google Cloud project id.
var projectID = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)

// seriesName is a Prometheus metric name.
var seriesName = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)

// volumeName is a Kubernetes volume's name, a DNS label.
var volumeName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// Location is a cluster and a namespace whose pods the view reads.
type Location struct {
	Cluster, Namespace string
}

// ErrNoLocations prevents a pod read when the deployment has not bounded its locations.
var ErrNoLocations = errors.New("the pod view names no cluster and namespace to read pods in")

// Config is what the server reads pods with. A zero Project reads none.
type Config struct {
	// Project is the Google Cloud project whose Managed Service for Prometheus holds the pods'
	// series. Each BigQuery read runs as a job of its table's own project (tableProject).
	Project string
	// Locations restrict the full cluster/namespace pair in the recorded Sandbox and pod series.
	Locations []Location
	// PersonDomain is the sign-in domain in which a protected owner handle names a person.
	// Without one, a Kubernetes label cannot stand in for the person's email.
	PersonDomain string
	// Evictions accepts counters with pod/namespace or pod_name/namespace_name labels.
	// Empty reads no pod as evicted.
	Evictions []string
	// OOMKills is the counter of containers the kernel killed for memory, labelled with each
	// container's runtime id `container_id`; empty reads no pod as killed for memory.
	OOMKills string
	// DiskVolume is the pod volume whose claim the view shows as its disk; empty sums every claim
	// of the pod.
	DiskVolume                    string
	GuestDiskUsed, GuestDiskTotal string
	// SpendTable is the table or view of model spend, with a root_session_id and a usd column,
	// project.dataset.table; empty reads no spend.
	SpendTable string
	// CallsTable is the table of the model gateway's calls, with a session_id and an event_time
	// column, partitioned by event_time, project.dataset.table; empty reads no last turn.
	CallsTable string

	// MonitoringAPI and BigQueryAPI replace Google's endpoints, for a test's fakes.
	MonitoringAPI string
	BigQueryAPI   string
}

// Enabled says the deployment reads pods at all.
func (c Config) Enabled() bool { return c.Project != "" }

// Refusal is one field of a Config whose name a query cannot hold. Field is the Config field's
// name: Project, Locations, Evictions, OOMKills, DiskVolume, GuestDiskUsed, GuestDiskTotal,
// SpendTable or CallsTable.
type Refusal struct {
	Field string
	Err   error
}

// Refusals lists each field of c whose names a query cannot hold, in field order.
func (c Config) Refusals() []Refusal {
	var refusals []Refusal
	refuse := func(field string, err error) { refusals = append(refusals, Refusal{Field: field, Err: err}) }
	if !c.Enabled() {
		besides := errors.New("read only beside the pod view's project")
		for _, field := range []struct {
			name string
			set  bool
		}{{"Locations", len(c.Locations) > 0}, {"Evictions", len(c.Evictions) > 0}, {"OOMKills", c.OOMKills != ""},
			{"DiskVolume", c.DiskVolume != ""}, {"GuestDiskUsed", c.GuestDiskUsed != ""}, {"GuestDiskTotal", c.GuestDiskTotal != ""},
			{"SpendTable", c.SpendTable != ""}, {"CallsTable", c.CallsTable != ""}} {
			if field.set {
				refuse(field.name, besides)
			}
		}
		return refusals
	}
	if !projectID.MatchString(c.Project) {
		refuse("Project", fmt.Errorf("%q is not a Google Cloud project id", c.Project))
	}
	for _, location := range c.Locations {
		if !volumeName.MatchString(location.Cluster) || !volumeName.MatchString(location.Namespace) {
			refuse("Locations", fmt.Errorf("%q is not a cluster/namespace pair of Kubernetes names", location.Cluster+"/"+location.Namespace))
			break
		}
	}
	for _, name := range c.Evictions {
		if !seriesName.MatchString(name) {
			refuse("Evictions", fmt.Errorf("%q is not a Prometheus metric name", name))
			break
		}
	}
	if c.OOMKills != "" && !seriesName.MatchString(c.OOMKills) {
		refuse("OOMKills", fmt.Errorf("%q is not a Prometheus metric name", c.OOMKills))
	}
	if c.DiskVolume != "" && !volumeName.MatchString(c.DiskVolume) {
		refuse("DiskVolume", fmt.Errorf("%q is not a Kubernetes volume name", c.DiskVolume))
	}
	for _, guest := range []struct{ field, name string }{{"GuestDiskUsed", c.GuestDiskUsed}, {"GuestDiskTotal", c.GuestDiskTotal}} {
		switch {
		case guest.name == "":
		case !seriesName.MatchString(guest.name):
			refuse(guest.field, fmt.Errorf("%q is not a Prometheus metric name", guest.name))
		case c.DiskVolume == "":
			refuse(guest.field, errors.New("read only beside the disk volume, the volume it measures"))
		case guest.field == "GuestDiskTotal" && c.GuestDiskUsed == "":
			refuse(guest.field, errors.New("read only beside the guest's used bytes, which it bounds"))
		}
	}
	if c.SpendTable != "" && !tableName.MatchString(c.SpendTable) {
		refuse("SpendTable", fmt.Errorf("%q is not a BigQuery table name, project.dataset.table", c.SpendTable))
	}
	if c.CallsTable != "" && !tableName.MatchString(c.CallsTable) {
		refuse("CallsTable", fmt.Errorf("%q is not a BigQuery table name, project.dataset.table", c.CallsTable))
	}
	return refusals
}

// State is what a pod is doing, as the view names it.
type State string

const (
	StateRunning         State = "running"
	StateRestarting      State = "restarting"
	StateKilledForMemory State = "killed_for_memory"
	StateEvicted         State = "evicted"
	StatePending         State = "pending"
	StateEnded           State = "ended"
	// StateUnknown is a pod Cloud Monitoring holds no phase of.
	StateUnknown State = "unknown"
)

// Session pairs a visible session id with its recorded pod binding.
type Session struct {
	ID string
	Binding
}

// Reading is what the view shows of one session's pod. A nil figure is one its source did not
// give; a zero read time is a source not read yet, or not configured.
type Reading struct {
	SessionID string
	Pod       string
	// Project, Cluster and Namespace locate the pod in Cloud Monitoring.
	Project, Cluster, Namespace string
	State                       State
	Restarts                    *int64
	CPUCores, CPULimitCores     *float64
	MemoryBytes, MemoryLimit    *float64
	DiskBytes, DiskLimit        *float64
	// MeasuredAt is when the series were read.
	MeasuredAt time.Time
	// LastTurnAt is the session's newest model call within TurnsLookback, nil for none;
	// TurnsReadAt is when that was read.
	LastTurnAt  *time.Time
	TurnsReadAt time.Time
	// SpendUSD is the session's model spend in the spend table, 0 for no row; SpendReadAt is when
	// it was read.
	SpendUSD    *float64
	SpendReadAt time.Time
	// LogsURL opens the bound pod's container logs in Cloud Logging.
	LogsURL string
}

// Reader reads pods for the view. Its zero value is not usable; New makes one.
type Reader struct {
	cfg      Config
	client   *http.Client
	lifetime context.Context
	now      func() time.Time

	seriesMu       sync.Mutex
	series         map[Session]podSeries
	bindings       map[string]Binding
	bindingsAt     time.Time
	bindingsErr    error
	bindingRefresh singleflight.Group

	metrics *sharedMetrics
}

// New uses client for the server's authorized Google requests. BigQuery sources require db,
// the Dispatch database shared by all replicas. Refreshes run on lifetime.
func New(lifetime context.Context, cfg Config, client *http.Client, now func() time.Time, db *store.Pool) *Reader {
	cfg.MonitoringAPI = cmp.Or(cfg.MonitoringAPI, defaultMonitoringAPI)
	cfg.BigQueryAPI = cmp.Or(cfg.BigQueryAPI, defaultBigQueryAPI)
	r := &Reader{cfg: cfg, client: client, lifetime: lifetime, now: now, series: map[Session]podSeries{}}
	if cfg.CallsTable != "" || cfg.SpendTable != "" {
		if db == nil {
			panic("podview: BigQuery metrics require the Dispatch database")
		}
		r.metrics = &sharedMetrics{db: db}
	}
	return r
}

// Read answers one Reading for each session, in order. It reads expired pod series from
// Cloud Monitoring. BigQuery metrics come from the saved snapshot; no request waits for its
// refresh.
func (r *Reader) Read(ctx context.Context, sessions []Session) ([]Reading, error) {
	if len(r.cfg.Locations) == 0 {
		return nil, ErrNoLocations
	}
	if len(sessions) == 0 {
		return []Reading{}, nil
	}
	series, err := r.podSeries(ctx, sessions)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	var metrics map[string]metricReading
	if r.metrics != nil {
		metrics = r.readMetrics(ctx, sessions)
	}
	readings := make([]Reading, 0, len(sessions))
	for _, session := range sessions {
		reading := series[session].reading(session, r.cfg.Project)
		metric := metrics[session.ID]
		reading.SpendUSD, reading.SpendReadAt = metric.spend, metric.spendAt
		reading.LastTurnAt, reading.TurnsReadAt = metric.turn, metric.turnAt
		readings = append(readings, reading)
	}
	return readings, nil
}

// StoredReadings answers Read from memory, where that holds the series of each of sessions. It starts no read, joins none and
// stands behind no lock, so false says to ask Read. The spend and the last turn are in the database, so a reader that
// shows them answers nothing from memory.
func (r *Reader) StoredReadings(sessions []Session) ([]Reading, bool) {
	if r.metrics != nil || !r.seriesMu.TryLock() {
		return nil, false
	}
	defer r.seriesMu.Unlock()
	now := r.now()
	readings := make([]Reading, 0, len(sessions))
	for _, session := range sessions {
		kept, fresh := r.freshSeries(session, now)
		if !fresh {
			return nil, false
		}
		readings = append(readings, kept.reading(session, r.cfg.Project))
	}
	return readings, true
}

func (r *Reader) freshSeries(session Session, now time.Time) (podSeries, bool) {
	kept, ok := r.series[session]
	return kept, ok && now.Sub(kept.at) < SeriesTTL
}

func (r *Reader) podSeries(ctx context.Context, sessions []Session) (map[Session]podSeries, error) {
	optionalDeadline := time.Now().Add(optionalSeriesTimeout)
	now := r.now()
	answer := make(map[Session]podSeries, len(sessions))
	var stale []Session
	r.seriesMu.Lock()
	for _, session := range sessions {
		if kept, fresh := r.freshSeries(session, now); fresh {
			answer[session] = kept
		} else {
			stale = append(stale, session)
		}
	}
	r.seriesMu.Unlock()
	if len(stale) == 0 {
		return answer, nil
	}

	type batch struct {
		pods   []string
		series map[string]podSeries
	}
	batches := make(map[Location]*batch)
	for _, session := range stale {
		read := batches[session.Location]
		if read == nil {
			read = new(batch)
			batches[session.Location] = read
		}
		read.pods = append(read.pods, session.Pod)
	}
	ctx, cancel := context.WithTimeout(ctx, SeriesTimeout)
	defer cancel()
	group, groupCtx := errgroup.WithContext(ctx)
	for at, read := range batches {
		group.Go(func() error {
			var err error
			read.series, err = r.readSeries(groupCtx, at, read.pods, now, optionalDeadline)
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}

	r.seriesMu.Lock()
	defer r.seriesMu.Unlock()
	for _, session := range stale {
		read := batches[session.Location].series[session.Pod]
		if !r.series[session].at.After(now) {
			r.series[session] = read
		}
		answer[session] = read
	}
	for session, kept := range r.series {
		if now.Sub(kept.at) >= askedFor {
			delete(r.series, session)
		}
	}
	return answer, nil
}

func logsURL(project, cluster, namespace, pod string) string {
	if project == "" || cluster == "" || namespace == "" {
		return ""
	}
	filter := strings.Join([]string{
		`resource.type="k8s_container"`,
		`resource.labels.project_id="` + project + `"`,
		`resource.labels.cluster_name="` + cluster + `"`,
		`resource.labels.namespace_name="` + namespace + `"`,
		`resource.labels.pod_name="` + pod + `"`,
	}, "\n")
	return "https://console.cloud.google.com/logs/query;query=" + escapeConsole(filter) + "?project=" + escapeConsole(project)
}
