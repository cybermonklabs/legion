//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const capabilityConversationAsk = "c0ffee00-0000-4000-8000-0000000000a1"

func TestAStepOnATargetItsCallerDoesNotSeeIsJudgedAsItsCall(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	judged := func(t *testing.T, class apitest.CredentialClass, command string, targets map[string]string, policy map[string]any, want apitest.MatrixWant) {
		t.Helper()
		step := apitest.OneStep(t, command, rig.Ask(t, class, command, targets, policy).Answer)
		call := rig.MakeCall(t, class, command, callArguments(targets, policy), nil)
		if step.Verdict != want.Verdict || step.Reason != want.Reason || step.Code != want.Code {
			t.Errorf("%s of %v by %s: the step is %+v, want %s; its call answered %d %s",
				command, targets, class.Name, step, want, call.Status, call.Body)
		}
		apitest.RequireStepAsCall(t, command+" by "+class.Name, step, call, want)
	}
	t.Run("an ask on a conversation's file, for a caller outside it", func(t *testing.T) {
		for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
			if _, err := twin.Database.Pool.Exec(t.Context(), `
				with file as (
					insert into artifacts (session_id, slug, name, kind, created_by)
					values ($1, 'capability-conversation-file', 'cover.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
					returning id)
				insert into asks (id, artifact_id, author, question)
				select $2::uuid, id, jsonb_build_object('kind', 'session', 'id', $1::text), 'Which photo goes on the cover?' from file`,
				apitest.ConversationSession, capabilityConversationAsk); err != nil {
				t.Fatalf("store an ask on a conversation's file: %v", err)
			}
		}
		judged(t, rig.Class(t, "person-broker"), "dispatch_follow", map[string]string{"ask": capabilityConversationAsk}, nil, wantTargetNotReadable())
	})
	t.Run("a token naming the private project, held by a person who does not read it", func(t *testing.T) {
		var ask string
		if err := rig.Check.Database.Pool.QueryRow(t.Context(), `select id::text from asks where issue_key = $1`, apitest.CapabilityPrivateIssue).Scan(&ask); err != nil {
			t.Fatalf("read the private ask: %v", err)
		}
		caller := testserver.NewBrokerCaller(t)
		const token = "bob's token naming the private project"
		answer := apitest.LiveNamedToken(caller.Jkt)
		answer.Person, answer.Projects = "bob", []string{apitest.PrivateTestProject}
		for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
			twin.Broker.Says(token, answer)
		}
		naming := apitest.CredentialClass{Name: "a token naming the private project for bob", Session: apitest.BrokerTestSession,
			Request: func(t *testing.T, method, path string, body any) *http.Request {
				return caller.Presenting(t, method, path, token, body)
			}}
		judged(t, naming, "dispatch_resolve_ask", map[string]string{"ask": ask}, map[string]any{"kind": "resolved", "reason": "Settled unseen."},
			apitest.WantDenied("PROJECT_SCOPE"))
		judged(t, naming, "dispatch_issue_update", map[string]string{"issue": apitest.CapabilityPrivateIssue}, map[string]any{"title": "Retitled unseen"},
			apitest.WantDenied("PROJECT_SCOPE"))
		judged(t, naming, "dispatch_issue_update", map[string]string{"issue": apitest.CapabilityTitled}, map[string]any{"parent": apitest.CapabilityPrivateIssue},
			apitest.WantDenied("PARENT_INPUT"))
	})
}

const (
	capabilityPairHiddenSession  = "ses_capability_pair_hidden"
	capabilityPairMissingSession = "ses_capability_pair_missing"
	capabilityPairPrivateShot    = "private-shot"
)

type hiddenTargetPair struct {
	of         core.ProjectPathForTest
	hidden     string
	missing    string
	hiddenRow  string
	missingRow string
}

type hiddenTargetFixtures struct {
	byPath             map[core.ProjectPathForTest]hiddenTargetPair
	projectDocumentID  string
	privateResultCheck hiddenTargetPair
	privateScreenshot  hiddenTargetPair
	authorLens         hiddenTargetPair
	privateSpecNode    hiddenTargetPair
}

type judgedBodyTarget struct {
	name      string
	argument  string
	pair      hiddenTargetPair
	valueOf   func(string) any
	base      map[string]any
	refused   map[string]any
	direct    bool
	directKey string
}

type judgedRouteTargetDrive struct {
	tool            string
	pathArgs        map[string]any
	refused         map[string]any
	noRefusedReason string
	pathRefusedOnly bool
	bodyTargets     []judgedBodyTarget
	noTargetReason  string
}

const lensOfItsOwnAuthor = "the author-only lens was written by the person this caller acts for, so the caller reads it and the call takes it: " +
	"only the missing lens is refused"

var pairsWhoseCallsDiffer = map[string]string{
	"person-broker: POST /api/v2/issues/{key}/lenses body/on-author-lens/valid":    lensOfItsOwnAuthor,
	"person-broker: POST /api/v2/issues/{key}/lenses body/triggered_by/valid":      lensOfItsOwnAuthor,
	"project-scoped: POST /api/v2/issues/{key}/lenses body/on-author-lens/valid":   lensOfItsOwnAuthor,
	"project-scoped: POST /api/v2/issues/{key}/lenses body/triggered_by/valid":     lensOfItsOwnAuthor,
	"writing-personal: POST /api/v2/issues/{key}/lenses body/on-author-lens/valid": lensOfItsOwnAuthor,
	"writing-personal: POST /api/v2/issues/{key}/lenses body/triggered_by/valid":   lensOfItsOwnAuthor,
}

