package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"golang.org/x/oauth2"
)

const (
	neighbourHoursFileName     = "neighbour-hours.json"
	neighbourHoursGateFileName = "neighbour-hours-gate.json"
)

const (
	neighbourHoursMost   = 7 * 24 * time.Hour
	neighbourHoursFewest = 24
	neighbourHoursFifth  = 0.2
)

// neighbourHoursNotHeld is the command's exit status where the calibration does not hold. It differs from
// a failed reading's, which writes no file and says nothing about the hour.
const neighbourHoursNotHeld = 3

// aFifth takes a hair off the bound, since 0.8 less 1 is a last bit above -0.2 in binary floating point.
func aFifth(change float64) bool { return math.Abs(change) >= neighbourHoursFifth-1e-9 }

// neighbourRelease is a release of another database's service: when it was fully in production, and the
// share by which it changed the work of the other databases together, below 0 where it took work away.
type neighbourRelease struct {
	At    time.Time `json:"at"`
	Share float64   `json:"share"`
	What  string    `json:"what"`
}

type neighbourReleaseRead struct {
	neighbourRelease
	Effect string `json:"effect"`
}

type neighbourHour struct {
	Start      time.Time `json:"start"`
	WorkS      float64   `json:"work_s"`
	InWindow   bool      `json:"in_window"`
	Incomplete string    `json:"incomplete,omitempty"`
}

func (h neighbourHour) String() string {
	return fmt.Sprintf("%s (%.1f s)", stampUTC(h.Start), h.WorkS)
}

// neighbourHoursFile is one reading. Busiest is the busiest hour inside the window, which the calibrated hour
// is held against, and AgainCPU is its CPU; CPU is that of the busiest hour of all 7 days. Heavier says that
// Busiest has a fifth less work than the calibrated hour or less, so that the calibrated load is the heavier.
type neighbourHoursFile struct {
	ProfileSHA256 string                 `json:"profile_sha256"`
	At            time.Time              `json:"at"`
	ReadAt        time.Time              `json:"read_at"`
	NewerSnapshot *time.Time             `json:"newer_snapshot"`
	AgeS          float64                `json:"age_s"`
	WindowStart   time.Time              `json:"window_start"`
	WindowEnd     time.Time              `json:"window_end"`
	WindowWhy     string                 `json:"window_why"`
	Releases      []neighbourReleaseRead `json:"releases"`
	WholeHours    int                    `json:"whole_hours"`
	Hours         []neighbourHour        `json:"hours"`
	Busiest       *neighbourHour         `json:"busiest"`
	Calibrated    neighbourHour          `json:"calibrated"`
	Ratio         float64                `json:"ratio"`
	CPU           *neighbourHoursCPU     `json:"cpu"`
	AgainCPU      *neighbourHoursCPU     `json:"again_cpu"`
	AgainCPUWhy   string                 `json:"again_cpu_why,omitempty"`
	Heavier       bool                   `json:"heavier,omitempty"`
	Holds         bool                   `json:"holds"`
	Why           string                 `json:"why"`
}

// neighbourHoursCPU is what the other databases' CPU at the profile's multiple would be in the busiest
// whole hour of the 7 days, which the window may leave out, by the arithmetic that gives the profile its
// target. FewestVCPUs is 0 where no tier holds it.
type neighbourHoursCPU struct {
	Hour                  neighbourHour    `json:"hour"`
	Multiple              float64          `json:"multiple"`
	Target                neighbourMinutes `json:"target_s_per_s"`
	P95                   float64          `json:"p95_s_per_s"`
	Peak                  float64          `json:"peak_s_per_s"`
	FewestVCPUs           int              `json:"fewest_vcpus"`
	CalibratedP95         float64          `json:"calibrated_p95_s_per_s"`
	CalibratedPeak        float64          `json:"calibrated_peak_s_per_s"`
	CalibratedFewestVCPUs int              `json:"calibrated_fewest_vcpus"`
	TierVCPUs             int              `json:"tier_vcpus,omitempty"`
	TierHolds             *bool            `json:"tier_holds,omitempty"`
}

