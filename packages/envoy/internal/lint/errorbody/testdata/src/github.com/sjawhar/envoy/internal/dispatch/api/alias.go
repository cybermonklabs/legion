package api

import code "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

var aliasedCode = code.Code{} // want "an apicode.Code literal outside package apicode"

var aliasedCondition = code.Condition{} // want "an apicode.Condition literal outside package apicode"

var aliasedConstant = code.NotFound
