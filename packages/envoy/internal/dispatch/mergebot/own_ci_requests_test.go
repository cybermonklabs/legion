package mergebot_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	ownCIRequestsPasses    = 3
	ownCIRequestsPerms     = `{"actions":"read","checks":"read","contents":"read","metadata":"read","pull_requests":"read"}`
	ownCIRequestsOlderRuns = 10
)

type ownCIRequestsVariant string

const (
	ownCIAsIs       ownCIRequestsVariant = "as is"
	ownCIRerun      ownCIRequestsVariant = "rerun"
	ownCIRerunPaged ownCIRequestsVariant = "rerun paged"
	ownCIRerunFails ownCIRequestsVariant = "rerun fails"
	ownCIUnread     ownCIRequestsVariant = "unread"
	ownCIDelivery   ownCIRequestsVariant = "delivery during the read"
)

type ownCIRequestsRow struct {
	path    string
	variant ownCIRequestsVariant
}

func (r ownCIRequestsRow) String() string {
	return r.path + "/" + string(r.variant)
}

func ownCIRequestsKey(mode string, row ownCIRequestsRow) string {
	if mode == mergebot.ModePrint {
		return row.String()
	}
	return mode + ":" + row.String()
}

func ownCIRequestsRows() []ownCIRequestsRow {
	var rows []ownCIRequestsRow
	for _, path := range []string{"judged", "judged/revision_moved", "judged/event", "judged/event_revision_moved", "lease_held"} {
		for _, variant := range []ownCIRequestsVariant{ownCIAsIs, ownCIRerun, ownCIRerunPaged, ownCIRerunFails, ownCIUnread, ownCIDelivery} {
			rows = append(rows, ownCIRequestsRow{path: path, variant: variant})
		}
	}
	return rows
}

type requestCount struct{ total, charged, conditional, listings, jobs, annotations int }

func mainRequests(total, charged, conditional, listings int) requestCount {
	return requestCount{total: total, charged: charged, conditional: conditional, listings: listings}
}

type ownCIPlant int

const (
	ownCIPlantNone ownCIPlant = iota
	ownCIPlantFresh
	ownCIPlantNotModified
)

