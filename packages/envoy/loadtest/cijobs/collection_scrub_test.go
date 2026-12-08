package cijobs

import (
	"bytes"
	"testing"
)

func TestTheScrubKeepsRetainedHistorySuitesAndCompleteSnapshots(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, kind, input, field string }{{"suite list", "github", "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\n{\"total_count\":1,\"check_suites\":[{\"id\":42,\"head_sha\":\"example-sha\"}]}", "check_suites"}, {"history parents", "github", "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\n[{\"sha\":\"example-sha\",\"parents\":[{\"sha\":\"parent-sha\"}]}]", "parents"}, {"complete snapshot", "daemon-log", "{\"msg\":\"github_installation_list\",\"app_id\":\"0000000001\",\"installations\":1,\"installation_list\":[{\"id\":\"0000000002\",\"owner\":\"owner-a\"}]}\n", "installation_list"}} {
		t.Run(row.name, func(t *testing.T) {
			out, err := Scrub(row.kind, []byte(row.input))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(out, []byte(`"`+row.field+`"`)) {
				t.Fatalf("required %s was dropped: %s", row.field, out)
			}
		})
	}
}
