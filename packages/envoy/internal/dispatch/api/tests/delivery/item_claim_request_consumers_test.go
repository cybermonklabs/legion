//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const itemConsumerRepo = "acme/widgets"

var itemConsumerNumbers = []int{7101, 7102, 7103, 7104, 7105}

const itemConsumerUnread = 7104

type itemConsumerFixture struct {
	testserver.AccessFixture
	visible string
	hidden  string
	at      time.Time
}

func newItemConsumerFixture(t *testing.T) itemConsumerFixture {
	t.Helper()
	return newItemConsumerFixtureOn(t, testserver.TestServerOptions{})
}

func newItemConsumerFixtureOn(t *testing.T, options testserver.TestServerOptions) itemConsumerFixture {
	t.Helper()
	f := testserver.NewAccessFixture(t, options)
	rig := itemConsumerFixture{AccessFixture: f, visible: f.Project(t, "ITEMOPEN"), hidden: f.Project(t, "ITEMHIDE"),
		at: time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)}
	apitest.SeedExec(t, f.Database, "set both canonical issue repositories", `update projects set default_repo=$1 where key in ('ITEMOPEN','ITEMHIDE')`, itemConsumerRepo)
	apitest.WantStatus(t, "list the limited reader on visible work", f.Send(t, http.MethodPut,
		"/api/v2/projects/ITEMOPEN/access/persons/"+apitest.AccessRestricted, nil, apitest.AccessOwner), http.StatusOK)
	for _, number := range itemConsumerNumbers {
		source := "external_link"
		if number == 7101 {
			source = "branch"
		}
		apitest.SeedExec(t, f.Database, "store a visibly attributed pull request", `insert into pull_request_heads
			(repo,number,head_sha,head_ref,base_ref,state,issue_key,attribution_source,attribution_complete,title,url,event_at,checked_at)
			values($1,$2,$3,$4,'main','open',$5,$6,true,'Visible work',$7,$8,$8)`,
			itemConsumerRepo, number, fmt.Sprintf("%040d", number), rig.branch(number), rig.visible, source,
			fmt.Sprintf("https://github.com/%s/pull/%d", itemConsumerRepo, number), rig.at)
		apitest.SeedExec(t, f.Database, "link visible work to its pull request", `insert into issue_external_links(issue_key,url,kind) values($1,$2,'url')`,
			rig.visible, fmt.Sprintf("https://github.com/%s/pull/%d", itemConsumerRepo, number))
		rig.deliver(t, delivery.DeliveryPullRequest{Number: number, Title: "Visible work"})
	}
	for _, address := range []string{"https://github.com/acme/widgets/pull/7105/files", "https://github.com/acme/widgets/issues/60"} {
		apitest.SeedExec(t, f.Database, "store an additional hidden claim", `insert into issue_external_links(issue_key,url,kind) values($1,$2,'url')`, rig.hidden, address)
	}
	rig.recordGroup(t, rig.at, itemConsumerNumbers...)
	return rig
}

func (f itemConsumerFixture) branch(number int) string {
	if number == 7101 {
		return "legion/" + f.visible
	}
	return "work"
}

func (f itemConsumerFixture) deliver(t *testing.T, pr delivery.DeliveryPullRequest) {
	t.Helper()
	pr.Repo, pr.Author, pr.IssueKey = itemConsumerRepo, "octocat", &f.visible
	pr.URL = fmt.Sprintf("https://github.com/%s/pull/%d", itemConsumerRepo, pr.Number)
	if err := delivery.UpsertPullRequest(t.Context(), f.Database.Pool, pr); err != nil {
		t.Fatal(err)
	}
	if pr.Number == itemConsumerUnread {
		return
	}
	body, commit := "", "Complete commit without an issue key"
	if pr.Number == 7102 {
		body = "Closes https://github.com/acme/widgets/issues/60."
	}
	if pr.Number == 7103 {
		commit = "Complete commit for " + f.hidden
	}
	parsed := attributiontext.ReadBody(itemConsumerRepo, body)
	inputs := delivery.AttributionInputs{
		TitleOnlyKeys: attributiontext.Keys(pr.Title), TitleKeys: attributiontext.Keys(pr.Title, body),
		CitedIssues: parsed.Cites, BranchKeys: attributiontext.Keys(strings.ToUpper(f.branch(pr.Number))),
		CommitKeys: attributiontext.Keys(commit), BodyTrailerKeys: attributiontext.TrailerKeys(parsed.Trailers...),
		CommitTrailerKeys: []string{}, HeadRepo: new(itemConsumerRepo),
	}
	var listed time.Time
	if err := f.Database.Pool.QueryRow(t.Context(), `select updated_at from delivery_pull_requests where repo=$1 and number=$2`,
		itemConsumerRepo, pr.Number).Scan(&listed); err != nil {
		t.Fatal(err)
	}
	if err := delivery.StoreAttributionInputs(t.Context(), f.Database.Pool, itemConsumerRepo, pr.Number, listed, inputs, pr.Sessions); err != nil {
		t.Fatal(err)
	}
}