var mainOwnCIPassRequests = map[string][ownCIRequestsPasses]requestCount{
	"judged/as is":                                               {mainRequests(5, 4, 1, 2), mainRequests(1, 0, 1, 1), mainRequests(1, 0, 1, 1)},
	"judged/delivery during the read":                            {mainRequests(7, 7, 1, 2), mainRequests(1, 0, 1, 1), mainRequests(1, 0, 1, 1)},
	"judged/event/as is":                                         {mainRequests(5, 4, 1, 2), mainRequests(1, 0, 1, 1), mainRequests(1, 0, 1, 1)},
	"judged/event/delivery during the read":                      {mainRequests(7, 7, 1, 2), mainRequests(1, 0, 1, 1), mainRequests(1, 0, 1, 1)},
	"judged/event/rerun":                                         {mainRequests(5, 4, 1, 2), mainRequests(2, 2, 1, 1), mainRequests(1, 0, 1, 1)},
	"judged/event/rerun fails":                                   {mainRequests(5, 4, 1, 2), mainRequests(3, 3, 1, 1), mainRequests(1, 0, 1, 1)},
	"judged/event/rerun paged":                                   {mainRequests(7, 5, 2, 4), mainRequests(3, 2, 2, 2), mainRequests(2, 0, 2, 2)},
	"judged/event/unread":                                        {mainRequests(5, 5, 0, 2), mainRequests(2, 0, 2, 2), mainRequests(1, 0, 1, 1)},
	"judged/event_revision_moved/as is":                          {mainRequests(5, 4, 1, 2), mainRequests(2, 0, 2, 2), mainRequests(2, 0, 2, 2)},
	"judged/event_revision_moved/delivery during the read":       {mainRequests(7, 7, 1, 2), mainRequests(2, 0, 2, 2), mainRequests(2, 0, 2, 2)},
	"judged/event_revision_moved/rerun":                          {mainRequests(5, 4, 1, 2), mainRequests(3, 2, 2, 2), mainRequests(2, 0, 2, 2)},
	"judged/event_revision_moved/rerun fails":                    {mainRequests(5, 4, 1, 2), mainRequests(4, 3, 2, 2), mainRequests(2, 0, 2, 2)},
	"judged/event_revision_moved/rerun paged":                    {mainRequests(7, 5, 2, 4), mainRequests(5, 2, 4, 4), mainRequests(4, 0, 4, 4)},
	"judged/event_revision_moved/unread":                         {mainRequests(5, 5, 0, 2), mainRequests(2, 0, 2, 2), mainRequests(2, 0, 2, 2)},
	"judged/rerun":                                               {mainRequests(5, 4, 1, 2), mainRequests(2, 2, 1, 1), mainRequests(1, 0, 1, 1)},
	"judged/rerun fails":                                         {mainRequests(5, 4, 1, 2), mainRequests(3, 3, 1, 1), mainRequests(1, 0, 1, 1)},
	"judged/rerun paged":                                         {mainRequests(7, 5, 2, 4), mainRequests(3, 2, 2, 2), mainRequests(2, 0, 2, 2)},
	"judged/revision_moved/as is":                                {mainRequests(5, 4, 1, 2), mainRequests(2, 0, 2, 2), mainRequests(2, 0, 2, 2)},
	"judged/revision_moved/delivery during the read":             {mainRequests(7, 7, 1, 2), mainRequests(2, 0, 2, 2), mainRequests(2, 0, 2, 2)},
	"judged/revision_moved/rerun":                                {mainRequests(5, 4, 1, 2), mainRequests(3, 2, 2, 2), mainRequests(2, 0, 2, 2)},
	"judged/revision_moved/rerun fails":                          {mainRequests(5, 4, 1, 2), mainRequests(4, 3, 2, 2), mainRequests(2, 0, 2, 2)},
	"judged/revision_moved/rerun paged":                          {mainRequests(7, 5, 2, 4), mainRequests(5, 2, 4, 4), mainRequests(4, 0, 4, 4)},
	"judged/revision_moved/unread":                               {mainRequests(5, 5, 0, 2), mainRequests(2, 0, 2, 2), mainRequests(2, 0, 2, 2)},
	"judged/unread":                                              {mainRequests(5, 5, 0, 2), mainRequests(2, 0, 2, 2), mainRequests(1, 0, 1, 1)},
	"land:judged/as is":                                          {mainRequests(5, 4, 1, 2), mainRequests(1, 0, 1, 1), mainRequests(1, 0, 1, 1)},
	"land:judged/delivery during the read":                       {mainRequests(7, 7, 1, 2), mainRequests(1, 0, 1, 1), mainRequests(1, 0, 1, 1)},
	"land:judged/event/as is":                                    {mainRequests(5, 4, 1, 2), mainRequests(1, 0, 1, 1), mainRequests(1, 0, 1, 1)},
	"land:judged/event/delivery during the read":                 {mainRequests(7, 7, 1, 2), mainRequests(1, 0, 1, 1), mainRequests(1, 0, 1, 1)},
	"land:judged/event/rerun":                                    {mainRequests(5, 4, 1, 2), mainRequests(2, 2, 1, 1), mainRequests(1, 0, 1, 1)},
	"land:judged/event/rerun fails":                              {mainRequests(5, 4, 1, 2), mainRequests(3, 3, 1, 1), mainRequests(1, 0, 1, 1)},
	"land:judged/event/rerun paged":                              {mainRequests(7, 5, 2, 4), mainRequests(3, 2, 2, 2), mainRequests(2, 0, 2, 2)},
	"land:judged/event/unread":                                   {mainRequests(5, 5, 0, 2), mainRequests(2, 0, 2, 2), mainRequests(1, 0, 1, 1)},
	"land:judged/event_revision_moved/as is":                     {mainRequests(5, 4, 1, 2), mainRequests(2, 0, 2, 2), mainRequests(2, 0, 2, 2)},
	"land:judged/event_revision_moved/delivery during the read":  {mainRequests(7, 7, 1, 2), mainRequests(2, 0, 2, 2), mainRequests(2, 0, 2, 2)},
	"land:judged/event_revision_moved/rerun":                     {mainRequests(5, 4, 1, 2), mainRequests(3, 2, 2, 2), mainRequests(2, 0, 2, 2)},
	"land:judged/event_revision_moved/rerun fails":               {mainRequests(5, 4, 1, 2), mainRequests(4, 3, 2, 2), mainRequests(2, 0, 2, 2)},
	"land:judged/event_revision_moved/rerun paged":               {mainRequests(7, 5, 2, 4), mainRequests(5, 2, 4, 4), mainRequests(4, 0, 4, 4)},
	"land:judged/event_revision_moved/unread":                    {mainRequests(5, 5, 0, 2), mainRequests(2, 0, 2, 2), mainRequests(2, 0, 2, 2)},
	"land:judged/rerun":                                          {mainRequests(5, 4, 1, 2), mainRequests(2, 2, 1, 1), mainRequests(1, 0, 1, 1)},
	"land:judged/rerun fails":                                    {mainRequests(5, 4, 1, 2), mainRequests(3, 3, 1, 1), mainRequests(1, 0, 1, 1)},
	"land:judged/rerun paged":                                    {mainRequests(7, 5, 2, 4), mainRequests(3, 2, 2, 2), mainRequests(2, 0, 2, 2)},
	"land:judged/revision_moved/as is":                           {mainRequests(5, 4, 1, 2), mainRequests(2, 0, 2, 2), mainRequests(2, 0, 2, 2)},
	"land:judged/revision_moved/delivery during the read":        {mainRequests(7, 7, 1, 2), mainRequests(2, 0, 2, 2), mainRequests(2, 0, 2, 2)},
	"land:judged/revision_moved/rerun":                           {mainRequests(5, 4, 1, 2), mainRequests(3, 2, 2, 2), mainRequests(2, 0, 2, 2)},
	"land:judged/revision_moved/rerun fails":                     {mainRequests(5, 4, 1, 2), mainRequests(4, 3, 2, 2), mainRequests(2, 0, 2, 2)},
	"land:judged/revision_moved/rerun paged":                     {mainRequests(7, 5, 2, 4), mainRequests(5, 2, 4, 4), mainRequests(4, 0, 4, 4)},
	"land:judged/revision_moved/unread":                          {mainRequests(5, 5, 0, 2), mainRequests(2, 0, 2, 2), mainRequests(2, 0, 2, 2)},
	"land:judged/unread":                                         {mainRequests(5, 5, 0, 2), mainRequests(2, 0, 2, 2), mainRequests(1, 0, 1, 1)},
	"land:lease_held/as is":                                      {mainRequests(5, 4, 1, 2), mainRequests(1, 0, 1, 1), mainRequests(1, 0, 1, 1)},
	"land:lease_held/delivery during the read":                   {mainRequests(7, 7, 1, 2), mainRequests(1, 0, 1, 1), mainRequests(1, 0, 1, 1)},
	"land:lease_held/rerun":                                      {mainRequests(5, 4, 1, 2), mainRequests(2, 2, 1, 1), mainRequests(1, 0, 1, 1)},
	"land:lease_held/rerun fails":                                {mainRequests(5, 4, 1, 2), mainRequests(3, 3, 1, 1), mainRequests(1, 0, 1, 1)},
	"land:lease_held/rerun paged":                                {mainRequests(7, 5, 2, 4), mainRequests(3, 2, 2, 2), mainRequests(2, 0, 2, 2)},
	"land:lease_held/unread":                                     {mainRequests(5, 5, 0, 2), mainRequests(2, 0, 2, 2), mainRequests(1, 0, 1, 1)},
	"lease_held/as is":                                           {mainRequests(5, 4, 1, 2), mainRequests(1, 0, 1, 1), mainRequests(1, 0, 1, 1)},
	"lease_held/delivery during the read":                        {mainRequests(7, 7, 1, 2), mainRequests(1, 0, 1, 1), mainRequests(1, 0, 1, 1)},
	"lease_held/rerun":                                           {mainRequests(5, 4, 1, 2), mainRequests(2, 2, 1, 1), mainRequests(1, 0, 1, 1)},
	"lease_held/rerun fails":                                     {mainRequests(5, 4, 1, 2), mainRequests(3, 3, 1, 1), mainRequests(1, 0, 1, 1)},
	"lease_held/rerun paged":                                     {mainRequests(7, 5, 2, 4), mainRequests(3, 2, 2, 2), mainRequests(2, 0, 2, 2)},
	"lease_held/unread":                                          {mainRequests(5, 5, 0, 2), mainRequests(2, 0, 2, 2), mainRequests(1, 0, 1, 1)},
	"stage:judged/as is":                                         {mainRequests(5, 4, 1, 2), mainRequests(1, 0, 1, 1), mainRequests(1, 0, 1, 1)},
	"stage:judged/delivery during the read":                      {mainRequests(7, 7, 1, 2), mainRequests(1, 0, 1, 1), mainRequests(1, 0, 1, 1)},
	"stage:judged/event/as is":                                   {mainRequests(5, 4, 1, 2), mainRequests(1, 0, 1, 1), mainRequests(1, 0, 1, 1)},
	"stage:judged/event/delivery during the read":                {mainRequests(7, 7, 1, 2), mainRequests(1, 0, 1, 1), mainRequests(1, 0, 1, 1)},
	"stage:judged/event/rerun":                                   {mainRequests(5, 4, 1, 2), mainRequests(2, 2, 1, 1), mainRequests(1, 0, 1, 1)},
	"stage:judged/event/rerun fails":                             {mainRequests(5, 4, 1, 2), mainRequests(3, 3, 1, 1), mainRequests(1, 0, 1, 1)},
	"stage:judged/event/rerun paged":                             {mainRequests(7, 5, 2, 4), mainRequests(3, 2, 2, 2), mainRequests(2, 0, 2, 2)},
	"stage:judged/event/unread":                                  {mainRequests(5, 5, 0, 2), mainRequests(2, 0, 2, 2), mainRequests(1, 0, 1, 1)},
	"stage:judged/event_revision_moved/as is":                    {mainRequests(5, 4, 1, 2), mainRequests(2, 0, 2, 2), mainRequests(2, 0, 2, 2)},
	"stage:judged/event_revision_moved/delivery during the read": {mainRequests(7, 7, 1, 2), mainRequests(2, 0, 2, 2), mainRequests(2, 0, 2, 2)},
	"stage:judged/event_revision_moved/rerun":                    {mainRequests(5, 4, 1, 2), mainRequests(3, 2, 2, 2), mainRequests(2, 0, 2, 2)},
	"stage:judged/event_revision_moved/rerun fails":              {mainRequests(5, 4, 1, 2), mainRequests(4, 3, 2, 2), mainRequests(2, 0, 2, 2)},
	"stage:judged/event_revision_moved/rerun paged":              {mainRequests(7, 5, 2, 4), mainRequests(5, 2, 4, 4), mainRequests(4, 0, 4, 4)},
	"stage:judged/event_revision_moved/unread":                   {mainRequests(5, 5, 0, 2), mainRequests(2, 0, 2, 2), mainRequests(2, 0, 2, 2)},
	"stage:judged/rerun":                                         {mainRequests(5, 4, 1, 2), mainRequests(2, 2, 1, 1), mainRequests(1, 0, 1, 1)},
	"stage:judged/rerun fails":                                   {mainRequests(5, 4, 1, 2), mainRequests(3, 3, 1, 1), mainRequests(1, 0, 1, 1)},
	"stage:judged/rerun paged":                                   {mainRequests(7, 5, 2, 4), mainRequests(3, 2, 2, 2), mainRequests(2, 0, 2, 2)},
	"stage:judged/revision_moved/as is":                          {mainRequests(5, 4, 1, 2), mainRequests(2, 0, 2, 2), mainRequests(2, 0, 2, 2)},
	"stage:judged/revision_moved/delivery during the read":       {mainRequests(7, 7, 1, 2), mainRequests(2, 0, 2, 2), mainRequests(2, 0, 2, 2)},
	"stage:judged/revision_moved/rerun":                          {mainRequests(5, 4, 1, 2), mainRequests(3, 2, 2, 2), mainRequests(2, 0, 2, 2)},
	"stage:judged/revision_moved/rerun fails":                    {mainRequests(5, 4, 1, 2), mainRequests(4, 3, 2, 2), mainRequests(2, 0, 2, 2)},
	"stage:judged/revision_moved/rerun paged":                    {mainRequests(7, 5, 2, 4), mainRequests(5, 2, 4, 4), mainRequests(4, 0, 4, 4)},
	"stage:judged/revision_moved/unread":                         {mainRequests(5, 5, 0, 2), mainRequests(2, 0, 2, 2), mainRequests(2, 0, 2, 2)},
	"stage:judged/unread":                                        {mainRequests(5, 5, 0, 2), mainRequests(2, 0, 2, 2), mainRequests(1, 0, 1, 1)},
	"stage:lease_held/as is":                                     {mainRequests(5, 4, 1, 2), mainRequests(1, 0, 1, 1), mainRequests(1, 0, 1, 1)},
	"stage:lease_held/delivery during the read":                  {mainRequests(7, 7, 1, 2), mainRequests(1, 0, 1, 1), mainRequests(1, 0, 1, 1)},
	"stage:lease_held/rerun":                                     {mainRequests(5, 4, 1, 2), mainRequests(2, 2, 1, 1), mainRequests(1, 0, 1, 1)},
	"stage:lease_held/rerun fails":                               {mainRequests(5, 4, 1, 2), mainRequests(3, 3, 1, 1), mainRequests(1, 0, 1, 1)},
	"stage:lease_held/rerun paged":                               {mainRequests(7, 5, 2, 4), mainRequests(3, 2, 2, 2), mainRequests(2, 0, 2, 2)},
	"stage:lease_held/unread":                                    {mainRequests(5, 5, 0, 2), mainRequests(2, 0, 2, 2), mainRequests(1, 0, 1, 1)},
}

