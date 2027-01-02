//go:build testhooks

package routes_test

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func keepsItsAnswer(route core.ApiRouteForTest, request testserver.TourRequest, param string) bool {
	switch {
	case param == "session_id":
		return true
	case param == "id" && route.Pattern == "/api/v2/me/marks/{kind}/{id}":
		return request.Path["kind"] == "agent"
	case param == "id" && route.Pattern == "/api/v2/me/invocations/{id}":
		return true
	case param == "owner" || param == "repo":
		return strings.HasSuffix(route.Pattern, "/app-installation") || strings.HasSuffix(route.Pattern, "/forward-merge") ||
			strings.HasSuffix(route.Pattern, "/snippet")
	}
	return false
}

const (
	tourCICheckBroken   = ":::check{#c1 ci_check=\"go-test\"}\nThe server builds at the head.\n:::\n"
	tourAskBlockBroken  = "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n\n```\ncode\n```\n:::\n\nAfter.\n"
	tourMarkdownRefused = "<details>x</details>"
)

var tourStaleDocumentToken = "sha256:" + strings.Repeat("0", 64)