func (f itemConsumerFixture) recordGroup(t *testing.T, at time.Time, numbers ...int) {
	t.Helper()
	group := mergebot.Group{Repo: itemConsumerRepo, ID: uuid.Must(uuid.NewV7()), PassAt: at,
		Judgement: storetest.Judgement(t, f.Database.Pool, at), BaseSHA: "base", Size: len(itemConsumerNumbers), Mode: mergebot.ModePrint}
	for _, number := range numbers {
		group.Members = append(group.Members, mergebot.Member{Number: number, Head: fmt.Sprintf("%040d", number),
			Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: f.visible, Project: "ITEMOPEN"}})
	}
	if recorded, err := mergebotstore.New(f.Database.Pool).RecordGroup(t.Context(), group); err != nil || !recorded {
		t.Fatalf("record real merge-bot group: %t, %v", recorded, err)
	}
}

func (f itemConsumerFixture) checkIssueReaders(t *testing.T, login string, credited, evidence []int) {
	t.Helper()
	var revision string
	for offset := 0; offset <= len(credited); offset++ {
		target := fmt.Sprintf("/api/v2/issues/%s/pull-requests?limit=1&offset=%d", f.visible, offset)
		response := f.Send(t, http.MethodGet, target, nil, login)
		apitest.RequireTaken(t, "read item-filtered credited page", response, http.StatusOK)
		answer := apitest.DecodeBody[api.PageOfIssuePullRequestV2ForTest](t, response)
		var numbers []int
		for _, item := range answer.Items {
			numbers = append(numbers, item.Number)
		}
		expected := credited[offset:min(offset+1, len(credited))]
		if answer.Total != len(credited) || !slices.Equal(numbers, expected) || answer.Revision == "" {
			t.Errorf("credited page as %s offset %d = %s; want total %d and %v", login, offset, response.Body, len(credited), expected)
		}
		if offset == 0 {
			revision = answer.Revision
		} else if answer.Revision != revision {
			t.Errorf("credited pages changed revision without a write: %q, %q", revision, answer.Revision)
		}
	}
	for _, version := range []string{"v1", "v2"} {
		target := "/api/" + version + "/issues/" + f.visible
		if version == "v2" {
			target += "?exclude=artifacts&include=blocker_evidence"
		}
		response := f.Send(t, http.MethodGet, target, nil, login)
		apitest.RequireTaken(t, "read the primary pull request and blocker evidence", response, http.StatusOK)
		answer := apitest.DecodeBody[struct {
			PullRequest *core.IssuePullRequest `json:"pull_request"`
			Evidence    struct {
				PullRequests []api.IssueBlockerPullForTest `json:"pull_requests"`
			} `json:"blocker_evidence"`
		}](t, response)
		if version == "v1" {
			primary, expected := 0, 0
			if answer.PullRequest != nil {
				primary = answer.PullRequest.Number
			}
			if len(credited) != 0 {
				expected = credited[len(credited)-1]
			}
			if primary != expected {
				t.Errorf("primary pull request as %s on %s = #%d; want #%d, where 0 is none", login, version, primary, expected)
			}
		}
		var numbers []int
		for _, pull := range answer.Evidence.PullRequests {
			numbers = append(numbers, pull.Number)
		}
		if version == "v2" && !slices.Equal(numbers, evidence) {
			t.Errorf("blocker evidence as %s on %s = %v; want %v", login, version, numbers, evidence)
		}
	}
	response := f.Send(t, http.MethodGet, "/api/v2/issues/"+f.visible+"/pull-requests?limit=0", nil, login)
	if response.Code != http.StatusBadRequest {
		t.Errorf("invalid pull request page = %d %s; want 400", response.Code, response.Body)
	}
}