type ownCIRequestsGitHub struct {
	t         *testing.T
	mu        sync.Mutex
	count     requestCount
	attempt   int
	older     int
	failed    bool
	unread    bool
	rerunNext bool
	plant     ownCIPlant
	planted   bool
}

func (f *ownCIRequestsGitHub) set(change func(f *ownCIRequestsGitHub)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

func ownCIListing(path string) bool {
	return strings.HasSuffix(path, "/actions/workflows/ci.yaml/runs")
}

func (f *ownCIRequestsGitHub) conclusion(attempt int) string {
	if f.failed && attempt > 1 {
		return "failure"
	}
	return "success"
}

func ownCIRequestsPage(r *http.Request, runs []string) (int, string, string) {
	query := r.URL.Query()
	per, err := strconv.Atoi(query.Get("per_page"))
	if err != nil || per < 1 {
		per = 30
	}
	page, err := strconv.Atoi(query.Get("page"))
	if err != nil || page < 1 {
		page = 1
	}
	from, to := min((page-1)*per, len(runs)), min(page*per, len(runs))
	link := ""
	if to < len(runs) {
		query.Set("page", strconv.Itoa(page+1))
		link = "<http://" + r.Host + r.URL.Path + "?" + query.Encode() + `>; rel="next"`
	}
	return http.StatusOK, fmt.Sprintf(`{"total_count":%d,"workflow_runs":[%s]}`, len(runs), strings.Join(runs[from:to], ",")), link
}

func (f *ownCIRequestsGitHub) answer(r *http.Request) (int, string, string) {
	const actions = "/repos/" + botRepo + "/actions/"
	head := botHead(1)
	path, query := r.URL.Path, r.URL.Query()
	f.mu.Lock()
	attempt, older, unread := f.attempt, f.older, f.unread
	f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && (path == "/repos/"+botRepo+"/installation" || path == "/app/installations/1"):
		return http.StatusOK, `{"id":1,"permissions":` + ownCIRequestsPerms + `}`, ""
	case r.Method == http.MethodPost && path == "/app/installations/1/access_tokens":
		return http.StatusCreated, fmt.Sprintf(`{"token":"ghs_ownci","expires_at":%q,"permissions":%s}`,
			time.Now().Add(time.Hour).UTC().Format(time.RFC3339), ownCIRequestsPerms), ""
	case r.Method == http.MethodGet && path == "/app":
		return http.StatusOK, `{"id":42,"slug":"merge-bot-ownci"}`, ""
	case r.Method == http.MethodGet && ownCIListing(path) && unread:
		return http.StatusNotFound, `{"message":"Not Found"}`, ""
	case r.Method == http.MethodGet && ownCIListing(path) && query.Get("event")+" "+query.Get("head_sha") == "pull_request "+head:
		runs := []string{fmt.Sprintf(`{"id":31,"run_attempt":%d,"head_sha":"`+head+`","event":"pull_request","path":".github/workflows/ci.yaml","head_branch":"branch-1",`+
			`"status":"completed","conclusion":%q,"created_at":"2026-12-07T09:00:00Z","run_started_at":"2026-12-07T%02d:00:00Z","updated_at":"2026-12-07T%02d:30:00Z"}`,
			attempt, f.conclusion(attempt), 8+attempt, 8+attempt)}
		for id := older; id >= 1; id-- {
			runs = append(runs, fmt.Sprintf(`{"id":%d,"run_attempt":1,"head_sha":"`+head+`","event":"pull_request","path":".github/workflows/ci.yaml","head_branch":"branch-1",`+
				`"status":"completed","conclusion":"success","created_at":"2026-12-06T%02d:00:00Z","run_started_at":"2026-12-06T%02d:00:00Z","updated_at":"2026-12-06T%02d:30:00Z"}`,
				id, id, id, id))
		}
		return ownCIRequestsPage(r, runs)
	case r.Method == http.MethodGet && strings.HasPrefix(path, actions+"runs/31/attempts/") && strings.HasSuffix(path, "/jobs"):
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, actions+"runs/31/attempts/"), "/jobs"))
		if err != nil || n < 1 || n > attempt {
			break
		}
		steps := `{"name":"Set up job","status":"completed","conclusion":"success"}`
		if f.conclusion(n) == "failure" {
			steps += `,{"name":"Build and test","status":"completed","conclusion":"failure"}`
		}
		return http.StatusOK, fmt.Sprintf(`{"total_count":1,"jobs":[{"name":"`+mergebot.CICheck+`","head_sha":"`+head+`","run_attempt":%d,"status":"completed","conclusion":%q,`+
			`"check_run_url":"https://api.github.com/repos/`+botRepo+`/check-runs/%d","steps":[%s]}]}`, n, f.conclusion(n), 3100+n, steps), ""
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/"+botRepo+"/check-runs/") && strings.HasSuffix(path, "/annotations"):
		return http.StatusOK, `[]`, ""
	}
	f.t.Errorf("the fake GitHub answers 404 to %s %s", r.Method, r.URL)
	return http.StatusNotFound, `{"message":"Not Found"}`, ""
}

