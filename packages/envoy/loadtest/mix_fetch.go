package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
)

const mixDay = mixSampleWindows * mixSampleSlot

const mixTopKeys = 20

const mixSessionsStep = 60 * time.Second

func mixSampleStarts(from time.Time) []time.Time {
	rng := rand.New(rand.NewPCG(mixSampleSeed, 0))
	span := int((mixSampleSlot - mixSampleWindow) / time.Second)
	starts := make([]time.Time, mixSampleWindows)
	for i := range starts {
		offset := time.Duration(rng.IntN(span+1)) * time.Second
		starts[i] = from.Add(time.Duration(i)*mixSampleSlot + offset).UTC()
	}
	return starts
}

type mixKey struct{ method, route string }

type mixTally struct {
	requests float64
	callers  map[string]struct{}
}

func (t *mixTally) add(weight float64, caller string) {
	t.requests += weight
	t.callers[caller] = struct{}{}
}

func (t *mixTally) count() mixCount { return mixCount{Requests: t.requests, Callers: len(t.callers)} }

func tallyOf[K comparable](m map[K]*mixTally, k K) *mixTally {
	t := m[k]
	if t == nil {
		t = &mixTally{callers: map[string]struct{}{}}
		m[k] = t
	}
	return t
}

type mixHole struct {
	name   string
	counts map[string]float64
	total  float64
}

type mixRouteTally struct {
	basis           mixBasis
	requests        float64
	hours           mixHours
	statuses        map[string]float64
	notModified     float64
	callerKinds     map[string]*mixTally
	agents          map[userAgent]*mixTally
	credentials     map[string]*mixTally
	holes           []*mixHole
	bytes           []int64
	forms           map[string]*mixForm
	searchShapes    map[string]float64
	socketEnded     float64
	lifetimeSeconds float64
	lifetimesMS     []int64
}

type mixTallies struct {
	basis  mixBasis
	routes map[mixKey]*mixRouteTally
}

func newMixTallies(basis mixBasis) *mixTallies {
	return &mixTallies{basis: basis, routes: map[mixKey]*mixRouteTally{}}
}

var mixSocketRoutes = sync.OnceValue(func() []mixKey {
	var out []mixKey
	for _, route := range familyMounts(familyWebsockets) {
		out = append(out, mixKey{route.Method, route.Pattern})
	}
	return out
})

func (m *mixTallies) add(line requestLine, weight float64) {
	key := mixKey{line.Method, line.Route}
	t := m.routes[key]
	if t == nil {
		t = &mixRouteTally{
			basis:        m.basis,
			statuses:     map[string]float64{},
			callerKinds:  map[string]*mixTally{},
			agents:       map[userAgent]*mixTally{},
			credentials:  map[string]*mixTally{},
			forms:        map[string]*mixForm{},
			searchShapes: map[string]float64{},
		}
		m.routes[key] = t
	}
	hour := line.At.UTC().Hour()
	t.requests += weight
	t.hours[hour] += weight
	t.statuses[fmt.Sprintf("%dxx", line.Status/100)] += weight
	if line.Status == http.StatusNotModified {
		t.notModified += weight
	}
	caller := line.CallerKind + "\x00" + line.Caller
	tallyOf(t.callerKinds, line.CallerKind).add(weight, caller)
	tallyOf(t.agents, parseUserAgent(line.UserAgent)).add(weight, caller)
	if line.Credential != "" {
		kind, _, _ := strings.Cut(line.Credential, ":")
		tallyOf(t.credentials, kind).add(weight, caller)
	}
	for i, hole := range pathHoles(line.Route, line.Path) {
		if i == len(t.holes) {
			t.holes = append(t.holes, &mixHole{name: hole.Key, counts: map[string]float64{}})
		}
		t.holes[i].counts[hole.Value] += weight
		t.holes[i].total += weight
	}
	t.bytes = append(t.bytes, line.Bytes)
	if forms := routeForms[line.Method+" "+line.Route]; forms != nil {
		name := formOf(forms, line.Bytes)
		f := t.forms[name]
		if f == nil {
			f = &mixForm{Form: name}
			t.forms[name] = f
		}
		f.PerDay += weight
		f.PerHour[hour] += weight
	}
	if line.SearchShape != "" {
		t.searchShapes[line.SearchShape] += weight
	}
	if slices.Contains(mixSocketRoutes(), key) && line.Status == http.StatusSwitchingProtocols {
		t.socketEnded += weight
		t.lifetimeSeconds += weight * float64(line.ElapsedMS) / 1000
		t.lifetimesMS = append(t.lifetimesMS, line.ElapsedMS)
	}
}

