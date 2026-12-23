package githubfake_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
	"github.com/sjawhar/envoy/mergegroupcancel"
)

// issuerJWT is an App's JSON Web Token naming iss as its issuer, which the fake reads and does not
// verify.
func issuerJWT(iss string) string {
	enc := base64.RawURLEncoding
	claims, _ := json.Marshal(map[string]any{"iss": iss, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix()})
	return enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + enc.EncodeToString(claims) + "." + enc.EncodeToString([]byte("signature"))
}

// TestTheFakeCountsTheCancelAppApartAndListsTheGroupsRunItCancels: the fake counts each request by
// the App it is made as, the merge-group cancel's App apart from the server's, its installation
// tokens included; and a listing of a removed group's head on its branch answers that group's
// unfinished run, on which the cancel's own decision (mergegroupcancel.DecideRemoval) over the
// fake's reads of the branch, the base and the compare cancels it, and the force-cancel the fake
// answers is counted under the cancel App.
func TestTheFakeCountsTheCancelAppApartAndListsTheGroupsRunItCancels(t *testing.T) {
	t.Parallel()
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone})
	const serverApp, cancelApp = "Iv1.server0000000000", "Iv1.cancel0000000000"
	mint := func(app string) string {
		response, body := call(t, http.MethodPost, base+"/app/installations/101/access_tokens", issuerJWT(app), map[string]any{}, nil)
		if response.StatusCode != http.StatusCreated {
			t.Fatalf("minting a token as %s answered %d %s", app, response.StatusCode, body)
		}
		var minted struct{ Token string }
		_ = json.Unmarshal(body, &minted)
		return minted.Token
	}
	serverToken, cancelToken := mint(serverApp), mint(cancelApp)
	call(t, http.MethodGet, base+"/repos/acme/widgets/pulls/1", serverToken, nil, nil)

	head, branch := "4f4f735db2e2ecbbf3c778ab5d0c0c463f45ffb2", "gh-readonly-queue/main/pr-7-1111111111111111111111111111111111111111"
	list := func(query url.Values) []mergegroupcancel.Run {
		response, body := call(t, http.MethodGet, base+"/repos/acme/widgets/actions/workflows/ci.yaml/runs?"+query.Encode(), cancelToken, nil, nil)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("listing runs answered %d %s", response.StatusCode, body)
		}
		var page struct {
			Runs []struct {
				ID         int64     `json:"id"`
				HeadBranch string    `json:"head_branch"`
				HeadSHA    string    `json:"head_sha"`
				Status     string    `json:"status"`
				Event      string    `json:"event"`
				CreatedAt  time.Time `json:"created_at"`
			} `json:"workflow_runs"`
		}
		_ = json.Unmarshal(body, &page)
		var runs []mergegroupcancel.Run
		for _, r := range page.Runs {
			runs = append(runs, mergegroupcancel.Run{ID: r.ID, HeadBranch: r.HeadBranch, HeadSha: r.HeadSHA, Status: r.Status, Event: r.Event, CreatedAt: r.CreatedAt})
		}
		return runs
	}
	runs := list(url.Values{"event": {"merge_group"}, "branch": {branch}, "head_sha": {head}})
	if len(runs) != 1 || runs[0].HeadSha != head || runs[0].HeadBranch != branch || runs[0].Status != "in_progress" {
		t.Fatalf("the listing of the group's head on its branch answered %+v, want its one unfinished run", runs)
	}
	if other := list(url.Values{"event": {"merge_group"}, "status": {"queued"}}); len(other) != 0 {
		t.Errorf("a listing of no head answered %+v, want none", other)
	}
	ref := func(name string) string {
		_, body := call(t, http.MethodGet, base+"/repos/acme/widgets/git/ref/heads/"+name, cancelToken, nil, nil)
		var answer struct {
			Object struct{ SHA string } `json:"object"`
		}
		_ = json.Unmarshal(body, &answer)
		return answer.Object.SHA
	}
	read := mergegroupcancel.Read{BranchTip: ref(branch), BaseTip: ref("main")}
	var merged []string
	_, body := call(t, http.MethodGet, base+"/repos/acme/widgets/compare/"+head+"...main", cancelToken, nil, nil)
	var compared struct{ Status string }
	_ = json.Unmarshal(body, &compared)
	if compared.Status == "identical" || compared.Status == "ahead" {
		merged = append(merged, head)
	}
	decision := mergegroupcancel.DecideRemoval(mergegroupcancel.Removed{Ref: branch, HeadSha: head, Reason: "dequeued"}, runs, [2]mergegroupcancel.Read{read, read}, merged)
	if len(decision.Cancels) != 1 {
		t.Fatalf("the cancel's decision over the fake's answers cancels %d runs (kept %+v), want the group's run", len(decision.Cancels), decision.Kept)
	}
	if response, body := call(t, http.MethodPost, base+"/repos/acme/widgets/actions/runs/"+strconv.FormatInt(decision.Cancels[0].Run.ID, 10)+"/force-cancel", cancelToken, nil, nil); response.StatusCode != http.StatusAccepted {
		t.Fatalf("the force-cancel answered %d %s", response.StatusCode, body)
	}

	response, body := call(t, http.MethodGet, base+githubfake.CountsPath, "", nil, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("counts answered %d", response.StatusCode)
	}
	var counts githubfake.Counts
	_ = json.Unmarshal(body, &counts)
	if counts.Apps[serverApp] != 2 || counts.Apps[cancelApp] != 7 {
		t.Errorf("the fake counts %v by App, want the server's App's mint and read (2) apart from the cancel App's mint, 2 listings, 2 refs, the compare and the force-cancel (7)", counts.Apps)
	}
	if counts.Requests["POST /repos/{owner}/{repo}/actions/runs/{run}/force-cancel"]["installation"] != 1 {
		t.Errorf("the fake did not count the force-cancel under an installation token: %v", counts.Requests)
	}
}