func TestEveryJudgedRouteAgreesOnHiddenAndMissingTargets(t *testing.T) {
	fixture := fillCapabilityMatrixAlone(t, "comments", "documents", "messages", "records")
	t.Parallel()
	callers := []string{"browser-outsider", "person-broker", "writing-personal", "shared-agent", "project-scoped"}
	for _, className := range callers {
		t.Run(className, func(t *testing.T) {
			t.Parallel()
			rig, class := newHiddenPairRig(t, fixture, className)
			targets := readHiddenTargetFixtures(t, rig)
			requireHiddenPairFixtures(t, rig, class, targets)
			drives := judgedRouteTargetDrives(targets)

			routes := api.ServerCapabilityRoutesForTest(rig.Check.Served)
			for _, routeName := range slices.Sorted(maps.Keys(core.JudgedRoutesForTest)) {
				drive, declared := drives[routeName]
				if !declared {
					t.Errorf("judgedRoutes declares %s with no hidden-vs-missing target driver", routeName)
					continue
				}
				t.Run(routeName, func(t *testing.T) {
					method, pattern, ok := strings.Cut(routeName, " ")
					if !ok {
						t.Fatalf("malformed judged route key %q", routeName)
					}
					route := requestkit.RouteMountedAtForTest(routes, method, pattern)
					pathKinds := routePathObjectKinds(route)
					if drive.noTargetReason != "" {
						if len(pathKinds) != 0 || route.Scope == core.ScopeProjectInBodyForTest {
							t.Fatalf("%s claims no stored-row target (%s), but path kinds=%v scope=%s",
								routeName, drive.noTargetReason, pathKinds, route.Scope)
						}
						return
					}
					if drive.tool == "" {
						t.Fatalf("%s has no tool declared to drive its targets", routeName)
					}
					if len(pathKinds) == 0 && len(drive.bodyTargets) == 0 {
						t.Fatalf("%s declares neither path targets nor body targets", routeName)
					}
					if len(pathKinds) > 1 {
						t.Fatalf("%s names %d objects in its path, and the test drives the first alone", routeName, len(pathKinds))
					}
					if route.Scope == core.ScopeProjectInBodyForTest && !slices.ContainsFunc(drive.bodyTargets, func(target judgedBodyTarget) bool {
						return target.argument == "project"
					}) {
						t.Fatalf("%s has scopeProjectInBody and no project body target pair", routeName)
					}
					if drive.refused == nil && !drive.pathRefusedOnly && drive.noRefusedReason == "" {
						t.Fatalf("%s declares neither a pre-read refusal policy nor a reason it has none", routeName)
					}
					if len(pathKinds) > 0 {
						pathArg, goingRoute := goingPathArgument(t, api.ServerGoingV2ForTest(rig.Check.Served), drive.tool, route)
						pair, held := targets.byPath[pathKinds[0]]
						if !held {
							t.Fatalf("%s has path target kind %d with no hidden/missing fixture", routeName, pathKinds[0])
						}
						if !drive.pathRefusedOnly {
							checkHiddenMissingPathPair(t, rig, class, route, goingRoute, drive.tool, pathArg, pair, drive.pathArgs, "valid")
						}
						if drive.refused != nil {
							merged := mergeMap(drive.pathArgs, drive.refused)
							checkHiddenMissingPathPair(t, rig, class, route, goingRoute, drive.tool, pathArg, pair, merged, "refused")
						}
					}
					for _, bodyTarget := range drive.bodyTargets {
						t.Run("body/"+bodyTarget.name, func(t *testing.T) {
							checkHiddenMissingBodyPair(t, rig, class, route, drive.tool, bodyTarget, bodyTarget.base, "valid")
							if bodyTarget.refused != nil {
								merged := mergeMap(bodyTarget.base, bodyTarget.refused)
								checkHiddenMissingBodyPair(t, rig, class, route, drive.tool, bodyTarget, merged, "refused")
							}
						})
					}
				})
			}
			for _, routeName := range slices.Sorted(maps.Keys(drives)) {
				if _, judged := core.JudgedRoutesForTest[routeName]; !judged {
					t.Errorf("hidden-vs-missing driver names %s, which is not in judgedRoutes", routeName)
				}
			}
			t.Run("documents by name", func(t *testing.T) { requireHiddenOwnersAnsweredAsMissing(t, rig, class) })
			t.Run("an issue by its GitHub reference", func(t *testing.T) { requireHiddenReferenceAnsweredAsMissing(t, rig, class) })
		})
	}
}

func newHiddenPairRig(t *testing.T, fixture storetest.Filled, className string) (testserver.CapabilityRig, apitest.CredentialClass) {
	t.Helper()
	options := matrixRecordsServers(t, nil)
	options.EnvoyURL = apitest.LiveSessionListener(t).URL
	issuer := apitest.NewServiceTokenIssuer(t)
	options.Oidc = issuer.Verifier(t)
	check, call := testserver.CapabilityTwins(t, fixture, options)
	for _, twin := range []*testserver.BrokerTokenRig{check, call} {
		testserver.SeedMember(t, twin.Database, twin.Deps, apitest.UnlistedPerson, "full", "")
		apitest.SeedExec(t, twin.Database, "mark session pairs filled",
			`insert into session_projects_filled default values on conflict do nothing`)
		apitest.SeedExec(t, twin.Database, "place the hidden session in the private project",
			`insert into session_projects (session_id, project_key) values ($1, $2) on conflict do nothing`,
			capabilityPairHiddenSession, apitest.PrivateTestProject)
		apitest.SeedExec(t, twin.Database, "tie the hidden session to the private project owner",
			`insert into session_owners (session_id, login) values ($1, $2) on conflict do nothing`,
			capabilityPairHiddenSession, apitest.BrokerTestPerson)
		apitest.SeedExec(t, twin.Database, "store a private screenshot artifact",
			`insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			 values ($1, $2, $3, $4, 'image', $5::jsonb) on conflict do nothing`,
			apitest.CapabilityPrivateIssue, apitest.PrivateTestProject, capabilityPairPrivateShot, capabilityPairPrivateShot+".png", apitest.IdPrefixAuthor)
		seedHiddenDocuments(t, twin)
	}
	cut := asof.CutAt(apitest.DatabaseClock(t, check.Database).Add(-time.Hour))
	rig := testserver.CapabilityRig{Check: check, Call: call, Classes: testserver.CredentialClasses(t, issuer, cut, check, call)}
	if className == "browser-outsider" {
		return rig, browserClassOf(t, className, apitest.UnlistedPerson, check, call)
	}
	return rig, rig.Class(t, className)
}

func browserClassOf(t *testing.T, name, login string, check, call *testserver.BrokerTokenRig) apitest.CredentialClass {
	t.Helper()
	checkGen, err := peoplestore.NewPgSessionStore(check.Database.Pool).EnsureSession(t.Context(), login)
	if err != nil {
		t.Fatalf("ensure %s browser session on check twin: %v", login, err)
	}
	callGen, err := peoplestore.NewPgSessionStore(call.Database.Pool).EnsureSession(t.Context(), login)
	if err != nil {
		t.Fatalf("ensure %s browser session on call twin: %v", login, err)
	}
	if checkGen != callGen {
		t.Fatalf("%s session generation differs across twins: check=%d call=%d", login, checkGen, callGen)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, checkGen, apitest.TestSigningKey, true))
	if err != nil {
		t.Fatalf("parse %s session cookie: %v", login, err)
	}
	return apitest.CredentialClass{
		Name: name,
		Request: func(t *testing.T, method, path string, body any) *http.Request {
			request := apitest.BrokerRequest(t, method, path, body, "", "")
			request.AddCookie(cookie)
			if method != http.MethodGet {
				request.Header.Set("Origin", apitest.TestServerURL)
			}
			return request
		},
	}
}