func (f *ownCIRequestsGitHub) serve(w http.ResponseWriter, r *http.Request) {
	status, body, link := f.answer(r)
	if link != "" {
		w.Header().Set("Link", link)
	}
	notModified := false
	if r.Method == http.MethodGet && status == http.StatusOK {
		digest := sha256.Sum256([]byte(body))
		etag := `"` + hex.EncodeToString(digest[:8]) + `"`
		w.Header().Set("ETag", etag)
		notModified = r.Header.Get("If-None-Match") == etag
	}
	f.mu.Lock()
	f.count.total++
	if r.Header.Get("If-None-Match") != "" {
		f.count.conditional++
	}
	if !notModified {
		f.count.charged++
	}
	switch {
	case ownCIListing(r.URL.Path):
		f.count.listings++
		if f.rerunNext {
			f.rerunNext = false
			f.attempt++
		}
	case strings.HasSuffix(r.URL.Path, "/jobs"):
		f.count.jobs++
	case strings.HasSuffix(r.URL.Path, "/annotations"):
		f.count.annotations++
	}
	f.mu.Unlock()
	if notModified {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(status)
	_, _ = fmt.Fprint(w, body)
}

func (f *ownCIRequestsGitHub) pass(run func()) requestCount {
	f.set(func(f *ownCIRequestsGitHub) { f.count, f.planted = requestCount{}, false })
	run()
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.count
}

func (f *ownCIRequestsGitHub) takePlant(r *http.Request, answered *http.Response) ownCIPlant {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.planted || f.plant == ownCIPlantNone || r.Method != http.MethodGet || !ownCIListing(r.URL.Path) || answered.Header.Get("ETag") == "" {
		return ownCIPlantNone
	}
	f.planted = true
	return f.plant
}

type ownCIPlanting struct {
	base http.RoundTripper
	fake *ownCIRequestsGitHub
}

func (p ownCIPlanting) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := p.base.RoundTrip(r)
	if err != nil {
		return response, err
	}
	again := r.Clone(r.Context())
	switch p.fake.takePlant(r, response) {
	case ownCIPlantNone:
		return response, nil
	case ownCIPlantFresh:
		again.Header.Del("If-None-Match")
	case ownCIPlantNotModified:
		again.Header.Set("If-None-Match", response.Header.Get("ETag"))
	}
	if extra, err := p.base.RoundTrip(again); err == nil {
		_, _ = io.Copy(io.Discard, extra.Body)
		_ = extra.Body.Close()
	}
	return response, nil
}

