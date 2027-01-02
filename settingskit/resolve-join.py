"""usage: resolve-join.py <worktree> -- resolves the join of the two settings with INFRA-9351's part 6"""
import re, sys
root = sys.argv[1] + "/"
def sides(text):
    return re.compile(r"<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n", re.S), text
def resolve(path, choose):
    s = open(root + path).read()
    at = iter(range(100))
    s, n = re.subn(r"<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n", lambda m: choose(next(at), m[1], m[2]), s, flags=re.S)
    assert n and "<<<<<<<" not in s and ">>>>>>>" not in s, (path, n)
    open(root + path, "w").write(s)
    print(path, n)
def sets(at, ours, theirs):
    s = theirs.replace("calloutSettings(nats)", "calloutSettings(login.options)")
    return s
resolve("packages/envoy/internal/cipher/natslogin/sets.go", sets)
def build(at, ours, theirs):
    if "identity/google" in ours and not theirs.strip():
        return ours
    if "programs_test.go" in ours:
        line = '        "migrate_test.go",\n'
        assert theirs.count(line) == 1
        return theirs.replace(line, line + '        "programs_test.go",\n')
    assert not ours.strip(), ours
    return theirs
resolve("packages/envoy/internal/envoylogin/BUILD.bazel", build)
resolve("packages/envoy/internal/cipher/natscallout/testdata/mutants/nats-sets-start-waits-for-the-new-servers.patch", lambda at, ours, theirs: theirs)
guide = "docs/site/src/content/docs/broker/operate.md"
mine = []
def both(at, ours, theirs):
    assert ours.startswith("### Programs that sign in at `envoy-login`") and theirs.startswith("## A judge beside the broker")
    mine.append(ours.strip("\n"))
    return theirs
resolve(guide, both)
s = open(root + guide).read()
old = "Set them only once Cipher's own part of the login is off at each copy. Cipher lets no such program in, so while both answer, a program would get in at some tries and not at others."
new = "Leave both out while the program is a judge. Cipher lets no such program in, so the judge would differ from it at each sign-in of one, and that is no fault. Set them once Cipher's own part of the login is off at each copy: while both answer, a program would get in at some tries and not at others."
assert mine[0].count(old) == 1
section = mine[0].replace(old, new)
end = "\n## After a restore of the broker's database\n"
assert s.count(end) == 1
open(root + guide, "w").write(s.replace(end, "\n" + section + "\n" + end))
names = "packages/envoy/internal/envoylogin/settingnames/settingnames.go"
s = open(root + names).read()
if "ENVOY_LOGIN_PROGRAM_AGENT_ACCOUNTS" not in s:
    line = '\t\t"ENVOY_LOGIN_MODE",\n'
    assert s.count(line) == 1
    open(root + names, "w").write(s.replace(line, line + '\t\t"ENVOY_LOGIN_PROGRAM_AGENT_ACCOUNTS",\n\t\t"ENVOY_LOGIN_PROGRAM_GOOGLE_PROJECTS",\n'))
print("resolved")
p = root + "packages/envoy/internal/cipher/natslogin/sets_test.go"
s = open(p).read()
if "sets.answerNewServers(t.Context(), options, deps" in s:
    for a, b in (("\toptions := Options{\n", "\tlogin := &Login{options: Options{\n"), ('{"example-project"}},\n\t}\n', '{"example-project"}},\n\t}}\n'), ("&Login{options: options}, deps", "login, deps"), ("answerNewServers(t.Context(), options, deps", "answerNewServers(t.Context(), login, deps")):
        assert s.count(a) == 1, a
        s = s.replace(a, b)
    open(p, "w").write(s)
