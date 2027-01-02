package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const (
	mixHourSchema        = 1
	productionHourLayout = "2006-01-02T15:04Z"
)

const mixSocketCloses = 36 * time.Hour

type mixHourDocument struct {
	Schema          int             `json:"schema"`
	FamiliesVersion int             `json:"families_version"`
	Hour            time.Time       `json:"hour"`
	Source          mixHourSource   `json:"source"`
	Requests        float64         `json:"requests"`
	Routes          []mixHourRoute  `json:"routes"`
	Sockets         []mixHourSocket `json:"sockets"`
	ReadFormsDay    []mixFormsDay   `json:"read_forms_day"`
}

type mixHourSource struct {
	View          string           `json:"view"`
	Filter        string           `json:"filter"`
	PagesRead     int64            `json:"pages_read"`
	LinesRead     int64            `json:"lines_read"`
	NoRequestLine int64            `json:"no_request_line"`
	SocketsTo     time.Time        `json:"sockets_to"`
	ReadAt        time.Time        `json:"read_at"`
	Complete      bool             `json:"complete"`
	Counter       *mixCounterCheck `json:"counter,omitempty"`
}

type mixHourRoute struct {
	Method      string          `json:"method"`
	Route       string          `json:"route"`
	Requests    float64         `json:"requests"`
	Keys        []mixKeySpread  `json:"keys,omitempty"`
	AnswerBytes mixBytes        `json:"answer_bytes"`
	Calls       *mixRouteCalls  `json:"calls,omitempty"`
	TopCaller   *mixTopCaller   `json:"top_caller,omitempty"`
	Clients     []mixHourClient `json:"clients"`
}

type mixHourClient struct {
	Client       string              `json:"client"`
	Requests     float64             `json:"requests"`
	NotModified  float64             `json:"not_modified"`
	Statuses     map[string]float64  `json:"statuses"`
	CallerKinds  map[string]mixCount `json:"caller_kinds"`
	UserAgents   []mixAgent          `json:"user_agents"`
	Credentials  map[string]mixCount `json:"credentials"`
	Forms        map[string]float64  `json:"forms,omitempty"`
	SearchShapes map[string]float64  `json:"search_shapes,omitempty"`
	ReadForms    map[string]float64  `json:"read_forms,omitempty"`
}

type mixHourSocket struct {
	Method  string                `json:"method"`
	Route   string                `json:"route"`
	Clients []mixHourSocketClient `json:"clients"`
}

type mixHourSocketClient struct {
	Client   string  `json:"client"`
	MeanOpen float64 `json:"mean_open"`
}

func captureMixHour(ctx context.Context, lr *loggingReader, view string, hour time.Time, counter *mixCounter, items *mixItemsTally) (mixHourDocument, error) {
	end := hour.Add(time.Hour)
	d := mixHourDocument{Schema: mixHourSchema, FamiliesVersion: familiesVersion, Hour: hour, Routes: []mixHourRoute{}, Sockets: []mixHourSocket{}, ReadFormsDay: []mixFormsDay{},
		Source: mixHourSource{View: view, Filter: requestFilter + " " + timeFilter(hour, end), SocketsTo: end.Add(mixSocketCloses), ReadAt: time.Now().UTC()}}
	red := newRedactor(false)
	pages, lines, loggedPath := lr.pages, lr.lines, ""
	read := func(what, filter string, each func(requestLine)) error {
		before := lr.pages
		if err := lr.readMixPaths(ctx, red, filter, &d.Source.NoRequestLine, func(line requestLine, path string) {
			loggedPath = path
			each(line)
		}); err != nil {
			return fmt.Errorf("%s of hour %s: page %d was not read: %w", what, hour.Format(time.RFC3339), lr.pages-before+1, err)
		}
		return nil
	}
	all, clients := newMixTallies(mixBasisExact), map[string]*mixTallies{}
	calls, callers := callTallies{}, mixCallerTallies{}
	minutes := make([]mixReadMinute, 60)
	for i := range minutes {
		minutes[i].start = hour.Add(time.Duration(i) * time.Minute)
	}
	err := read("the request lines", d.Source.Filter, func(line requestLine) {
		minutes[line.At.UTC().Minute()].lines++
		all.add(line, 1)
		calls.add(line)
		callers.add(line)
		items.add(line, loggedPath)
		d.Requests++
		client := parseUserAgent(line.UserAgent).Product
		if clients[client] == nil {
			clients[client] = newMixTallies(mixBasisExact)
		}
		clients[client].add(line, 1)
	})
	if err == nil {
		d.Source.Counter, err = counter.compare(minutes, false)
	}
	for _, r := range all.mixRoutes() {
		route := mixHourRoute{Method: r.Method, Route: r.Route, Requests: r.RequestsPerDay, Keys: r.Keys, AnswerBytes: r.AnswerBytes,
			Calls: calls[mixKey{r.Method, r.Route}].calls(), TopCaller: callers.top(mixKey{r.Method, r.Route})}
		for _, client := range sortedKeys(clients) {
			if t := clients[client].routes[mixKey{r.Method, r.Route}]; t != nil {
				route.Clients = append(route.Clients, t.hourClient(mixKey{r.Method, r.Route}, client))
			}
		}
		d.Routes = append(d.Routes, route)
	}
	if err == nil {
		err = d.readFormsOfDay(read)
	}
	for _, key := range mixSocketRoutes() {
		if err != nil {
			break
		}
		open := map[string]float64{}
		err = read("the closes of "+key.route, requestFilter+" "+routeFilter(key.method, key.route)+" "+timeFilter(hour, d.Source.SocketsTo), func(line requestLine) {
			if line.Status != http.StatusSwitchingProtocols || !mountMatches(key.method, key.route, line.Method, line.Route) {
				return
			}
			from, to := line.At.Add(-time.Duration(line.ElapsedMS)*time.Millisecond), line.At
			if from.Before(hour) {
				from = hour
			}
			if to.After(end) {
				to = end
			}
			if to.After(from) {
				open[parseUserAgent(line.UserAgent).Product] += to.Sub(from).Seconds() / time.Hour.Seconds()
			}
		})
		socket := mixHourSocket{Method: key.method, Route: key.route, Clients: []mixHourSocketClient{}}
		for _, client := range sortedKeys(open) {
			socket.Clients = append(socket.Clients, mixHourSocketClient{Client: client, MeanOpen: open[client]})
		}
		d.Sockets = append(d.Sockets, socket)
	}
	d.Source.PagesRead, d.Source.LinesRead, d.Source.Complete = lr.pages-pages, lr.lines-lines, err == nil
	return d, err
}