// neighbourHourMetrics are the parts of a statement's time: its work is the first less the others.
var neighbourHourMetrics = []string{"aggregate/execution_time", "aggregate/io_time", "aggregate/lock_time"}

type neighbourHourRead struct {
	start   time.Time
	figures neighbourHourFigures
	held    [3][60]bool
	later   [3]bool
}

// incomplete says why an hour cannot be ranked: one that Cloud Monitoring holds in part would read as an
// hour of little work. All databases together show a gap, since one with no statement has no sample.
func (h neighbourHourRead) incomplete() string {
	missing := 0
	for m := range 60 {
		if !h.held[0][m] || !h.held[1][m] || !h.held[2][m] {
			missing++
		}
	}
	switch {
	case missing > 0:
		return fmt.Sprintf("%d of its 60 minutes are missing", missing)
	case !h.later[0] || !h.later[1] || !h.later[2]:
		return "no sample ends after it, so its last minute may not be whole"
	}
	return ""
}

func (h neighbourHourRead) databases(dispatchDB string) []string {
	return slices.DeleteFunc(sortedKeys(h.figures.exec), func(db string) bool { return db == "" || neighbourGroupOf(db, dispatchDB) == "" })
}

func (h neighbourHourRead) hour(dispatchDB string, windowStart time.Time) neighbourHour {
	us := 0.0
	for _, db := range h.databases(dispatchDB) {
		us += h.figures.workUs(db).sum()
	}
	return neighbourHour{Start: h.start, WorkS: math.Round(us/1e3) / 1e3, InWindow: !h.start.Before(windowStart), Incomplete: h.incomplete()}
}

type neighbourHoursReader struct {
	api, project, instance string
	tokens                 oauth2.TokenSource
}

// hours reads the clock hours from start to end, a day at a time: one answer for the whole week is longer
// than the client reads. It reads one minute past each day, since a sample there shows the last hour whole.
func (r neighbourHoursReader) hours(ctx context.Context, start, end time.Time) ([]neighbourHourRead, error) {
	var out []neighbourHourRead
	for from := start; from.Before(end); from = from.Add(24 * time.Hour) {
		to := from.Add(24 * time.Hour)
		if to.After(end) {
			to = end
		}
		day := make([]neighbourHourRead, int(to.Sub(from)/time.Hour))
		for i := range day {
			day[i].start = from.Add(time.Duration(i) * time.Hour)
			day[i].figures = neighbourHourFigures{exec: map[string]neighbourMinutes{}, io: map[string]neighbourMinutes{}, lock: map[string]neighbourMinutes{}}
		}
		for k, name := range neighbourHourMetrics {
			metric := insightsMetricPrefix + name
			series, err := readGroupedSeries(ctx, shortClient, r.api, r.tokens, r.project, metric, insightsFilter(metric, r.project, r.instance),
				"ALIGN_DELTA", []string{"resource.label.database"}, cloudsqlAlignment, from, to.Add(cloudsqlAlignment))
			if err != nil {
				return nil, err
			}
			var last time.Time
			for _, s := range series {
				minutes := make([]neighbourMinutes, len(day))
				for _, p := range s.points {
					if p.At.After(last) {
						last = p.At
					}
					if m, ok := minuteIndex(from, p.At); ok && m/60 < len(day) {
						minutes[m/60][m%60] += p.Value
						day[m/60].held[k][m%60] = true
					}
				}
				for i, v := range minutes {
					of := []map[string]neighbourMinutes{day[i].figures.exec, day[i].figures.io, day[i].figures.lock}[k]
					of[s.labels["database"]] = of[s.labels["database"]].plus(v)
				}
			}
			for i := range day {
				day[i].later[k] = last.After(day[i].start.Add(time.Hour))
			}
		}
		out = append(out, day...)
	}
	return out, nil
}