func runOwnCIRequests(t *testing.T, mode string, row ownCIRequestsRow, plant ownCIPlant) [ownCIRequestsPasses]requestCount {
	t.Helper()
	key := ownCIRequestsKey(mode, row)
	fake := &ownCIRequestsGitHub{t: t, attempt: 1, plant: plant}
	switch row.variant {
	case ownCIRerunPaged:
		fake.older = ownCIRequestsOlderRuns
	case ownCIRerunFails, ownCIDelivery:
		fake.failed = true
	}
	server := githubtest.Serve(t, githubtest.Spec{Handle: fake.serve})
	own := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(own.CloseIdleConnections)
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.ownci-requests", PEM: pem}, server.URL,
		githubapp.WithHTTPClient(&http.Client{Transport: ownCIPlanting{base: own, fake: fake}}))
	if err != nil || client == nil {
		t.Fatalf("the App client: %v", err)
	}
	reads := mergebotgithub.New(client)
	event := strings.HasPrefix(row.path, "judged/event")
	store := &passOwnCIStore{modeStepStore: &modeStepStore{}, revision: "revision-1"}
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mode}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: store,
		GitHub: &reads, OwnCI: reads.OwnCI, Now: func() time.Time { return botPassAt },
		Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
			return mergebot.IssueResults{Read: true, AcceptanceRequired: true, AcceptancePassed: true, DependsOnCI: event}, nil
		}}
	if mode != mergebot.ModePrint {
		bot.Stagings = store
	}
	in := botInput([]mergewindow.PullRequest{readyPull(1, 1)}, 4)
	in.Snapshot.EventCIEvidence = event
	view := mergebot.View{Bot: bot, Store: store, Takes: new(mergebot.TakeCache)}
	pass := func(i int) {
		s := in.Snapshot
		facts, err := view.Facts(t.Context(), s)
		if err != nil || facts == nil {
			t.Fatalf("%s pass %d: the bot's facts: %+v, %v", key, i+1, facts, err)
		}
		s.Bot = facts
		switch {
		case row.variant == ownCIUnread && i == 0:
			fake.set(func(f *ownCIRequestsGitHub) { f.unread = true })
		case row.variant == ownCIDelivery && i == 0:
			fake.set(func(f *ownCIRequestsGitHub) { f.rerunNext = true })
		}
		view.WouldTake(t.Context(), s, s.PullRequests[0], botBaseSHA)
		fake.set(func(f *ownCIRequestsGitHub) { f.unread = false })
		groups := len(store.groups)
		if row.path == "lease_held" && i > 0 {
			bot.OnPass(t.Context(), botRepo)
		} else {
			e := in.Evaluation
			e.Judgement = int64(i + 1)
			bot.OnEvaluation(t.Context(), botRepo, s, e)
		}
		bot.Step(t.Context())
		if len(store.groups) != groups+1 {
			t.Errorf("%s pass %d: the step recorded %d groups, want one", key, i+1, len(store.groups)-groups)
		}
	}
	var counts [ownCIRequestsPasses]requestCount
	for i := range counts {
		if i == 1 && (row.variant == ownCIRerun || row.variant == ownCIRerunPaged || row.variant == ownCIRerunFails) {
			fake.set(func(f *ownCIRequestsGitHub) { f.attempt++ })
		}
		if strings.HasSuffix(row.path, "revision_moved") {
			store.revision = fmt.Sprintf("revision-%d", i+1)
		}
		counts[i] = fake.pass(func() { pass(i) })
		members := -1
		if n := len(store.groups); n > 0 {
			members = len(store.groups[n-1].Members)
		}
		t.Logf("%s pass %d: total %d, charged %d, conditional %d, listings %d, jobs %d, annotations %d, members %d", key, i+1,
			counts[i].total, counts[i].charged, counts[i].conditional, counts[i].listings, counts[i].jobs, counts[i].annotations, members)
	}
	return counts
}