func writeMixHour(ctx context.Context, lr *loggingReader, view string, hour time.Time, week *mixWeek, counter *mixCounter, out string) error {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	logger, name := newLogger("mix-fetch"), hour.Format("2006-01-02T15")+".json"
	items := newMixItemsTally()
	doc, readErr := captureMixHour(ctx, lr, view, hour, counter, items)
	path := filepath.Join(out, "mix-hour-"+name)
	if err := writeIndentedJSON(path, doc); err != nil {
		return err
	}
	logger.Printf("wrote %s: %.0f requests of %d routes, complete %t", path, doc.Requests, len(doc.Routes), doc.Source.Complete)
	path = filepath.Join(out, "mix-items-"+name)
	if err := writeMixItems(path, items.document(doc.Hour, doc.Source)); err != nil {
		return err
	}
	logger.Printf("wrote %s: the items of the same lines, with their keys, slugs and ids, which its owner alone may read", path)
	if doc.Source.ReadAt.Before(doc.Source.SocketsTo) {
		logger.Printf("the closes of the sockets are read to %s, before %s: a socket that is open since the hour is not counted", doc.Source.ReadAt.Format(time.RFC3339), doc.Source.SocketsTo.Format(time.RFC3339))
	}
	if readErr != nil || week == nil {
		return readErr
	}
	path = filepath.Join(out, "schedule-"+name)
	sched, sum, err := writeMixSchedule(ctx, lr, view, hour, week, counter, path)
	switch {
	case err != nil:
		return fmt.Errorf("no schedule is written for hour %s: %w", hour.Format(time.RFC3339), err)
	case sum == "":
		return fmt.Errorf("the schedule of hour %s has no request lines, so no file is written", hour.Format(time.RFC3339))
	}
	logger.Printf("wrote %s (SHA-256 %s): %d request lines, busiest minute %d", path, sum, sched.Total, sched.BusiestMinute)
	return nil
}

func (t *mixRouteTally) hourClient(key mixKey, client string) mixHourClient {
	r := t.mixRoute(key)
	out := mixHourClient{Client: client, Requests: t.requests, NotModified: t.notModified, Statuses: r.Statuses, CallerKinds: r.Peers.CallerKinds,
		UserAgents: r.UserAgents, Credentials: r.Peers.Credentials, SearchShapes: r.SearchShapes, ReadForms: t.readForms}
	for name, form := range t.forms {
		if out.Forms == nil {
			out.Forms = map[string]float64{}
		}
		out.Forms[name] = form.PerDay
	}
	return out
}

func readMixHour(path string) (mixHourDocument, string, error) {
	var d mixHourDocument
	b, err := os.ReadFile(path)
	if err != nil {
		return d, "", fmt.Errorf("-hour-count: %w", err)
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return d, "", fmt.Errorf("-hour-count %s: %w", path, err)
	}
	switch {
	case d.Schema != mixHourSchema:
		return d, "", fmt.Errorf("-hour-count %s has schema %d; this loadgen reads schema %d", path, d.Schema, mixHourSchema)
	case d.FamiliesVersion != familiesVersion:
		return d, "", fmt.Errorf("-hour-count %s was classed by families version %d; this loadgen's is %d", path, d.FamiliesVersion, familiesVersion)
	case !d.Source.Complete:
		return d, "", fmt.Errorf("-hour-count %s is not complete (source.complete false): a page of its hour was not read", path)
	}
	return d, sha256Hex(b), nil
}
