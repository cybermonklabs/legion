package mergebot_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type modeWritePaths struct {
	mu       sync.Mutex
	requests []string
	tokens   int
}

func (w *modeWritePaths) Stage(_ context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if req.Push {
		w.requests = append(w.requests, "push "+req.Ref)
	}
	return conflicts.StageAnswer{SHA: req.ExpectSHA, Tree: strings.Repeat("b", 40), Commits: []string{req.ExpectSHA}, Pushed: req.Push}, nil
}
func (w *modeWritePaths) DeleteStagingRefs(_ context.Context, req conflicts.DeleteRefsRequest) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, ref := range req.Refs {
		w.requests = append(w.requests, "delete "+ref)
	}
	return nil
}
func (w *modeWritePaths) StagingAccess(context.Context, string, bool) (mergebot.StagingAccess, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.tokens++
	return mergebot.StagingAccess{Token: "test-scoped-token"}, nil
}
func (w *modeWritePaths) PostCheck(context.Context, string, githubapp.CheckRunPost, func(context.Context) error) (int64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.requests = append(w.requests, "check-run post")
	return 1, nil
}
func (w *modeWritePaths) PrepareMerge(ctx context.Context, _ string, _ bool) (context.Context, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.tokens++
	return ctx, nil
}
func (w *modeWritePaths) SquashMerge(context.Context, string, int, string, string, bool) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.requests = append(w.requests, "merge")
	return "", errors.New("the mode test merges nothing")
}
func (w *modeWritePaths) MergeStack(context.Context, string, int, string, string, bool) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.requests = append(w.requests, "merge-async")
	return "", errors.New("the mode test merges nothing")
}
func (w *modeWritePaths) StackMerge(context.Context, string, int, string) (mergebot.StackMerge, error) {
	return mergebot.StackMerge{}, errors.New("the mode test merges nothing")
}
func (w *modeWritePaths) StackOf(context.Context, string, int) (mergebot.GitHubStack, error) {
	return mergebot.GitHubStack{}, errors.New("the mode test merges nothing")
}
func (w *modeWritePaths) CreateStack(context.Context, string, []int, bool) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.requests = append(w.requests, "stack create")
	return 0, errors.New("the mode test merges nothing")
}
func (w *modeWritePaths) AddToStack(context.Context, string, int, []int, bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.requests = append(w.requests, "stack add")
	return errors.New("the mode test merges nothing")
}
func (w *modeWritePaths) OweWindowReads(context.Context, string, []int, string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.requests = append(w.requests, "window reads owed")
	return nil
}
func (w *modeWritePaths) snapshot() ([]string, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.requests), w.tokens
}

func seedModeStagings(t *testing.T, pool *store.Pool) {
	t.Helper()
	members, err := json.Marshal([]struct {
		Number int    `json:"number"`
		Head   string `json:"head"`
		Rank   struct {
			Known    bool `json:"known"`
			HasIssue bool `json:"has_issue"`
		} `json:"rank"`
	}{{Number: 1, Head: botHead(1)}})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		id    string
		ended bool
	}{
		{"019404f0-0000-7000-8000-000000000001", false},
		{"019404f0-0000-7000-8000-000000000002", true},
	} {
		_, err = pool.Exec(t.Context(), `insert into merge_bot_stagings
   (repo,id,group_id,base_sha,members,sha,tree,commits,ended_at,verdict)
   values ($1,$2,$2,$3,$4,$5,$6,jsonb_build_array($5::text),case when $7 then now()-interval '7 hours' end,case when $7 then 'passed' end)`,
			botRepo, row.id, botBaseSHA, members, strings.Repeat("a", 40), strings.Repeat("b", 40), row.ended)
		if err != nil {
			t.Fatal(err)
		}
		_, err = pool.Exec(t.Context(), `insert into merge_bot_staging_pushes (repo,staging,n,ref,reason,sent_at)
   values ($1,$2,1,$3,'first',case when $4 then now()-interval '8 hours' end)`, botRepo, row.id, "automation/merge-bot/"+row.id+"/1", row.ended)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		id, state string
		check     int64
	}{
		{"019404f0-0000-7000-8000-000000000003", "post_intended", 0},
		{"019404f0-0000-7000-8000-000000000004", "ci_intended", 1},
	} {
		_, err := pool.Exec(t.Context(), `insert into merge_bot_tree_checks
   (repo,id,kind,head_sha,head_ref,base_sha,verdict,state,check_run,conclusion)
   values ($1,$2::uuid,'merge_group',$2::text,'gh-readonly-queue/main/pr-1-parent',$3,'runs_ci',$4,$5,'success')`,
			botRepo, row.id, botBaseSHA, row.state, row.check)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func controlModeRecorder(t *testing.T, g *recordingGitHub) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, g.base+"/control-tagged-write", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	_, writes := g.requests()
	if !slices.Equal(writes, []string{"POST /control-tagged-write"}) {
		t.Fatalf("recorder did not retain the control-tagged write: %v", writes)
	}
}

