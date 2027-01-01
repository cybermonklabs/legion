#!/usr/bin/env bash
# people-nl4-red.sh [NAME...]: each new row without the code that it stands for. One line for each: RED name, or GREEN where the row passes without it
python3 - "$@" <<'X'
import pathlib, subprocess, sys
E = pathlib.Path("packages/envoy"); N = "natslayout/verify/native_rules.go"; R = "natslayout/reviewed/native.go"; H = "infra/gcp/clusteredhub.go"
V = ("./natslayout/verify/", "TestTheVerifierRefusesEachHoleAtNative/")
G = ("./gcp", "TestTheClusteredHubRendersTheLayoutStep/")
L = ("./natslayout/reviewed/", "TestEachFamilyHasItsRowAtNative/")
off = lambda c: (c, c.replace("if ", "if false && ", 1))
given = off("if program.given {")
rows = [
 (V, "one-login-writes-and-answers-where-it-hears", N, [('first == "*" || first == ">" {', 'first == "*" || first == ">" {\n\t\t\t\tif slices.ContainsFunc(o.grant.Subscribe, func(heard string) bool { return subjectUnder(entry, strings.Fields(heard)[0]) }) {\n\t\t\t\t\tcontinue\n\t\t\t\t}')]),
 (V, "a-program-sends-a-sessions-call", N, [off("if publishes(o.grant, service.calls) {")]),
 (V, "a-program-hears-a-sessions-call", N, [off("if hears(o.grant, service.calls) {")]),
 (V, "a-program-answers-a-session", N, [off("if publishes(o.grant, service.answers) {")]),
 (V, "a-crossing-that-is-missing", N, [off("if !slices.Contains(found, c) {")]),
 (V, "a-call-that-gets-one-answer-of-many", N, [(f"if !slices.Contains({l}, c) {{", f'if !slices.ContainsFunc({l}, func(w reviewed.NativeCrossing) bool {{\n\t\t\tif w.Answers != "" && c.Answers != "" {{\n\t\t\t\tw.Answers = c.Answers\n\t\t\t}}\n\t\t\treturn w == c\n\t\t}}) {{') for l in ("written", "found")]),
 (V, "a-user-that-changes-what-fan-out-keeps", "natslayout/verify/rules.go", [("\tfanoutStaticUser,\n", "")]),
 (V, "flow-control-without-the-create", "natslayout/verify/rules.go", [("func flowControlExport(j *judge) {\n\tif j.l.Step != natslayout.StepContainment && !j.onNewServers() {", "func flowControlExport(j *judge) {\n\tif j.l.Step != natslayout.StepContainment {")]),
 (L, "a-family-without-a-row", R, [('return fmt.Errorf("the family %s has no row", family.Pattern)', "continue")]),
 (L, "a-row-of-no-family", R, [('return fmt.Errorf("families.json does not name the family %s", row.Pattern)', "continue")]),
 (L, "exceptions-of-no-family", R, [('return fmt.Errorf("families.json does not name the family %s, which has exceptions", row.Pattern)', "continue")]),
 (("./core", "TestASessionHearsOnlyItsMailAtNative"), "", "natslayout/layout.go", [('\t\tnative.SessionInboxPrefix + "*.*." + native.RoleReplyToken + ".>",\n', "")]),
 (("./core", "TestEachProgramReachesItsStoresAtNative/"), "catchup-store-catchup-store", "natslayout/native.go", [("		return streamedResponse, nil", "		return Response{}, nil")]),
 (V, "old-mail-that-gets-one-copy-of-many", N, [(f"if !slices.Contains({l}, c) {{", f'if !slices.ContainsFunc({l}, func(w reviewed.NativeCrossing) bool {{\n\t\t\tif w.Answers != "" && c.Answers != "" {{\n\t\t\t\tw.Answers = c.Answers\n\t\t\t}}\n\t\t\treturn w == c\n\t\t}}) {{') for l in ("written", "found")]),
 (V, "the-read-service-pulls-from-every-reader-of-mail", N, [off("if !slices.Contains(written, c) {")]),
 (("./natslayout/", "TestAnUnknownStoreStopsTheNativeLayout/"), "a-store-whose-account-is-not-there", "natslayout/native.go", [("!slices.Contains(nativeStoreAccounts, st.account)", 'st.account == ""')]),
 (("./natsgrant/", "TestOperatorIsExactly"), "", "natsgrant/natsgrant.go", [("return operatorGrant(OperatorPhaseReleased, operatorReleased())", "return Operator(OperatorPhaseReleased)")]),
 (V, "a-session-hears-every-sessions-mail", N, [("case session != own:", 'case session != own && session != "*":')]),
 (V, "a-session-hears-another-session", N, [("case session != own:", 'case session != own && session == "*":')]),
 (V, "one-login-writes-and-answers-a-service", N, [("first == serversServiceReplies || ", "")]),

]
bad = 0
for (package, test), row, file, edits in rows:
    if sys.argv[1:] and not any(a in (row or test) for a in sys.argv[1:]): continue
    p = E / file; old = p.read_text(); s = old
    for a, b in edits:
        assert s.count(a) == 1, (row, a, s.count(a)); s = s.replace(a, b)
    p.write_text(s)
    try:
        cwd = E / "infra" if package in ("./gcp", "./core") else E
        r = subprocess.run(["go", "test", "-tags", "testhooks", "-count=1", "-v", "-timeout", "10m", "-run", "^" + (test + row).replace("/", "$/^") + "$", package], cwd=cwd, capture_output=True, text=True)
    finally:
        p.write_text(old)
    out = r.stdout + r.stderr; name = test + row; failed = f"--- FAIL: {name} " in out
    bad += not failed
    why = [l.strip() for l in out.splitlines() if "Error:" in l or "_test.go:" in l or "want" in l or ".go:" in l][:3]
    print("RED  " if failed else "GREEN", name, "|", " ".join(" ".join(why).split())[:420], flush=True)
print("rows that pass without their code:", bad); sys.exit(bad)
X
