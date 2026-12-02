package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/oauth2"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
)

// loadgen route-census (F-dispatch-server-423) names the mounted workload routes nobody called in
// the last days: for each workload route of api.DeclaredRoutes, one filtered read of its request
// lines over the days with a page of one line, which says whether it had a call, beside the
// requests a day a mix document (mix-fetch) gives it. It names the days the request log held,
// each found by a read of one line of that day, since a view keeps no day before it was made: an
// older bucket's view, where one holds the days before, is read beside it (-view twice).

// censusRoute is one workload route's line of the census.
type censusRoute struct {
	Method  string
	Pattern string
	Class   routeClass
	// Called is whether a request line of the route is in the days; Read whether the read of it
	// was made whole, so a route not read is never listed as one with no call.
	Called bool
	Read   bool
	// PerDay and Basis are the mix's requests a day of the route, at every method for a mount that
	// takes them all.
	PerDay float64
	Basis  mixBasis
}

func runRouteCensus(args []string) error {
	return routeCensusCommand(context.Background(), args, googleTokenSource, loggingQuota, time.Now)
}

// routeCensusCommand is loadgen route-census with where its access tokens come from, how far apart
// its Logging reads go, and its clock, which the default end is today's start by.
func routeCensusCommand(ctx context.Context, args []string, tokenSource func(context.Context) (oauth2.TokenSource, error), pacing loggingPacing, now func() time.Time) error {
	fs := flag.NewFlagSet("route-census", flag.ExitOnError)
	days := fs.Int("days", 30, "how many whole UTC days before -to the census reads")
	out := fs.String("out", "", "the directory ROUTE-CENSUS-<date>.md is written to (required)")
	var views []string
	fs.Func("view", "a request-log view's resource name (required); give it again for an older bucket's view that holds the days before the first view's", func(v string) error {
		views = append(views, v)
		return nil
	})
	mixPath := fs.String("mix", "", "the mix document mix-fetch wrote, whose requests a day the census gives each route (required)")
	toFlag := fs.String("to", "", "the census's end, RFC3339 at a UTC midnight (default today's 00:00 UTC)")
	loggingAPI := fs.String("logging-api", loggingBase, "Cloud Logging's base URL, for a test server")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: loadgen route-census -days 30 -out <dir> -view <view> [-view <older view>] -mix <mix.json>")
		fmt.Fprintln(fs.Output(), "For each mounted workload route, reads whether the request-log view holds a line of it in the days, with")
		fmt.Fprintf(fs.Output(), "pages of one line, at most %d Logging requests a minute, and writes ROUTE-CENSUS-<date>.md: the days the\n", loggingPerMinute)
		fmt.Fprintln(fs.Output(), "log held, the routes with no call, and every route with the mix's requests a day.")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *days < 1:
		return fmt.Errorf("-days must be 1 or more, not %d", *days)
	case *out == "":
		return errors.New("-out is required: the directory the census is written to")
	case len(views) == 0:
		return errors.New("-view is required: the request-log view's resource name")
	case *mixPath == "":
		return errors.New("-mix is required: the mix document whose requests a day the census gives each route")
	}
	to := now().UTC().Truncate(24 * time.Hour)
	if *toFlag != "" {
		t, err := time.Parse(time.RFC3339, *toFlag)
		if err != nil {
			return fmt.Errorf("-to: %w", err)
		}
		if to = t.UTC(); !to.Equal(to.Truncate(24 * time.Hour)) {
			return fmt.Errorf("-to must be a UTC midnight, not %s", *toFlag)
		}
	}
	from := to.AddDate(0, 0, -*days)
	b, err := os.ReadFile(*mixPath)
	if err != nil {
		return err
	}
	var mix mixDocument
	if err := json.Unmarshal(b, &mix); err != nil {
		return fmt.Errorf("%s is no mix document: %w", *mixPath, err)
	}
	if mix.Schema != mixSchema {
		return fmt.Errorf("%s is a mix of schema %d, not %d", *mixPath, mix.Schema, mixSchema)
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	tokens, err := tokenSource(ctx)
	if err != nil {
		return err
	}
	lr := &loggingReader{client: &http.Client{Timeout: 2 * time.Minute}, base: *loggingAPI, tokens: tokens, views: views, pacing: pacing}
	logger := newLogger("route-census")

	var held, unreadDays []time.Time
	var unread []string
	for day := from; day.Before(to); day = day.AddDate(0, 0, 1) {
		found := false
		err := lr.read(ctx, requestFilter+" "+timeFilter(day, day.AddDate(0, 0, 1)), 1, func(entries []loggingEntry) bool {
			found = len(entries) > 0
			return !found
		})
		switch {
		case err != nil:
			unreadDays = append(unreadDays, day)
			unread = append(unread, fmt.Sprintf("the day %s: %v", day.Format(time.DateOnly), err))
		case found:
			held = append(held, day)
		}
	}
	logger.Printf("the request log holds %d of the %d days from %s", len(held), *days, from.Format(time.DateOnly))

	var routes []censusRoute
	for _, mount := range dispatchapi.DeclaredRoutes() {
		if !mount.Workload {
			continue
		}
		route := censusRoute{Method: mount.Method, Pattern: mount.Pattern, Class: classifyRoute(mount.Method, mount.Pattern)}
		for _, r := range mix.Routes {
			if r.Route == mount.Pattern && (mount.Method == "" || r.Method == mount.Method) {
				route.PerDay += r.RequestsPerDay
				route.Basis = r.Basis
			}
		}
		filter := requestFilter + " " + routeFilter(mount.Method, mount.Pattern) + " " + timeFilter(from, to)
		err := lr.read(ctx, filter, 1, func(entries []loggingEntry) bool {
			for _, entry := range entries {
				fields, err := parseLineFields(entry.TextPayload)
				if err != nil {
					continue
				}
				line, err := requestLineOf(entry.Timestamp, fields)
				if err == nil && line.Route == mount.Pattern && (mount.Method == "" || line.Method == mount.Method) {
					route.Called = true
				}
			}
			return !route.Called
		})
		if err != nil {
			unread = append(unread, fmt.Sprintf("the route %s: %v", strings.TrimSpace(mount.Method+" "+mount.Pattern), err))
		} else {
			route.Read = true
		}
		routes = append(routes, route)
	}

	name := "ROUTE-CENSUS-" + to.Format(time.DateOnly) + ".md"
	md := renderRouteCensus(routeCensusFacts{
		From: from, To: to, Days: *days, Views: views, Held: held, UnreadDays: unreadDays,
		Mix: mix, MixFile: filepath.Base(*mixPath), Routes: routes,
	})
	if err := os.WriteFile(filepath.Join(*out, name), []byte(md), 0o644); err != nil {
		return err
	}
	logger.Printf("wrote %s: %d workload routes, %d Logging requests", filepath.Join(*out, name), len(routes), lr.requests)
	if len(unread) > 0 {
		return fmt.Errorf("the census is not whole: %d reads failed: %s", len(unread), strings.Join(unread, "; "))
	}
	return nil
}