func TestMergeBotOffAndPrintSendNoWrite(t *testing.T) {
	for _, mode := range []string{mergebot.ModeOff, mergebot.ModePrint} {
		t.Run(mode, func(t *testing.T) {
			database := storetest.Open(t)
			seedModeStagings(t, database.Pool)
			if _, err := database.Pool.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now() where staging='019404f0-0000-7000-8000-000000000001'`); err != nil {
				t.Fatal(err)
			}
			g, client := newRecordingGitHub(t)
			controlModeRecorder(t, g)
			paths := &modeWritePaths{}
			records := mergebotstore.New(database.Pool)
			reads := mergebotgithub.New(client)
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mode}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: records, Stagings: records,
				GitHub: reads, StagingGitHub: reads, Builder: paths, Tokens: paths, Writes: paths, Now: func() time.Time { return botPassAt }}
			bot.OnPass(t.Context(), botRepo)
			bot.Step(t.Context())
			_, writes := g.requests()
			writes = slices.DeleteFunc(writes, func(write string) bool { return write == "POST /control-tagged-write" })
			worker, tokens := paths.snapshot()
			if len(writes) != 0 || len(worker) != 0 || tokens != 0 {
				t.Fatalf("inactive bot requests: GitHub=%v worker/land/dispatch=%v token mints=%d", writes, worker, tokens)
			}
		})
	}
}

func TestMergeBotStageReadsTheSeededSentPushsRun(t *testing.T) {
	database := storetest.Open(t)
	seedModeStagings(t, database.Pool)
	if _, err := database.Pool.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now() where staging='019404f0-0000-7000-8000-000000000001'`); err != nil {
		t.Fatal(err)
	}
	g, client := newRecordingGitHub(t)
	paths := &modeWritePaths{}
	records := mergebotstore.New(database.Pool)
	reads := mergebotgithub.New(client)
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModeStage}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: records, Stagings: records,
		GitHub: reads, StagingGitHub: reads, Builder: paths, Tokens: paths, Writes: paths, Now: func() time.Time { return botPassAt }}
	bot.OnPass(t.Context(), botRepo)
	bot.Step(t.Context())
	read, writes := g.requests()
	if !slices.Contains(read, "GET /repos/"+botRepo+"/actions/workflows/ci.yaml/runs") {
		t.Fatalf("stage-mode bot did not read the seeded push's run: reads=%v writes=%v", read, writes)
	}
}

func TestMergeBotStageWritesOnlyStagingRefs(t *testing.T) {
	database := storetest.Open(t)
	seedModeStagings(t, database.Pool)
	g, client := newRecordingGitHub(t)
	g.pull(1, time.Time{}, "a/a.go")
	paths := &modeWritePaths{}
	records := mergebotstore.New(database.Pool)
	reads := mergebotgithub.New(client)
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModeStage}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: records, Stagings: records,
		GitHub: reads, StagingGitHub: reads, Builder: paths, Tokens: paths, Writes: paths, Now: func() time.Time { return botPassAt }}
	bot.OnPass(t.Context(), botRepo)
	bot.Step(t.Context())
	requests, _ := paths.snapshot()
	want := []string{"push automation/merge-bot/019404f0-0000-7000-8000-000000000001/1", "delete automation/merge-bot/019404f0-0000-7000-8000-000000000002/1"}
	slices.Sort(requests)
	slices.Sort(want)
	_, writes := g.requests()
	if !slices.Equal(requests, want) || len(writes) != 0 {
		t.Fatalf("stage requests = %v, GitHub = %v; want only %v", requests, writes, want)
	}
}
