package apicode // want `^codesites: no function of package apicode calls declare, so the rule finds no constructor of a code$`

import "embed"

//go:embed codes.go
var declarationFiles embed.FS

// Code is a refusal's code.
type Code struct{ name string }

func declare(skip int, c Code) Code { return c }

var recorded = declare
