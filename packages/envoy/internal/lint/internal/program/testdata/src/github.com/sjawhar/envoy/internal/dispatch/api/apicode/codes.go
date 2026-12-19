package apicode // want package:`\Q") internal/dispatch/api/apicode (declares 3, codes IssueClosed=both("ISSUE_CLOSED" "409") Moved=renamed("OLD_NAME" "400" "NEW_NAME") Computed=both("" "400"))}\E$`

// The summary keeps each variable a call of a function of the package declares, with the
// constant value of each argument: a literal, a constant joined of two, a constant of net/http,
// and none for a call's result. A variable declared otherwise is no code.

import "net/http"

type Code struct {
	name   string
	status int
}

func both(name string, status int) Code { return Code{name: name, status: status} }

func renamed(v1Name string, status int, name string) Code { return Code{name: name, status: status} }

func computed() string { return "COMPUTED" }

const closedName = "ISSUE_" + "CLOSED"

var (
	IssueClosed = both(closedName, http.StatusConflict)
	Moved       = renamed("OLD_NAME", 400, "NEW_NAME")
	Computed    = both(computed(), 400)
	Plain       = Code{name: "PLAIN"}
)
