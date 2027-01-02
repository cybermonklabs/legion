import re, sys, pathlib
root = pathlib.Path(sys.argv[1]) / "packages/envoy"
def conflict(path, pick):
    p = root / path; s = p.read_text(); n = 0
    def one(m):
        nonlocal n
        n += 1
        return pick(n, m.group(1), m.group(2))
    s = re.sub(r"<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n", one, s, flags=re.S)
    assert "<<<<<<<" not in s
    p.write_text(s)
    print(path, n)
ours = lambda n, a, b: a
theirs = lambda n, a, b: b
conflict("cmd/cipherd/BUILD.bazel", lambda n, a, b: {1: '        "program_records_check.go",\n', 2: '        "//packages/envoy/natslayout",\n'}.get(n, b))
conflict("cmd/cipherd/connection_cut.go", lambda n, a, b: "func endRoutes(cfg config.NATSCallout, identities identityboot.Settings, login *natslogin.Database) api.NATSEnds {\n")
conflict("cmd/cipherd/main.go", lambda n, a, b: b.replace("endRoutes(cfg.NATS, login.Database)", "endRoutes(cfg.NATS, cfg.Identity, login.Database)"))
conflict("internal/cipher/natscallout/BUILD.bazel", ours)
conflict("internal/cipher/natscallout/decision_log_test.go", ours)
conflict("internal/cipher/natslogin/sets.go", theirs)
conflict("internal/cipher/signinlog/signinlog.go", ours)