func (f itemConsumerFixture) checkMergeBot(t *testing.T, login string, want []int) {
	t.Helper()
	response := f.Send(t, http.MethodGet, "/api/v2/merge-bot/groups?repo=acme/widgets&day=2026-12-07", nil, login)
	if login == apitest.AccessRestricted {
		apitest.AssertRankRouteRefusal(t, response, http.StatusForbidden, "RESTRICTED_MEMBER")
		return
	}
	apitest.RequireTaken(t, "read item-filtered merge-bot members", response, http.StatusOK)
	answer := apitest.DecodeBody[api.MergeBotGroupsV2ForTest](t, response)
	var numbers []int
	for _, group := range answer.Groups {
		for _, member := range group.Members {
			numbers = append(numbers, member.Number)
		}
	}
	if !slices.Equal(numbers, want) {
		t.Errorf("merge-bot members as %s = %v; want %v: %s", login, numbers, want, response.Body)
	}
}

func (f itemConsumerFixture) makePrivateDuringARead(t *testing.T) {
	t.Helper()
	apitest.RequireTaken(t, "have the hidden issue wait for the visible one", f.Send(t, http.MethodPatch, "/api/v1/issues/"+f.hidden,
		map[string]any{"blocked_by": []string{f.visible}}, apitest.AccessOwner), http.StatusOK)
	commits := storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, f.Database, commits)})
	commits.Arm(func() { f.MakePrivate(t, "ITEMHIDE") })
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+f.visible, nil, apitest.AccessFull)
	if !commits.Fired() {
		t.Fatal("no project turned private while the issue was read")
	}
	apitest.RequireTaken(t, "read the issue while a project turns private", response, http.StatusOK)
	answer := apitest.DecodeBody[struct {
		PullRequest *core.IssuePullRequest `json:"pull_request"`
		Blocks      []string               `json:"blocks"`
	}](t, response)
	if answer.PullRequest == nil {
		t.Fatalf("the read names no pull request, want #7101 or #7105: %s", response.Body)
	}
	if (answer.PullRequest.Number == 7105) != slices.Contains(answer.Blocks, f.hidden) {
		t.Errorf("one read names #%d and the blocked issues %v, which mixes the access before the project turned private with the access after",
			answer.PullRequest.Number, answer.Blocks)
	}
}

func TestItemClaimRequestConsumersProtectTheirRealAnswersBeforeAndAfterFill(t *testing.T) {
	f := newItemConsumerFixture(t)
	f.recordGroup(t, f.at.Add(time.Minute), 7101)
	bothGroups := append(slices.Clone(itemConsumerNumbers), 7101)
	t.Run("no private projects", func(t *testing.T) {
		f.checkIssueReaders(t, apitest.AccessFull, itemConsumerNumbers, itemConsumerNumbers)
		f.checkMergeBot(t, apitest.AccessFull, bothGroups)
	})
	f.makePrivateDuringARead(t)
	for _, phase := range []string{"before fill", "after fill"} {
		if phase == "after fill" {
			if err := f.Database.FillKeys(t.Context(), slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
				t.Fatal(err)
			}
			if done, err := f.Database.KeyFillsDone(t.Context()); err != nil || !done {
				t.Fatalf("completed key fill = %t, %v", done, err)
			}
		} else {
			apitest.SeedExec(t, f.Database, "retain legacy unfilled item targets", `alter table pull_request_heads disable trigger user;
				update pull_request_heads set target_project_keys=null,target_owner_required=null,target_parties=null where repo='acme/widgets';
				alter table pull_request_heads enable trigger user`)
		}
		// Full members alone read a head whose keys are not filled.
		limited := []int{7101}
		if phase == "before fill" {
			limited = nil
		}
		t.Run(phase, func(t *testing.T) {
			for _, reader := range []struct {
				login                       string
				credited, admitted, grouped []int
			}{
				// The group of all five lists hidden pull requests, so it is hidden whole; the group of #7101 is not.
				{apitest.AccessFull, []int{7101}, []int{7101}, []int{7101}},
				{apitest.AccessRestricted, limited, []int{7101}, nil},
				{apitest.AccessOwner, itemConsumerNumbers, itemConsumerNumbers, bothGroups},
			} {
				t.Run(reader.login, func(t *testing.T) {
					f.checkIssueReaders(t, reader.login, reader.credited, reader.admitted)
					f.checkMergeBot(t, reader.login, reader.grouped)
				})
			}
		})
	}
}

