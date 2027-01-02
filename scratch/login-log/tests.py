import re, sys
root = sys.argv[1] + "/packages/envoy/"
def edit(path, *pairs):
    p = root + path
    s = open(p).read()
    for old, new in pairs:
        assert s.count(old) == 1, (path, s.count(old), old)
        s = s.replace(old, new)
    open(p, "w").write(s)
N = "internal/cipher/natscallout/"
p = root + N + "decision_log.go"
s = open(p).read()
s = re.sub(r"(?m)^//.*\n", "", s)
open(p, "w").write(s)
ROW = """	type refusalRow struct {
		name   string
		deps   Deps
		ctx    context.Context
		req    Request
		label  string
		reason string
	}
"""
edit(N + "decide_test.go",
("func TestRefusals(t *testing.T) {\n\tt.Parallel()\n", ROW.replace("\n\t", "\n")[1:] + "\nfunc refusals(t *testing.T) []refusalRow {\n\tt.Helper()\n"),
(ROW, ""),
("""labelNotASession, "token is no session's credential"})
	}
	for _, row := range rows {
""", """labelNotASession, "token is no session's credential"})
	}
	return rows
}

func TestRefusals(t *testing.T) {
	t.Parallel()
	for _, row := range refusals(t) {
"""))
edit(N + "refusal_log_test.go",
("""	entered  chan struct{}
	once     sync.Once
	released chan struct{}
}""", """	entered  chan struct{}
	once     sync.Once
	released chan struct{}
	release  func()
}"""),
("""	return &writeGate{entered: make(chan struct{}), released: make(chan struct{})}
""", """	released := make(chan struct{})
	return &writeGate{entered: make(chan struct{}), released: released, release: sync.OnceFunc(func() { close(released) })}
"""),
("t.Cleanup(func() { close(g.released) })", "t.Cleanup(g.release)"))
edit(N + "callout_test.go", ("""func replicaLiveness(""", """func replicaLines(letIn, refused int) replicaOption {
	return func(rs *replicaSettings) { rs.maxLinesLetIn, rs.maxLinesRefused = letIn, refused }
}

func replicaLiveness("""))
edit("cmd/cipherd/nats_sets_sessions_test.go",
("""	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/testnats"
""", """	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/signinlog"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
"""),
("""				conn.Close()
				s.requireNotHere(t, p, s.otherThan(in), token)
			}
""", """				conn.Close()
				s.requireNotHere(t, p, s.otherThan(in), token)
			}
			s.awaitLinesOfSignIns(t, p, in, row.told, 2)
"""),
("""func TestEachSetLetsInItsOwnPaths(""", """func (s *setsStand) awaitLinesOfSignIns(t *testing.T, p pathSession, at letsIn, path string, count int) {
	t.Helper()
	want := map[string]any{"program": "cipher", "name": "session/" + p.name, "answer": signinlog.Yes, "path": path}
	testwait.Until(t, "the log's line of each sign-in of "+p.name+" at "+at.name, func() ([]map[string]any, bool) {
		var lines []map[string]any
		for _, broker := range s.brokers {
			for _, record := range recordsWith(broker.Log(), signinlog.Message, nil) {
				line, _ := record[signinlog.Member].(map[string]any)
				hub, _ := line["hub"].(string)
				if carries(line, want) && (hub == "native") == (at == s.newServers()) {
					lines = append(lines, line)
				}
			}
		}
		return lines, len(lines) == count
	})
}

func TestEachSetLetsInItsOwnPaths("""))
# BUILD
p = root + N + "BUILD.bazel"
s = open(p).read()
s = s.replace('        "decide.go",\n', '        "decide.go",\n        "decision_log.go",\n', 1)
s = s.replace('        "decide_test.go",\n', '        "decide_test.go",\n        "decision_log_test.go",\n', 1)
s = s.replace('        "//packages/envoy/clock",\n        "//packages/envoy/internal/bus",\n', '        "//packages/envoy/clock",\n        "//packages/envoy/internal/buildversion",\n        "//packages/envoy/internal/bus",\n', 1)
s = s.replace('        "//packages/envoy/internal/cipher/sessionpath",\n        "//packages/envoy/internal/ciphertoken",\n', '        "//packages/envoy/internal/cipher/sessionpath",\n        "//packages/envoy/internal/cipher/signinlog",\n        "//packages/envoy/internal/ciphertoken",\n', 1)
s = s.replace('    data = glob(["testdata/**"]) + [\n        "//packages/envoy/scripts:lib/legacy', '    data = glob(["testdata/**"]) + [\n        "decide.go",\n        "//packages/envoy/scripts:lib/legacy', 1)
s = s.replace('DROPS = [\n    "TestABudget', 'DROPS = [\n    "TestABudget', 1)
s = s.replace('    "TestAClosingReplicaCountsWhatNatsDroppedSinceItsLastTick",\n', '    "TestAClosingReplicaCountsWhatNatsDroppedSinceItsLastTick",\n', 1)
s = s.replace('    "TestADeployedReplicaQueuesAHubRestartAndRefusesTheFloodPastIt",\n', '    "TestADeployedReplicaQueuesAHubRestartAndRefusesTheFloodPastIt",\n    "TestALogThatStandsStillHoldsUpNobody",\n', 1)
I = "            "
def branch(s, after, new):
    line = I + '"' + after + '",\n'
    return s.replace(line, line + I + '"' + new + '",\n')
s = branch(s, "//packages/envoy/internal/cipher/logindb", "//packages/envoy/internal/cipher/logmask")
s = branch(s, "//packages/envoy/internal/cipher/sessionpath", "//packages/envoy/internal/cipher/signinlog")
s = branch(s, "//packages/envoy/internal/contracts", "//packages/envoy/internal/logging")
open(p, "w").write(s)
p = root + "cmd/cipherd/BUILD.bazel"
s = open(p).read()
i = s.index('name = "cipherd_test"')
head, tail = s[:i], s[i:]
pat = re.compile(r'( +)"//packages/envoy/internal/cipher/sessionpath(/[a-z]+)?",\n(?! +"//packages/envoy/internal/cipher/sessionpath)')
print("cipherd deps lines", len(pat.findall(tail)))
tail = pat.sub(lambda m: m.group(0) + m.group(1) + '"//packages/envoy/internal/cipher/signinlog",\n', tail)
open(p, "w").write(head + tail)
