//go:build testhooks

package access_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	listedWritesOwner = "bob"
	listedBySession   = "a session's token"
	listedByDaemon    = "the project's Legion daemon"
	listedByOwnCaller = "the drive's own caller"
)

var listedCallers = map[string]func(*compatibilityWorld, *testing.T, []string, string) testserver.TourCaller{
	listedBySession: func(world *compatibilityWorld, t *testing.T, projects []string, session string) testserver.TourCaller {
		t.Helper()
		caller := testserver.NewBrokerCaller(t)
		answer := apitest.LiveNamedToken(caller.Jkt)
		answer.Projects, answer.Session = projects, session
		token := "a-listed-writer-" + uuid.NewString()
		world.tour.BrokerSays(token, answer)
		return testserver.TourCaller{Token: token, Broker: caller}
	},
	listedByDaemon: func(world *compatibilityWorld, t *testing.T, projects []string, _ string) testserver.TourCaller {
		t.Helper()
		caller := testserver.NewBrokerCaller(t)
		token := "a-listed-daemon-" + uuid.NewString()
		world.tour.BrokerSays(token, testserver.LiveDaemonTokenOf(caller.Jkt, projects[0]))
		return testserver.TourCaller{Token: token, Broker: caller}
	},
	"a token of the person's sessions": func(world *compatibilityWorld, t *testing.T, projects []string, _ string) testserver.TourCaller {
		t.Helper()
		return testserver.TourBearer(world.mintListedToken(t, apitest.BrokerTestPerson, projects))
	},
}

func listedFirstPlanDrives(tour *testserver.RouteTour) []compatibilityDrive {
	var drives []compatibilityDrive
	for _, route := range api.ServerRoutesForTest(tour.Served) {
		if route.Method != http.MethodPut || !strings.HasSuffix(route.Pattern, "/issues/{key}/plans/{id}") {
			continue
		}
		drives = append(drives, compatibilityDrive{route: route, name: route.Method + " " + route.Pattern + ": a first plan of tasks", status: http.StatusOK,
			setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				return testserver.TourRequest{Path: map[string]string{"key": issue.Key, "id": uuid.NewString()}, As: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As,
					Body: map[string]any{"source": "default", "generation": 1, "tasks": []map[string]any{{"id": "work", "role": "implementer"}}}}
			}})
	}
	return drives
}

const (
	listedWriteParts  = 18
	listedWritePrefix = "TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart"
)

