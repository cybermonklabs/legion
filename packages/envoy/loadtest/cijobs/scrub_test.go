package cijobs

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
)

func TestTheScrubKeepsOnlyTheFieldsTheReadersParse(t *testing.T) {
	t.Parallel()
	rows := []struct {
		kind, input   string
		kept, removed []string
	}{
		{"logging-json", `[{"timestamp":"2026-12-08T00:00:00Z","resource":{"labels":{"project_id":"private-project","cluster_name":"private-cluster","pod_name":"private-namespace/private-pod"}},"labels":{"node":"private-node"},"logName":"projects/private-project/logs/private-log","insertId":"private-insert","receiveTimestamp":"private-receive","severity":"INFO","jsonPayload":{"time":"2026-12-08T00:00:00Z","level":"INFO","msg":"github_rate_reading","app_id":"456","app_slug":"private-app","owner":"private-owner","installation_id":"789","installations":3,"before_reset":false,"permissions":{"private-permission":"read"},"project":"private-project","process":"private-node"}}]`, []string{"timestamp", "jsonPayload", "installations", "app_slug"}, []string{"private-", "resource", "labels", "logName", "insertId", "receiveTimestamp", "severity", "permissions", "process"}},
		{"prometheus", `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"__name__":"nats_stream_last_seq","project_id":"private-project","cluster":"private-cluster","pod":"private-namespace/private-node","stream_name":"KV_envoy_webhook_redelivery","server_id":"private-server"},"values":[[1796688000,"123"]]}]}}`, []string{"server-0", "stream_name", "values", "123"}, []string{"private-", "project_id", "cluster", "server_id", "__name__"}},
		{"monitoring", `{"timeSeries":[{"metric":{"type":"run.googleapis.com/request_count","labels":{"service":"private-service"}},"resource":{"labels":{"project_id":"private-project"}},"metricKind":"DELTA","valueType":"INT64","points":[{"interval":{"startTime":"2026-12-08T00:00:00Z","endTime":"2026-12-08T00:01:00Z"},"value":{"int64Value":"12"}}]}]}`, []string{"run.googleapis.com/request_count", "points", "interval", "int64Value"}, []string{"private-", "resource", "labels", "metricKind", "valueType"}},
		{"installation-repositories", `{"total_count":1,"repositories":[{"id":123,"full_name":"private-owner/private-repo","name":"private-repo","owner":{"login":"private-owner","email":"private@example.invalid"},"private":true,"archived":false,"description":"private-description"}]}`, []string{"total_count", "repositories", "full_name", "private", "archived"}, []string{"private-owner", "private-repo", "123", "email", "description"}},
		{"environments", `{"total_count":1,"environments":[{"id":123,"name":"private-environment","url":"https://github.com/private-owner/private-repo","protection_rules":[{"id":456,"type":"required_reviewers","reviewers":[{"type":"User","reviewer":{"id":789,"login":"private-user","email":"private@example.invalid"}}]}]}]}`, []string{"name", "protection_rules", "required_reviewers", "reviewer", "user-"}, []string{"private-", "url", "email"}},
		{"deployments", `[{"id":123,"environment":"private-environment","created_at":"2026-12-08T00:00:00Z","creator":{"login":"private-user"},"payload":{"project":"private-project"}}]`, []string{"id", "environment", "created_at"}, []string{"private-", "creator", "payload"}},
		{"deployment-statuses", `[{"id":123,"state":"success","target_url":"https://github.com/private-owner/private-repo/actions/runs/456/job/789","log_url":"https://github.com/private-owner/private-repo/actions/runs/456/job/789","created_at":"2026-12-08T00:00:00Z","description":"private-description"}]`, []string{"state", "success", "target_url", "/actions/runs/", "/job/", "created_at"}, []string{"private-", "description", "/456/", "/789"}},
		{"approvals", `[{"environments":[{"id":123,"name":"private-environment"}],"state":"approved","created_at":"2026-12-08T00:00:00Z","user":{"id":456,"login":"private-user","avatar_url":"https://private-host.invalid/avatar"},"comment":"private-comment"}]`, []string{"environments", "state", "created_at", "user", "user-"}, []string{"private-", "avatar_url", "comment"}},
		{"daemon-log", `{"time":"2026-12-08T00:00:00Z","level":"INFO","msg":"github_rate_reading","app_id":"456","app_slug":"private-app","owner":"private-owner","installation_id":"789","installations":3,"error":"list the implement App's installations: private-host.invalid refused","before_reset":false,"project":"private-project","process":"private-node","core_used":12}`, []string{"github_rate_reading", "installations", "list the implement App's installations:"}, []string{"private-", "project", "process", "core_used"}},
	}
	for _, row := range rows {
		t.Run(row.kind, func(t *testing.T) {
			input := []byte(row.input)
			if row.kind == "installation-repositories" || row.kind == "environments" || row.kind == "deployments" || row.kind == "deployment-statuses" || row.kind == "approvals" {
				input = append([]byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nX-Ratelimit-Limit: 15000\r\nLink: <https://api.github.com/repos/private-owner/private-repo?page=2>; rel=\"next\"\r\n\r\n"), input...)
			}
			out, e := Scrub(row.kind, input)
			if e != nil {
				t.Fatal(e)
			}
			for _, k := range row.kept {
				if !bytes.Contains(out, []byte(k)) {
					t.Errorf("lost %q in %s", k, out)
				}
			}
			for _, k := range row.removed {
				if bytes.Contains(out, []byte(k)) {
					t.Errorf("kept %q in %s", k, out)
				}
			}
			again, e := Scrub(row.kind, input)
			if e != nil || !bytes.Equal(out, again) {
				t.Fatal("placeholders not stable", e)
			}
		})
	}
	t.Run("owner-only URLs and commit heads stay scrubbed", func(t *testing.T) {
		raw := []byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\n" + `{"html_url":"https://github.com/private-owner","sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","head":{"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","ref":"private-branch"}}`)
		out, err := Scrub("github", raw)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(out, []byte("private-")) || bytes.Contains(out, []byte(strings.Repeat("a", 40))) || !bytes.Contains(out, []byte("\"sha\"")) || !bytes.Contains(out, []byte("\"head\"")) {
			t.Fatalf("unsafe or missing commit data: %s", out)
		}
	})
	t.Run("unknown kind refuses", func(t *testing.T) {
		if _, e := Scrub("typo", []byte(`{}`)); e == nil {
			t.Fatal("unknown scrub accepted")
		}
	})
}

func readingFixtureBytes(name string) []byte {
	var b bytes.Buffer
	fixed := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	log := slog.New(slog.NewJSONHandler(&b, &slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Time(slog.TimeKey, fixed)
		}
		return a
	}}))
	base := githubrate.Reading{Program: "daemon", Process: "host-1", Project: "project-a", AppID: "0000000001", AppSlug: "app-1"}
	switch name {
	case "daemon-rate-reading-error.log":
		base.Error = "GET /app/installations listed no installation of the App"
		githubrate.Write(log, base)
	case "daemon-rate-reading-refused.log", "daemon-rate-reading-own-error.log":
		for i, owner := range []string{"owner-a", "owner-b", "owner-c"} {
			r := base
			r.Owner = owner
			r.InstallationID = []string{"0000000001", "0000000002", "0000000003"}[i]
			r.Installations = 3
			if strings.Contains(name, "refused") {
				r.Error = "list the implement App's installations: request refused"
			} else if i == 1 {
				r.Error = "mint the implement App's read token on owner-b: request refused"
			} else {
				r.Core = githubrate.Bucket{Used: 100, Limit: 15000, Reset: fixed.Add(time.Hour)}
				r.GraphQL = githubrate.Bucket{Used: 10, Limit: 15000, Reset: fixed.Add(time.Hour)}
			}
			githubrate.Write(log, r)
		}
	}
	return b.Bytes()
}

func TestTheDerivedReadingFixturesAreTheWritersBytes(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"daemon-rate-reading-error.log", "daemon-rate-reading-refused.log", "daemon-rate-reading-own-error.log"} {
		t.Run(name, func(t *testing.T) {
			want := readingFixtureBytes(name)
			got := fixture(t, name)
			if !bytes.Equal(got, want) {
				t.Fatalf("fixture differs from githubrate.Write\ngot %s\nwant %s", got, want)
			}
		})
	}
}