func (r neighbourHoursReader) cpu(ctx context.Context, start time.Time) (neighbourMinutes, error) {
	var out neighbourMinutes
	points, err := readCloudSQLSeries(ctx, shortClient, r.api, r.tokens, r.project, neighbourCPUUsageMetric, cloudsqlAlignSum,
		cloudsqlDatabaseID(r.project, r.instance), start, start.Add(time.Hour))
	if err != nil {
		return out, err
	}
	var held [60]bool
	for _, p := range points {
		if m, ok := minuteIndex(start, p.At); ok && m < len(held) {
			out[m] += p.Value / cloudsqlAlignment.Seconds()
			held[m] = true
		}
	}
	return out, neighbourWholeWindow(neighbourCPUUsageMetric, 0, len(held), func(m int) bool { return held[m] })
}

func readNeighbourReleases(path string) ([]neighbourRelease, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("-releases: %w", err)
	}
	var read []struct {
		At    *time.Time `json:"at"`
		Share *float64   `json:"share"`
		What  string     `json:"what"`
	}
	if err := strictJSON(b, &read); err != nil {
		return nil, fmt.Errorf("-releases %s is not a JSON list of {at, share, what}: %w", path, err)
	}
	if read == nil {
		return nil, fmt.Errorf("-releases %s holds no list: [] says that there was no release", path)
	}
	releases := []neighbourRelease{}
	for i, r := range read {
		if r.At == nil || r.Share == nil || strings.TrimSpace(r.What) == "" || *r.Share < -1 {
			return nil, fmt.Errorf("-releases %s: release %d needs at, the RFC 3339 time when it was fully in production, share, the share of the other databases' work that it changed (0.25 for a quarter more, -0.25 for a quarter less), and what, its name", path, i+1)
		}
		releases = append(releases, neighbourRelease{At: r.At.UTC(), Share: *r.Share, What: r.What})
	}
	slices.SortStableFunc(releases, func(a, b neighbourRelease) int { return a.At.Compare(b.At) })
	return releases, nil
}

// neighbourHoursWindow is the start of the hours that may stand for the load: the last release that changed
// the work by a fifth or more, since the hours before it are of a load that production no longer has, or
// 7 days before the moment where no such release came since.
func neighbourHoursWindow(at time.Time, releases []neighbourRelease) (time.Time, string, []neighbourReleaseRead) {
	first := at.Add(-neighbourHoursMost)
	start, why := first, "no release changed the work by a fifth or more in the 7 days, the longest window"
	read := []neighbourReleaseRead{}
	window := -1
	for _, r := range releases {
		effect := "it starts the window"
		switch {
		case r.At.After(at):
			effect = "none: it came after the moment"
		case !aFifth(r.Share):
			effect = "none: it changed under a fifth of the work"
		case !r.At.After(first):
			effect = "none: it is over 7 days before the moment"
		default:
			if window >= 0 {
				read[window].Effect = "none: a later release starts the window"
			}
			window = len(read)
			start, why = r.At, fmt.Sprintf("%s, fully in production at %s, changed the work by %+.1f%%", r.What, stampUTC(r.At), 100*r.Share)
		}
		read = append(read, neighbourReleaseRead{neighbourRelease: r, Effect: effect})
	}
	return start, why, read
}

func busiestNeighbourHour(hours []neighbourHour, of func(neighbourHour) bool) int {
	busiest := -1
	for i, h := range hours {
		if h.Incomplete == "" && of(h) && (busiest < 0 || h.WorkS > hours[busiest].WorkS) {
			busiest = i
		}
	}
	return busiest
}

