package delivery

import (
	"fmt"
	"time"
)

const (
	repairRepo       = "octo-org/octo-repo"
	repairRepoID     = 1
	repairUserAgent  = "envoy-dispatch-ci-repair"
	actionsAppID     = 15368
	otherRepairAppID = 9999
)

func repairSHA(n int) string { return fmt.Sprintf("%040x", 0xc0000000+n) }

func githubTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func nullable(s string) string {
	if s == "" {
		return "null"
	}
	return fmt.Sprintf("%q", s)
}

type runSeed struct {
	id, suite, app     int64
	sha                string
	status, conclusion string
	at                 time.Time
}

func (s runSeed) json() string {
	app := s.app
	if app == 0 {
		app = otherRepairAppID
	}
	completed := "null"
	if s.status == "completed" {
		completed = fmt.Sprintf("%q", githubTime(s.at))
	}
	return fmt.Sprintf(`{"id":%d,"name":"job-%d","head_sha":%q,"status":%q,"conclusion":%s,"started_at":%q,`+
		`"completed_at":%s,"html_url":"https://github.com/%s/actions/runs/%d/job/%d","app":{"id":%d,"slug":"app-%d"},`+
		`"check_suite":{"id":%d},"output":{"title":null,"summary":null}}`,
		s.id, s.id, s.sha, s.status, nullable(s.conclusion), githubTime(s.at), completed, repairRepo, s.suite+1000, s.id,
		app, app, s.suite)
}

func (s runSeed) delivery(action string) string {
	return fmt.Sprintf(`{"action":%q,"check_run":%s,"repository":{"id":%d,"full_name":%q}}`, action, s.json(), repairRepoID, repairRepo)
}
