package api

func quotedColumns(route any) {
	set := func(column string, value any) {}
	set(`"route"`, route)                // want `^issueroute: .* names the route column in a set`
	set("ROUTE", route)                  // want `^issueroute: .* names the route column in a set`
	set(` /* column */ "route" `, route) // want `^issueroute: .* names the route column in a set`
	set(`"r""oute"`, route)
	set("'route'", route)
	set(`"route" || title`, route)
	set(`"ROUTE"`, route)
	set(`"route`, route)
	set(`route /* unfinished`, route)
	set(`"route" /* unfinished`, route)
}