// In every mode, passes of the merge window that judge a pull request, each followed by the bot's
// step that records it, have sent by the end of each pass at most the requests main has sent by
// then in the same mode for its own ci, in all, charged (not 304), conditional (If-None-Match) and
// runs listings, in each row: with nothing moved, with the issue's revision moved at each pass, both
// in the event serving mode, and with lease-held passes after the first; as is, after a rerun at the
// same head (one page, several pages, a failing attempt), after a first read that answered unread,
// and after a delivery during the first read, whose new attempt main's first step reads and the
// next pass reads here.
// The bot reads GitHub through the production reader (mergebotgithub.Reads) and a GitHub App
// client, against a fake GitHub that answers 304 to a matching If-None-Match. Where the window's
// WouldTake listed the head's runs in a judged pass, the step sends no listing of its own, so that
// pass sends fewer listings than main. These passes start no staging; a start reads each reused
// fact once (TestMergeBotStartsAStagingOfReusedOwnCIOnlyWhereGitHubReadsTheSame). A row whose
// first pass sends no request measured nothing: UNKNOWN, a failure. Main's counts
// (mainOwnCIPassRequests) are this harness's at 1e581f86a249.
func TestOwnCIPassesSendNoMoreGitHubRequestsThanMain(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{mergebot.ModePrint, mergebot.ModeStage, mergebot.ModeLand} {
		for _, row := range ownCIRequestsRows() {
			key := ownCIRequestsKey(mode, row)
			t.Run(key, func(t *testing.T) {
				t.Parallel()
				bound, measured := mainOwnCIPassRequests[key]
				if !measured {
					t.Fatalf("UNKNOWN: main's counts hold no row %s", key)
				}
				counts := runOwnCIRequests(t, mode, row, ownCIPlantNone)
				if counts[0].total == 0 {
					t.Fatalf("UNKNOWN: the first pass sent no request, so the row measured nothing")
				}
				for _, over := range ownCIOverMain(counts, bound) {
					t.Errorf("by pass %d the passes sent more than main: %s", over.pass, over.detail)
				}
				if row.variant != ownCIUnread && ownCIListedAgain(counts, bound) {
					t.Errorf("the first judged pass listed the head's runs %d times, as main (%d): its step listed them again",
						counts[0].listings, bound[0].listings)
				}
			})
		}
	}
}

