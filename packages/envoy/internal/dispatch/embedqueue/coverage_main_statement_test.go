package embedqueue

import _ "embed"

//go:embed testdata/main_route_coverage_statement.sql
var mainRouteCoverageStatement string

//go:embed testdata/main_route_coverage_settings.sql
var mainRouteCoverageSettings string