func formOf(forms []routeForm, bytes int64) string {
	other := ""
	for _, form := range forms {
		switch {
		case form.BelowBytes == 0:
			other = form.Name
		case bytes < form.BelowBytes:
			return form.Name
		}
	}
	return other
}

func (m *mixTallies) estimate(method, pattern string) float64 {
	var sum float64
	for key, t := range m.routes {
		if key.route == pattern && (method == "" || key.method == method) {
			sum += t.requests
		}
	}
	return sum
}

func mixLine(red *redactor, entry loggingEntry) (requestLine, error) {
	fields, err := parseLineFields(entry.line())
	if err != nil {
		return requestLine{}, err
	}
	return requestLineOf(entry.Timestamp, red.fields(fields))
}

func (m *mixTallies) mixRoutes() []mixRoute {
	routes := make([]mixRoute, 0, len(m.routes))
	for key, t := range m.routes {
		routes = append(routes, t.mixRoute(key))
	}
	slices.SortFunc(routes, func(a, b mixRoute) int {
		return cmp.Or(cmp.Compare(a.Route, b.Route), cmp.Compare(a.Method, b.Method))
	})
	return routes
}

func (t *mixRouteTally) mixRoute(key mixKey) mixRoute {
	class := classifyRoute(key.method, key.route)
	route := mixRoute{
		Method:          key.method,
		Route:           key.route,
		Family:          class.Family,
		Kind:            class.Kind,
		RequestsPerDay:  t.requests,
		Basis:           t.basis,
		RequestsPerHour: t.hours,
		Statuses:        t.statuses,
		Conditional:     t.notModified > 0,
		CallerKinds:     map[string]float64{},
		Peers: mixPeers{
			CallerKinds: map[string]mixCount{},
			Credentials: map[string]mixCount{},
			RoomSchema:  mixUnavailable,
			Issuer:      mixUnavailable,
		},
		AnswerBytes: mixBytes{P50: quantileInt(t.bytes, 0.5), P95: quantileInt(t.bytes, 0.95)},
	}
	if t.requests > 0 {
		route.NotModifiedShare = t.notModified / t.requests
	}
	for kind, tally := range t.callerKinds {
		route.CallerKinds[kind] = tally.requests
		route.Peers.CallerKinds[kind] = tally.count()
	}
	for kind, tally := range t.credentials {
		route.Peers.Credentials[kind] = tally.count()
	}
	route.UserAgents = []mixAgent{}
	route.Peers.Agents = []mixAgent{}
	for ua, tally := range t.agents {
		agent := mixAgent{Product: ua.Product, Version: ua.Version, Requests: tally.requests, Callers: len(tally.callers)}
		route.UserAgents = append(route.UserAgents, agent)
		if !ua.Browser {
			route.Peers.Agents = append(route.Peers.Agents, agent)
		}
	}
	sortAgents(route.UserAgents)
	sortAgents(route.Peers.Agents)
	for _, hole := range t.holes {
		route.Keys = append(route.Keys, hole.spread())
	}
	for _, form := range routeForms[key.method+" "+key.route] {
		f := mixForm{Form: form.Name}
		if counted := t.forms[form.Name]; counted != nil {
			f = *counted
		}
		route.Forms = append(route.Forms, f)
	}
	if class.Kind == kindRead {
		route.Modeled = append(route.Modeled, mixModeledQuery)
	} else {
		route.Modeled = append(route.Modeled, mixModeledBody)
	}
	if class.Family == familySearch {
		route.Modeled = append(route.Modeled, mixModeledSearchText)
	}
	if len(t.searchShapes) > 0 {
		route.SearchShapes = t.searchShapes
	}
	return route
}

