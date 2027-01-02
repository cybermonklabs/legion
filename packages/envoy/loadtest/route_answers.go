package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const routeAnswersFile = "route-answers.json"

const (
	routeAnswersNotGiven  = "no file gives production's"
	routeAnswersNotInFile = "the file of production's does not give it"
	routeAnswersNotLogged = "no answer's line holds it"
)

type productionRouteAnswers struct {
	Route         string `json:"route"`
	MedianBytes   *int64 `json:"median_bytes,omitempty"`
	MedianDBMs    *int64 `json:"median_db_ms,omitempty"`
	MedianDBCalls *int64 `json:"median_db_calls,omitempty"`
}

type routeAnswersMedian struct {
	Run           *int64 `json:"run"`
	RunWhy        string `json:"run_why,omitempty"`
	Production    *int64 `json:"production"`
	ProductionWhy string `json:"production_why,omitempty"`
}

type routeAnswers struct {
	Route   string             `json:"route"`
	Answers int64              `json:"answers"`
	Bytes   routeAnswersMedian `json:"median_bytes"`
	DBMs    routeAnswersMedian `json:"median_db_ms"`
	DBCalls routeAnswersMedian `json:"median_db_calls"`
}

type routeAnswersTable struct {
	Window reportWindow   `json:"window"`
	Routes []routeAnswers `json:"routes"`
}

func readProductionRouteAnswers(path string) (map[string]productionRouteAnswers, error) {
	if path == "" {
		return nil, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("-production-answers: %w", err)
	}
	var rows []productionRouteAnswers
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&rows); err != nil {
		return nil, fmt.Errorf("-production-answers %s is no list of routes with median_bytes, median_db_ms and median_db_calls: %w", path, err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("-production-answers %s holds more than one list", path)
	}
	out := make(map[string]productionRouteAnswers, len(rows))
	for i, row := range rows {
		method, pattern, _ := strings.Cut(row.Route, " ")
		switch {
		case method == "" || !strings.HasPrefix(pattern, "/"):
			return nil, fmt.Errorf("-production-answers %s: route %d is not a method and a pattern (POST /api/v1/issues)", path, i+1)
		case out[row.Route].Route != "":
			return nil, fmt.Errorf("-production-answers %s gives %s twice", path, row.Route)
		}
		for _, n := range []*int64{row.MedianBytes, row.MedianDBMs, row.MedianDBCalls} {
			if n != nil && *n < 0 {
				return nil, fmt.Errorf("-production-answers %s gives %s a number below 0", path, row.Route)
			}
		}
		out[row.Route] = row
	}
	return out, nil
}

func routeAnswersOf(window reportWindow, run callTallies, mix *mixDocument, production map[string]productionRouteAnswers) routeAnswersTable {
	sampled := map[string]*mixRouteCalls{}
	for _, route := range mix.Routes {
		sampled[route.Method+" "+route.Route] = route.Calls
	}
	table := routeAnswersTable{Window: window, Routes: []routeAnswers{}}
	for key, tally := range run {
		name := key.method + " " + key.route
		given, calls := production[name], sampled[name]
		if calls == nil {
			calls = &mixRouteCalls{}
		}
		table.Routes = append(table.Routes, routeAnswers{
			Route:   name,
			Answers: tally.requests,
			Bytes:   routeAnswersMedianOf(tally.bytes, cmp.Or(given.MedianBytes, spreadMedian(calls.AnswerBytes)), production != nil),
			DBMs:    routeAnswersMedianOf(tally.dbMs, given.MedianDBMs, production != nil),
			DBCalls: routeAnswersMedianOf(tally.dbCalls, cmp.Or(given.MedianDBCalls, spreadMedian(calls.DBCalls)), production != nil),
		})
	}
	slices.SortFunc(table.Routes, func(a, b routeAnswers) int { return cmp.Compare(a.Route, b.Route) })
	return table
}

func spreadMedian(s *mixSpread) *int64 {
	if s == nil {
		return nil
	}
	return new(s.P50)
}

func routeAnswersMedianOf(run map[int64]int64, production *int64, given bool) routeAnswersMedian {
	out := routeAnswersMedian{Run: spreadMedian(countedSpread(run)), Production: production}
	if out.Run == nil {
		out.RunWhy = routeAnswersNotLogged
	}
	if production == nil {
		out.ProductionWhy = routeAnswersNotGiven
		if given {
			out.ProductionWhy = routeAnswersNotInFile
		}
	}
	return out
}

func writeRouteAnswers(dir string, table routeAnswersTable) error {
	return writeIndentedJSON(filepath.Join(dir, routeAnswersFile), table)
}
