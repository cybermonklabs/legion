#!/usr/bin/env bash
# people-final-lostfaults.sh [FAULT...]: each planted fault of the lost-project change, in the form with one name, with the line of the test that catches it
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
timeout 120 go -C packages/envoy mod download 2>&1 | tail -1
exec python3 -I - "$@" <<'PY'
import subprocess, sys, os, re
root = os.getcwd() + "/packages/envoy/"
C, A, D = "internal/ciphertoken/", "internal/dispatch/access/", "internal/dispatch/api/"
READ, RULE, WALK, LSTN, CMD = "./internal/ciphertoken", "./internal/dispatch/access", "./internal/dispatch/api/tests/access", "./cmd/listener", "./cmd/dispatch"
READS, REFUSES, KEEPS = "TestAnAnswerIsReadWithTheProjectsItsTokenLost", "TestAnAnswerIsRefusedWhereItsLossCannotBeTrue", "TestATokenThatLostItsProjectKeepsItsPrincipal"
ROUTES, NEVER = "TestALostProjectOpensNoV[12]Route", "ThatNeverNamedAProjectIsHeldToNoneOnV[12]"
SOCKETS, SECOND, LOCKS = "TestAnOpenSocketClosesOnce", "TestTheResultRoutesSecondChecksAnswerAPrivateCheckAsAMissingOne", "TestTheReadsUnderTheLocksAnswerAPrivateKeyAsAMissingKey"
FORMS, CREATE, RESULTS = "TestAnAnswerWithoutALossGivesOneActorInEachForm", "TestARepeatedCreateAnswersNoIssueOfALostProject", "TestAResultsTokenThatLostItsProjectWritesNoResult"
LOST = "return len(caller.Projects) == 0 && len(caller.RefusedProjects()) > 0\n"
USE, STORE = "TestANamedTokenGivesItsSessionItsProject", "./internal/dispatch/store"
TIE = "token.LostProjects && (token.ProjectScope == ciphertoken.ProjectScopeNamed || token.ResultsOnly)"
faults = [
 ("an-empty-list-read-as-a-loss", D+"core/session_use.go", LOST, "return len(caller.Projects) == 0\n", WALK, NEVER),
 ("an-issued-list-read-as-a-loss", D+"core/session_use.go", LOST, "return len(caller.IssuedProjects) > 0\n", WALK, FORMS),
 ("two-forms-of-an-empty-list", D+"core/broker_token.go", "append([]string(nil), caller.Projects...)", "caller.Projects", WALK, FORMS),
 ("a-results-token-that-lost-is-bound-to-none", D+"core/project_scope.go", TIE, "token.LostProjects && token.ProjectScope == ciphertoken.ProjectScopeNamed", WALK, RESULTS),
 ("deployment-check-ignores-the-loss", D+"core/project_scope.go", TIE, "false && token.ProjectScope == ciphertoken.ProjectScopeNamed", WALK, ROUTES),
 ("tie-of-a-person-token", D+"core/project_scope.go", TIE, "token.LostProjects && token.ProjectScope != ciphertoken.ProjectScopePublic", WALK, ROUTES),
 ("tie-of-an-empty-list", D+"core/project_scope.go", "token != nil && token.LostProjects &&", "token != nil && len(token.Projects) == 0 &&", WALK, NEVER),
 ("tie-covers-as-a-list-that-never-was", D+"core/project_scope.go", "access.Credential{Lost: true, Restricted: restricted}", "access.Credential{Restricted: restricted}", WALK, ROUTES),
 ("service-alone-ignores-the-loss", D+"core/covered_repositories.go", "!TieOf(caller).Tied()", "len(caller.Credential.Projects) == 0", WALK, ROUTES),
 ("a-lost-project-in-the-actor", D+"core/broker_token.go", "\tif oneProject {\n\t\tproject := caller.Projects[0]\n\t\tactor.Project = &project\n\t}\n", "\tif oneProject {\n\t\tproject := caller.Projects[0]\n\t\tactor.Project = &project\n\t} else if lost := caller.RefusedProjects(); len(lost) == 1 {\n\t\tactor.Project = &lost[0]\n\t}\n", WALK, "TestAnActorNamesNoProjectThatItsTokenLost"),
 ("a-loss-meets-an-empty-team-project", D+"core/project_scope.go", "return !tie.gone && tie.project == project", "return tie.project == project", WALK, "TestALostProjectIsNotTheEmptyTeamProjectOfARecord"),
 ("limited-member-only-where-named", A+"access.go", "actor.Credential.LostProjects,\n\t}", "actor.Credential.LostProjects && actor.Credential.ProjectScope == \"named\",\n\t}", WALK, "TestALimitedMembersTokenThatLostItsWholeListReachesNoProject"),
 ("go-rule-forgets-the-limited-member", A+"credential.go", "(cred.Lost || len(cred.Listed) > 0)", "len(cred.Listed) > 0", RULE, "TestTheListRuleIsOneInGoAndSQL|TestCredentialCoversDecidesOnlyPrivateProjects"),
 ("sql-forgets-the-limited-member", A+"access.go", "(viewer.listed or viewer.lost)", "viewer.listed", RULE, "TestTheListRuleIsOneInGoAndSQL"),
 ("go-rule-closes-every-lost-list", A+"credential.go", "cred.Restricted && (cred.Lost || len(cred.Listed) > 0)", "cred.Lost || cred.Restricted && len(cred.Listed) > 0", RULE, "TestTheListRuleIsOneInGoAndSQL|TestCredentialCoversDecidesOnlyPrivateProjects"),
 ("go-rule-closes-an-empty-list", A+"credential.go", "cred.Restricted && (cred.Lost || len(cred.Listed) > 0)", "cred.Restricted", RULE, "TestTheListRuleIsOneInGoAndSQL|TestCredentialCoversDecidesOnlyPrivateProjects"),
 ("sql-closes-every-lost-list", A+"access.go", "viewer.restricted and (viewer.listed or viewer.lost)", "(viewer.lost or viewer.restricted and viewer.listed)", RULE, "TestTheListRuleIsOneInGoAndSQL"),
 ("sql-closes-an-empty-list", A+"access.go", "viewer.restricted and (viewer.listed or viewer.lost)", "viewer.restricted", RULE, "TestTheListRuleIsOneInGoAndSQL"),
 ("caller-key-forgets-the-loss", A+"access.go", "\t\tvisibility, err != nil,\n", "\t\tvisibility.Person, visibility.Session, err != nil,\n", RULE, "TestTwoCallersShareAKeyOnlyWhereTheyResolveAlike"),
 ("proven-use-forgets-the-loss", D+"core/session_use.go", "Lost: lostEveryProject(caller), ", "", WALK, USE),
 ("named-use-forgets-the-loss", D+"core/session_use.go", "use.Projects, use.Lost = caller.Credential.Projects, caller.Credential.LostProjects", "use.Projects = caller.Credential.Projects", WALK, USE),
 ("remembered-use-forgets-the-loss", D+"core/session_use.go", "last.Lost == use.Lost && ", "", WALK, USE),
 ("first-use-of-a-lost-list-is-one-without-a-list", "internal/dispatch/store/session_use.go", "case when c.without_list then", "case when cardinality(c.projects) = 0 then", STORE, "TestTheRowKeepsWhoUsedTheSessionWithoutAList"),
 ("later-use-of-a-lost-list-is-one-without-a-list", "internal/dispatch/store/session_use.go", "used_without_list_by = case when cardinality($4::text[]) = 0 and not $6::boolean", "used_without_list_by = case when cardinality($4::text[]) = 0", STORE, "TestTheRowKeepsWhoUsedTheSessionWithoutAList"),
 ("argument-drops-the-loss", A+"access.go", "`json:\"lost\"`", "`json:\"-\"`", RULE, "TestTheListRuleIsOneInGoAndSQL"),
 ("alike-ignores-the-loss", A+"access.go", "a.Credential.LostProjects == b.Credential.LostProjects &&", "", RULE, "TestARunResolvesAlikeWithWhatItReadsAs"),
 ("reader-judges-the-kept-list", C+"brokertoken.go", "\t\tissued.Projects = answer.IssuedProjects\n", "", READ, READS),
 ("reader-takes-a-service-that-names-none", C+"brokertoken.go", "len(issued.Projects) == 0 && !oauthwire.AccountSubject.MatchString(answer.Service))", "len(issued.Projects) == 0 && false)", READ, REFUSES),
 ("reader-takes-a-kept-project-that-is-not-named", C+"brokertoken.go", "return !slices.Contains(answer.IssuedProjects, project) }", "return false }", READ, REFUSES),
 ("reader-takes-an-unsorted-issued-list", C+"brokertoken.go", "oauthwire.ValidProjects(issued.Projects) != nil || oauthwire.ValidProjects(answer.Projects) != nil", "oauthwire.ValidProjects(answer.Projects) != nil", READ, REFUSES),
 ("reader-takes-no-kept-list", C+"brokertoken.go", "\t\tif answer.Projects == nil {\n\t\t\treturn Caller{}, ErrNotASession\n\t\t}\n", "", READ, REFUSES),
 ("principal-forgets-the-loss", C+"principal.go", "c.ProjectScope, c.NamedProjects(), c.ReadOnly", "c.ProjectScope, c.Projects, c.ReadOnly", READ, KEEPS),
 ("principal-forgets-the-loss-at-the-listener", C+"principal.go", "c.ProjectScope, c.NamedProjects(), c.ReadOnly", "c.ProjectScope, c.Projects, c.ReadOnly", LSTN, "TestTheHandoverGateHandsOverOnly"),
 ("dispatch-asks-for-the-effective-projects", "cmd/dispatch/startup_auth.go", "\t\tServesReadOnly:    true,\n", "\t\tAsksCurrentProjects: true,\n\t\tServesReadOnly:    true,\n", CMD, "TestDispatchNeverAsksTheBrokerForTheEffectiveProjects"),
 ("sockets-compare-nothing", D+"broker_token.go", "requireSameBrokerActor(caller, kept.Admitted())", "func(ciphertoken.Caller) error { return nil }(caller)", WALK, SOCKETS),
 ("create-v1-without-its-hook", D+"route_api_v1_issues+post.go", "AuthorizeStoredSuccess: (*core.Server).AuthorizeStoredIssue,", "", WALK, CREATE),
 ("create-v2-without-its-hook", D+"route_api_v2_issues+post.go", "AuthorizeStoredSuccess: s.AuthorizeStoredIssue,", "", WALK, CREATE),
 ("result-check-skips-a-lost-token", D+"results.go", "if !caller.Tied() {", "if caller.Key() == \"\" {", WALK, SECOND),
 ("retraction-skips-a-lost-token", D+"results_retract.go", "if !caller.Tied() {", "if caller.Key() == \"\" {", WALK, SECOND),
 ("create-skips-a-lost-token", D+"core/issue_create.go", "if caller.Tied() && !access.CredentialCovers(ListedCredential(ctx, caller), project, private)", "if caller.Key() != \"\" && !access.CredentialCovers(ListedCredential(ctx, caller), project, private)", WALK, LOCKS),
 ("parent-skips-a-lost-token", D+"core/issue_parent.go", "(caller.Tied() && !access.CredentialCovers(ListedCredential(ctx, caller), parentProject, parentPrivate))", "(caller.Key() != \"\" && !access.CredentialCovers(ListedCredential(ctx, caller), parentProject, parentPrivate))", WALK, LOCKS),
 ("blocked-by-skips-a-lost-token", D+"core/issue_parent.go", "if targetProject != project && caller.Tied() &&", "if targetProject != project && caller.Key() != \"\" &&", WALK, LOCKS),
]
wanted = sys.argv[1:]
missed = 0
for name, path, old, new, package, test in faults:
    if wanted and name not in wanted: continue
    text = open(root + path).read()
    if text.count(old) != 1:
        print(f"### {name}: the fault does not apply ({text.count(old)} places)"); missed += 1; continue
    open(root + path, "w").write(text.replace(old, new))
    ran = subprocess.run(["go", "test", "-tags", "testhooks", "-count=1", "-timeout", "20m", "-run", test, package], cwd=root, capture_output=True, text=True)
    open(root + path, "w").write(text)
    out = ran.stdout + ran.stderr
    lines = [l.strip()[:420] for l in out.splitlines() if re.search(r"_test\.go:\d+:", l)]
    built = "build failed" not in out and "[setup failed]" not in out
    caught = ran.returncode != 0 and built and bool(lines)
    missed += not caught
    print(f"### {name}: {'CAUGHT' if caught else 'NOT CAUGHT'} by {test} (exit {ran.returncode}, {len(lines)} lines)")
    for l in (lines[:14 if package == RULE else 2] if caught else out.splitlines()[-12:]): print("    " + l)
    sys.stdout.flush()
print(f"=== {missed} of {len(wanted) or len(faults)} not caught"); sys.exit(1 if missed else 0)
PY
