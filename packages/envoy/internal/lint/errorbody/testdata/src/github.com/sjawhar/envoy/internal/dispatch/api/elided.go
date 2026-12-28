package api

import (
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

var elidedBodies = []*apirefusal.ErrorBody{{Code: "NOT_FOUND", Error: "not found"}} // want "a refusal body built outside apirefusal's newBody"

var elidedProblems = map[string]*dispatchwire.Problem{"k": {Code: "GITHUB_UPSTREAM"}} // want "a refusal body built outside apirefusal's newBody"

var elidedCodes = []*apicode.Code{{}} // want "an apicode.Code literal outside package apicode"

var heldBodies = []*apirefusal.ErrorBody{nil}