// routeCensusFacts are what ROUTE-CENSUS-<date>.md renders.
type routeCensusFacts struct {
	From, To   time.Time
	Days       int
	Views      []string
	Held       []time.Time
	UnreadDays []time.Time
	Mix        mixDocument
	MixFile    string
	Routes     []censusRoute
}

func renderRouteCensus(f routeCensusFacts) string {
	var b strings.Builder
	last := f.To.AddDate(0, 0, -1)
	fmt.Fprintf(&b, "# Route census of %s to %s\n\n", f.From.Format(time.DateOnly), last.Format(time.DateOnly))
	fmt.Fprintf(&b, "Read by `loadgen route-census` from %s, `%s`: for each mounted workload route (`api.DeclaredRoutes`), one filtered read of its request lines of the %d UTC days with a page of one line, which says whether it had a call. The requests a day are those of the mix `%s` of %s to %s (sha256 `%s`).\n\n",
		plural(len(f.Views), "request-log view"), strings.Join(f.Views, "`, `"), f.Days, f.MixFile,
		f.Mix.Source.From.Format(time.RFC3339), f.Mix.Source.To.Format(time.RFC3339), f.Mix.Source.SHA256)

	b.WriteString("## The days the request log held\n\n")
	fmt.Fprintf(&b, "The request log held request lines on %d of the %d days: %s.\n", len(f.Held), f.Days, dayRanges(f.Held))
	var empty []time.Time
	for day := f.From; day.Before(f.To); day = day.AddDate(0, 0, 1) {
		if !containsDay(f.Held, day) && !containsDay(f.UnreadDays, day) {
			empty = append(empty, day)
		}
	}
	if len(empty) > 0 {
		fmt.Fprintf(&b, "It held no line of %d days: %s. A route's \"no call\" covers only the days it held.\n", len(empty), dayRanges(empty))
	}
	if len(f.UnreadDays) > 0 {
		fmt.Fprintf(&b, "The read of %d days failed: %s.\n", len(f.UnreadDays), dayRanges(f.UnreadDays))
	}

	var none []censusRoute
	for _, r := range f.Routes {
		if r.Read && !r.Called {
			none = append(none, r)
		}
	}
	fmt.Fprintf(&b, "\n## Routes with no call in the days the log held (%d)\n\n", len(none))
	for _, r := range none {
		fmt.Fprintf(&b, "- `%s` (%s)\n", strings.TrimSpace(r.Method+" "+r.Pattern), r.Class.Family)
	}

	fmt.Fprintf(&b, "\n## Every workload route (%d)\n\n| method | route | family | kind | called | requests a day (mix) | basis |\n| --- | --- | --- | --- | --- | ---: | --- |\n", len(f.Routes))
	for _, r := range f.Routes {
		called := "no"
		switch {
		case !r.Read:
			called = "not read"
		case r.Called:
			called = "yes"
		}
		method := r.Method
		if method == "" {
			method = "any"
		}
		fmt.Fprintf(&b, "| %s | `%s` | %s | %s | %s | %.0f | %s |\n", method, r.Pattern, r.Class.Family, r.Class.Kind, called, r.PerDay, r.Basis)
	}
	return b.String()
}

// dayRanges names days as runs of consecutive days: 2026-11-26 to 2026-11-30, 2026-12-02.
func dayRanges(days []time.Time) string {
	if len(days) == 0 {
		return "none"
	}
	var runs []string
	start, prev := days[0], days[0]
	flush := func() {
		if start.Equal(prev) {
			runs = append(runs, start.Format(time.DateOnly))
		} else {
			runs = append(runs, start.Format(time.DateOnly)+" to "+prev.Format(time.DateOnly))
		}
	}
	for _, day := range days[1:] {
		if !day.Equal(prev.AddDate(0, 0, 1)) {
			flush()
			start = day
		}
		prev = day
	}
	flush()
	return strings.Join(runs, ", ")
}

func containsDay(days []time.Time, day time.Time) bool {
	for _, d := range days {
		if d.Equal(day) {
			return true
		}
	}
	return false
}
