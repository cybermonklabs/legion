import sys, pathlib
root = pathlib.Path(sys.argv[1]) / "packages/envoy"
def swap(path, pairs):
    p = root / path; s = p.read_text()
    for old, new in pairs:
        assert s.count(old) == 1, (path, s.count(old), old)
        s = s.replace(old, new)
    p.write_text(s)
def cut(path, first, after):
    p = root / path; s = p.read_text()
    assert s.count(first) == 1 and s.count(after) == 1, (path, first, after)
    i, j = s.index(first), s.index(after); assert i < j
    p.write_text(s[:i] + s[j:])

M = "internal/testnats/ownmail/mailservices/"
p = root / (M + "mailservices.go"); s = p.read_text(); i = s.index("\nfunc comparesTheLists("); p.write_text(s[:i])
swap(M + "mailservices.go", [
('''// Start makes the stores and starts both services on them, until the test ends. Of the projects, private alone is private.
func Start(t testing.TB, s Settings, private string) {
''', '''// Start makes the stores and starts both services on them, until the test ends, and the read service until stopReading is
// called. Of the projects, private alone is private.
func Start(t testing.TB, s Settings, private string) (stopReading func()) {
'''),
('''	comparesTheLists(t, s.Admin, js)
	reads := catchup.New(catchup.Values{NATSURLs: s.Servers, TokenFile: s.ReadToken, OldMailBytes: 1 << 30}, logs(t, "the read service"), clock.Real())
	ownmail.Run(t, "the read service", reads.Run, reads.Handler())
}
''', '''	ownmail.CompareLists(t, s.Admin)
	return Read(t, s, clock.Real())
}

// Read starts the read service with the clock c, on the stores that Start made, until stop is called or the test ends.
func Read(t testing.TB, s Settings, c clock.Clock) (stop func()) {
	t.Helper()
	reads := catchup.New(catchup.Values{NATSURLs: s.Servers, TokenFile: s.ReadToken, OldMailBytes: 1 << 30}, logs(t, "the read service"), c)
	return ownmail.Run(t, "the read service", reads.Run, reads.Handler())
}
'''),
('	"github.com/sjawhar/envoy/internal/catchup/stores"\n', ''),
('	"log/slog"\n	"strings"\n', '	"log/slog"\n'),
])
swap(M + "BUILD.bazel", [('        "//packages/envoy/internal/catchup/stores",\n', '')])

L = "cmd/envoy-follow/envoy_live_test.go"
cut(L, "func (e *envoy) makesTheStores(", "func accountOf(")
cut(L, "func (e *envoy) startsFanOut(", "func (e *envoy) passes(")
swap(L, [
('''	e.makesTheStores(t)
	e.letsIn(t, keys)
	e.startsFanOut(t)
	ownmail.CompareLists(t, e.admin)
	e.stopReading = e.startsTheReadService(t, clock.Real())
	return e
}
''', '''	e.letsIn(t, keys)
	e.stopReading = mailservices.Start(t, e.services(t, clock.Real()), privateProject)
	return e
}

func (e *envoy) services(t *testing.T, c clock.Clock) mailservices.Settings {
	t.Helper()
	_, fanOut := testnatscallout.ServiceToken(t, fanoutAccount, c.Now())
	_, reads := testnatscallout.ServiceToken(t, readAccount, c.Now())
	return mailservices.Settings{Servers: e.urls, Admin: e.admin, FanOutToken: fanOut, ReadToken: reads}
}
'''),
('''	e.stopReading = e.startsTheReadService(t, clocktest.Ahead(clock.Real(), d))
''', '''	later := clocktest.Ahead(clock.Real(), d)
	e.stopReading = mailservices.Read(t, e.services(t, later), later)
'''),
('	"github.com/sjawhar/envoy/internal/catchup"\n', ''),
('	"github.com/sjawhar/envoy/internal/fanout/service"\n', ''),
('	"github.com/sjawhar/envoy/internal/testnats/ownmail"\n', '	"github.com/sjawhar/envoy/internal/testnats/ownmail/mailservices"\n'),
])
swap("cmd/envoy-follow/BUILD.bazel", [
('        "//packages/envoy/internal/catchup",\n', ''),
('        "//packages/envoy/internal/fanout/service",\n', ''),
('        "//packages/envoy/internal/testnats/ownmail",\n', '        "//packages/envoy/internal/testnats/ownmail/mailservices",\n'),
])
