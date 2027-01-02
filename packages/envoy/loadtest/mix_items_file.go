package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
)

// mixGzipFrom is the size from which the server gzips an answer.
const mixGzipFrom = 2000

var mixNoGzipProducts = []string{"curl", "Python-urllib", "https-probe"}

type mixItemsTally struct {
	lines  int64
	routes map[mixKey]map[string]*mixPathTally
}

type mixPathTally struct {
	requests, withoutGzip int64
	gzipped, plain        []float64
}

func newMixItemsTally() *mixItemsTally {
	return &mixItemsTally{routes: map[mixKey]map[string]*mixPathTally{}}
}

func (t *mixItemsTally) add(line requestLine, path string) {
	t.lines++
	path, _, _ = strings.Cut(path, "?")
	key := mixKey{line.Method, line.Route}
	if t.routes[key] == nil {
		t.routes[key] = map[string]*mixPathTally{}
	}
	p := t.routes[key][path]
	if p == nil {
		p = &mixPathTally{}
		t.routes[key][path] = p
	}
	p.requests++
	withoutGzip := slices.Contains(mixNoGzipProducts, parseUserAgent(line.UserAgent).Product)
	if withoutGzip {
		p.withoutGzip++
	}
	switch {
	case line.Status/100 != 2 || !line.HasBytes:
	case withoutGzip:
		p.plain = append(p.plain, float64(line.Bytes))
	default:
		p.gzipped = append(p.gzipped, float64(line.Bytes))
	}
}

// noGzipRatio is how many times larger an answer is for a client that takes no gzip: the median over
// the reads of one path that both kinds of client made.
func (t *mixItemsTally) noGzipRatio() float64 {
	var ratios []float64
	for key, paths := range t.routes {
		if key.method != http.MethodGet {
			continue
		}
		for _, p := range paths {
			if len(p.gzipped) == 0 || len(p.plain) == 0 {
				continue
			}
			slices.Sort(p.gzipped)
			slices.Sort(p.plain)
			if gzipped := median(p.gzipped); gzipped > mixGzipFrom {
				ratios = append(ratios, median(p.plain)/gzipped)
			}
		}
	}
	if len(ratios) == 0 {
		return 1
	}
	slices.Sort(ratios)
	return median(ratios)
}

func (p *mixPathTally) sizes() []int64 {
	var out []int64
	for _, bytes := range slices.Concat(p.gzipped, p.plain) {
		out = append(out, int64(bytes))
	}
	slices.Sort(out)
	return out
}

func (t *mixItemsTally) document(hour time.Time, source mixHourSource) mixItemsDocument {
	d := mixItemsDocument{Schema: mixItemsSchema, Hour: hour, View: source.View, ReadAt: source.ReadAt, Lines: t.lines, Complete: source.Complete,
		NoGzip: &mixNoGzip{Products: mixNoGzipProducts, Ratio: math.Round(100*t.noGzipRatio()) / 100, AsSent: true}, Routes: []mixItemsRoute{}}
	var polls, answered int
	for key, paths := range t.routes {
		route := mixItemsRoute{Method: key.method, Route: key.route, Holes: mixItemHoles(key.route), Items: []mixItem{}}
		var all []int64
		var withoutGzip int64
		for path, p := range paths {
			sizes := p.sizes()
			all = append(all, sizes...)
			route.Requests += p.requests
			withoutGzip += p.withoutGzip
			values := pathHoles(key.route, path)
			if len(values) == 0 {
				continue
			}
			item := mixItem{requests: p.requests, plain: &p.withoutGzip}
			for _, value := range values {
				item.values = append(item.values, value.Value)
			}
			if len(sizes) > 0 {
				middle := nearestRank(sizes, 0.5)
				item.bytes = &middle
			}
			route.Items = append(route.Items, item)
		}
		route.Plain = math.Round(10000*float64(withoutGzip)/float64(route.Requests)) / 10000
		if slices.Sort(all); len(all) > 0 {
			route.Answers = mixItemAnswers{Lines: int64(len(all)), P50: nearestRank(all, 0.5), P90: nearestRank(all, 0.9), P95: nearestRank(all, 0.95)}
		}
		if classifyRoute(key.method, key.route).Family == familyAnswersPoll {
			empty, _ := slices.BinarySearch(all, mixEmptyPollBytes+1)
			polls, answered = polls+len(all), answered+len(all)-empty
		}
		slices.SortFunc(route.Items, func(a, b mixItem) int {
			return cmp.Or(cmp.Compare(b.requests, a.requests), slices.Compare(a.values, b.values))
		})
		d.Routes = append(d.Routes, route)
	}
	if polls > 0 {
		d.AnsweredPolls = &mixAnsweredPolls{OverBytes: mixEmptyPollBytes, Share: math.Round(10000*float64(answered)/float64(polls)) / 10000}
	}
	slices.SortFunc(d.Routes, func(a, b mixItemsRoute) int {
		return cmp.Or(cmp.Compare(a.Route, b.Route), cmp.Compare(a.Method, b.Method))
	})
	return d
}

func writeMixItems(path string, d mixItemsDocument) error {
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err = f.Chmod(0o600); err == nil {
		_, err = f.Write(append(b, '\n'))
	}
	return errors.Join(err, f.Close())
}
