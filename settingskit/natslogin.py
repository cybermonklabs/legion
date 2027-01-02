import sys, pathlib
root = pathlib.Path(sys.argv[1]) / "packages/envoy/internal/cipher/natslogin"
def swap(path, pairs):
    p = root / path; s = p.read_text()
    for old, new in pairs:
        assert s.count(old) == 1, (path, s.count(old), old)
        s = s.replace(old, new)
    p.write_text(s)
swap("login.go", [("""	// Program is the name that this program's decisions have in the log.
	Program string
}""", """	// Program is the name that this program's decisions have in the log.
	Program string
	// Programs are the programs that may sign in by themselves, and nil lets none in. The broker leaves it out.
	Programs *natscallout.Programs
}""")])
swap("sets.go", [
("""func calloutSettings(nats config.NATSCallout) natscallout.Settings {
	return natscallout.Settings{""", """func calloutSettings(options Options) natscallout.Settings {
	nats := options.NATS
	return natscallout.Settings{"""),
("""		WakeReaders: nats.WakeReaders,
	}
}""", """		WakeReaders: nats.WakeReaders, Programs: options.Programs,
	}
}"""),
("natscallout.Start(ctx, calloutSettings(nats), deps)", "natscallout.Start(ctx, calloutSettings(login.options), deps)"),
("go s.answerNewServers(ctx, nats, OnNewServers(deps), answering)", "go s.answerNewServers(ctx, login.options, OnNewServers(deps), answering)"),
("""func (s *Sets) answerNewServers(ctx context.Context, nats config.NATSCallout, deps natscallout.Deps, answering func()) {
	settings := calloutSettings(nats)
""", """func (s *Sets) answerNewServers(ctx context.Context, options Options, deps natscallout.Deps, answering func()) {
	nats, settings := options.NATS, calloutSettings(options)
"""),
])
swap("sets_test.go", [("""import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/natscallout"
)
""", """import (
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/natsgrant"
)
""")])
p = root / "sets_test.go"
p.write_text(p.read_text() + '''
func TestTheProgramsReachTodaysServersAndTheNewOnes(t *testing.T) {
	t.Parallel()
	const refused = "no account is named that agents' pods run as"
	options := Options{
		NATS:     config.NATSCallout{Protected: &natsgrant.ProtectedConsumers{}},
		Programs: &natscallout.Programs{GoogleProjects: []string{"example-project"}},
	}
	written := &logtest.Buffer{}
	deps := natscallout.Deps{Log: slog.New(slog.NewTextHandler(written, nil))}
	answering := func() { t.Error("the login answers") }

	sets := new(Sets)
	err := sets.Start(t.Context(), &Login{options: options}, deps, answering, func(error) {})
	if err == nil || !strings.Contains(err.Error(), refused) {
		t.Errorf("the start at today's servers: %v, want an error with %q", err, refused)
	}
	sets.answerNewServers(t.Context(), options, deps, answering)
	if !strings.Contains(written.String(), refused) {
		t.Errorf("the start at the new servers wrote %q, want %q in it", written, refused)
	}
}
''')
