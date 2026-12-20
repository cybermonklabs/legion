package capabilitycensus

import (
	"strconv"
	"strings"
)

// census maps a corpus tree's table to the census's Census, with pins, the tree's stops_held.txt.
// It reads the stops and the sink's table; each field a later task reads is mapped by that task.
func (table corpusTable) census(pins string) Census {
	census := Census{
		Walk:            map[string]WalkStop{},
		Sites:           map[string]map[string]SiteStop{},
		Routes:          map[string]map[string]RouteStop{},
		OneRow:          map[string]map[string]OneRowStop{},
		Held:            pins,
		StatusAnswerers: table.statusAnswerers,
		StatusReaders:   map[string]StatusReader{},
		NoStatus:        table.noStatus,
		ServeHTTP:       map[SiteKey]string{},
	}
	for name, stop := range table.walk {
		census.Walk[name] = WalkStop{Reason: stop.reason, Kind: kindOf(stop)}
	}
	for route, stops := range table.routes {
		census.Routes[route] = map[string]RouteStop{}
		for name, stop := range stops {
			census.Routes[route][name] = RouteStop{Reason: stop.reason, AtCall: stop.atCall, Kind: kindOf(stop)}
		}
	}
	for name, codes := range table.sites {
		census.Sites[name] = map[string]SiteStop{}
		for code, count := range codes {
			census.Sites[name][code] = SiteStop{Count: count.count, Reason: count.reason}
		}
	}
	for _, literal := range table.literals {
		census.Literals = append(census.Literals, LiteralStop{In: literal.in, Code: literal.code, Count: literal.count, Reason: literal.reason})
	}
	for name, statements := range table.oneRow {
		census.OneRow[name] = map[string]OneRowStop{}
		for hash, reason := range statements {
			census.OneRow[name][hash] = OneRowStop{Reason: reason}
		}
	}
	census.Built = table.built
	for name, how := range table.statusReaders {
		census.StatusReaders[name] = statusReaderOf(how)
	}
	for site, reason := range table.serveHTTP {
		census.ServeHTTP[SiteKey{Function: site.function, Form: site.form, Ordinal: site.ordinal}] = reason
	}
	return census
}

// statusReaderOf reads how, a corpus table's word for how a function reads its status: "argument
// <index>", or the statuses it writes itself ("404", "412 416").
func statusReaderOf(how string) StatusReader {
	if index, ok := strings.CutPrefix(how, "argument "); ok {
		argument, _ := strconv.Atoi(index)
		return StatusReader{Argument: argument, Reason: "a corpus reader: " + how}
	}
	reader := StatusReader{Argument: -1, Reason: "a corpus reader: " + how}
	for field := range strings.FieldsSeq(how) {
		status, _ := strconv.Atoi(field)
		reader.Statuses = append(reader.Statuses, status)
	}
	return reader
}

func kindOf(stop corpusStop) Kind {
	switch stop.kind {
	case corpusHolds:
		return Holds
	case corpusDrops:
		return Drops
	}
	return 0
}
