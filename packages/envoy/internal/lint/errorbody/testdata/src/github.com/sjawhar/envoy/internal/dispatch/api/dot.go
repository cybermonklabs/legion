package api

import . "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

var dottedCode = Code{} // want "an apicode.Code literal outside package apicode"

var dottedCondition = Condition{} // want "an apicode.Condition literal outside package apicode"

var dottedConstant = NotFound