func readNeighbourHours(ctx context.Context, r neighbourHoursReader, p neighbourProfile, sum string, at time.Time, releases []neighbourRelease, tierVCPUs int) (neighbourHoursFile, error) {
	dispatchDB := p.Instance.DispatchDatabase
	f := neighbourHoursFile{ProfileSHA256: sum, At: at, WindowEnd: at}
	f.WindowStart, f.WindowWhy, f.Releases = neighbourHoursWindow(at, releases)
	first := at.Add(-neighbourHoursMost)
	if whole := first.Truncate(time.Hour); whole.Before(first) {
		first = whole.Add(time.Hour)
	}
	week, err := r.hours(ctx, first, at.Truncate(time.Hour))
	if err != nil {
		return f, err
	}
	calibrated, err := r.hours(ctx, p.Hour, p.Hour.Add(time.Hour))
	if err != nil {
		return f, err
	}
	f.Calibrated = calibrated[0].hour(dispatchDB, f.WindowStart)
	switch {
	case f.Calibrated.Incomplete != "":
		return f, fmt.Errorf("%w: the calibrated hour %s: %s", errMonitoringLate, stampUTC(p.Hour), f.Calibrated.Incomplete)
	case f.Calibrated.WorkS == 0:
		return f, fmt.Errorf("the calibrated hour %s holds no work of the other databases: no hour can be held against it", stampUTC(p.Hour))
	}
	f.Hours = make([]neighbourHour, len(week))
	for i, h := range week {
		f.Hours[i] = h.hour(dispatchDB, f.WindowStart)
		if f.Hours[i].InWindow && f.Hours[i].Incomplete == "" {
			f.WholeHours++
		}
	}
	again := busiestNeighbourHour(f.Hours, func(h neighbourHour) bool { return h.InWindow })
	if again >= 0 {
		f.Busiest, f.Ratio = &f.Hours[again], f.Hours[again].WorkS/f.Calibrated.WorkS
	}
	if i := busiestOfTheWeek(f.Hours); i >= 0 {
		if f.CPU, err = r.arithmetic(ctx, p, week[i], f.Hours[i], tierVCPUs); err != nil {
			return f, err
		}
		if again == i {
			f.AgainCPU = f.CPU
		} else if again >= 0 {
			if f.AgainCPU, err = r.arithmetic(ctx, p, week[again], f.Hours[again], tierVCPUs); err != nil {
				f.AgainCPUWhy = err.Error()
			}
		}
	}
	f.judge(p.Sizes.Newer)
	return f, nil
}

func busiestOfTheWeek(hours []neighbourHour) int {
	return busiestNeighbourHour(hours, func(neighbourHour) bool { return true })
}

func (f *neighbourHoursFile) judge(newer *neighbourSnapshotRef) {
	var not []string
	week := ""
	if i := busiestOfTheWeek(f.Hours); i >= 0 {
		week = fmt.Sprintf("; the busiest hour of the 7 days is %s", f.Hours[i])
	}
	apart := f.Busiest != nil && aFifth(f.Ratio-1)
	f.Heavier = apart && f.Ratio < 1
	if f.WholeHours < neighbourHoursFewest {
		not = append(not, fmt.Sprintf("the window from %s to %s holds %s, fewer than %d", stampUTC(f.WindowStart), stampUTC(f.WindowEnd), plural(f.WholeHours, "whole hour"), neighbourHoursFewest))
	}
	if apart && !f.Heavier {
		not = append(not, fmt.Sprintf("the busiest hour of the window, %s, has %.4g times the work of the calibrated hour, %s: a fifth or more apart", f.Busiest, f.Ratio, f.Calibrated))
	}
	if newer == nil {
		not = append(not, "the profile records no pair of catalog snapshots, so the calibration has no age")
	} else {
		at := newer.StartedAt.UTC()
		age := f.At.Sub(at)
		f.NewerSnapshot, f.AgeS = &at, age.Seconds()
		if age > neighbourHoursMost {
			not = append(not, fmt.Sprintf("the newer snapshot, %s, is %s old: more than 7 days", stampUTC(at), age))
		}
	}
	if len(not) > 0 {
		f.Why = strings.Join(not, "; ") + week
		return
	}
	f.Holds = true
	below := ""
	if f.Heavier {
		below = ", a fifth or more below it, so that the calibrated load is the heavier one"
	}
	f.Why = fmt.Sprintf("the busiest hour of the window, %s, has %.4g times the work of the calibrated hour, %s%s, and the newer snapshot is %s old%s", f.Busiest, f.Ratio, f.Calibrated, below, f.At.Sub(*f.NewerSnapshot), week)
}

