package daemon

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testnats"
)

func TestControllerLaunchUsesProjectDefaultRepository(t *testing.T) {
	const projectRepo = "acme/controller-guidance"
	const roleFile = ".legion/roles/controller.md"
	const projectText = "Keep the project handover in the blue register."
	const issueText = "Keep the issue handover in the yellow register."

	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	paths, err := composer.ControllerPromptPaths(true)
	if err != nil || len(paths) != 1 {
		t.Fatalf("read built-in headless controller prompt: %v, %v", paths, err)
	}
	body, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	builtIn := strings.TrimRight(string(body), "\n")
	t.Run("ordering-control", func(t *testing.T) {
		first, rest, ok := strings.Cut(builtIn, "\n\n")
		if !ok || rest == "" {
			t.Fatal("the built-in prompt has no paragraph boundary for the ordering control")
		}
		early := first + "\n\n" + runtime.RepositoryRolePreamble + "\n\n" + projectText + "\n\n" + rest
		if controllerRepositoryPromptMatches(early, builtIn, projectText, issueText) {
			t.Fatal("accepted repository guidance before the built-in role was complete")
		}
	})

	for _, plantWrongSource := range []bool{true, false} {
		name := "project-default"
		if plantWrongSource {
			name = "wrong-source-control"
		}
		t.Run(name, func(t *testing.T) {
			_, nats := testnats.StartInProcess(t)
			proof := newLiveProofOn(t, nats)
			fixture := newTasksPodRig(t, &proof, false)
			project := githubtest.GitRepository(t, "acme", "controller-guidance", "trunk")
			project.Identify(77)
			fixture.repo.Identify(attestationRepositoryID)
			projectHead := project.Commit(t, "trunk", map[string]string{roleFile: projectText + "\n"}, "Set board guidance")
			issueHead := fixture.repo.Commit(t, "main", map[string]string{roleFile: issueText + "\n"}, "Set different issue guidance")
			if projectHead == issueHead {
				t.Fatal("the conflicting role files need distinct Git commits")
			}
			projectApp, issueApp := newRigGitHubCore(t, projectHead), newRigGitHubCore(t, issueHead)
			projectRoutes, issueRoutes := http.NewServeMux(), http.NewServeMux()
			projectPath, issuePath := "/repos/"+projectRepo, "/repos/"+liveRepo
			projectApp.registerRoutes(projectRoutes, projectPath)
			issueApp.registerRoutes(issueRoutes, issuePath)
			var projectReads, issueReads atomic.Int64
			serveRole := func(w http.ResponseWriter, req *http.Request, repo *githubtest.GitRepo, head string) {
				if ref := req.URL.Query().Get("ref"); ref != head {
					t.Errorf("role file was requested at %q, want exact Git commit %s", ref, head)
					http.NotFound(w, req)
					return
				}
				if plantWrongSource && repo == project {
					repo, head = fixture.repo, issueHead
				}
				body, err := fixture.git.Try(repo.Dir(), "git", "show", "--no-ext-diff", head+":"+roleFile)
				if err != nil {
					t.Errorf("read real Git role file: %v", err)
					http.NotFound(w, req)
					return
				}
				_, _ = fmt.Fprint(w, body)
			}
			github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case projectPath + "/contents/" + roleFile:
					projectReads.Add(1)
					serveRole(w, req, project, projectHead)
					return
				case issuePath + "/contents/" + roleFile:
					issueReads.Add(1)
					serveRole(w, req, fixture.repo, issueHead)
					return
				}
				if project.Handler(w, req) || fixture.repo.Handler(w, req) {
					return
				}
				if strings.HasPrefix(req.URL.Path, projectPath+"/") {
					projectRoutes.ServeHTTP(w, req)
					return
				}
				issueRoutes.ServeHTTP(w, req)
			}})
			board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: nats, github: github})
			rig := seededOwnerStepsRig(t, proof, board, 0, config.Project{}, nil)
			rig.person(http.MethodPatch, "/api/v2/projects/"+rig.cfg.Project,
				map[string]string{"default_repository": projectRepo}, http.StatusOK, nil)
			var issue struct {
				Key string `json:"key"`
			}
			rig.person(http.MethodPost, "/api/v1/issues", map[string]any{
				"project": rig.cfg.Project, "title": "Issue with a separate repository", "repo": liveRepo, "force": true,
			}, http.StatusCreated, &issue)
			if issue.Key == "" {
				t.Fatal("Dispatch did not create the contrasting issue")
			}
			var resolved struct {
				Key  string `json:"key"`
				Repo string `json:"resolved_repo"`
			}
			rig.person(http.MethodGet, "/api/v2/issues/"+issue.Key, nil, http.StatusOK, &resolved)
			if resolved.Key != issue.Key || resolved.Repo != liveRepo {
				t.Fatalf("Dispatch read back issue %q in %q, want %s in %s", resolved.Key, resolved.Repo, issue.Key, liveRepo)
			}
			rig.cfg.ControllerLaunch, rig.cfg.DispatchTokenBroker, rig.cfg.DispatchTokenFile = config.ControllerLaunchDaemon, true, ""
			launcher, built := fake.NewRuntime(), &built{}
			launchOpts := fakeRuntime(launcher, built)
			launchOpts.githubAPI, launchOpts.workflowTokens = github, &workflowTokenRecorder{}
			startDaemon(t, rig.cfg, launchOpts)
			launch := controllerLaunched(t, launcher, claim.ControllerToken(rig.project))
			prompt, _, err := runtime.ComposeLaunchPrompt(&launch)
			if err != nil {
				t.Fatal(err)
			}
			correct := controllerRepositoryPromptMatches(prompt, builtIn, projectText, issueText)
			if correct == plantWrongSource || projectReads.Load() != 1 || issueReads.Load() != 0 ||
				plantWrongSource && !controllerRepositoryPromptMatches(prompt, builtIn, issueText, projectText) {
				t.Fatalf("controller prompt verdict=%v with wrong source=%v, project file reads=%d, issue file reads=%d; prompt:\n%s",
					correct, plantWrongSource, projectReads.Load(), issueReads.Load(), prompt)
			}
			t.Logf("controller launch %s generation %d, issue %s in %s@%s, project default %s@%s, source assertion=%v",
				launch.Claim, launch.Generation, issue.Key, resolved.Repo, issueHead, projectRepo, projectHead, correct)
		})
	}
}

func controllerRepositoryPromptMatches(prompt, builtIn, selected, excluded string) bool {
	prefix := builtIn + "\n\n" + runtime.RepositoryRolePreamble + "\n\n" + selected
	rest, ok := strings.CutPrefix(prompt, prefix)
	return ok && (rest == "" || strings.HasPrefix(rest, "\n\n")) &&
		strings.Count(prompt, selected) == 1 && !strings.Contains(prompt, excluded)
}
