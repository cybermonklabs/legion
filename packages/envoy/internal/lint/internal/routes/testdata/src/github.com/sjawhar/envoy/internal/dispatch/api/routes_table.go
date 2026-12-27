package api

type routeDecl struct {
	Method  string
	Pattern string
	Auth    string
	Note    string
}

type routeRow struct {
	Method string
	Kind   string
}

func declareRoute(routeDecl) bool { return true }

func declareRow(func() routeRow) bool { return true }
