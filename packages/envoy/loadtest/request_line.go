package main

import (
	"strings"

	"github.com/sjawhar/envoy/dispatchlog"
)

const requestLineMessage = "dispatch: request"

// readServerLine accepts raw stderr and Cloud Logging payloads because the load-test tools read
// both local runs and stored production entries.
func readServerLine(line string) (dispatchlog.Line, error) {
	if strings.HasPrefix(line, "{") {
		return dispatchlog.CloudLineOrPayload(line)
	}
	return dispatchlog.TextLine(line)
}

func clipField(s string) string {
	if len(s) > 40 {
		return s[:40] + "..."
	}
	return s
}
