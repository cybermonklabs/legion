package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	mixItemsSchema = 1
	mixItemsFlag   = "mix-items"
)

type mixItemsDocument struct {
	Schema        int               `json:"schema"`
	Hour          time.Time         `json:"hour"`
	View          string            `json:"view,omitempty"`
	ReadAt        time.Time         `json:"read_at,omitzero"`
	Lines         int64             `json:"lines"`
	Complete      bool              `json:"complete"`
	NoGzip        *mixNoGzip        `json:"no_gzip,omitempty"`
	AnsweredPolls *mixAnsweredPolls `json:"answered_polls,omitempty"`
	Routes        []mixItemsRoute   `json:"routes"`
}

// mixNoGzip names the clients that take no gzip and how many times larger than a gzipped answer theirs
// is. Where AsSent holds, the file's sizes are as each client got them, and a route's Plain is the share of
// its requests without gzip. Otherwise all sizes are as a client that takes gzip would have got them.
type mixNoGzip struct {
	Products []string `json:"products"`
	Ratio    float64  `json:"ratio"`
	AsSent   bool     `json:"as_sent,omitempty"`
}

type mixItemsRoute struct {
	Method   string         `json:"method"`
	Route    string         `json:"route"`
	Requests int64          `json:"requests"`
	Holes    []string       `json:"holes"`
	Plain    float64        `json:"plain,omitempty"`
	Answers  mixItemAnswers `json:"answers"`
	Items    []mixItem      `json:"items"`
}

type mixItemAnswers struct {
	Lines int64 `json:"lines"`
	P50   int64 `json:"p50"`
	P90   int64 `json:"p90"`
	P95   int64 `json:"p95"`
}

// mixItem is the values of a path's parameters in the path's order, taken together, with their requests
// of the hour and the median size of their 2xx answers, nil where they had none.
type mixItem struct {
	values   []string
	requests int64
	bytes    *int64
	plain    *int64
}

// MarshalJSON writes [values, requests, bytes], and the requests without gzip after them where the item has their number.
func (i mixItem) MarshalJSON() ([]byte, error) {
	parts := []any{i.values, i.requests, i.bytes}
	if i.plain != nil {
		parts = append(parts, *i.plain)
	}
	return json.Marshal(parts)
}

// UnmarshalJSON reads [values, requests, bytes] and [values, requests, bytes, requests without gzip].
func (i *mixItem) UnmarshalJSON(b []byte) error {
	var parts []json.RawMessage
	if err := json.Unmarshal(b, &parts); err != nil {
		return err
	}
	into := []any{&i.values, &i.requests, &i.bytes, &i.plain}
	if len(parts) != len(into) && len(parts) != len(into)-1 {
		return fmt.Errorf("an item has %d parts, and not its values, its requests, its bytes and, where the file counts them, its requests without gzip", len(parts))
	}
	for at, part := range parts {
		if err := json.Unmarshal(part, into[at]); err != nil {
			return err
		}
	}
	return nil
}

type mixItemsInput struct {
	doc    mixItemsDocument
	name   string
	sha256 string
	routes map[mixKey]*mixItemsRoute
}

func readMixItems(path string) (*mixItemsInput, error) {
	b, sum, err := neighbourProfileBytes(path)
	if err != nil {
		return nil, fmt.Errorf("-%s: %w", mixItemsFlag, err)
	}
	in := &mixItemsInput{name: filepath.Base(path), sha256: sum, routes: map[mixKey]*mixItemsRoute{}}
	if err := json.Unmarshal(b, &in.doc); err != nil {
		return nil, fmt.Errorf("-%s %s: %w", mixItemsFlag, path, err)
	}
	if err := in.check(); err != nil {
		return nil, fmt.Errorf("-%s %s: %w", mixItemsFlag, path, err)
	}
	return in, nil
}

func mixItemHoles(route string) []string {
	holes := []string{}
	for _, hole := range routeHoles(route) {
		holes = append(holes, strings.TrimSuffix(hole, "..."))
	}
	return holes
}

