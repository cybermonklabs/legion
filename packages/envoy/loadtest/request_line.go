package main

import (
	"strings"

	"github.com/sjawhar/envoy/dispatchlog"
)

const requestLineMessage = "dispatch: request"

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
