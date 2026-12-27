package model

import "github.com/sjawhar/envoy/internal/dispatch/apirefusal"

var body = apirefusal.ErrorBody{Code: "NOT_FOUND", Error: "not found"}