func (in *mixItemsInput) check() error {
	d := &in.doc
	switch {
	case d.Schema != mixItemsSchema:
		return fmt.Errorf("it has schema %d; this loadgen reads schema %d", d.Schema, mixItemsSchema)
	case !d.Complete:
		return errors.New("it is not complete (complete false): a page of its hour was not read")
	case d.Hour.IsZero() || !d.Hour.Equal(d.Hour.Truncate(time.Hour)):
		return fmt.Errorf("its hour %s is no whole hour", d.Hour.Format(time.RFC3339Nano))
	case d.AnsweredPolls != nil && (d.AnsweredPolls.Share < 0 || d.AnsweredPolls.Share > 1):
		return fmt.Errorf("its answered_polls has the share %g, and not one from 0 to 1", d.AnsweredPolls.Share)
	}
	for i := range d.Routes {
		r := &d.Routes[i]
		key := mixKey{r.Method, r.Route}
		if in.routes[key] != nil {
			return fmt.Errorf("it names %s %s twice", r.Method, r.Route)
		}
		if r.Plain < 0 || r.Plain > 1 {
			return fmt.Errorf("%s %s reads the share %g without gzip, and not one from 0 to 1", r.Method, r.Route, r.Plain)
		}
		if holes := mixItemHoles(r.Route); !slices.Equal(r.Holes, holes) {
			return fmt.Errorf("%s %s has the parameters %q, and its holes name %q", r.Method, r.Route, holes, r.Holes)
		}
		for at, item := range r.Items {
			switch {
			case len(item.values) != len(r.Holes):
				return fmt.Errorf("item %d of %s %s has %d values for %d parameters", at+1, r.Method, r.Route, len(item.values), len(r.Holes))
			case item.requests < 1:
				return fmt.Errorf("item %d of %s %s has %d requests", at+1, r.Method, r.Route, item.requests)
			case item.plain != nil && (*item.plain < 0 || *item.plain > item.requests):
				return fmt.Errorf("item %d of %s %s has %d of its %d requests without gzip", at+1, r.Method, r.Route, *item.plain, item.requests)
			}
		}
		in.routes[key] = r
	}
	return nil
}

func (in *mixItemsInput) checkHour(doc mixDocument, hour int) error {
	if hour < 0 {
		return fmt.Errorf("-%s cannot be used with -mix-hour day: the file holds the requests of one hour", mixItemsFlag)
	}
	replayed := doc.Source.From.UTC().Truncate(mixDay).Add(time.Duration(hour) * time.Hour)
	if doc.Agents != nil {
		replayed = doc.Agents.Hour.UTC()
	}
	if !in.doc.Hour.Equal(replayed) {
		return fmt.Errorf("-%s %s is of the hour %s, and the replay is of %s", mixItemsFlag, in.name, in.doc.Hour.UTC().Format(time.RFC3339), replayed.Format(time.RFC3339))
	}
	return nil
}

func (s *mixSetup) plainShare(e *mixEntry, item *mixItem) float64 {
	if s.opt.items == nil || e.source == nil || e.Kind == kindWrite {
		return 0
	}
	if item != nil && item.plain != nil {
		return float64(*item.plain) / float64(item.requests)
	}
	for _, key := range []mixKey{{e.source.Method, e.source.Route}, {e.Method, e.Route}} {
		if r := s.opt.items.routes[key]; r != nil {
			return r.Plain
		}
	}
	return 0
}

func (s *mixSetup) drawnPlainShare(e *mixEntry) float64 {
	if e.items == nil {
		return s.plainShare(e, nil)
	}
	var plain, requests float64
	for i, item := range e.items.items {
		requests += float64(item.requests)
		plain += float64(item.requests) * s.plainShare(e, &e.items.items[e.items.sent[i]])
	}
	return plain / requests
}

func (s *mixSetup) itemRoute(e *mixEntry) *mixItemsRoute {
	if s.opt.items == nil || e.source == nil || e.closes || e.oneProject {
		return nil
	}
	holes := routeHoles(e.Route)
	for _, key := range []mixKey{{e.source.Method, e.source.Route}, {e.Method, e.Route}} {
		if r := s.opt.items.routes[key]; r != nil && len(r.Items) > 0 && slices.Equal(r.Holes, holes) {
			return r
		}
	}
	return nil
}

var mixIssueItems = mixKey{"GET", "/api/v1/issues/{key}"}

func namesIssueInQuery(e *mixEntry) bool {
	q := mixReadQueries[e.Method+" "+e.Route]
	if q.uses(drawQuestion) {
		return true
	}
	resolver, _ := holeResolver(e.Route, "key")
	return (q.uses(drawKey) || q.uses(drawKeyRef)) && (resolver != resolveIssue || !slices.Contains(routeHoles(e.Route), "key"))
}

// itemGap says why the entry's addresses stay with the mix's own draw where the file holds its items.
func itemGap(e *mixEntry) string {
	holes := routeHoles(e.Route)
	if slices.Contains(holes, "session_id") {
		return "its {session_id} names a session of the run"
	}
	if e.Kind == kindWrite {
		resolver, _ := holeResolver(e.Route, "key")
		spec := mixTargetSpecs[e.Method+" "+e.Route]
		switch {
		case resolver != resolveIssue || !slices.Contains(holes, "key"):
			return "a write that names no issue by its key keeps the pool of what takes it"
		case spec.once:
			return "the write uses its item up, so it keeps the pool of what takes it"
		case spec.hole != "" && spec.hole != "key":
			return "the write goes to a row that its {" + spec.hole + "} names, so it keeps the pool of what takes it"
		}
		return ""
	}
	for _, hole := range holes {
		if resolver, _ := holeResolver(e.Route, hole); resolver == "" {
			return "no table of the copy holds its {" + hole + "}"
		}
	}
	return ""
}
