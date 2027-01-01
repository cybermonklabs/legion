#!/usr/bin/env bash
# people-lostnext8-faults.sh [FAULT...]: the same faults where #19316 put their code, with the line of the test that catches it
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
[ -d node_modules ] || bun install --frozen-lockfile 2>&1 | tail -1
exec python3 -I - "$@" <<'PY'
import subprocess, sys, os, re
D, T = "packages/envoy/internal/dispatch/api/", "./internal/dispatch/api/tests/"
STREAM, HEART = (T+"rest", "TestAnEventStreamEndsOnceItsCallersSignInDoes"), (T+"documents", "TestADocumentSocketHeartbeatRefusesABrokerTokenWithNoDecidedCaller")
def walk(name): return (T+"access", name)
WHO, CREATE, SECOND = walk("TestTheCallerReadsSayThatATokenLostItsProjectAndNotWhich"), walk("TestARepeatedCreateAnswersNoIssueOfALostProject"), walk("TestTheResultRoutesSecondChecksAnswerAPrivateCheckAsAMissingOne")
ACTOR = walk("TestAnActorNamesNoProjectThatItsTokenLost")
ROW = ("./internal/dispatch/store", "TestTheRowKeepsWhoUsedTheSessionWithoutAList")
USE, SIGHT = ("./internal/dispatch/store", "TestASessionUseRecordsItsProjectAndItsOnlyUser"), (T+"conversations", "TestAFullMemberFindsNoAgentWhoseTokenLostAPrivateProjectThatTheyAreNotOn")
STORE = "packages/envoy/internal/dispatch/store/session_use.go"
SAME = "if err := core.RequireSameBrokerActor(caller, admitted); err != nil {"
LOST = "core.TieOf(actor).Lost()"
faults = [
 ("whoami-tells-no-loss", D+"access/issue_assignee.go", "\t\tProjectLost:    "+LOST+",\n", "", WHO),
 ("me-tells-no-loss", D+"access/v2_me.go", "ProjectLost: "+LOST+", ", "", WHO),
 ("whoami-tells-the-loss-of-a-token-bound-to-none", D+"access/issue_assignee.go", LOST, "(actor.Credential != nil && len(actor.Credential.LostProjects) > 0)", WHO),
 ("me-tells-the-loss-of-a-token-bound-to-none", D+"access/v2_me.go", LOST, "(actor.Credential != nil && len(actor.Credential.LostProjects) > 0)", WHO),
 ("me-tells-the-loss-of-an-empty-list", D+"access/v2_me.go", LOST, "(actor.Project == nil)", WHO),
 ("streams-compare-nothing", D+"access/broker_token.go", SAME, "if err := core.RequireSameBrokerActor(caller, admitted); err != nil && socket {", STREAM),
 ("a-check-with-nothing-to-compare-stands", D+"access/broker_token.go", "\t} else if !found {\n\t\treturn core.ErrNoAdmittedCaller\n\t}\n", "\t} else if !found {\n\t\treturn nil\n\t}\n", HEART),
 ("sockets-compare-nothing", D+"access/broker_token.go", SAME, "if err := core.RequireSameBrokerActor(caller, admitted); err != nil && !socket {", walk("TestAnOpenSocketClosesOnce")),
 ("sockets-compare-only-a-whole-loss", D+"access/broker_token.go", SAME, "if err := core.RequireSameBrokerActor(caller, admitted); err != nil && core.BrokerSessionActor(caller).Credential.LostEveryProject() {", walk("TestAnOpenSocketClosesOnceItsPersonsTokenLostOneOfTwoProjects")),
 ("repeated-create-skips-its-check", D+"core/issue_create_read.go", "err = RequireCreateProject(r.Context(), s.Database(), writer, issue.Project)", "_ = RequireCreateProject(r.Context(), s.Database(), writer, issue.Project)", CREATE),
 ("a-lost-token-is-told-wrong-words", D+"core/project_scope.go", "return \"no project any more\"", "return \"project \" + tie.project", SECOND),
 ("no-kind-is-bound-to-its-list-but-results", D+"core/project_scope.go", "return projectScope == cipheroauth.ProjectScopeNamed || resultsOnly", "return resultsOnly", ACTOR),
 ("every-kind-is-bound-to-its-list", D+"core/project_scope.go", "return projectScope == cipheroauth.ProjectScopeNamed || resultsOnly", "return true", ACTOR),
 ("a-lost-list-counts-as-none", "packages/envoy/internal/dispatch/store/session_use.go", "cardinality($4::text[] || $6::text[]) = 0 as without_list", "cardinality($4::text[]) = 0 as without_list", ROW),
 ("the-proven-way-keeps-no-lost-project", D+"core/session_use.go", "use.Project, use.Broker = Deref(actor.Project), true", "use.Project, use.Broker, use.Lost = Deref(actor.Project), true, nil", SIGHT),
 ("the-named-way-keeps-no-lost-project", D+"core/session_use.go", "use.Projects, use.Lost = caller.Credential.Projects, caller.Credential.LostProjects", "use.Projects = caller.Credential.Projects", SIGHT),
 ("a-lost-project-places-its-agent", STORE, "use.Project, projects, use.Broker, lost)", "use.Project, append(projects, lost...), use.Broker, lost)", USE),
 ("a-standing-row-misses-a-loss", STORE, "or not held.target_project_keys @> excluded.target_project_keys", "or not held.target_project_keys @> $4::text[]", USE),
 ("a-loss-that-is-not-recorded-goes-on", "packages/envoy/internal/dispatch/access/recipient.go", "slices.Concat(use.Projects, use.Lost)", "slices.Concat(use.Projects)", ("./internal/dispatch/access", "TestAUseHasToBeRecordedOnlyWhereItsRecordHidesTheAgent")),
 ("a-token-of-another-project-gets-the-roles-rights", D+"issues/issuekit/issue_status_rights.go", "if err != nil || writer.CallerProject.Allows(step.Project) {", "if err != nil || writer.CallerProject.Allows(step.Project) || !writer.CallerProject.Lost() {", (T+"issuestate", "TestManagingArchitectKeepsItsRefusalsInAnUnlistedProjectWhenItsTokenIsNotForTheProject")),
 ("the-proven-way-takes-no-project", D+"core/session_use.go", "use.Project, use.Broker = Deref(actor.Project), true", "use.Broker = true", (T+"access", "TestTheCallerReadsSay|TestANamedTokenGives|TestAnUnrecordedSessionUse")),
 ("a-read-only-token-is-told-nothing", "packages/envoy-client/src/dispatch-commands/session.ts", "const projectSentence = projectLost\n", "const projectSentence = projectLost && !readOnly\n", None),
 ("a-read-only-token-is-told-of-writes", "packages/envoy-client/src/dispatch-commands/session.ts", "${readOnly ? \"\" : ", "${false ? \"\" : ", None),
 ("client-ignores-the-loss", "packages/envoy-client/src/dispatch-commands/session.ts", "identity.project_lost === true", "false", None),
]
wanted, missed = sys.argv[1:], 0
for name, path, old, new, test in faults:
    if wanted and name not in wanted: continue
    text = open(path).read()
    if text.count(old) != 1:
        print(f"### {name}: the fault does not apply ({text.count(old)} places)"); missed += 1; continue
    open(path, "w").write(text.replace(old, new))
    if test: ran = subprocess.run(["go", "test", "-tags", "testhooks", "-count=1", "-timeout", "15m", "-run", test[1], test[0]], cwd="packages/envoy", capture_output=True, text=True)
    else: ran = subprocess.run(["bun", "test", "--timeout", "20000", "-t", "dispatch_whoami", "src/__tests__/dispatch-execute.test.ts"], cwd="packages/envoy-client", capture_output=True, text=True, env={k: v for k, v in os.environ.items() if k not in ("AGENT", "CLAUDECODE")})
    open(path, "w").write(text)
    out = ran.stdout + ran.stderr
    lines = [l.strip()[:420] for l in out.splitlines() if re.search(r"_test\.go:\d+:|^\(fail\)|^error: expect", l) and "cloned from" not in l]
    caught = ran.returncode != 0 and "build failed" not in out and "[setup failed]" not in out and bool(lines)
    missed += not caught
    print(f"### {name}: {'CAUGHT' if caught else 'NOT CAUGHT'} by {test[1] if test else 'dispatch_whoami'} (exit {ran.returncode}, {len(lines)} lines)")
    for l in (lines[:3] if caught else out.splitlines()[-12:]): print("    " + l[:420])
    sys.stdout.flush()
print(f"=== {missed} of {len(wanted) or len(faults)} not caught"); sys.exit(1 if missed else 0)
PY
