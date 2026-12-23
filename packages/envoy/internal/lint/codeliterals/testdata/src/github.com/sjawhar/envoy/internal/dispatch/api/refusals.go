package api

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

const plantedNotFound = "NOT_FOUND" // want `^codeliterals: the string "NOT_FOUND", a wire name apicode declares, is the value of a const or var declaration outside apicode: use the apicode\.Code that declares it \(Name, V1Name, ServerName or FrameName for its spelling\)$`

var graphQLRateLimitedType = []byte("RATE_LIMITED") // want `^codeliterals: the string "RATE_LIMITED", a wire name apicode declares, is the value of a const or var declaration outside apicode`

var known = map[string]bool{"NOT_FOUND": true} // want `^codeliterals: the string "NOT_FOUND", a wire name apicode declares, is the value of a const or var declaration`

var converted = string("NOT_FOUND") // want `^codeliterals: the string "NOT_FOUND", a wire name apicode declares, is the value of a const or var declaration`

type codeName string

var named = codeName("NOT_FOUND") // want `^codeliterals: the string "NOT_FOUND", a wire name apicode declares, is the value of a const or var declaration`

type row struct{ Code string }

var plantedRow = &row{Code: "NOT_FOUND"} // want `^codeliterals: the string "NOT_FOUND", a wire name apicode declares, is the value of a const or var declaration`

const (
	endedV1 = "API_V1_ENDED"      // want `^codeliterals: the string "API_V1_ENDED", a wire name apicode declares, is the value of a const or var declaration`
	frame   = "INVALID_FRAME"     // want `^codeliterals: the string "INVALID_FRAME", a wire name apicode declares, is the value of a const or var declaration`
	hook    = "TEST_HOOK_TIMEOUT" // want `^codeliterals: the string "TEST_HOOK_TIMEOUT", a wire name apicode declares, is the value of a const or var declaration`
)

func inAFunction() {
	var code = "INVALID_FRAME" // want `^codeliterals: the string "INVALID_FRAME", a wire name apicode declares, is the value of a const or var declaration`
	_ = code
}

func shortDeclared() {
	code := "NOT_FOUND"                         // want `^codeliterals: the string "NOT_FOUND", a wire name apicode declares, is the value of a const or var declaration`
	name, frame := "x", "INVALID_FRAME"         // want `^codeliterals: the string "INVALID_FRAME", a wire name apicode declares, is the value of a const or var declaration`
	known := map[string]bool{"NOT_FOUND": true} // want `^codeliterals: the string "NOT_FOUND", a wire name apicode declares, is the value of a const or var declaration`
	described := describe("code", "NOT_FOUND")
	_, _, _, _, _ = code, name, frame, known, described
}

func compares(s string) bool {
	return s == "NOT_FOUND" // want `^codeliterals: the string "NOT_FOUND", a wire name apicode declares, is an operand of == outside apicode`
}

func comparesTheNameFirst(s string) bool {
	return ("TEST_HOOK_TIMEOUT") != s // want `^codeliterals: the string "TEST_HOOK_TIMEOUT", a wire name apicode declares, is an operand of != outside apicode`
}

func cases(s string) {
	switch s {
	case "x", `NOT_FOUND`: // want `^codeliterals: the string "NOT_FOUND", a wire name apicode declares, is a case of a switch outside apicode`
	}
}

func comparesTheDeclaredCode(s string) bool {
	return s == apicode.NotFound.Name()
}

func casesTheDeclaredCode(s string) {
	switch s {
	case apicode.NotFound.Name():
	}
}

const notACode = "NOT_A_CODE"

func lowerCase(s string) bool { return s == "not_found" }

const sentence = "NOT_FOUND is a code"

func returns() string { return "NOT_FOUND" }

func describe(field, code string) string { return field + code }

var described = describe("reply_to_block", "INVALID_COMMENT")

var deferred = func() string { return "NOT_FOUND" }

func logs() { _ = describe("code", "NOT_FOUND") }