func (r neighbourHoursReader) arithmetic(ctx context.Context, p neighbourProfile, read neighbourHourRead, hour neighbourHour, tierVCPUs int) (*neighbourHoursCPU, error) {
	if len(p.Instance.CPUPerWork) == 0 {
		var err error
		if read.figures.cpu, err = r.cpu(ctx, read.start); err != nil {
			return nil, err
		}
	}
	c := &neighbourHoursCPU{Hour: hour, Multiple: p.Multiple, Target: roundMinutes(p.groupCPU(read.figures, read.databases(p.Instance.DispatchDatabase))), TierVCPUs: tierVCPUs}
	calibrated, _ := neighbourGroupsTotal(p.Groups)
	busiest, own := neighbourTierOf(c.Target, nil), neighbourTierOf(calibrated, nil)
	c.P95, c.Peak, c.FewestVCPUs = busiest.TargetP95, busiest.TargetPeak, busiest.TargetVCPUs
	c.CalibratedP95, c.CalibratedPeak, c.CalibratedFewestVCPUs = own.TargetP95, own.TargetPeak, own.TargetVCPUs
	if tierVCPUs > 0 {
		c.TierHolds = new(neighbourTierHolds(tierVCPUs, c.P95, c.Peak))
	}
	return c, nil
}

func runNeighbourHours(args []string) error {
	return neighbourHoursCommand(context.Background(), args, googleTokenSource, clock.Real())
}

