package apicode // want `^codesites: package apicode declares no var declarationFiles with a //go:embed directive, so the rule cannot read which files the page of problem types reads a code's meaning from$`

import "embed"

// declarationFiles has lost its directive.
var declarationFiles embed.FS

// Code is a refusal's code.
type Code struct{ name string }

func declare(skip int, c Code) Code { return c }

func both(name string) Code { return declare(1, Code{name: name}) }

var Fine = both("FINE")
