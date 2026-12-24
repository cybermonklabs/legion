// Package apicode declares the codes.
package apicode

// Code is a refusal's code.
type Code struct{ name string }

var all []Code

func declare(skip int, c Code) Code {
	all = append(all, c)
	return c
}

func both(name string, status int) Code { return declare(1, Code{name: name}) }

func server(name string, status int) Code {
	code := Code{name: name}
	return declare(1, code)
}

// Relayed calls no declare, so it is no constructor.
func Relayed(name string, status int) Code { return Code{name: name} }

// The codes declared as the page of problem types reads them.
var (
	// Fine is a code.
	Fine = both("FINE", 400)
	// Served is a server code.
	Served = server("SERVED", 400)
)

// Alone is a code declared alone.
var Alone = both("ALONE", 400)

var Passed = Relayed("PASSED", 502)

var Planted, Twice = both("PLANTED", 400), both("TWICE", 400) // want `^codesites: both, a constructor of a code, is named outside the value of a package-level var of one name, so the line declare records is no such var's and the page of problem types cannot read the code's meaning: declare the code as a package-level var of one name whose value is its call$` `^codesites: both, a constructor of a code, is named outside`

var Wrapped = func() Code { return both("WRAPPED", 400) }() // want `^codesites: both, a constructor of a code, is named outside`

var Parenthesised = (both("PARENTHESISED", 400)) // want `^codesites: both, a constructor of a code, is named outside`

var Direct = declare(0, Code{name: "DIRECT"}) // want `^codesites: declare is named outside a constructor's call of it, so the line it records is no code's declaration: declare a code as a package-level var of one name whose value is a call of a constructor \(both, server\)$`

var alias = both // want `^codesites: both, a constructor of a code, is named outside`

var Late Code

func init() {
	Late = both("LATE", 400) // want `^codesites: both, a constructor of a code, is named outside`
}

func wrapper(name string) Code {
	return both(name, 400) // want `^codesites: both, a constructor of a code, is named outside`
}

var ViaWrapper = wrapper("VIA_WRAPPER")

func local() Code {
	var code = server("LOCAL", 400) // want `^codesites: server, a constructor of a code, is named outside`
	return code
}