func readHiddenTargetFixtures(t *testing.T, rig testserver.CapabilityRig) hiddenTargetFixtures {
	t.Helper()
	queryOne := func(what, sql string) string {
		t.Helper()
		var id string
		if err := rig.Check.Database.Pool.QueryRow(t.Context(), sql).Scan(&id); err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		return id
	}
	privateArtifact := queryOne("private artifact", matrixPrivateProjectDocument["artifact"])
	privateAsk := queryOne("private ask", matrixPrivateAskID)
	privateResult := queryOne("private check result", matrixPrivateResult)
	projectDocument := queryOne("public project document", matrixProjectDocumentID)
	return hiddenTargetFixtures{
		byPath: map[core.ProjectPathForTest]hiddenTargetPair{
			core.ProjectPathIssueForTest:    {of: core.ProjectPathIssueForTest, hidden: apitest.CapabilityPrivateIssue, missing: apitest.MissingIssue},
			core.ProjectPathProjectForTest:  {of: core.ProjectPathProjectForTest, hidden: apitest.PrivateTestProject, missing: apitest.MissingProject},
			core.ProjectPathArtifactForTest: {of: core.ProjectPathArtifactForTest, hidden: privateArtifact, missing: capabilityMissingID},
			core.ProjectPathAskForTest:      {of: core.ProjectPathAskForTest, hidden: privateAsk, missing: capabilityMissingID},
			core.ProjectPathCommentForTest:  {of: core.ProjectPathCommentForTest, hidden: apitest.CapabilityPrivateComment, missing: capabilityMissingID},
			core.ProjectPathMessageForTest:  {of: core.ProjectPathMessageForTest, hidden: matrixMessageID(matrixPrivateMessage), missing: capabilityMissingID},
			core.ProjectPathResultForTest:   {of: core.ProjectPathResultForTest, hidden: privateResult, missing: capabilityMissingID},
			core.ProjectPathSessionForTest:  {of: core.ProjectPathSessionForTest, hidden: capabilityPairHiddenSession, missing: capabilityPairMissingSession},
		},
		projectDocumentID: projectDocument,
		privateResultCheck: hiddenTargetPair{
			of:         core.ProjectPathIssueForTest,
			hidden:     matrixPrivateCarry,
			missing:    "dispatch://MXNONE-1/artifact/verification-md#b-k1@v1",
			hiddenRow:  matrixRecordsPrivate + "-1",
			missingRow: "MXNONE-1",
		},
		privateScreenshot: hiddenTargetPair{
			of:         core.ProjectPathIssueForTest,
			hidden:     "dispatch://" + apitest.CapabilityPrivateIssue + "/artifact/" + capabilityPairPrivateShot,
			missing:    "dispatch://" + apitest.MissingIssue + "/artifact/" + capabilityPairPrivateShot,
			hiddenRow:  apitest.CapabilityPrivateIssue,
			missingRow: apitest.MissingIssue,
		},
		authorLens: hiddenTargetPair{
			hidden:  graphkit.LensAddressForTest(matrixAuthorLens),
			missing: graphkit.LensAddressForTest(matrixMissingLens),
		},
		privateSpecNode: hiddenTargetPair{
			of:         core.ProjectPathIssueForTest,
			hidden:     "dispatch://" + apitest.CapabilityPrivateIssue + "/spec",
			missing:    "dispatch://" + apitest.MissingIssue + "/spec",
			hiddenRow:  apitest.CapabilityPrivateIssue,
			missingRow: apitest.MissingIssue,
		},
	}
}

func requireHiddenPairFixtures(t *testing.T, rig testserver.CapabilityRig, class apitest.CredentialClass, targets hiddenTargetFixtures) {
	t.Helper()
	rig.RequireRowsHeld(t, "the hidden targets", targets.projectDocumentID, targets.privateResultCheck.hiddenRow, targets.privateScreenshot.hiddenRow,
		targets.privateSpecNode.hiddenRow, matrixAuthorLens)
	owner := rig.Class(t, "browser")
	testserver.WithCallerTx(t, rig.Check, class, func(ctx context.Context, tx pgx.Tx, caller core.RuleCallerForTest) {
		for _, kind := range []core.ProjectPathForTest{
			core.ProjectPathIssueForTest, core.ProjectPathProjectForTest, core.ProjectPathArtifactForTest, core.ProjectPathAskForTest,
			core.ProjectPathCommentForTest, core.ProjectPathMessageForTest, core.ProjectPathResultForTest, core.ProjectPathSessionForTest,
		} {
			pair := targets.byPath[kind]
			key := core.SightRowValueOfForTest(core.SightRowsForTest[kind])
			found, sees, err := core.ReadSightRowForTest(ctx, tx, kind, core.StepPathForTest{key: pair.hidden}, core.RuleCallerViewerForTest(&caller))
			if err != nil {
				t.Fatalf("read hidden target kind %d (%s) as %s: %v", kind, pair.hidden, class.Name, err)
			}
			if !found || sees {
				t.Fatalf("hidden target kind %d (%s) for %s: found=%t sees=%t, want found=true sees=false",
					kind, pair.hidden, class.Name, found, sees)
			}
			missingFound, missingSees, err := core.ReadSightRowForTest(ctx, tx, kind, core.StepPathForTest{key: pair.missing}, core.RuleCallerViewerForTest(&caller))
			if err != nil {
				t.Fatalf("read missing target kind %d (%s) as %s: %v", kind, pair.missing, class.Name, err)
			}
			if kind == core.ProjectPathSessionForTest {
				if missingSees {
					t.Fatalf("missing session target (%s) for %s: sees=true, want false", pair.missing, class.Name)
				}
			} else if missingFound || missingSees {
				t.Fatalf("missing target kind %d (%s) for %s: found=%t sees=%t, want false",
					kind, pair.missing, class.Name, missingFound, missingSees)
			}
		}
	})
	testserver.WithCallerTx(t, rig.Check, owner, func(ctx context.Context, tx pgx.Tx, caller core.RuleCallerForTest) {
		for _, kind := range []core.ProjectPathForTest{
			core.ProjectPathIssueForTest, core.ProjectPathProjectForTest, core.ProjectPathArtifactForTest, core.ProjectPathAskForTest,
			core.ProjectPathCommentForTest, core.ProjectPathMessageForTest, core.ProjectPathResultForTest, core.ProjectPathSessionForTest,
		} {
			pair := targets.byPath[kind]
			key := core.SightRowValueOfForTest(core.SightRowsForTest[kind])
			found, sees, err := core.ReadSightRowForTest(ctx, tx, kind, core.StepPathForTest{key: pair.hidden}, core.RuleCallerViewerForTest(&caller))
			if err != nil || !found || !sees {
				t.Fatalf("owner sight check for hidden target kind %d (%s): found=%t sees=%t err=%v, want found=true sees=true",
					kind, pair.hidden, found, sees, err)
			}
		}
	})
}