type ownCIOver struct {
	pass     int
	counters []string
	detail   string
}

func ownCIOverMain(counts, bound [ownCIRequestsPasses]requestCount) []ownCIOver {
	var over []ownCIOver
	var sent, mainSent requestCount
	for i, c := range counts {
		b := bound[i]
		sent.total, sent.charged, sent.conditional, sent.listings = sent.total+c.total, sent.charged+c.charged, sent.conditional+c.conditional, sent.listings+c.listings
		mainSent.total, mainSent.charged, mainSent.conditional, mainSent.listings = mainSent.total+b.total, mainSent.charged+b.charged, mainSent.conditional+b.conditional, mainSent.listings+b.listings
		var names, details []string
		for _, counter := range []struct {
			name      string
			got, most int
		}{{"total", sent.total, mainSent.total}, {"charged", sent.charged, mainSent.charged}, {"conditional", sent.conditional, mainSent.conditional}, {"listings", sent.listings, mainSent.listings}} {
			if counter.got > counter.most {
				names = append(names, counter.name)
				details = append(details, fmt.Sprintf("%s %d > %d", counter.name, counter.got, counter.most))
			}
		}
		if len(names) > 0 {
			over = append(over, ownCIOver{pass: i + 1, counters: names, detail: strings.Join(details, ", ")})
		}
	}
	return over
}

