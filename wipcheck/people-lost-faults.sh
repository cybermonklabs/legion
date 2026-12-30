#!/usr/bin/env bash
# people-lost-faults.sh [FAULT...]: each planted fault with the line of the test that catches it
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
timeout 120 go -C packages/envoy mod download 2>&1 | tail -1
exec python3 -I - "$@" <<'PY'
import subprocess, sys, os, re
root = os.getcwd() + "/packages/envoy/"
C, A, D = "internal/ciphertoken/", "internal/dispatch/access/", "internal/dispatch/api/"
READ, RULE, WALK, LSTN = "./internal/ciphertoken", "./internal/dispatch/access", "./internal/dispatch/api/tests/access", "./cmd/listener"
faults = [
 ("rule-without-the-omitted-names", D+"core/broker_token.go", "len(caller.Projects) == 0 && len(caller.OmittedProjects) > 0,", "len(caller.Projects) == 0,", WALK, "TestATokenThatNeverNamedAProjectIsAllowedWhatItWas"),
 ("deployment-check-ignores-the-loss", D+"core/project_scope.go", "token != nil && token.LostProjects && token.ProjectScope", "token != nil && false && token.ProjectScope", WALK, "TestALostProjectOpensNoRouteAndClosesNoneThatIsNotItsOwn"),
 ("tie-of-a-person-token", D+"core/project_scope.go", "token.LostProjects && token.ProjectScope == ciphertoken.ProjectScopeNamed", "token.LostProjects && token.ProjectScope != ciphertoken.ProjectScopeResults", WALK, "TestALostProjectOpensNoRouteAndClosesNoneThatIsNotItsOwn"),
 ("tie-covers-as-a-list-that-never-was", D+"core/project_scope.go", "access.Credential{Lost: true, Restricted: restricted}", "access.Credential{Restricted: restricted}", WALK, "TestALostProjectOpensNoRouteAndClosesNoneThatIsNotItsOwn"),
 ("service-alone-ignores-the-loss", D+"core/covered_repositories.go", "!TieOf(caller).Tied()", "len(caller.Credential.Projects) == 0", WALK, "TestALostProjectOpensNoRouteAndClosesNoneThatIsNotItsOwn"),
 ("omitted-project-in-the-actor", D+"core/broker_token.go", "\tif oneProject {\n\t\tproject := caller.Projects[0]\n\t\tactor.Project = &project\n\t}\n", "\tif oneProject {\n\t\tproject := caller.Projects[0]\n\t\tactor.Project = &project\n\t} else if len(caller.OmittedProjects) == 1 {\n\t\tactor.Project = &caller.OmittedProjects[0]\n\t}\n", WALK, "TestAnActorNamesNoProjectThatItsTokenLost"),
 ("a-loss-meets-an-empty-team-project", D+"core/project_scope.go", "return !tie.gone && tie.project == project", "return tie.project == project", WALK, "TestALostProjectIsNotTheEmptyTeamProjectOfARecord"),
 ("limited-member-only-where-named", A+"access.go", "actor.Credential.LostProjects,\n\t}", "actor.Credential.LostProjects && actor.Credential.ProjectScope == \"named\",\n\t}", WALK, "TestALimitedMembersTokenThatLostItsWholeListReachesNoProject"),
 ("go-rule-forgets-the-limited-member", A+"credential.go", "(cred.Lost || len(cred.Listed) > 0)", "len(cred.Listed) > 0", RULE, "TestTheListRuleIsOneInGoAndSQL|TestCredentialCoversDecidesOnlyPrivateProjects"),
 ("sql-forgets-the-limited-member", A+"access.go", "(viewer.listed or viewer.lost)", "viewer.listed", RULE, "TestTheListRuleIsOneInGoAndSQL"),
 ("argument-drops-the-loss", A+"access.go", "`json:\"lost\"`", "`json:\"-\"`", RULE, "TestTheListRuleIsOneInGoAndSQL"),
 ("alike-ignores-the-loss", A+"access.go", "a.Credential.LostProjects == b.Credential.LostProjects &&", "", RULE, "TestARunResolvesAlikeWithWhatItReadsAs"),
 ("reader-refuses-a-service-that-lost", C+"brokertoken.go", "len(answer.Projects) == 0 && len(answer.OmittedProjects) == 0 && !oauthwire", "len(answer.Projects) == 0 && !oauthwire", READ, "TestAnAnswerThatOmitsProjectsIsReadWithThem|TestAnAnswerIsRefusedWhereItsOmissionCannotBeTrue"),
 ("reader-takes-a-service-that-names-none", C+"brokertoken.go", "len(answer.Projects) == 0 && len(answer.OmittedProjects) == 0 && !oauthwire.AccountSubject.MatchString(answer.Service))", "len(answer.Projects) == 0 && len(answer.OmittedProjects) == 0 && false)", READ, "TestAnAnswerIsRefusedWhereItsOmissionCannotBeTrue"),
 ("reader-does-not-judge-the-whole-list", C+"brokertoken.go", "servesDelegation, servesDeploys); err != nil {", "servesDelegation, servesDeploys); err != nil && false {", READ, "TestAnAnswerIsRefusedWhereItsOmissionCannotBeTrue"),
 ("reader-takes-a-public-omission", C+"brokertoken.go", "(!named && oauthwire.BaseProjectScope(answer.ProjectScope) != ProjectScopePerson) ||\n", "", READ, "TestAnAnswerIsRefusedWhereItsOmissionCannotBeTrue"),
 ("reader-takes-an-unsorted-omission", C+"brokertoken.go", " ||\n\t\t\toauthwire.ValidProjects(answer.OmittedProjects) != nil {", " {", READ, "TestAnAnswerIsRefusedWhereItsOmissionCannotBeTrue"),
 ("principal-forgets-the-loss", C+"principal.go", "withOmitted(c.Projects, c.OmittedProjects)", "withOmitted(c.Projects, nil)", READ, "TestATokenThatLostItsProjectKeepsItsPrincipal"),
 ("principal-forgets-the-loss-at-the-listener", C+"principal.go", "withOmitted(c.Projects, c.OmittedProjects)", "withOmitted(c.Projects, nil)", LSTN, "TestTheHandoverGateHandsOverOnly"),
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
    for l in (lines[:3] if caught else out.splitlines()[-12:]): print("    " + l)
    sys.stdout.flush()
print(f"=== {missed} of {len(wanted) or len(faults)} not caught"); sys.exit(1 if missed else 0)
PY
