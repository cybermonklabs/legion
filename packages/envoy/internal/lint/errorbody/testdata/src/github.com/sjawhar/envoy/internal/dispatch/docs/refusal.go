package docs

import "github.com/sjawhar/envoy/internal/dispatch/apirefusal"

var refusal = apirefusal.ErrorBody{} // want "a refusal body built outside apirefusal's newBody"