func ownCIListedAgain(counts, bound [ownCIRequestsPasses]requestCount) bool {
	return counts[0].listings >= bound[0].listings
}

// The bound check catches a request planted in each pass of the judged row. A runs listing sent
// again without If-None-Match (planted_excess) adds one request to the pass's total, charged and
// listings counts; one sent again with the ETag GitHub answered (planted_not_modified) adds one to
// its total, conditional and listings counts and none to charged, so the harness counts 304
// answers. The bound check names, at each pass, exactly the counters whose running total the
// planted row takes past main's, and the first pass's repeated listing trips the check that the
// step listed the runs again. The same row with nothing planted trips neither. A row whose first
// pass sends no request measured nothing: UNKNOWN, a failure.
func TestOwnCIRequestBoundCatchesAPlantedRequest(t *testing.T) {
	t.Parallel()
	row := ownCIRequestsRow{path: "judged", variant: ownCIAsIs}
	bound, measured := mainOwnCIPassRequests[row.String()]
	if !measured {
		t.Fatalf("UNKNOWN: main's counts hold no row %s", row)
	}
	plain := runOwnCIRequests(t, mergebot.ModePrint, row, ownCIPlantNone)
	if plain[0].total == 0 {
		t.Fatalf("UNKNOWN: the first pass sent no request, so the row measured nothing")
	}
	if over := ownCIOverMain(plain, bound); len(over) != 0 || ownCIListedAgain(plain, bound) {
		t.Fatalf("the row with nothing planted trips the checks: over %+v, listed again %t", over, ownCIListedAgain(plain, bound))
	}
	for _, tc := range []struct {
		name  string
		plant ownCIPlant
		added requestCount
		over  []ownCIOver
	}{
		{"planted_excess", ownCIPlantFresh, requestCount{total: 1, charged: 1, listings: 1}, []ownCIOver{
			{pass: 1, counters: []string{"charged"}},
			{pass: 2, counters: []string{"total", "charged", "listings"}},
			{pass: 3, counters: []string{"total", "charged", "listings"}},
		}},
		{"planted_not_modified", ownCIPlantNotModified, requestCount{total: 1, conditional: 1, listings: 1}, []ownCIOver{
			{pass: 2, counters: []string{"total", "conditional", "listings"}},
			{pass: 3, counters: []string{"total", "conditional", "listings"}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			counts := runOwnCIRequests(t, mergebot.ModePrint, row, tc.plant)
			for i, c := range counts {
				p := plain[i]
				added := requestCount{total: c.total - p.total, charged: c.charged - p.charged, conditional: c.conditional - p.conditional, listings: c.listings - p.listings}
				if added != tc.added {
					t.Errorf("pass %d: the planted request added %+v, want %+v", i+1, added, tc.added)
				}
			}
			over := ownCIOverMain(counts, bound)
			t.Logf("the bound check reports %+v", over)
			if !slices.EqualFunc(over, tc.over, func(a, b ownCIOver) bool { return a.pass == b.pass && slices.Equal(a.counters, b.counters) }) {
				t.Errorf("the bound check found %+v, want passes and counters %+v", over, tc.over)
			}
			if !ownCIListedAgain(counts, bound) {
				t.Errorf("the first pass listed the runs %d times with one listing planted, and the check that the step listed them again did not fire (main %d)",
					counts[0].listings, bound[0].listings)
			}
		})
	}
}
