package apicode // want `^codesites: package apicode declares no function declare, so the rule cannot find where a code is declared$`

import "embed"

//go:embed codes.go
var declarationFiles embed.FS

// Code is a refusal's code.
type Code struct{ name string }

func record(c Code) Code { return c }

func both(name string) Code { return record(Code{name: name}) }

var Fine = both("FINE")