func sortAgents(agents []mixAgent) {
	slices.SortFunc(agents, func(a, b mixAgent) int {
		return cmp.Or(cmp.Compare(b.Requests, a.Requests), cmp.Compare(a.Product, b.Product), cmp.Compare(a.Version, b.Version))
	})
}

func (h *mixHole) spread() mixKeySpread {
	keys := make([]string, 0, len(h.counts))
	for key := range h.counts {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b string) int {
		return cmp.Or(cmp.Compare(h.counts[b], h.counts[a]), cmp.Compare(a, b))
	})
	spread := mixKeySpread{Hole: h.name, Top: []mixKeyWeight{}, Distinct: len(keys)}
	rest := h.total
	for _, key := range keys[:min(len(keys), mixTopKeys)] {
		spread.Top = append(spread.Top, mixKeyWeight{Key: key, Weight: h.counts[key] / h.total})
		rest -= h.counts[key]
	}
	if rest > 0 {
		spread.RestWeight = rest / h.total
	}
	return spread
}

func quantileInt(values []int64, q float64) int64 {
	if len(values) == 0 {
		return 0
	}
	slices.Sort(values)
	return nearestRank(values, q)
}

func (m *mixTallies) mixSockets() []mixSocket {
	sockets := make([]mixSocket, 0, len(mixSocketRoutes()))
	for _, key := range mixSocketRoutes() {
		socket := mixSocket{Route: key.route}
		if t := m.routes[key]; t != nil {
			socket.EndedPerDay = t.socketEnded
			socket.MeanConcurrent = t.lifetimeSeconds / mixDay.Seconds()
			socket.LifetimeP50Seconds = float64(quantileInt(t.lifetimesMS, 0.5)) / 1000
			socket.LifetimeP95Seconds = float64(quantileInt(t.lifetimesMS, 0.95)) / 1000
		}
		sockets = append(sockets, socket)
	}
	return sockets
}

func mixSessionsOf(query string, points []promPoint, routes []mixRoute) mixSessions {
	s := mixSessions{Metric: query}
	var daySum float64
	var hourSum [24]float64
	var hourN [24]int
	for _, p := range points {
		hour := p.At.UTC().Hour()
		daySum += p.Value
		hourSum[hour] += p.Value
		hourN[hour]++
		s.Day.Peak = max(s.Day.Peak, p.Value)
		s.Hours[hour].Peak = max(s.Hours[hour].Peak, p.Value)
	}
	if len(points) > 0 {
		s.Day.Mean = daySum / float64(len(points))
	}
	var dayPolls float64
	var hourPolls [24]float64
	for _, route := range routes {
		if route.Family != familyAnswersPoll {
			continue
		}
		dayPolls += route.RequestsPerDay
		for hour, n := range route.RequestsPerHour {
			hourPolls[hour] += n
		}
	}
	s.Day.AnswersPollsPerSecond = dayPolls / mixDay.Seconds()
	for hour := range s.Hours {
		if hourN[hour] > 0 {
			s.Hours[hour].Mean = hourSum[hour] / float64(hourN[hour])
		}
		s.Hours[hour].AnswersPollsPerSecond = hourPolls[hour] / time.Hour.Seconds()
	}
	return s
}

func mixCanonicalSHA256(doc mixDocument) (string, error) {
	doc.Source.SHA256 = ""
	b, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	return sha256Hex(b), nil
}

func runMixFetch(args []string) error {
	return mixFetchCommand(context.Background(), args, googleTokenSource, loggingQuota)
}