func TestDeliveryLiveReadersOmitAdditionalHiddenPullRequestClaims(t *testing.T) {
	f := newItemConsumerFixture(t)
	f.MakePrivate(t, "ITEMHIDE")
	settings := apitest.PipelineSettings()
	if _, err := delivery.PutSettings(t.Context(), f.Database.Pool, settings, model.BrowserActor(apitest.AccessOwner)); err != nil {
		t.Fatal(err)
	}
	for _, number := range itemConsumerNumbers {
		merged := f.at.Add(-2 * time.Hour)
		f.deliver(t, delivery.DeliveryPullRequest{Number: number, Title: fmt.Sprintf("Delivery %d", number),
			CreatedAt: new(merged.Add(-time.Hour)), MergedAt: &merged, FirstCommitAt: new(merged.Add(-time.Hour))})
		started := f.at.Add(-time.Hour)
		apitest.SeedPipelineRun(t, f.Database.Pool, delivery.DeliveryRun{RunID: int64(number), PRNumber: new(number),
			Kind: delivery.DeliveryRunKindPRChecks, StartedAt: started, CreatedAt: &started,
			CompletedAt: new(started.Add(time.Minute)), Conclusion: new(delivery.DeliveryRunConclusionFailure), Event: new("pull_request")},
			[]apitest.PipelineFixtureJob{{Name: *settings.PRChecksRollupJobName, Conclusion: "failure", Start: started, End: started.Add(time.Minute)}})
	}
	for _, reader := range []struct {
		login string
		want  int
	}{{apitest.AccessFull, 1}, {apitest.AccessRestricted, 1}, {apitest.AccessOwner, 5}} {
		t.Run(reader.login, func(t *testing.T) {
			for _, view := range []core.DeliveryLiveView{testserver.TimelineRange(f.at.Add(-24*time.Hour), f.at.Add(time.Hour), ""), testserver.MeasuresRange(f.at.Add(-24*time.Hour), f.at.Add(time.Hour), ""), testserver.LivePipelineView(&f.at)} {
				if reader.login == apitest.AccessRestricted {
					assertRelationshipDeliveryViewRefusal(t, f.Handler, view, reader.login)
					continue
				}
				raw := readRelationshipDeliveryView(t, f.Handler, view, reader.login)
				if view.Kind == core.DeliveryLivePipelineForTest {
					var answer core.DeliveryPipelineResponseForTest
					if err := json.Unmarshal(raw, &answer); err != nil {
						t.Fatal(err)
					}
					if answer.PRChecks.Run.Total.N != reader.want {
						t.Errorf("live pipeline as %s has %d checks; want %d: %s", reader.login, answer.PRChecks.Run.Total.N, reader.want, raw)
					}
				} else if reader.want == 1 {
					for _, number := range []int{7102, 7103, 7104, 7105} {
						if strings.Contains(string(raw), fmt.Sprint(number)) {
							t.Errorf("live %s as %s disclosed hidden PR %d: %s", view.Kind, reader.login, number, raw)
						}
					}
					if view.Kind == core.DeliveryLiveTimelineForTest && !strings.Contains(string(raw), "7101") {
						t.Errorf("live timeline lost the own-source positive: %s", raw)
					}
				}
			}
		})
	}
}