var listedWritesTaken = map[string][]string{
	listedBySession: {
		"PATCH /api/v1/issues/{key}", "PATCH /api/v2/issues/{key}",
		"POST /api/v1/issues/{key}/asks", "POST /api/v2/issues/{key}/asks",
		"POST /api/v1/issues/{key}/claim", "PUT /api/v2/issues/{key}/claim",
		"POST /api/v1/issues/{key}/messages", "POST /api/v2/issues/{key}/messages",
		"POST /api/v1/issues/{key}/results", "POST /api/v2/issues/{key}/results",
		"POST /api/v1/issues/{key}/results/dry-run", "POST /api/v2/issues/{key}/results/dry-run",
		"POST /api/v1/issues/{key}/status-change", "PUT /api/v2/issues/{key}/state",
		"POST /api/v1/issues/{key}/status-writes", "POST /api/v2/issues/{key}/status-writes",
	},
	listedByDaemon: {
		"PATCH /api/v2/issues/{key}", "PUT /api/v2/issues/{key}/claim", "POST /api/v2/issues/{key}/close",
		"POST /api/v2/issues/{key}/results", "POST /api/v2/issues/{key}/status-writes",
		"PUT /api/v2/issues/{key}/role-holder-set", "PUT /api/v2/issues/{key}/role-holder-set: the set it holds, in another order",
		"PUT /api/v2/issues/{key}/role-holder-session-set", "PUT /api/v2/issues/{key}/role-holder-session-set: the set it holds, in another order",
	},
	listedByOwnCaller: {
		"POST /api/v2/issues/{key}/tasks/{task}/take",
		"PUT /api/v1/issues/{key}/plans/{id}: a first plan of tasks", "PUT /api/v2/issues/{key}/plans/{id}: a first plan of tasks",
		"PUT /api/v2/issues/{key}/runs/{run}/reports",
	},
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart1(t *testing.T) {
	requireListedWrites(t, 0)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart2(t *testing.T) {
	requireListedWrites(t, 1)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart3(t *testing.T) {
	requireListedWrites(t, 2)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart4(t *testing.T) {
	requireListedWrites(t, 3)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart5(t *testing.T) {
	requireListedWrites(t, 4)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart6(t *testing.T) {
	requireListedWrites(t, 5)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart7(t *testing.T) {
	requireListedWrites(t, 6)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart8(t *testing.T) {
	requireListedWrites(t, 7)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart9(t *testing.T) {
	requireListedWrites(t, 8)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart10(t *testing.T) {
	requireListedWrites(t, 9)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart11(t *testing.T) {
	requireListedWrites(t, 10)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart12(t *testing.T) {
	requireListedWrites(t, 11)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart13(t *testing.T) {
	requireListedWrites(t, 12)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart14(t *testing.T) {
	requireListedWrites(t, 13)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart15(t *testing.T) {
	requireListedWrites(t, 14)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart16(t *testing.T) {
	requireListedWrites(t, 15)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart17(t *testing.T) {
	requireListedWrites(t, 16)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart18(t *testing.T) {
	requireListedWrites(t, 17)
}

func requireListedWrites(t *testing.T, part int) {
	t.Helper()
	if want := listedWritePrefix + strconv.Itoa(part+1); t.Name() != want {
		t.Fatalf("%s runs the drives of %s", t.Name(), want)
	}
	t.Parallel()
	worlds := []*compatibilityWorld{newCompatibilityWorld(t, false), newCompatibilityWorld(t, true)}
	answered := map[string]map[string]*httptest.ResponseRecorder{}
	for at, drive := range listedDrives(t, worlds[0].tour) {
		if (at+1)%listedWriteParts != part {
			continue
		}
		for _, kind := range slices.Sorted(maps.Keys(listedCallers)) {
			t.Run(drive.name+" by "+kind, func(t *testing.T) {
				answers, own := sendListedWrite(t, worlds, drive, kind)
				if own && kind != listedBySession {
					return
				}
				caller := kind
				if own {
					caller = listedByOwnCaller
				}
				if answered[drive.name] == nil {
					answered[drive.name] = map[string]*httptest.ResponseRecorder{}
				}
				answered[drive.name][caller] = answers[0][0]
				for attempt, what := range []string{"first", "repeated", "repeated after its key expired"} {
					t.Run(what, func(t *testing.T) {
						requireCompatibleAnswer(t, drive.route, answers[0][attempt], answers[1][attempt])
					})
				}
			})
		}
	}
	taken := map[string]int{}
	var refused []string
	for name, callers := range answered {
		for caller, answer := range callers {
			if answer.Code < http.StatusBadRequest {
				taken[caller]++
				continue
			}
			refused = append(refused, fmt.Sprintf("%d %s by %s: %.200s", answer.Code, name, caller, strings.TrimSpace(answer.Body.String())))
		}
		for caller, names := range listedWritesTaken {
			if !slices.Contains(names, name) {
				continue
			}
			if answer := callers[caller]; answer == nil {
				t.Errorf("%s was not sent by %s, so its comparison shows nothing", name, caller)
			} else if answer.Code >= http.StatusBadRequest {
				t.Errorf("%s by %s is refused on both pools, so its comparison shows nothing: %d %s", name, caller, answer.Code, answer.Body)
			}
		}
	}
	slices.Sort(refused)
	t.Logf("writes taken with a project private to %s that a credential of %s lists: %v; %d refused:\n%s",
		listedWritesOwner, apitest.BrokerTestPerson, taken, len(refused), strings.Join(refused, "\n"))
	if len(answered) == 0 {
		t.Error("no write was sent, so the comparison shows nothing")
	}
}

func listedDrives(t *testing.T, tour *testserver.RouteTour) []compatibilityDrive {
	t.Helper()
	families := compatibilityDrives(t)
	families["issues"] = append(families["issues"], listedFirstPlanDrives(tour)...)
	order := []string{"issues", "artifacts", "asks", "comments", "messages", "projects", "agents", "me", "other"}
	if known := slices.Sorted(maps.Keys(families)); !slices.Equal(known, slices.Sorted(slices.Values(order))) {
		t.Fatalf("the write families are %v, and the listed writes send %v", known, order)
	}
	var drives []compatibilityDrive
	named := map[string]int{}
	for _, family := range order {
		for _, drive := range families[family] {
			drives, named[drive.name] = append(drives, drive), named[drive.name]+1
		}
	}
	for caller, names := range listedWritesTaken {
		for _, name := range names {
			if named[name] != 1 {
				t.Errorf("%d writes are named %q, want one that %s must take", named[name], name, caller)
			}
		}
	}
	return drives
}

func (world *compatibilityWorld) awaitQuiet(t *testing.T) {
	t.Helper()
	world.server.AwaitWork(t)
	apitest.AwaitNoSettlementPending(t, world.tour.Database)
}

func writingSession(t *testing.T, sent testserver.TourRequest) string {
	t.Helper()
	var actor model.Actor
	if upload, ok := sent.Body.(apitest.TourUpload); ok {
		if err := json.Unmarshal([]byte(upload.Fields["actor"]), &actor); err != nil {
			t.Fatalf("read the upload's session: %v", err)
		}
	} else if named, ok := compatibilityBody(t, sent.Body)["actor"].(map[string]any); ok && named["kind"] == "session" {
		actor.ID, _ = named["id"].(string)
	}
	return cmp.Or(actor.ID, sent.Path["session_id"], apitest.BrokerTestSession)
}

func sendListedWrite(t *testing.T, worlds []*compatibilityWorld, drive compatibilityDrive, kind string) (answers [2][3]*httptest.ResponseRecorder, own bool) {
	t.Helper()
	for index, world := range worlds {
		before := world.projects(t, false)
		sent := drive.setup(t, world.tour)
		targets := slices.DeleteFunc(world.projects(t, false), func(project string) bool { return slices.Contains(before, project) })
		if len(targets) == 0 || len(targets) > api.MaxTokenProjectsForTest {
			targets = []string{compatibilityAdmitted}
		}
		if own = sent.As.Broker != nil; !own {
			original, acts := sent.As, world.callers["shared-agent"]
			if kind == listedByDaemon {
				acts = listedCallers[kind](world, t, targets, "")
			}
			sent = compatibilitySessionRequest(t, world.tour, drive.route, sent, acts)
			world.prepareSessionDrive(t, drive, &sent, original, "as-the-drive")
			if kind == listedByDaemon {
				sent.As = acts
			} else {
				sent.As = listedCallers[kind](world, t, targets, writingSession(t, sent))
			}
		}
		world.awaitQuiet(t)
		for _, project := range targets {
			apitest.MakeProjectPrivateTo(t, world.tour.Database, api.ServerDepsForTest(world.tour.Served).Events, project, listedWritesOwner)
		}
		key := uuid.NewString()
		for attempt := range answers[index] {
			if attempt == 2 {
				apitest.SeedExec(t, world.tour.Database, "let the request's key expire", `delete from request_keys`)
			}
			answers[index][attempt] = world.server.Serve(t, world.tour.Request(t, drive.route, sent, key))
			world.awaitQuiet(t)
		}
		for _, project := range targets {
			apitest.GiveProjectBackToTheReader(t, world.tour.Database, api.ServerDepsForTest(world.tour.Served).Events, project)
		}
	}
	return answers, own
}