func mixFetchCommand(ctx context.Context, args []string, tokenSource func(context.Context) (oauth2.TokenSource, error), pacing loggingPacing) error {
	fs := newCommandFlagSet("mix-fetch", "", "")
	fromFlag := fs.String("from", "", "the day's start, RFC3339 at a whole UTC hour (required)")
	toFlag := fs.String("to", "", fmt.Sprintf("the day's end, RFC3339, %s after -from (required)", mixDay))
	out := fs.String("out", "", "the directory mix-<day>.json and MIX-<day>.md are written to (required)")
	view := fs.String("view", "", "the request-log view's resource name, projects/<p>/locations/<l>/buckets/<b>/views/<v> (required)")
	project := fs.String("project", "", "the Google project whose Cloud Monitoring holds the container's log_entry_count and the listener's live sessions (required)")
	sessionsQuery := fs.String("sessions-query", "", "the PromQL query answering one series, the listener's live sessions ("+mixSessionsMetric+"), for example sum(envoy_active_sessions{job=\"<listener's job>\"}) (required)")
	loggingAPI := fs.String("logging-api", loggingBase, "Cloud Logging's base URL, for a test server")
	monitoringAPI := fs.String("monitoring-api", cloudsqlMonitoringBase, "Cloud Monitoring's base URL, for a test server")
	prometheusAPI := fs.String("prometheus-api", "", "the Managed Prometheus query base, down to .../location/global/prometheus of the project, for the live-sessions read (required)")
	scheduleHours := fs.String("schedule-hours", "", "complete request-minute counts for comma-separated UTC hours 0 to 23, or all; writes schedule-<day>T<HH>.json beside the mix (default: no schedule pass)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen mix-fetch -from <t> -to <t+span> -out <dir> -view <view> -project <project> -sessions-query <PromQL>")
		_, _ = fmt.Fprintf(fs.Output(), "Reads the day's request lines from the request-log view as this process's Google identity: %d windows\n", mixSampleWindows)
		_, _ = fmt.Fprintf(fs.Output(), "of %s, one in each %s slot, every page of each, and an exact count of each mounted workload\n", mixSampleWindow, mixSampleSlot)
		_, _ = fmt.Fprintf(fs.Output(), "route whose sampled estimate is under %d a day, at most %d Logging requests a minute; writes the mix\n", mixExactBelow, loggingPerMinute)
		_, _ = fmt.Fprintln(fs.Output(), "document and its markdown. A read it cannot make whole makes the document incomplete, and exits 1 naming it.")
		_, _ = fmt.Fprintln(fs.Output(), "-schedule-hours also counts every request timestamp of each selected hour, separately from the sample.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *fromFlag == "" || *toFlag == "":
		return errors.New("-from and -to are required: the day's bounds, RFC3339")
	case *out == "":
		return errors.New("-out is required: the directory the mix is written to")
	case *view == "":
		return errors.New("-view is required: the request-log view's resource name")
	case *project == "":
		return errors.New("-project is required: the Google project whose Cloud Monitoring holds the day's series")
	case *sessionsQuery == "":
		return errors.New("-sessions-query is required: the PromQL query of the listener's live sessions")
	case *prometheusAPI == "":
		return errors.New("-prometheus-api is required: the Managed Prometheus query base for the live-sessions read")
	}
	from, err := time.Parse(time.RFC3339, *fromFlag)
	if err != nil {
		return fmt.Errorf("-from: %w", err)
	}
	to, err := time.Parse(time.RFC3339, *toFlag)
	if err != nil {
		return fmt.Errorf("-to: %w", err)
	}
	from, to = from.UTC(), to.UTC()
	switch {
	case to.Sub(from) != mixDay:
		return fmt.Errorf("-to must be %s after -from, the sample's %d slots of %s, not %s", mixDay, mixSampleWindows, mixSampleSlot, to.Sub(from))
	case !from.Equal(from.Truncate(time.Hour)):
		return fmt.Errorf("-from must be a whole UTC hour, so each hour holds the same windows: %s", from.Format(time.RFC3339))
	}
	hoursToCount, err := parseMixScheduleHours(*scheduleHours, from)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	tokens, err := tokenSource(ctx)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 2 * time.Minute}
	logger := newLogger("mix-fetch")

	logEntries, err := readLogEntryCount(ctx, client, *monitoringAPI, tokens, *project, from, to)
	if err != nil {
		return err
	}
	sessionPoints, err := readPromRange(ctx, client, *prometheusAPI, tokens, *sessionsQuery, from, to, mixSessionsStep)
	if err != nil {
		return err
	}

	lr := &loggingReader{client: client, base: *loggingAPI, tokens: tokens, views: []string{*view}, pacing: pacing}
	red := newRedactor(false)
	weight := mixDay.Seconds() / (mixSampleWindows * mixSampleWindow).Seconds()
	starts := mixSampleStarts(from)
	tallies := newMixTallies(mixBasisSample)
	var incomplete []string
	var sampleLines, unparsed int64
	var hours mixHours
	for i, start := range starts {
		filter := requestFilter + " " + timeFilter(start, start.Add(mixSampleWindow))
		err := lr.read(ctx, filter, loggingPageSize, func(entries []loggingEntry) bool {
			for _, entry := range entries {
				line, err := mixLine(red, entry)
				if err != nil {
					unparsed++
					continue
				}
				tallies.add(line, weight)
				sampleLines++
				hours[line.At.UTC().Hour()] += weight
			}
			return true
		})
		if err != nil {
			incomplete = append(incomplete, fmt.Sprintf("the window at %s: %v", start.Format(time.RFC3339), err))
			logger.Printf("the window at %s is not read whole: %v", start.Format(time.RFC3339), err)
		}
		if (i+1)%12 == 0 {
			logger.Printf("read %d of %d windows: %d lines in %d pages", i+1, len(starts), sampleLines, lr.pages)
		}
	}

	exact := newMixTallies(mixBasisExact)
	counted := map[mixKey]bool{}
	for _, mount := range workloadMounts() {
		if tallies.estimate(mount.Method, mount.Pattern) >= mixExactBelow {
			continue
		}
		counted[mixKey{mount.Method, mount.Pattern}] = true
		filter := requestFilter + " " + routeFilter(mount.Method, mount.Pattern) + " " + timeFilter(from, to)
		err := lr.read(ctx, filter, loggingPageSize, func(entries []loggingEntry) bool {
			for _, entry := range entries {
				line, err := mixLine(red, entry)
				if err != nil {
					unparsed++
					continue
				}
				if mountMatches(mount.Method, mount.Pattern, line.Method, line.Route) {
					exact.add(line, 1)
				}
			}
			return true
		})
		if err != nil {
			name := mountPattern(mount)
			incomplete = append(incomplete, fmt.Sprintf("the exact count of %s: %v", name, err))
			logger.Printf("the exact count of %s is not read whole: %v", name, err)
		}
	}
	for key := range tallies.routes {
		if counted[key] || counted[mixKey{"", key.route}] {
			delete(tallies.routes, key)
		}
	}
	for key, t := range exact.routes {
		tallies.routes[key] = t
	}
	if len(tallies.routes) == 0 {
		incomplete = append(incomplete, fmt.Sprintf("%s holds no request line from %s to %s", *view, from.Format(time.RFC3339), to.Format(time.RFC3339)))
	}
	logger.Printf("counted %d routes exactly; %d Logging requests, %d pages, %d lines, %d that are no request line",
		len(counted), lr.requests, lr.pages, lr.lines, unparsed)

	doc := mixDocument{
		Schema:          mixSchema,
		FamiliesVersion: familiesVersion,
		Source: mixSource{
			View:   *view,
			From:   from,
			To:     to,
			Filter: requestFilter,
			Sample: mixSample{
				Windows:       mixSampleWindows,
				WindowSeconds: int(mixSampleWindow.Seconds()),
				SlotSeconds:   int(mixSampleSlot.Seconds()),
				Seed:          mixSampleSeed,
				Starts:        starts,
				Weight:        weight,
			},
			PagesRead: lr.pages,
			LinesRead: lr.lines,
			Complete:  len(incomplete) == 0,
		},
		Totals: mixTotals{
			RequestLines:     float64(sampleLines) * weight,
			LogEntries:       logEntries,
			LogEntriesMetric: logEntryMetric,
		},
		Hours:   hours,
		Routes:  tallies.mixRoutes(),
		Sockets: tallies.mixSockets(),
	}
	doc.Sessions = mixSessionsOf(*sessionsQuery, sessionPoints, doc.Routes)
	if doc.Source.SHA256, err = mixCanonicalSHA256(doc); err != nil {
		return err
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	day := from.Format(time.DateOnly)
	jsonName := "mix-" + day + ".json"
	if err := os.WriteFile(filepath.Join(*out, jsonName), b, 0o644); err != nil {
		return err
	}
	md := renderMixMarkdown(doc, jsonName, sha256Hex(b), unparsed)
	var unscheduled []string
	for _, hour := range hoursToCount {
		name := "schedule-" + hour.Format("2006-01-02T15") + ".json"
		if err := os.Remove(filepath.Join(*out, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		sched, err := captureMixSchedule(ctx, lr, *view, hour)
		if err != nil {
			unscheduled = append(unscheduled, fmt.Sprintf("hour %s: %v", hour.Format(time.RFC3339), err))
			logger.Printf("the schedule of hour %s is not read whole, so no file is written: %v", hour.Format(time.RFC3339), err)
			continue
		}
		if sched.Total == 0 {
			logger.Printf("the schedule of hour %s has no request lines, so no file is written", hour.Format(time.RFC3339))
			continue
		}
		sb, err := json.MarshalIndent(sched, "", "  ")
		if err != nil {
			return err
		}
		sb = append(sb, '\n')
		if err := os.WriteFile(filepath.Join(*out, name), sb, 0o644); err != nil {
			return err
		}
		md += fmt.Sprintf("\n- Schedule `%s`: total %d; busiest minute %d, %d requests; SHA-256 `%s`.\n", name, sched.Total, sched.BusiestMinute, sched.Counts[sched.BusiestMinute], sha256Hex(sb))
		logger.Printf("wrote %s: %d request lines, busiest minute %d", filepath.Join(*out, name), sched.Total, sched.BusiestMinute)
	}
	if len(md) > mixMarkdownMax {
		return fmt.Errorf("MIX-%s.md is %d bytes, over its bound of %d", day, len(md), mixMarkdownMax)
	}
	if err := os.WriteFile(filepath.Join(*out, "MIX-"+day+".md"), []byte(md), 0o644); err != nil {
		return err
	}
	logger.Printf("wrote %s and MIX-%s.md: %d routes, %.0f request lines a day, complete %t",
		filepath.Join(*out, jsonName), day, len(doc.Routes), doc.Totals.RequestLines, doc.Source.Complete)
	var failures []string
	if len(incomplete) > 0 {
		failures = append(failures, fmt.Sprintf("the mix is not complete: %d reads could not be read whole: %s", len(incomplete), strings.Join(incomplete, "; ")))
	}
	if len(unscheduled) > 0 {
		failures = append(failures, fmt.Sprintf("no schedule was written for %d hours: %s", len(unscheduled), strings.Join(unscheduled, "; ")))
	}
	if len(failures) > 0 {
		return errors.New(strings.Join(failures, "; "))
	}
	return nil
}

func renderMixMarkdown(doc mixDocument, jsonName, fileSHA256 string, unparsed int64) string {
	var b strings.Builder
	src := doc.Source
	fmt.Fprintf(&b, "# The mix of %s to %s\n\n", src.From.Format(time.RFC3339), src.To.Format(time.RFC3339))
	fmt.Fprintf(&b, "Read by `loadgen mix-fetch` from the request-log view `%s`, filter `%s`.\n\n", src.View, src.Filter)
	fmt.Fprintf(&b, "- The JSON: `%s`, sha256 of the file `%s`; the document's own sha256 (its canonical JSON with `source.sha256` empty) `%s`.\n", jsonName, fileSHA256, src.SHA256)
	fmt.Fprintf(&b, "- Complete (every page of every read): **%t**. Pages read %d, lines read %d, lines that are no request line %d.\n", src.Complete, src.PagesRead, src.LinesRead, unparsed)
	fmt.Fprintf(&b, "- The sample: %d windows of %d s, one at a random offset in each %d-minute slot, seed %d; a sampled line stands for %g lines.\n",
		src.Sample.Windows, src.Sample.WindowSeconds, src.Sample.SlotSeconds/60, src.Sample.Seed, src.Sample.Weight)
	fmt.Fprintf(&b, "- Routes classed by the family table version %d. A route's basis is `exact` where its sampled estimate was under %d a day and every one of its lines of the day was counted.\n\n", doc.FamiliesVersion, mixExactBelow)

	b.WriteString("## Totals\n\n| request lines a day (sampled lines × weight) | the container's log entries a day (`" + doc.Totals.LogEntriesMetric + "`) |\n| ---: | ---: |\n")
	fmt.Fprintf(&b, "| %.0f | %d |\n\n", doc.Totals.RequestLines, doc.Totals.LogEntries)

	b.WriteString("## Requests by UTC hour (sampled)\n\n| hour | requests |\n| ---: | ---: |\n")
	for hour, n := range doc.Hours {
		fmt.Fprintf(&b, "| %02d | %.0f |\n", hour, n)
	}

	b.WriteString("\n## Routes\n\n| method | route | family | kind | requests a day | basis | 1xx | 2xx | 3xx | 4xx | 5xx | 304 share | bytes p50 | bytes p95 |\n")
	b.WriteString("| --- | --- | --- | --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, r := range doc.Routes {
		fmt.Fprintf(&b, "| %s | `%s` | %s | %s | %.0f | %s | %.0f | %.0f | %.0f | %.0f | %.0f | %.3f | %d | %d |\n",
			r.Method, r.Route, r.Family, r.Kind, r.RequestsPerDay, r.Basis,
			r.Statuses["1xx"], r.Statuses["2xx"], r.Statuses["3xx"], r.Statuses["4xx"], r.Statuses["5xx"],
			r.NotModifiedShare, r.AnswerBytes.P50, r.AnswerBytes.P95)
	}

	b.WriteString("\n## Forms\n\n| route | form | requests a day |\n| --- | --- | ---: |\n")
	for _, r := range doc.Routes {
		for _, f := range r.Forms {
			fmt.Fprintf(&b, "| %s `%s` | %s | %.0f |\n", r.Method, r.Route, f.Form, f.PerDay)
		}
	}

	b.WriteString("\n## Search shapes\n\n| route | search_shape | requests a day |\n| --- | --- | ---: |\n")
	for _, r := range doc.Routes {
		for _, shape := range slices.Sorted(maps.Keys(r.SearchShapes)) {
			fmt.Fprintf(&b, "| %s `%s` | %s | %.0f |\n", r.Method, r.Route, shape, r.SearchShapes[shape])
		}
	}

	b.WriteString("\n## Peers\n\nBy user-agent product and version (browsers left out), and by credential kind. The room clients' schema and a credential's issuer are recorded by no source of the day (`unavailable`).\n\n")
	b.WriteString("| method | route | peer | requests a day | callers |\n| --- | --- | --- | ---: | ---: |\n")
	for _, r := range doc.Routes {
		for _, a := range r.Peers.Agents {
			fmt.Fprintf(&b, "| %s | `%s` | %s %s | %.0f | %d |\n", r.Method, r.Route, a.Product, a.Version, a.Requests, a.Callers)
		}
		for _, kind := range slices.Sorted(maps.Keys(r.Peers.Credentials)) {
			c := r.Peers.Credentials[kind]
			fmt.Fprintf(&b, "| %s | `%s` | credential %s | %.0f | %d |\n", r.Method, r.Route, kind, c.Requests, c.Callers)
		}
	}

	b.WriteString("\n## Sockets\n\n| route | connections ended a day | mean concurrent | lifetime p50 s | lifetime p95 s |\n| --- | ---: | ---: | ---: | ---: |\n")
	for _, s := range doc.Sockets {
		fmt.Fprintf(&b, "| `%s` | %.0f | %.1f | %.1f | %.1f |\n", s.Route, s.EndedPerDay, s.MeanConcurrent, s.LifetimeP50Seconds, s.LifetimeP95Seconds)
	}

	fmt.Fprintf(&b, "\n## Live sessions\n\nFrom `%s`; the answers polls a second from the answers-poll family's routes.\n\n| span | mean | peak | answers polls a second |\n| --- | ---: | ---: | ---: |\n", doc.Sessions.Metric)
	fmt.Fprintf(&b, "| day | %.0f | %.0f | %.2f |\n", doc.Sessions.Day.Mean, doc.Sessions.Day.Peak, doc.Sessions.Day.AnswersPollsPerSecond)
	for hour, s := range doc.Sessions.Hours {
		fmt.Fprintf(&b, "| %02dZ | %.0f | %.0f | %.2f |\n", hour, s.Mean, s.Peak, s.AnswersPollsPerSecond)
	}
	return b.String()
}
