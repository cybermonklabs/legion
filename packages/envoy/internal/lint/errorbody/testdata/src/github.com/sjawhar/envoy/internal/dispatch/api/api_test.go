package api

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

// A test builds what it compares with.
var (
	testCode = apicode.Code{}             // allowed: a test file
	testBody = errorBody{Code: "MADE_UP"} // allowed: a test file
)
