package main

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

type mixCounterRoute struct {
	Method string `json:"method"`
	Route  string `json:"route"`
}

func runMixTopUpFile(args []string) error {
	fs := newCommandFlagSet("mix-top-up", "-mix FILE -counts FILE -hour RFC3339 -out FILE", "Writes route rates at ten times an hour's server request-counter counts.\nEach route carries its mix entry and its exact/sample parameter basis. The counts are not request-log counts.\nThe output is a new file. Do not overwrite an input of a running campaign.")
	mix := fs.String("mix", "", "complete saved mix that describes each counted route")
	counts := fs.String("counts", "", "JSON with calls: [[{method, route}, {UTC-hour: count}]] from the server request counter")
	hour := fs.String("hour", "", "whole UTC hour inside the mix's day, such as 2026-12-26T20:00:00Z")
	out := fs.String("out", "", "new route-rate file for -mix-top-up")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if *mix == "" || *counts == "" || *hour == "" || *out == "" {
		return fmt.Errorf("-mix, -counts, -hour and -out are required")
	}
	at, err := time.Parse(time.RFC3339, *hour)
	if err != nil || !at.Equal(at.Truncate(time.Hour)) || !strings.HasSuffix(*hour, "Z") {
		return fmt.Errorf("-hour must name a whole UTC hour, not %q", *hour)
	}
	doc, sha, err := readMixFile(*mix)
	if err != nil {
		return err
	}
	if at.Before(doc.Source.From) || !at.Before(doc.Source.To) {
		return fmt.Errorf("-hour %s is outside the mix's day", *hour)
	}
	b, err := os.ReadFile(*counts)
	if err != nil {
		return err
	}
	var counter struct {
		Calls [][2]json.RawMessage `json:"calls"`
	}
	if err := json.Unmarshal(b, &counter); err != nil {
		return fmt.Errorf("-counts: %w", err)
	}
	result := mixTopUpDocument{Schema: 1, Source: mixTopUpSource{Day: at.Format("2006-01-02"), Hour: at, MixSHA256: sha,
		CountsSHA256: sha256Hex(b), CountSource: "request-counter", Multiple: 10}}
	seen := map[string]bool{}
	for _, pair := range counter.Calls {
		var r mixCounterRoute
		var hours map[string]float64
		if err := json.Unmarshal(pair[0], &r); err != nil {
			return err
		}
		if err := json.Unmarshal(pair[1], &hours); err != nil {
			return err
		}
		name := r.Method + " " + r.Route
		if seen[name] {
			return fmt.Errorf("-counts names %s twice", name)
		}
		seen[name] = true
		n := hours[strconv.Itoa(at.Hour())]
		if !finite(n) || n < 0 {
			return fmt.Errorf("-counts: %s has a non-finite or negative count %g", name, n)
		}
		if n == 0 {
			continue
		}
		i := slices.IndexFunc(doc.Routes, func(e mixRoute) bool { return e.Method == r.Method && e.Route == r.Route })
		if i < 0 {
			return fmt.Errorf("-mix holds no entry for counted route %s", name)
		}
		entry := doc.Routes[i]
		if entry.Family == familyNone {
			continue
		}
		result.Routes = append(result.Routes, mixTopUpRoute{Method: r.Method, Route: r.Route, PerSecond: n * 10 / time.Hour.Seconds(), Count: n, Basis: entry.Basis, Entry: entry})
	}
	slices.SortFunc(result.Routes, func(a, b mixTopUpRoute) int { return strings.Compare(a.Method+" "+a.Route, b.Method+" "+b.Route) })
	if len(result.Routes) == 0 {
		return fmt.Errorf("-counts holds no workload requests for %s", *hour)
	}
	if err := result.check(); err != nil {
		return err
	}
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	var w io.Writer = f
	var z *gzip.Writer
	if strings.HasSuffix(*out, ".gz") {
		z = gzip.NewWriter(f)
		w = z
	}
	_, err = w.Write(append(data, '\n'))
	if z != nil {
		if closeErr := z.Close(); err == nil {
			err = closeErr
		}
	}
	closed := f.Close()
	if err != nil {
		return err
	}
	return closed
}
