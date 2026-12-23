//go:build testhooks

package api

// routes_v2_tour_refusals_test.go holds each refusal the route tour draws to the committed /api/v2
// document, as R6 of dispatch://INFRA-4071 asks: the document states what the server answers, so
// the operation a refusal answers on names its code, at the status it was answered, in its
// x-refusal-codes, and declares a response of that status, or a default one, whose schema its
// body holds to. A code the document lists once for the whole of /api/v2 tells a client nothing
// about the operation it calls.

import (
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// tourNewerContentVersion is the markdown of a version holding an element no manifest of this
// build names (docs.UnknownElementForTest), as a newer build serving the same database renders one.
const tourNewerContentVersion = "Before.\n\n:::" + docs.UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n"
