package main

import (
	"strings"

	"github.com/sjawhar/envoy/dispatchlog"
)

const requestLineMessage = "dispatch: request"

func readServerLine(line string) (dispatchlog.Line, error) {
	if strings.HasPrefix(line, "{") {
		cloud, cloudErr := dispatchlog.CloudLineOrPayload(line)
		if cloudErr == nil {
			return cloud, nil
		}
		slogLine, slogErr := dispatchlog.SlogJSONLine(line)
		if slogErr == nil {
			return slogLine, nil
		}
		if cloud.Message != "" {
			return cloud, cloudErr
		}
		if slogLine.Message != "" {
			return slogLine, slogErr
		}
		return cloud, cloudErr
	}
	return dispatchlog.TextLine(line)
}

func clipField(s string) string {
	if len(s) > 40 {
		return s[:40] + "..."
	}
	return s
}
