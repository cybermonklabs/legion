//go:build unix

package intaketest

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func Send(t testing.TB, request *http.Request) int {
	t.Helper()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	return response.StatusCode
}

func Count(registry *metrics.Registry, name string, labels map[string]string) int64 {
	var total int64
	for line := range strings.Lines(string(registry.Text(name))) {
		line = strings.TrimSpace(line)
		series, value, ok := strings.Cut(line, " ")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		got := map[string]string{}
		if open := strings.IndexByte(series, '{'); open >= 0 {
			if series[:open] != name {
				continue
			}
			for _, pair := range strings.Split(strings.TrimSuffix(series[open+1:], "}"), ",") {
				key, quoted, _ := strings.Cut(pair, "=")
				got[key], _ = strconv.Unquote(quoted)
			}
		} else if series != name {
			continue
		}
		if !holds(got, labels) {
			continue
		}
		n, err := strconv.ParseInt(value, 10, 64)
		if err == nil {
			total += n
		}
	}
	return total
}

func holds(got, want map[string]string) bool {
	for key, value := range want {
		if got[key] != value {
			return false
		}
	}
	return true
}

func LinesOf(t testing.TB, logs *logtest.Buffer, msg string) []map[string]any {
	t.Helper()
	var found []map[string]any
	for line := range strings.Lines(logs.String()) {
		var decoded map[string]any
		if json.Unmarshal([]byte(line), &decoded) != nil || decoded["msg"] != msg {
			continue
		}
		found = append(found, decoded)
	}
	return found
}