func neighbourHoursCommand(ctx context.Context, args []string, tokenSource func(context.Context) (oauth2.TokenSource, error), now clock.Clock) error {
	fs := newCommandFlagSet("neighbour-hours", "-profile <profile> -project <project> -instance <name> -releases <file> -out <file> [-at <RFC 3339>] [-tier <neighbour-cpu.json>] [-api <url>]",
		`Reads from Cloud Monitoring, as this process's Google identity (Application Default Credentials), the
work of the other databases in each clock hour (UTC) of the 7 days before a moment, and says whether the
hour that -profile was calibrated on still stands for their load. The work of an hour is the time of its
statements less their I/O and lock time (Query Insights' aggregate execution_time, io_time and
lock_time), of every database but Dispatch's and the server's own, the profile's measure.

The window ends at the moment, -at, and only whole hours before it count. It starts where the last
release that changed the work by a fifth or more was fully in production, or 7 days before the moment
where none did. The busiest hour is the whole hour of the window with the most work. An hour with a
minute missing in any of the three series, or with no sample after it, is named with why (incomplete),
is not ranked and does not count as whole. The calibrated hour is read again in the same way and must be
whole.

The calibration holds where the window has at least `+fmt.Sprint(neighbourHoursFewest)+` whole hours, the busiest hour's work is less than a fifth
above the calibrated hour's (exactly a fifth does not hold), and the moment is at most 7 days
after the newer of the profile's two catalog snapshots. A profile made from a dry run's seed sizes
records no snapshot, so it never holds. Where the busiest hour's work is a fifth or more below the
calibrated hour's, the calibration holds as the heavier load (heavier). The hours are compared by the sum
of the databases' work, so an hour with less work can hold more of one database's.

-releases is a JSON list of {"at", "share", "what"}: when the release was fully in production, the share
of the other databases' work that it changed (0.25 for a quarter more, -0.25 for a quarter less) and its
name. [] says that there was none, so that nobody leaves one out by silence. A release after the moment
changes nothing.

-out gets: window_start, window_end and window_why; releases, each with its effect; hours, every hour of
the 7 days with its work_s and in_window; whole_hours, the window's; busiest, calibrated and ratio (the
first's work over the second's); newer_snapshot and age_s; holds and why. cpu is what the other
databases' CPU at the profile's multiple would be, by the arithmetic of the profile's target, in the
busiest whole hour of all 7 days, which the window may leave out: target_s_per_s by minute, its p95 and
highest minute, and the fewest vCPUs that hold them, 0 where no tier does, beside the same of the
calibrated hour; tier_holds says whether -tier's tier would hold it. again_cpu is the same of busiest;
where it alone could not be read, again_cpu_why says why and the reading stands.

Exits 0 where the calibration holds and `+fmt.Sprint(neighbourHoursNotHeld)+` where it does not, with the file written in both cases. With no
file it exits 1 where an input is missing or refused or the reading failed, and 2 for a flag it does not
know or cannot parse.`)
	profilePath := fs.String("profile", "", "neighbour-profile's output, whose hour the load was calibrated on (required)")
	project := fs.String("project", "", "the Google project of the instance that serves the databases in production (required)")
	instance := fs.String("instance", "", "that Cloud SQL instance (required)")
	releasesPath := fs.String("releases", "", "the releases of the other databases' services, a JSON list of {at, share, what}, [] for none (required)")
	atFlag := fs.String("at", "", "the moment the hours are read for, RFC 3339: a run's replay start, say (default: now)")
	tierPath := fs.String("tier", "", "the calibration's final "+neighbourCPUFileName+", whose tier is held against the busiest hour of the 7 days (default: none)")
	out := fs.String("out", "", "where the file is written (required)")
	api := fs.String("api", cloudsqlMonitoringBase, "Cloud Monitoring's base URL, for a test server")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *project == "":
		return errors.New("-project is required: the Google project of production's instance")
	case *instance == "":
		return errors.New("-instance is required: production's Cloud SQL instance")
	case *releasesPath == "":
		return errors.New("-releases is required: the releases of the other databases' services, a file that holds [] where there was none")
	case *out == "":
		return errors.New("-out is required: where the hours are written")
	}
	at := now.Now().UTC().Truncate(time.Second)
	readAt := at
	if *atFlag != "" {
		given, err := time.Parse(time.RFC3339, *atFlag)
		if err != nil {
			return fmt.Errorf("-at %q is not an RFC 3339 time", *atFlag)
		}
		if at = given.UTC(); at.After(readAt) {
			return fmt.Errorf("-at %s has not come yet: it is %s", stampUTC(at), stampUTC(readAt))
		}
	}
	p, sum, err := readNeighbourProfile(*profilePath)
	if err != nil {
		return err
	}
	if newer := p.Sizes.Newer; newer != nil && newer.StartedAt.After(at) {
		return fmt.Errorf("-at %s is before -profile's newer catalog snapshot, %s", stampUTC(at), stampUTC(newer.StartedAt))
	}
	releases, err := readNeighbourReleases(*releasesPath)
	if err != nil {
		return err
	}
	tierVCPUs := 0
	if *tierPath != "" {
		calibration, _, err := readStepFile[neighbourCPUFile](*tierPath, "calibration", "a "+neighbourCPUFileName, false)
		if err != nil {
			return err
		}
		if calibration.Tier != nil {
			tierVCPUs = calibration.Tier.VCPUs
		}
	}
	tokens, err := tokenSource(ctx)
	if err != nil {
		return err
	}
	var f neighbourHoursFile
	if err := readMonitoring(ctx, now, p.Hour.Add(time.Hour), func() (err error) {
		f, err = readNeighbourHours(ctx, neighbourHoursReader{api: *api, project: *project, instance: *instance, tokens: tokens}, p, sum, at, releases, tierVCPUs)
		return err
	}); err != nil {
		return err
	}
	f.ReadAt = readAt
	if err := writeIndentedJSON(*out, f); err != nil {
		return err
	}
	logger := newLogger("neighbour-hours")
	for _, h := range f.Hours {
		if h.Incomplete != "" {
			logger.Printf("%s is not counted: %s", stampUTC(h.Start), h.Incomplete)
		}
	}
	logger.Printf("holds %t: %s; wrote %s", f.Holds, f.Why, *out)
	if !f.Holds {
		return exitStatusError{status: neighbourHoursNotHeld, err: errors.New("the calibrated hour does not stand for the other databases' load: " + f.Why)}
	}
	return nil
}
