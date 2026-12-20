package capabilitycensus

// census maps a corpus tree's table to the census's Census, with pins, the tree's stops_held.txt.
// It reads the stops; each field a later task reads is mapped by that task.
func (table corpusTable) census(pins string) Census {
	census := Census{
		Walk:   map[string]WalkStop{},
		Sites:  map[string]map[string]SiteStop{},
		Routes: map[string]map[string]RouteStop{},
		Held:   pins,
	}
	for name, stop := range table.walk {
		census.Walk[name] = WalkStop{Reason: stop.reason, Drops: dropToday(stop)}
	}
	for route, stops := range table.routes {
		census.Routes[route] = map[string]RouteStop{}
		for name, stop := range stops {
			census.Routes[route][name] = RouteStop{Reason: stop.reason, AtCall: stop.atCall, Drops: dropToday(stop)}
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
	return census
}

func dropToday(stop corpusStop) Drop {
	switch stop.dropsToday {
	case "own":
		return DropsOwn
	case "callers":
		return DroppedByCallers
	}
	return 0
}
