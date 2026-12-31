//go:build race && testhooks

package xidwindowtest

import _ "github.com/sjawhar/envoy/internal/dispatch/asks"

const raceDetector = true
