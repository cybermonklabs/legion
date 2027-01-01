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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const writeConversationAsk = "c0ffee00-0000-4000-8000-0000000000a1"

func TestAWriteToATargetItsCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{})
	requireCall := func(t *testing.T, class apitest.CredentialClass, command string, arguments map[string]any, want apitest.CallWant) {
		t.Helper()
		apitest.RequireCall(t, command+" by "+class.Name, rig.MakeCall(t, class, command, arguments, nil), want)
	}
	t.Run("an ask on a conversation's file, for a caller outside it", func(t *testing.T) {
		if _, err := rig.Database.Pool.Exec(t.Context(), `
			with file as (
				insert into artifacts (session_id, slug, name, kind, created_by)
				values ($1, 'conversation-file', 'cover.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
				returning id)
			insert into asks (id, artifact_id, author, question)
			select $2::uuid, id, jsonb_build_object('kind', 'session', 'id', $1::text), 'Which photo goes on the cover?' from file`,
			apitest.ConversationSession, writeConversationAsk); err != nil {
			t.Fatalf("store an ask on a conversation's file: %v", err)
		}
		requireCall(t, rig.Class(t, "person-broker"), "dispatch_follow", map[string]any{"ask": writeConversationAsk}, targetHidden)
	})
	t.Run("a token naming the private project, held by a person who does not read it", func(t *testing.T) {
		var ask string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select id::text from asks where issue_key = $1`, apitest.WriteIssuePrivate).Scan(&ask); err != nil {
			t.Fatalf("read the private ask: %v", err)
		}
		caller := testserver.NewBrokerCaller(t)
		const token = "bob's token naming the private project"
		answer := apitest.LiveNamedToken(caller.Jkt)
		answer.Person, answer.Projects = "bob", []string{apitest.PrivateTestProject}
		rig.Broker.Says(token, answer)
		naming := apitest.CredentialClass{Name: "a token naming the private project for bob", Session: apitest.BrokerTestSession,
			Request: func(t *testing.T, method, path string, body any) *http.Request {
				return caller.Presenting(t, method, path, token, body)
			}}
		requireCall(t, naming, "dispatch_resolve_ask", map[string]any{"ask": ask, "kind": "resolved", "reason": "Settled unseen."},
			apitest.CallRefused("PROJECT_SCOPE"))
		requireCall(t, naming, "dispatch_issue_update", map[string]any{"issue": apitest.WriteIssuePrivate, "title": "Retitled unseen"},
			apitest.CallRefused("PROJECT_SCOPE"))
		requireCall(t, naming, "dispatch_issue_update", map[string]any{"issue": apitest.WriteIssueTitled, "parent": apitest.WriteIssuePrivate},
			apitest.CallRefused("PARENT_INPUT"))
	})
	t.Run("a closed issue and a deleted document of a project its caller does not read", func(t *testing.T) {
		owner := rig.Class(t, "browser")
		requireCall(t, owner, "dispatch_artifact", map[string]any{"issue": apitest.WriteIssuePrivate, "name": "gone.md", "content": "alpha"}, apitest.CallTaken())
		deleted := rig.RowID(t, `select id::text from artifacts where issue_key = '`+apitest.WriteIssuePrivate+`' and name = 'gone.md'`)
		apitest.MarkDeleted(t, rig.Database, deleted, 1)
		requireCall(t, owner, "dispatch_issue_update", map[string]any{"issue": apitest.WriteIssuePrivate, "status": "done"}, apitest.CallTaken())
		testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
		outsider := browserClassOf(t, "browser-outsider", apitest.UnlistedPerson, rig)
		for _, write := range []struct {
			command, argument string
			pair              hiddenTargetPair
			arguments         map[string]any
			owner             apitest.CallWant
		}{
			{"dispatch_artifact", "issue", hiddenTargetPair{hidden: apitest.WriteIssuePrivate, missing: apitest.MissingIssue},
				map[string]any{"name": "more.md", "content": "# More"}, apitest.CallRefused("ISSUE_CLOSED")},
			{"dispatch_doc_edit", "artifact", hiddenTargetPair{hidden: deleted, missing: writeMissingID},
				map[string]any{"ops": matrixEditOps}, apitest.CallRefused("ARTIFACT_DELETED")},
		} {
			of := func(target string) map[string]any {
				return mergeMap(write.arguments, map[string]any{write.argument: target})
			}
			requireCall(t, owner, write.command, of(write.pair.hidden), write.owner)
			requireCall(t, outsider, write.command, of(write.pair.hidden), targetHidden)
			requireHiddenMissingPair(t, write.command, write.pair, rig.MakeCall(t, outsider, write.command, of(write.pair.hidden), nil),
				rig.MakeCall(t, outsider, write.command, of(write.pair.missing), nil))
		}
	})
}

const (
	writePairHiddenSession  = "ses_write_pair_hidden"
	writePairMissingSession = "ses_write_pair_missing"
	writePairPrivateShot    = "private-shot"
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

type writeBodyTarget struct {
	name      string
	argument  string
	pair      hiddenTargetPair
	valueOf   func(string) any
	base      map[string]any
	refused   map[string]any
	direct    bool
	directKey string
}

type writeTargetDrive struct {
	tool            string
	pathArgs        map[string]any
	refused         map[string]any
	noRefusedReason string
	pathRefusedOnly bool
	bodyTargets     []writeBodyTarget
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

func TestEveryWriteAgreesOnHiddenAndMissingTargets(t *testing.T) {
	fixture := fillWriteMatrixAlone(t, "comments", "documents", "messages", "records")
	t.Parallel()
	callers := []string{"browser-outsider", "person-broker", "writing-personal", "shared-agent", "project-scoped"}
	for _, className := range callers {
		t.Run(className, func(t *testing.T) {
			t.Parallel()
			rig, class := newHiddenPairRig(t, fixture, className)
			targets := readHiddenTargetFixtures(t, rig)
			requireHiddenPairFixtures(t, rig, class, targets)
			drives := writeTargetDrives(targets)
			for _, routeName := range slices.Sorted(maps.Keys(drives)) {
				drive := drives[routeName]
				t.Run(routeName, func(t *testing.T) {
					mounted := testserver.TableRoute(t, routeName)
					route := &mounted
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
					if route.Scope == core.ScopeProjectInBodyForTest && !slices.ContainsFunc(drive.bodyTargets, func(target writeBodyTarget) bool {
						return target.argument == "project"
					}) {
						t.Fatalf("%s has scopeProjectInBody and no project body target pair", routeName)
					}
					if drive.refused == nil && !drive.pathRefusedOnly && drive.noRefusedReason == "" {
						t.Fatalf("%s declares neither a pre-read refusal policy nor a reason it has none", routeName)
					}
					if len(pathKinds) > 0 {
						pathArg, _ := goingPathArgument(t, api.ServerGoingV2ForTest(rig.Served), drive.tool, route)
						pair, held := targets.byPath[pathKinds[0]]
						if !held {
							t.Fatalf("%s has path target kind %d with no hidden/missing fixture", routeName, pathKinds[0])
						}
						if !drive.pathRefusedOnly {
							checkHiddenMissingPathPair(t, rig, class, route, drive.tool, pathArg, pair, drive.pathArgs, "valid")
						}
						if drive.refused != nil {
							merged := mergeMap(drive.pathArgs, drive.refused)
							checkHiddenMissingPathPair(t, rig, class, route, drive.tool, pathArg, pair, merged, "refused")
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
		})
	}
}

func newHiddenPairRig(t *testing.T, fixture storetest.Filled, className string) (testserver.WriteRig, apitest.CredentialClass) {
	t.Helper()
	options := matrixRecordsServers(t, nil)
	options.EnvoyURL = apitest.LiveSessionListener(t).URL
	rig := testserver.NewWriteRigOn(t, fixture, options)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	apitest.SeedExec(t, rig.Database, "mark session pairs filled",
		`insert into session_projects_filled default values on conflict do nothing`)
	apitest.SeedExec(t, rig.Database, "place the hidden session in the private project",
		`insert into session_projects (session_id, project_key) values ($1, $2) on conflict do nothing`,
		writePairHiddenSession, apitest.PrivateTestProject)
	apitest.SeedExec(t, rig.Database, "tie the hidden session to the private project owner",
		`insert into session_owners (session_id, login) values ($1, $2) on conflict do nothing`,
		writePairHiddenSession, apitest.BrokerTestPerson)
	apitest.SeedExec(t, rig.Database, "store a private screenshot artifact",
		`insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		 values ($1, $2, $3, $4, 'image', $5::jsonb) on conflict do nothing`,
		apitest.WriteIssuePrivate, apitest.PrivateTestProject, writePairPrivateShot, writePairPrivateShot+".png", apitest.IdPrefixAuthor)
	if className == "browser-outsider" {
		return rig, browserClassOf(t, className, apitest.UnlistedPerson, rig)
	}
	return rig, rig.Class(t, className)
}

func browserClassOf(t *testing.T, name, login string, rig testserver.WriteRig) apitest.CredentialClass {
	t.Helper()
	generation, err := peoplestore.NewPgSessionStore(rig.Database.Pool).EnsureSession(t.Context(), login)
	if err != nil {
		t.Fatalf("ensure %s browser session: %v", login, err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, apitest.TestSigningKey, true))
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

func readHiddenTargetFixtures(t *testing.T, rig testserver.WriteRig) hiddenTargetFixtures {
	t.Helper()
	queryOne := func(what, sql string) string {
		t.Helper()
		var id string
		if err := rig.Database.Pool.QueryRow(t.Context(), sql).Scan(&id); err != nil {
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
			core.ProjectPathIssueForTest:    {of: core.ProjectPathIssueForTest, hidden: apitest.WriteIssuePrivate, missing: apitest.MissingIssue},
			core.ProjectPathProjectForTest:  {of: core.ProjectPathProjectForTest, hidden: apitest.PrivateTestProject, missing: apitest.MissingProject},
			core.ProjectPathArtifactForTest: {of: core.ProjectPathArtifactForTest, hidden: privateArtifact, missing: writeMissingID},
			core.ProjectPathAskForTest:      {of: core.ProjectPathAskForTest, hidden: privateAsk, missing: writeMissingID},
			core.ProjectPathCommentForTest:  {of: core.ProjectPathCommentForTest, hidden: apitest.WriteCommentPrivate, missing: writeMissingID},
			core.ProjectPathMessageForTest:  {of: core.ProjectPathMessageForTest, hidden: matrixMessageID(matrixPrivateMessage), missing: writeMissingID},
			core.ProjectPathResultForTest:   {of: core.ProjectPathResultForTest, hidden: privateResult, missing: writeMissingID},
			core.ProjectPathSessionForTest:  {of: core.ProjectPathSessionForTest, hidden: writePairHiddenSession, missing: writePairMissingSession},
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
			hidden:     "dispatch://" + apitest.WriteIssuePrivate + "/artifact/" + writePairPrivateShot,
			missing:    "dispatch://" + apitest.MissingIssue + "/artifact/" + writePairPrivateShot,
			hiddenRow:  apitest.WriteIssuePrivate,
			missingRow: apitest.MissingIssue,
		},
		authorLens: hiddenTargetPair{
			hidden:  graphkit.LensAddressForTest(matrixAuthorLens),
			missing: graphkit.LensAddressForTest(matrixMissingLens),
		},
		privateSpecNode: hiddenTargetPair{
			of:         core.ProjectPathIssueForTest,
			hidden:     "dispatch://" + apitest.WriteIssuePrivate + "/spec",
			missing:    "dispatch://" + apitest.MissingIssue + "/spec",
			hiddenRow:  apitest.WriteIssuePrivate,
			missingRow: apitest.MissingIssue,
		},
	}
}

func requireHiddenPairFixtures(t *testing.T, rig testserver.WriteRig, class apitest.CredentialClass, targets hiddenTargetFixtures) {
	t.Helper()
	rig.RequireRowsHeld(t, "the hidden targets", targets.projectDocumentID, targets.privateResultCheck.hiddenRow, targets.privateScreenshot.hiddenRow,
		targets.privateSpecNode.hiddenRow, matrixAuthorLens)
	owner := rig.Class(t, "browser")
	rig.WithCallerTx(t, class, func(ctx context.Context, tx pgx.Tx, caller core.RuleCallerForTest) {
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
	rig.WithCallerTx(t, owner, func(ctx context.Context, tx pgx.Tx, caller core.RuleCallerForTest) {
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

func writeTargetDrives(targets hiddenTargetFixtures) map[string]writeTargetDrive {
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

	return map[string]writeTargetDrive{
		"POST /api/v2/issues/{key}/asks": {
			tool:     "dispatch_ask",
			pathArgs: map[string]any{"question": "Which direction?"},
			refused:  map[string]any{"question": longQuestion},
			bodyTargets: []writeBodyTarget{
				{
					name:     "anchored-document",
					argument: "anchor",
					pair:     documentPair,
					valueOf:  func(value string) any { return map[string]any{"artifact": value, "quote": "A passage"} },
					base:     map[string]any{"issue": apitest.WriteIssueTitled, "question": "Does this passage hold?"},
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
			bodyTargets: []writeBodyTarget{
				{
					name:     "reply_to",
					argument: "reply_to",
					pair:     commentPair,
					valueOf:  asString,
					base:     map[string]any{"issue": apitest.WriteIssueTitled, "body": "A reply."},
					refused:  map[string]any{"body": apitest.TheDecisionBlock},
				},
				{
					name:     "reply_to_ask",
					argument: "reply_to_ask",
					pair:     askPair,
					valueOf:  asString,
					base:     map[string]any{"issue": apitest.WriteIssueTitled, "body": "An ask reply."},
					refused:  map[string]any{"body": apitest.TheDecisionBlock},
				},
				{
					name:     "quoted-document",
					argument: "artifact",
					pair:     documentPair,
					valueOf:  asString,
					base:     map[string]any{"issue": apitest.WriteIssueTitled, "body": "A comment on a passage.", "quote": "A passage"},
					refused:  map[string]any{"body": apitest.TheDecisionBlock},
				},
			},
		},
		"POST /api/v2/artifacts/{id}/comments": {
			tool:     "dispatch_comment",
			pathArgs: map[string]any{"body": "A document comment."},
			refused:  map[string]any{"body": apitest.TheDecisionBlock},
			bodyTargets: []writeBodyTarget{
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
			noRefusedReason: "the route refuses by the token's scope and by its acting person before it reads the document; dispatch_artifact_delete sends no body inputs",
		},
		"PATCH /api/v2/issues/{key}": {
			tool:     "dispatch_issue_update",
			pathArgs: map[string]any{"title": "Renamed issue"},
			refused:  map[string]any{"title": "   "},
			bodyTargets: []writeBodyTarget{
				{
					name:     "parent",
					argument: "parent",
					pair:     issuePair,
					valueOf:  asString,
					base:     map[string]any{"issue": apitest.WriteIssueTitled},
					refused:  map[string]any{"title": "   "},
				},
				{
					name:     "before",
					argument: "before",
					pair:     issuePair,
					valueOf:  asString,
					base:     map[string]any{"issue": apitest.WriteIssueTitled},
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
					directKey: apitest.WriteIssueTitled,
				},
			},
		},
		"POST /api/v2/issues": {
			tool:            "dispatch_issue",
			noRefusedReason: "each body target carries its own pre-read refusal policy",
			bodyTargets: []writeBodyTarget{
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
			tool:            "dispatch_issue_update",
			pathArgs:        map[string]any{"status": "done", "ended": true, "reason": "The work was superseded.", "expected_sequence": 1},
			noRefusedReason: "the close route's caller rule runs in its late layer, inside the sight layer that reads the issue",
		},
		"POST /api/v2/issues/{key}/messages": {
			tool:     "dispatch_message",
			pathArgs: map[string]any{"body": "A message."},
			refused:  map[string]any{"body": "   "},
			bodyTargets: []writeBodyTarget{
				{
					name:     "in_reply_to",
					argument: "in_reply_to",
					pair:     messagePair,
					valueOf:  asString,
					base:     map[string]any{"issue": apitest.WriteIssueTitled, "body": "A reply."},
					refused:  map[string]any{"body": "   "},
				},
			},
		},
		"POST /api/v2/agents/{session_id}/messages": {
			tool:            "dispatch_send_to_agent",
			pathArgs:        map[string]any{"delivery": "btw"},
			refused:         map[string]any{"body": "   "},
			pathRefusedOnly: true,
			bodyTargets: []writeBodyTarget{
				{
					name:     "in_reply_to",
					argument: "in_reply_to",
					pair:     messagePair,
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
			bodyTargets: []writeBodyTarget{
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
			bodyTargets: []writeBodyTarget{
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
			bodyTargets: []writeBodyTarget{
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

func checkHiddenMissingPathPair(t *testing.T, rig testserver.WriteRig, class apitest.CredentialClass, route *core.ApiRouteForTest, tool, pathArg string, pair hiddenTargetPair, args map[string]any, variant string) {
	t.Helper()
	t.Run("path/"+variant, func(t *testing.T) {
		name := class.Name + ": " + route.Method + " " + route.Pattern + " path/" + variant
		requireHiddenMissingPair(t, name, pair,
			sendPlannedWrite(t, rig, class, tool, route, mergeMap(args, map[string]any{pathArg: pair.hidden})),
			sendPlannedWrite(t, rig, class, tool, route, mergeMap(args, map[string]any{pathArg: pair.missing})))
	})
}

func checkHiddenMissingBodyPair(t *testing.T, rig testserver.WriteRig, class apitest.CredentialClass, route *core.ApiRouteForTest, tool string, target writeBodyTarget, args map[string]any, variant string) {
	t.Helper()
	t.Run(variant, func(t *testing.T) {
		name := class.Name + ": " + route.Method + " " + route.Pattern + " body/" + target.name + "/" + variant
		send := func(value string) apitest.CallResult {
			t.Helper()
			body := mergeMap(args, map[string]any{target.argument: target.valueOf(value)})
			if !target.direct {
				return sendPlannedWrite(t, rig, class, tool, route, body)
			}
			if actor := class.Actor(); actor != nil {
				body["actor"] = actor
			}
			return rig.SendCall(t, class, route.Method, route.Pattern, strings.ReplaceAll(route.Pattern, "{key}", target.directKey), body)
		}
		requireHiddenMissingPair(t, name, target.pair, send(target.pair.hidden), send(target.pair.missing))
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

func sendPlannedWrite(t *testing.T, rig testserver.WriteRig, class apitest.CredentialClass, tool string, route *core.ApiRouteForTest, args map[string]any) apitest.CallResult {
	t.Helper()
	catalogue := api.ServerGoingV2ForTest(rig.Served)
	entry, held := catalogue.Lookup(tool)
	if !held {
		t.Fatalf("going catalogue holds no action %q", tool)
	}
	sent := maps.Clone(args)
	actor, named := sent["actor"]
	delete(sent, "actor")
	if !named {
		actor = class.Actor()
	}
	_, going := goingPathArgument(t, catalogue, tool, route)
	session := class.Session
	if session == "" && usesCallerSession(going) {
		session = apitest.WriteActingSession
	}
	given := apitest.GoingArguments(t, sent)
	chosen, path, ok := apigoing.ChooseGoingRoute(entry, given, session)
	if !ok || chosen.Method != route.Method || chosen.Pattern != route.Pattern {
		t.Fatalf("%s with %v takes %s %s, want %s %s", tool, sent, chosen.Method, chosen.Pattern, route.Method, route.Pattern)
	}
	if route.Body.Kind == requestkit.BodyNoneForTest {
		return rig.SendCall(t, class, route.Method, route.Pattern, path, nil)
	}
	var body map[string]any
	if err := json.Unmarshal(apigoing.GoingRequestBody(entry, chosen, given).JSON(), &body); err != nil {
		t.Fatalf("%s: read its body: %v", tool, err)
	}
	if route.Pattern == "/api/v2/issues/{key}/close" {
		delete(body, "status")
		body["request_id"] = uuid.NewString()
	}
	if actor != nil {
		body["actor"] = actor
	}
	return rig.SendCall(t, class, route.Method, route.Pattern, path, body)
}

func requireHiddenMissingPair(t *testing.T, name string, pair hiddenTargetPair, hidden, missing apitest.CallResult) {
	t.Helper()
	if max(hidden.Status, missing.Status) >= http.StatusInternalServerError {
		t.Errorf("%s: the hidden target answered %d %s, and the missing one %d %s", name, hidden.Status, hidden.Body, missing.Status, missing.Body)
	}
	message := func(call apitest.CallResult, identifiers ...string) string {
		if call.Status < http.StatusBadRequest {
			return ""
		}
		var refusal apitest.RefusalAnswer
		if err := json.Unmarshal([]byte(call.Body), &refusal); err != nil {
			t.Fatalf("%s: read the refusal %s: %v", name, call.Body, err)
		}
		return normalizePairIdentifier(refusal.Error, identifiers...)
	}
	_, recorded := pairsWhoseCallsDiffer[name]
	alike := hidden.Status == missing.Status && hidden.Code == missing.Code &&
		message(hidden, pair.hidden, pair.hiddenRow) == message(missing, pair.missing, pair.missingRow)
	if alike == recorded {
		t.Errorf("%s: the calls answer alike: %t, and pairsWhoseCallsDiffer names the pair: %t:\n  hidden:  %d %s\n  missing: %d %s",
			name, alike, recorded, hidden.Status, hidden.Body, missing.Status, missing.Body)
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
