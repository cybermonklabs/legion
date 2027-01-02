import sys, pathlib
root = pathlib.Path(sys.argv[1]); kit = pathlib.Path(sys.argv[0]).parent
def swap(path, pairs):
    p = root / path; s = p.read_text()
    for old, new in pairs:
        assert s.count(old) == 1, (path, s.count(old), old)
        s = s.replace(old, new)
    p.write_text(s)
E = "packages/envoy/"
swap(E + "internal/cipher/natslogin/BUILD.bazel", [
('''        "//packages/envoy/internal/cipher/store/storetest",
        "//packages/envoy/internal/metrics",
        "//packages/envoy/internal/testwait",
''', '''        "//packages/envoy/internal/cipher/store/storetest",
        "//packages/envoy/internal/logtest",
        "//packages/envoy/internal/metrics",
        "//packages/envoy/internal/testwait",
        "//packages/envoy/natsgrant",
''')])
swap(E + "internal/envoylogin/BUILD.bazel", [
('''        "program.go",
        "settings.go",
''', '''        "program.go",
        "programs.go",
        "settings.go",
'''),
('''        "//packages/envoy/internal/cipher/config",
        "//packages/envoy/internal/cipher/natslogin",
''', '''        "//packages/envoy/internal/cipher/config",
        "//packages/envoy/internal/cipher/identity/boot",
        "//packages/envoy/internal/cipher/identity/google",
        "//packages/envoy/internal/cipher/natscallout",
        "//packages/envoy/internal/cipher/natslogin",
'''),
('''    srcs = ["migrate_test.go"],
    services = ["postgres"],
    deps = [
        ":envoylogin",
        "//packages/envoy/internal/cipher/config",
''', '''    srcs = [
        "migrate_test.go",
        "programs_test.go",
    ],
    embed = [":envoylogin"],
    services = ["postgres"],
    deps = [
        "//packages/envoy/internal/cipher/config",
        "//packages/envoy/internal/cipher/identity",
        "//packages/envoy/internal/cipher/identity/google",
        "//packages/envoy/internal/cipher/identity/kubernetes",
'''),
('''        "//packages/envoy/internal/cipher/logindb",
''', '''        "//packages/envoy/internal/cipher/logindb",
        "//packages/envoy/internal/cipher/natscallout",
'''),
('''        "//packages/envoy/internal/logtest",
        "//packages/envoy/internal/testwait",
        "@com_github_jackc_pgx_v5//:pgx",
''', '''        "//packages/envoy/internal/logtest",
        "//packages/envoy/internal/metrics",
        "//packages/envoy/internal/testwait",
        "@com_github_jackc_pgx_v5//:pgx",
        "@com_github_nats_io_nkeys//:nkeys",
'''),
])
rows, _, when = (kit / "operate-rows.md").read_text().strip().partition("\n\n")
swap("docs/site/src/content/docs/broker/operate.md", [('''
## After a restore of the broker's database
''', '''
### Programs that sign in at `envoy-login`

`envoy-login` can let in programs that follow topics of Envoy, each with the token of its own service account.
Without the two settings below it lets none in. The broker has no such setting and lets none in either.

| Setting | Holds | Required |
| --- | --- | --- |
''' + rows + "\n\n" + when + '''

## After a restore of the broker's database
''')])
s = (root / E / "ARCHITECTURE.md").read_text()
at = s.index("- What a program needs to decide the hub's sign-ins has one place, `internal/cipher/natslogin`")
end = s.index("\n\n", at) + 2
(root / E / "ARCHITECTURE.md").write_text(s[:end] + (kit / "architecture.md").read_text().strip() + "\n\n" + s[end:])
(root / E / ".changes/unreleased/INFRA-9590-envoy-login-programs-Added-20270102-070000.yaml").write_text((kit / "fragment.yaml").read_text())
p = root / E / "internal/cipher/natscallout/decision_log_test.go"; s = p.read_text()
at = s.index("	unreadHold := service\n")
s = s[:at] + "	unreadPrograms := programs\n	unreadPrograms.Hold = holdUnknown.Hold\n" + s[at:]
rowsAt = s.index('		{name: "a token that was told another path"')
line = next(l for l in s.splitlines() if "deps: programs," in l and '"program"' in l and "refusedAs" not in l)
req = line[line.index("req: "):line.index(", want:")]
s = s[:rowsAt] + '		{name: "a program while the hold cannot be read", deps: unreadPrograms, ' + req + ', want: refusedAs("program", "hold_unknown")},\n' + s[rowsAt:]
p.write_text(s)
