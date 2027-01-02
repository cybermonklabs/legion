import sys, pathlib
root = pathlib.Path(sys.argv[1]) / "packages/envoy/internal/cipher"
def swap(path, pairs):
    p = root / path
    text = p.read_text()
    for old, new in pairs:
        assert text.count(old) == 1, (path, text.count(old), old)
        text = text.replace(old, new)
    p.write_text(text)
swap("natscallout/BUILD.bazel", [(
'''<<<<<<< HEAD
        "//packages/envoy/infra/core:testdata/authorization-native.golden",
=======
        "decide.go",
>>>>>>> f25462c1fe5395ba376a666bafbd3cb9bcf02f17
''', '''        "decide.go",
        "//packages/envoy/infra/core:testdata/authorization-native.golden",
''')])
swap("natscallout/metrics.go", [("(session, service, clickhouse, none)", "(session, service, clickhouse, program, none)")])
swap("signinlog/signinlog.go", [
    ("// session, service, clickhouse or none", "// session, service, clickhouse, program or none"),
    ("// the user that a service asked for, where it was let in", "// the user that a service or a program asked for, where it was let in"),
])
swap("natscallout/decision_log_test.go", [
    ("labelPathAnotherList, labelServiceEnded, labelPathNotHere, labelNoAccount,\n", "labelPathAnotherList, labelServiceEnded, labelPathNotHere, labelNoAccount, labelProgram,\n"),
    ('''	unreadHold := service
''', '''	programs := service
	programs.programs, programs.ServiceToken = examplePrograms(), serviceTokens(map[string]platformToken{
		signedFor(t, programCluster, programAccount): {account: programAccount, issued: now, expiry: now.Add(time.Hour)},
		signedFor(t, programCluster, agentAccount):   {account: agentAccount, issued: now, expiry: now.Add(time.Hour)},
	})
	unreadHold := service
'''),
    ('''		{name: "let in: the operator", deps: service,''', '''		{name: "let in: a program", deps: programs, req: programRequest(signedFor(t, programCluster, programAccount)), want: letIn("program", natscred.ProgramUser, 600)},
		{name: "refused: an agent of a pod as a program", deps: programs, req: programRequest(signedFor(t, programCluster, agentAccount)), want: refusedAs("program", "program_not_admitted")},
		{name: "let in: the operator", deps: service,'''),
    ("	claims.UserNkey, claims.Server.ID = userKey, s.serverPublic\n", "	claims.UserNkey, claims.Server.ID, claims.Server.Tags = userKey, s.serverPublic, row.req.ServerTags\n"),
])