func routePathObjectKinds(route *core.ApiRouteForTest) []core.ProjectPathForTest {
	segments := strings.Split(route.Pattern, "/")
	var kinds []core.ProjectPathForTest
	for index := 1; index < len(segments); index++ {
		of := requestkit.PathObjectOfForTest(segments[index-1], segments[index])
		if of == core.ProjectPathNoneForTest {
			continue
		}
		if of == core.ProjectPathSessionForTest && route.ProjectOf != core.ProjectPathSessionForTest && !strings.HasPrefix(route.Pattern, "/api/v2/agents/{session_id}/") {
			continue
		}
		kinds = append(kinds, of)
	}
	return kinds
}

func goingPathArgument(t *testing.T, catalogue core.GoingCatalogue, tool string, route *core.ApiRouteForTest) (string, core.GoingRoute) {
	t.Helper()
	entry, held := catalogue.Lookup(tool)
	if !held {
		t.Fatalf("going catalogue holds no action %q for %s %s", tool, route.Method, route.Pattern)
	}
	for _, candidate := range entry.Routes {
		if candidate.Method == route.Method && candidate.Pattern == route.Pattern {
			for _, arg := range core.GoingRoutePathForTest(&candidate) {
				if arg != goingtools.CallerSession {
					return arg, candidate
				}
			}
			return goingtools.CallerSession, candidate
		}
	}
	t.Fatalf("action %q has no route matching %s %s", tool, route.Method, route.Pattern)
	return "", core.GoingRoute{}
}

