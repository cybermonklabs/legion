package capabilitycensus

import (
	"strconv"
	"strings"
)

// census maps a corpus tree's table to the census's Census, with pins, the tree's stops_held.txt.
// It maps the stops, the sink's table, the lists of the writes walk, the named mappings and the
// not-found reads.
func (table corpusTable) census(pins string) Census {
	census := Census{
		Walk:            map[string]WalkStop{},
		Sites:           map[string]map[string]SiteStop{},
		Routes:          map[string]map[string]RouteStop{},
		OneRow:          map[string]map[string]OneRowStop{},
		SameRead:        map[string]map[string]SameReadStop{},
		Held:            pins,
		StatusAnswerers: table.statusAnswerers,
		StatusReaders:   map[string]StatusReader{},
		NoStatus:        table.noStatus,
		ServeHTTP:       map[SiteKey]string{},
		ResultOnly:      table.resultOnly,
		DocsReads:       table.docsReads,
		OutboundReads:   table.outboundReads,
		ValueMethods:    table.valueMethods,
		Calls:           map[SiteKey]Call{},
		Seams:           table.seams,
		DepsFields:      table.depsFields,
		NotFoundReads:   table.notFoundReads,
		AtCalls:         map[SiteKey][]string{},
		Callbacks:       map[string]Callback{},
	}
	for name, stop := range table.walk {
		census.Walk[name] = WalkStop{Reason: stop.reason, Kind: kindOf(stop)}
	}
	for route, stops := range table.routes {
		census.Routes[route] = map[string]RouteStop{}
		for name, stop := range stops {
			census.Routes[route][name] = RouteStop{Reason: stop.reason, Kind: kindOf(stop)}
		}
	}
	for name, codes := range table.sites {
		census.Sites[name] = map[string]SiteStop{}
		for code, count := range codes {
			census.Sites[name][code] = SiteStop{Count: count.count, Reason: count.reason, Code: count.code}
		}
	}
	for name, statements := range table.oneRow {
		census.OneRow[name] = map[string]OneRowStop{}
		for hash, reason := range statements {
			census.OneRow[name][hash] = OneRowStop{Reason: reason}
		}
	}
	for name, statements := range table.sameRead {
		census.SameRead[name] = map[string]SameReadStop{}
		for hash, stop := range statements {
			census.SameRead[name][hash] = SameReadStop{Earlier: stop.earlier, Code: stop.code, Reason: stop.reason}
		}
	}
	census.Built = table.built
	for name, how := range table.statusReaders {
		census.StatusReaders[name] = statusReaderOf(how)
	}
	for site, reason := range table.serveHTTP {
		census.ServeHTTP[SiteKey{Function: site.function, Form: site.form, Ordinal: site.ordinal}] = reason
	}
	for site, call := range table.calls {
		census.Calls[SiteKey{Function: site.function, Form: site.form, Ordinal: site.ordinal}] = Call{Read: call.read, Followed: call.followed, Reason: call.reason}
	}
	for site, rules := range table.atCalls {
		census.AtCalls[SiteKey{Function: site.function, Form: site.form, Ordinal: site.ordinal}] = rules
	}
	for outside, callback := range table.callbacks {
		census.Callbacks[outside] = Callback{Arg: callback.arg, Param: callback.param, Runs: callback.runs, Reason: callback.reason, Code: callback.code}
	}
	for _, write := range table.resolution {
		census.Resolution = append(census.Resolution, ResolutionWrite{
			Site:  SiteKey{Function: write.site.function, Form: write.site.form, Ordinal: write.site.ordinal},
			Table: write.table, Columns: write.columns,
		})
	}
	for site, read := range table.builtReads {
		if census.BuiltReads == nil {
			census.BuiltReads = map[SiteKey]BuiltRead{}
		}
		census.BuiltReads[SiteKey{Function: site.function, Form: site.form, Ordinal: site.ordinal}] = read
	}
	for _, mapping := range table.mappings {
		census.Mappings = append(census.Mappings, Mapping{In: mapping.in, Err: mapping.err, Constraint: mapping.constraint, Code: mapping.code, Reason: mapping.reason})
	}
	census.CarryHelpers = entries(table.carryHelpers)
	census.Translations = map[SiteKey]Translation{}
	for site, entry := range table.translations {
		census.Translations[SiteKey{Function: site.function, Form: site.form, Ordinal: site.ordinal}] = Translation{Reason: entry.reason, Later: entry.later, Code: entry.code}
	}
	census.Joins = siteEntries(table.joins)
	census.Results = map[SiteKey]ResultCarry{}
	for site, entry := range table.results {
		census.Results[SiteKey{Function: site.function, Form: site.form, Ordinal: site.ordinal}] = ResultCarry{Reason: entry.reason, Code: entry.code}
	}
	census.Contexts = entries(table.contexts)
	census.Rewrites = siteEntries(table.rewrites)
	census.LaterInterfaces = table.laterInterfaces
	census.LaterOutside = map[string]LaterCallee{}
	for name, entry := range table.laterOutside {
		census.LaterOutside[name] = LaterCallee{Reason: entry.reason, Writes: entry.writes, Runs: entry.runs, Holds: entry.holds}
	}
	return census
}

// entries is a corpus table's pinned entries by name as Census keys them.
func entries(named map[string]corpusResult) map[string]CarryEntry {
	keyed := make(map[string]CarryEntry, len(named))
	for name, entry := range named {
		keyed[name] = CarryEntry{Reason: entry.reason, Code: entry.code}
	}
	return keyed
}

// siteEntries is a corpus table's pinned entries by site as Census keys them.
func siteEntries(sites map[corpusSite]corpusResult) map[SiteKey]CarryEntry {
	keyed := make(map[SiteKey]CarryEntry, len(sites))
	for site, entry := range sites {
		keyed[SiteKey{Function: site.function, Form: site.form, Ordinal: site.ordinal}] = CarryEntry{Reason: entry.reason, Code: entry.code}
	}
	return keyed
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