func judgedRouteTargetDrives(targets hiddenTargetFixtures) map[string]judgedRouteTargetDrive {
	otherActor := map[string]any{"actor": matrixOtherSession}
	longQuestion := strings.Repeat("x", 999) + "\U0001F600"
	longArtifactName := strings.Repeat("a", documentkit.MaxNewArtifactKeyBytesForTest)
	asString := func(value string) any { return value }
	asList := func(value string) any { return []any{value} }
	issuePair := targets.byPath[core.ProjectPathIssueForTest]
	projectPair := targets.byPath[core.ProjectPathProjectForTest]
	documentPair := targets.byPath[core.ProjectPathArtifactForTest]
	commentPair := targets.byPath[core.ProjectPathCommentForTest]
	askPair := targets.byPath[core.ProjectPathAskForTest]
	messagePair := targets.byPath[core.ProjectPathMessageForTest]
	directPair := hiddenTargetPair{of: core.ProjectPathMessageForTest, hidden: matrixMessageID(matrixDirectMessage), missing: capabilityMissingID}

	return map[string]judgedRouteTargetDrive{
		"POST /api/v2/issues/{key}/asks": {
			tool:     "dispatch_ask",
			pathArgs: map[string]any{"question": "Which direction?"},
			refused:  map[string]any{"question": longQuestion},
			bodyTargets: []judgedBodyTarget{
				{
					name:     "anchored-document",
					argument: "anchor",
					pair:     documentPair,
					valueOf:  func(value string) any { return map[string]any{"artifact": value, "quote": "A passage"} },
					base:     map[string]any{"issue": apitest.CapabilityTitled, "question": "Does this passage hold?"},
					refused:  map[string]any{"question": longQuestion},
				},
			},
		},
		"POST /api/v2/artifacts/{id}/asks": {
			tool:     "dispatch_ask",
			pathArgs: map[string]any{"question": "Which direction?"},
			refused:  map[string]any{"question": longQuestion},
		},
		"PATCH /api/v2/asks/{id}": {
			tool:     "dispatch_edit_ask",
			pathArgs: map[string]any{"question": "Reworded question?"},
			refused:  map[string]any{"question": "   "},
		},
		"PUT /api/v2/asks/{id}/state": {
			tool:     "dispatch_resolve_ask",
			pathArgs: map[string]any{"kind": "resolved", "reason": "Settled."},
			refused:  map[string]any{"kind": "resolved", "reason": "   "},
		},
		"PUT /api/v2/asks/{id}/followers/{session_id}": {
			tool:    "dispatch_follow",
			refused: otherActor,
		},
		"DELETE /api/v2/asks/{id}/followers/{session_id}": {
			tool:    "dispatch_unfollow",
			refused: otherActor,
		},
		"PUT /api/v2/comments/{id}/followers/{session_id}": {
			tool:    "dispatch_follow",
			refused: otherActor,
		},
		"DELETE /api/v2/comments/{id}/followers/{session_id}": {
			tool:    "dispatch_unfollow",
			refused: otherActor,
		},
		"POST /api/v2/issues/{key}/comments": {
			tool:     "dispatch_comment",
			pathArgs: map[string]any{"body": "A comment."},
			refused:  map[string]any{"body": apitest.TheDecisionBlock},
			bodyTargets: []judgedBodyTarget{
				{
					name:     "reply_to",
					argument: "reply_to",
					pair:     commentPair,
					valueOf:  asString,
					base:     map[string]any{"issue": apitest.CapabilityTitled, "body": "A reply."},
					refused:  map[string]any{"body": apitest.TheDecisionBlock},
				},
				{
					name:     "reply_to_ask",
					argument: "reply_to_ask",
					pair:     askPair,
					valueOf:  asString,
					base:     map[string]any{"issue": apitest.CapabilityTitled, "body": "An ask reply."},
					refused:  map[string]any{"body": apitest.TheDecisionBlock},
				},
				{
					name:     "quoted-document",
					argument: "artifact",
					pair:     documentPair,
					valueOf:  asString,
					base:     map[string]any{"issue": apitest.CapabilityTitled, "body": "A comment on a passage.", "quote": "A passage"},
					refused:  map[string]any{"body": apitest.TheDecisionBlock},
				},
			},
		},
		"POST /api/v2/artifacts/{id}/comments": {
			tool:     "dispatch_comment",
			pathArgs: map[string]any{"body": "A document comment."},
			refused:  map[string]any{"body": apitest.TheDecisionBlock},
			bodyTargets: []judgedBodyTarget{
				{
					name:     "reply_to",
					argument: "reply_to",
					pair:     commentPair,
					valueOf:  asString,
					base:     map[string]any{"artifact": targets.projectDocumentID, "body": "A reply."},
					refused:  map[string]any{"body": apitest.TheDecisionBlock},
				},
			},
		},
		"PATCH /api/v2/comments/{id}": {
			tool:     "dispatch_edit_comment",
			pathArgs: map[string]any{"body": "An edited comment."},
			refused:  map[string]any{"body": apitest.TheDecisionBlock},
		},
		"DELETE /api/v2/comments/{id}": {
			tool:    "dispatch_delete_comment",
			refused: otherActor,
		},
		"PUT /api/v2/comments/{id}/state": {
			tool:    "dispatch_resolve_comment",
			refused: otherActor,
		},
		"POST /api/v2/artifacts/{id}/edits": {
			tool:     "dispatch_doc_edit",
			pathArgs: map[string]any{"ops": matrixEditOps},
			refused:  map[string]any{"ops": []any{map[string]any{"op": "replace", "find": "alpha", "with": "beta", "markdown": "beta"}}},
		},
		"POST /api/v2/artifacts/{id}/approval-requests": {
			tool:     "dispatch_request_approval",
			pathArgs: map[string]any{"summary": "Approve this document."},
			refused:  map[string]any{"summary": "   "},
		},
		"POST /api/v2/artifacts/{id}/plan-reviews": {
			tool:     "dispatch_plan_approve",
			pathArgs: map[string]any{"version": 1},
			refused:  otherActor,
		},
		"POST /api/v2/artifacts/{id}/restores": {
			tool:    "dispatch_artifact_restore",
			refused: otherActor,
		},
		"DELETE /api/v2/artifacts/{id}": {
			tool:            "dispatch_artifact_delete",
			noRefusedReason: "judgeDocumentRemoval checks routeScopeRefusal (person scope, tripped by project-scoped) and actingPersonOf before reading; dispatch_artifact_delete sends no body inputs",
		},
		"PATCH /api/v2/issues/{key}": {
			tool:     "dispatch_issue_update",
			pathArgs: map[string]any{"title": "Renamed issue"},
			refused:  map[string]any{"title": "   "},
			bodyTargets: []judgedBodyTarget{
				{
					name:     "parent",
					argument: "parent",
					pair:     issuePair,
					valueOf:  asString,
					base:     map[string]any{"issue": apitest.CapabilityTitled},
					refused:  map[string]any{"title": "   "},
				},
				{
					name:     "before",
					argument: "before",
					pair:     issuePair,
					valueOf:  asString,
					base:     map[string]any{"issue": apitest.CapabilityTitled},
					refused:  map[string]any{"title": "   "},
				},
				{
					name:      "blocked_by",
					argument:  "blocked_by",
					pair:      issuePair,
					valueOf:   asList,
					base:      map[string]any{},
					refused:   map[string]any{"title": "   "},
					direct:    true,
					directKey: apitest.CapabilityTitled,
				},
			},
		},
		"POST /api/v2/issues": {
			tool:            "dispatch_issue",
			noRefusedReason: "each body target carries its own pre-read refusal policy",
			bodyTargets: []judgedBodyTarget{
				{
					name:     "project",
					argument: "project",
					pair:     projectPair,
					valueOf:  asString,
					base:     map[string]any{"title": "Filed in hidden project", "force": true},
					refused:  otherActor,
				},
				{
					name:     "parent",
					argument: "parent",
					pair:     issuePair,
					valueOf:  asString,
					base:     map[string]any{"project": apitest.BrokerTestProject, "title": "Filed under hidden parent", "force": true},
					refused:  map[string]any{"title": "   "},
				},
				{
					name:     "blocked_by",
					argument: "blocked_by",
					pair:     issuePair,
					valueOf:  asList,
					base:     map[string]any{"project": apitest.BrokerTestProject, "title": "Filed blocked by hidden issue", "force": true},
					refused:  map[string]any{"title": "   "},
				},
			},
		},
		"PUT /api/v2/issues/{key}/claim": {
			tool:    "dispatch_claim",
			refused: otherActor,
		},
		"DELETE /api/v2/issues/{key}/claim": {
			tool:     "dispatch_claim",
			pathArgs: map[string]any{"release": true},
			refused:  otherActor,
		},
		"POST /api/v2/issues/{key}/close": {
			tool:     "dispatch_issue_update",
			pathArgs: map[string]any{"status": "done", "ended": true, "reason": "The work was superseded.", "expected_sequence": 1},
			noRefusedReason: "the close route's caller rule runs in its late layer, inside the sight layer that reads the issue, " +
				"and judgeIssueClose reads the issue before any rule of its own",
		},
		"POST /api/v2/issues/{key}/messages": {
			tool:     "dispatch_message",
			pathArgs: map[string]any{"body": "A message."},
			refused:  map[string]any{"body": "   "},
			bodyTargets: []judgedBodyTarget{
				{
					name:     "in_reply_to",
					argument: "in_reply_to",
					pair:     messagePair,
					valueOf:  asString,
					base:     map[string]any{"issue": apitest.CapabilityTitled, "body": "A reply."},
					refused:  map[string]any{"body": "   "},
				},
			},
		},
		"POST /api/v2/agents/{session_id}/messages": {
			tool:            "dispatch_send_to_agent",
			pathArgs:        map[string]any{"delivery": "btw"},
			refused:         map[string]any{"body": "   "},
			pathRefusedOnly: true,
			bodyTargets: []judgedBodyTarget{
				{
					name:     "in_reply_to",
					argument: "in_reply_to",
					pair:     messagePair,
					valueOf:  asString,
					base:     map[string]any{"session": apitest.UnreadableRowRecipient, "delivery": "btw", "body": "A reply."},
					refused:  map[string]any{"body": "   "},
				},
				{
					name:     "in_reply_to-of-anothers-conversation",
					argument: "in_reply_to",
					pair:     directPair,
					valueOf:  asString,
					base:     map[string]any{"session": apitest.UnreadableRowRecipient, "delivery": "btw", "body": "A reply."},
					refused:  map[string]any{"body": "   "},
				},
			},
		},
		"POST /api/v2/messages/{id}/replies": {
			tool:     "dispatch_message",
			pathArgs: map[string]any{"body": "A delivery reply."},
			refused:  map[string]any{"body": "   "},
		},
		"PATCH /api/v2/messages/{id}": {
			tool:     "dispatch_edit_message",
			pathArgs: map[string]any{"body": "Edited message."},
			refused:  map[string]any{"body": "   "},
		},
		"DELETE /api/v2/messages/{id}": {
			tool:    "dispatch_delete_message",
			refused: otherActor,
		},
		"PUT /api/v2/results/{id}/state": {
			tool:     "dispatch_result",
			pathArgs: map[string]any{"reason": "The run was stale."},
			refused:  map[string]any{"reason": "   "},
		},
		"POST /api/v2/issues/{key}/results": {
			tool:     "dispatch_result",
			pathArgs: map[string]any{"check": "k1", "verdict": "fail", "commit": apitest.HeadCommit},
			refused:  map[string]any{"check": "k1", "verdict": "pass", "commit": apitest.HeadCommit, "failed": 1, "negative_control": "Removed the guard and the test failed."},
			bodyTargets: []judgedBodyTarget{
				{
					name:     "check",
					argument: "check",
					pair:     targets.privateResultCheck,
					valueOf:  asString,
					base:     map[string]any{"issue": matrixRecord(matrixPrivateCheckResults), "verdict": "fail", "commit": apitest.NewHeadCommit},
					refused:  map[string]any{"verdict": "pass", "failed": 1, "negative_control": "Removed the guard and the test failed."},
				},
				{
					name:     "screenshots",
					argument: "screenshots",
					pair:     targets.privateScreenshot,
					valueOf:  asList,
					base:     map[string]any{"issue": matrixUnlinked(matrixUnlinkedChecks), "check": matrixUnlinkedCheck, "verdict": "fail", "commit": apitest.HeadCommit},
					refused:  map[string]any{"verdict": "pass", "failed": 1, "negative_control": "Removed the guard and the test failed."},
				},
			},
		},
		"POST /api/v2/issues/{key}/result-carries": {
			tool:     "dispatch_result",
			pathArgs: map[string]any{"check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
			refused:  map[string]any{"reason": " "},
			bodyTargets: []judgedBodyTarget{
				{
					name:     "check",
					argument: "check",
					pair:     targets.privateResultCheck,
					valueOf:  asString,
					base:     map[string]any{"issue": matrixRecord(matrixPrivateCheckResults), "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
					refused:  map[string]any{"reason": " "},
				},
				{
					name:     "screenshots",
					argument: "screenshots",
					pair:     targets.privateScreenshot,
					valueOf:  asList,
					base:     map[string]any{"issue": matrixRecord(matrixCarryResults), "check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
					refused:  map[string]any{"reason": " "},
				},
			},
		},
		"POST /api/v2/deploys": {
			noTargetReason: "external deployment repo and commit only; no existing stored row target",
		},
		"POST /api/v2/projects": {
			noTargetReason: "creates a new project key; no existing stored row target",
		},
		"POST /api/v2/projects/{key}/architecture-syncs": {
			tool:    "dispatch_architecture_sync",
			refused: map[string]any{"repo": "matrix-no-owner"},
		},
		"POST /api/v2/issues/{key}/handoffs": {
			tool:     "dispatch_handoff_write",
			pathArgs: map[string]any{"phase": "implement", "body": `{"note": "A handoff."}`},
			refused:  map[string]any{"phase": "implement", "body": "[1]"},
		},
		"POST /api/v2/issues/{key}/lenses": {
			tool:     "dispatch_lens",
			pathArgs: map[string]any{"on": matrixLensSpec, "kind": "trade-off"},
			refused:  map[string]any{"findings": []any{"   "}},
			bodyTargets: []judgedBodyTarget{
				{
					name:     "on-author-lens",
					argument: "on",
					pair:     targets.authorLens,
					valueOf:  asString,
					base:     map[string]any{"issue": matrixRecord(matrixLenses), "kind": "trade-off"},
					refused:  map[string]any{"findings": []any{"   "}},
				},
				{
					name:     "on-private-node",
					argument: "on",
					pair:     targets.privateSpecNode,
					valueOf:  asString,
					base:     map[string]any{"issue": matrixRecord(matrixLenses), "kind": "trade-off"},
					refused:  map[string]any{"findings": []any{"   "}},
				},
				{
					name:     "triggered_by",
					argument: "triggered_by",
					pair:     targets.authorLens,
					valueOf:  asString,
					base:     map[string]any{"issue": matrixRecord(matrixLenses), "on": matrixLensSpec, "kind": "trade-off"},
					refused:  map[string]any{"findings": []any{"   "}},
				},
			},
		},
		"POST /api/v2/issues/{key}/artifacts": {
			tool:     "dispatch_artifact",
			pathArgs: map[string]any{"name": "matrix-hidden.md", "content": ""},
			refused:  map[string]any{"name": longArtifactName, "content": ""},
		},
		"POST /api/v2/projects/{key}/artifacts": {
			tool:     "dispatch_artifact",
			pathArgs: map[string]any{"name": "matrix-hidden.md", "content": ""},
			refused:  map[string]any{"name": longArtifactName, "content": ""},
		},
	}
}

func checkHiddenMissingPathPair(
	t *testing.T,
	rig testserver.CapabilityRig,
	class apitest.CredentialClass,
	route *core.ApiRouteForTest,
	goingRoute core.GoingRoute,
	tool, pathArg string,
	pair hiddenTargetPair,
	args map[string]any,
	variant string,
) {
	t.Helper()
	t.Run("path/"+variant, func(t *testing.T) {
		name := class.Name + ": " + route.Method + " " + route.Pattern + " path/" + variant
		hiddenArgs := mergeMap(args, map[string]any{pathArg: pair.hidden})
		missingArgs := mergeMap(args, map[string]any{pathArg: pair.missing})
		callSession := class.Session
		if callSession == "" && usesCallerSession(goingRoute) {
			callSession = apitest.CapabilityActingSession
		}
		hiddenStep := planPairStep(t, rig.Check.Served, class, tool, route, hiddenArgs, callSession)
		missingStep := planPairStep(t, rig.Check.Served, class, tool, route, missingArgs, callSession)
		hiddenTargets, hiddenPolicy := splitPairInputs(goingRoute, hiddenArgs)
		missingTargets, missingPolicy := splitPairInputs(goingRoute, missingArgs)
		hiddenAdvice := httpPairAdvice(t, rig, class, tool, route, hiddenTargets, hiddenPolicy, class.Session == "" && usesCallerSession(goingRoute))
		missingAdvice := httpPairAdvice(t, rig, class, tool, route, missingTargets, missingPolicy, class.Session == "" && usesCallerSession(goingRoute))
		hiddenCall := testserver.ServeRawPairCall(t, rig.Call, class, hiddenStep)
		missingCall := testserver.ServeRawPairCall(t, rig.Call, class, missingStep)
		assertHiddenMissingPair(t, name, pair, hiddenAdvice, missingAdvice, hiddenCall, missingCall)
	})
}

func checkHiddenMissingBodyPair(
	t *testing.T,
	rig testserver.CapabilityRig,
	class apitest.CredentialClass,
	route *core.ApiRouteForTest,
	tool string,
	target judgedBodyTarget,
	args map[string]any,
	variant string,
) {
	t.Helper()
	t.Run(variant, func(t *testing.T) {
		name := class.Name + ": " + route.Method + " " + route.Pattern + " body/" + target.name + "/" + variant
		hiddenArgs := mergeMap(args, map[string]any{target.argument: target.valueOf(target.pair.hidden)})
		missingArgs := mergeMap(args, map[string]any{target.argument: target.valueOf(target.pair.missing)})
		if target.direct {
			hiddenStep := directBodyStep(t, class, route, target.directKey, hiddenArgs)
			missingStep := directBodyStep(t, class, route, target.directKey, missingArgs)
			hiddenAdvice := testserver.DirectStepAdvice(t, rig.Check, class, hiddenStep)
			missingAdvice := testserver.DirectStepAdvice(t, rig.Check, class, missingStep)
			hiddenCall := testserver.ServeRawPairCall(t, rig.Call, class, hiddenStep)
			missingCall := testserver.ServeRawPairCall(t, rig.Call, class, missingStep)
			assertHiddenMissingPair(t, name, target.pair, hiddenAdvice, missingAdvice, hiddenCall, missingCall)
			return
		}
		_, goingRoute := goingPathArgument(t, api.ServerGoingV2ForTest(rig.Check.Served), tool, route)
		callSession := class.Session
		if callSession == "" && usesCallerSession(goingRoute) {
			callSession = apitest.CapabilityActingSession
		}
		hiddenStep := planPairStep(t, rig.Check.Served, class, tool, route, hiddenArgs, callSession)
		missingStep := planPairStep(t, rig.Check.Served, class, tool, route, missingArgs, callSession)
		hiddenTargets, hiddenPolicy := splitPairInputs(goingRoute, hiddenArgs)
		missingTargets, missingPolicy := splitPairInputs(goingRoute, missingArgs)
		hiddenAdvice := httpPairAdvice(t, rig, class, tool, route, hiddenTargets, hiddenPolicy, false)
		missingAdvice := httpPairAdvice(t, rig, class, tool, route, missingTargets, missingPolicy, false)
		hiddenCall := testserver.ServeRawPairCall(t, rig.Call, class, hiddenStep)
		missingCall := testserver.ServeRawPairCall(t, rig.Call, class, missingStep)
		assertHiddenMissingPair(t, name, target.pair, hiddenAdvice, missingAdvice, hiddenCall, missingCall)
	})
}

func usesCallerSession(route core.GoingRoute) bool {
	for _, arg := range core.GoingRoutePathForTest(&route) {
		if arg == goingtools.CallerSession {
			return true
		}
	}
	return false
}

func splitPairInputs(route core.GoingRoute, args map[string]any) (map[string]string, map[string]any) {
	pathArgs := map[string]bool{}
	for _, arg := range core.GoingRoutePathForTest(&route) {
		if arg != goingtools.CallerSession {
			pathArgs[arg] = true
		}
	}
	targets := map[string]string{}
	policy := map[string]any{}
	for name, value := range args {
		if pathArgs[name] {
			if text, ok := value.(string); ok {
				targets[name] = text
				continue
			}
		}
		policy[name] = value
	}
	return targets, policy
}

func planPairStep(t *testing.T, served *api.ServerForTest, class apitest.CredentialClass, tool string, route *core.ApiRouteForTest, args map[string]any, session string) requestkit.PlannedStepForTest {
	t.Helper()
	entry, held := api.ServerGoingV2ForTest(served).Lookup(tool)
	if !held {
		t.Fatalf("going catalogue holds no action %q", tool)
	}
	cleaned := maps.Clone(args)
	actor, named := cleaned["actor"]
	delete(cleaned, "actor")
	if !named {
		actor = class.Actor()
	}
	steps, gaps, err := usecases.GoingStepsForTest(api.ServerCapabilityRoutesForTest(served), entry, apitest.GoingArguments(t, cleaned), session)
	if err != nil {
		t.Fatalf("plan %s for %s %s: %v", tool, route.Method, route.Pattern, err)
	}
	if len(gaps) != 0 || len(steps) != 1 {
		t.Fatalf("plan %s for %s %s produced %d steps and gaps %+v, want 1 step and no gaps",
			tool, route.Method, route.Pattern, len(steps), gaps)
	}
	step := steps[0]
	if requestkit.PlannedStepRouteForTest(&step).Method != route.Method || requestkit.PlannedStepRouteForTest(&step).Pattern != route.Pattern {
		t.Fatalf("plan %s targeted %s %s, want %s %s",
			tool, requestkit.PlannedStepRouteForTest(&step).Method, requestkit.PlannedStepRouteForTest(&step).Pattern, route.Method, route.Pattern)
	}
	return withPairActor(t, testserver.WithKnownIDs(step), actor)
}

func withPairActor(t *testing.T, step requestkit.PlannedStepForTest, actor any) requestkit.PlannedStepForTest {
	t.Helper()
	if actor == nil {
		return step
	}
	named, err := json.Marshal(actor)
	if err != nil {
		t.Fatalf("encode the acting session: %v", err)
	}
	body, err := usecases.WithStepActorForTest(step, named)
	if err != nil {
		t.Fatalf("attach actor to %s %s: %v", requestkit.PlannedStepRouteForTest(&step).Method, requestkit.PlannedStepRouteForTest(&step).Pattern, err)
	}
	(*requestkit.PlannedStepBodyForTest(&step)) = body
	return step
}

func directBodyStep(t *testing.T, class apitest.CredentialClass, route *core.ApiRouteForTest, key string, bodyMap map[string]any) requestkit.PlannedStepForTest {
	t.Helper()
	encoded, err := json.Marshal(bodyMap)
	if err != nil {
		t.Fatalf("encode direct body for %s %s: %v", route.Method, route.Pattern, err)
	}
	return withPairActor(t, *requestkit.NewPlannedStepForTest(requestkit.PlannedStepFieldsForTest{
		Route:  route,
		Path:   strings.ReplaceAll(route.Pattern, "{key}", key),
		Values: core.StepPathForTest{"key": key},
		Body:   encoded,
	}), class.Actor())
}

func httpPairAdvice(
	t *testing.T,
	rig testserver.CapabilityRig,
	class apitest.CredentialClass,
	tool string,
	route *core.ApiRouteForTest,
	targets map[string]string,
	policy map[string]any,
	expectRouteGap bool,
) apitest.PairAdviceAnswer {
	t.Helper()
	answered := rig.Ask(t, class, tool, targets, policy)
	if expectRouteGap {
		if answered.Answer.Decision != "at-call" || len(answered.Answer.Steps) != 0 ||
			len(answered.Answer.Gaps) != 1 || answered.Answer.Gaps[0].Reason != "ROUTE_NOT_CHOSEN" {
			t.Fatalf("%s (%s %s) as %s answered %+v, want at-call with one ROUTE_NOT_CHOSEN gap",
				tool, route.Method, route.Pattern, class.Name, answered.Answer)
		}
		return apitest.PairAdviceAnswer{Raw: answered.Response.Body.String(), Gap: true}
	}
	if len(answered.Answer.Gaps) != 0 {
		t.Fatalf("%s (%s %s) as %s returned unexpected gaps %+v",
			tool, route.Method, route.Pattern, class.Name, answered.Answer.Gaps)
	}
	step := apitest.OneStep(t, tool+" "+route.Method+" "+route.Pattern, answered.Answer)
	if step.Method != route.Method || step.Route != route.Pattern {
		t.Fatalf("%s as %s planned %s %s, want %s %s",
			tool, class.Name, step.Method, step.Route, route.Method, route.Pattern)
	}
	return apitest.PairAdviceAnswer{Raw: answered.Response.Body.String(), Step: &step}
}

func assertHiddenMissingPair(
	t *testing.T,
	name string,
	pair hiddenTargetPair,
	hiddenAdvice, missingAdvice apitest.PairAdviceAnswer,
	hiddenCall, missingCall apitest.PairCallAnswer,
) {
	t.Helper()
	if hiddenCall.Status >= http.StatusInternalServerError {
		t.Errorf("%s: hidden call answered %d %s", name, hiddenCall.Status, hiddenCall.Body)
	}
	if missingCall.Status >= http.StatusInternalServerError {
		t.Errorf("%s: missing call answered %d %s", name, missingCall.Status, missingCall.Body)
	}
	requireAdviceMatchesCall(t, name+", hidden", hiddenAdvice, hiddenCall)
	requireAdviceMatchesCall(t, name+", missing", missingAdvice, missingCall)

	hiddenCallMessage := normalizePairIdentifier(hiddenCall.Message, pair.hidden, pair.hiddenRow)
	missingCallMessage := normalizePairIdentifier(missingCall.Message, pair.missing, pair.missingRow)
	reason, recorded := pairsWhoseCallsDiffer[name]
	if hiddenCall.Status != missingCall.Status || hiddenCall.Code != missingCall.Code || hiddenCallMessage != missingCallMessage {
		if reason == "" {
			t.Errorf("%s: the real calls differ, and pairsWhoseCallsDiffer gives no reason:\n  hidden:  %d %s\n  missing: %d %s",
				name, hiddenCall.Status, hiddenCall.Body, missingCall.Status, missingCall.Body)
		}
		return
	}
	if recorded {
		t.Errorf("%s: pairsWhoseCallsDiffer names this pair, and its real calls answered alike: %d %s %q", name, hiddenCall.Status, hiddenCall.Code, hiddenCallMessage)
	}
	hiddenAdviceNorm := normalizePairIdentifier(hiddenAdvice.Raw, pair.hidden, pair.hiddenRow)
	missingAdviceNorm := normalizePairIdentifier(missingAdvice.Raw, pair.missing, pair.missingRow)
	if hiddenAdviceNorm != missingAdviceNorm {
		t.Errorf("%s: real calls answered alike (%d %s %q), but advice differed:\n  hidden:  %s\n  missing: %s",
			name, hiddenCall.Status, hiddenCall.Code, hiddenCallMessage, hiddenAdvice.Raw, missingAdvice.Raw)
	}
}

func requireAdviceMatchesCall(t *testing.T, what string, advice apitest.PairAdviceAnswer, call apitest.PairCallAnswer) {
	t.Helper()
	if advice.Gap {
		return
	}
	step := *advice.Step
	switch step.Verdict {
	case "allowed":
		if call.Status < http.StatusOK || call.Status >= http.StatusMultipleChoices {
			t.Errorf("%s: advice is allowed, but call answered %d %s", what, call.Status, call.Body)
		}
	case "denied":
		if call.Status < http.StatusBadRequest || call.Status >= http.StatusInternalServerError ||
			call.Code != step.Code || call.Message != step.Message {
			t.Errorf("%s: advice is denied %s %q, but call answered %d %s %q (%s)",
				what, step.Code, step.Message, call.Status, call.Code, call.Message, call.Body)
		}
	case "at-call":
		if step.Reason == "INPUT_REFUSED" {
			if call.Status < http.StatusBadRequest || call.Status >= http.StatusInternalServerError ||
				call.Code != step.Code || call.Message != step.Message {
				t.Errorf("%s: advice is INPUT_REFUSED %s %q, but call answered %d %s %q (%s)",
					what, step.Code, step.Message, call.Status, call.Code, call.Message, call.Body)
			}
		}
	default:
		t.Errorf("%s: unexpected advice verdict %+v (call answered %d %s)", what, step, call.Status, call.Body)
	}
}

func normalizePairIdentifier(text string, identifiers ...string) string {
	var unique []string
	for _, id := range identifiers {
		if id != "" && !slices.Contains(unique, id) {
			unique = append(unique, id)
		}
	}
	slices.SortFunc(unique, func(a, b string) int { return len(b) - len(a) })
	for _, id := range unique {
		text = strings.ReplaceAll(text, id, "<target>")
	}
	return text
}

func mergeMap(base, overlay map[string]any) map[string]any {
	merged := make(map[string]any, len(base)+len(overlay))
	maps.Copy(merged, base)
	maps.Copy(merged, overlay)
	return merged
}
