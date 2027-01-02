import sys, pathlib
root = pathlib.Path(sys.argv[1]) / "packages/envoy"; kit = pathlib.Path(sys.argv[0]).parent
def swap(path, pairs):
    p = root / path; s = p.read_text()
    for old, new in pairs:
        assert s.count(old) == 1, (path, s.count(old), old)
        s = s.replace(old, new)
    p.write_text(s)
for name in ("programs.go", "programs_test.go"):
    (root / "internal/envoylogin" / name).write_text((kit / name).read_text())
swap("internal/envoylogin/settings.go", [
('''	HubKeys           HubKeys
	MetricsListenAddr string
}''', '''	HubKeys           HubKeys
	MetricsListenAddr string
	// Programs are whom the program lets in as programs that follow topics, and nil where it lets none in.
	Programs *natscallout.Programs
}'''),
('''	if err := natslogin.RefuseSettings(''', '''	if settings.Programs, err = loadPrograms(getenv, settings.Login.NATS.ServerNames != nil); err != nil {
		return Settings{}, err
	}
	if err := natslogin.RefuseSettings('''),
('''	"github.com/sjawhar/envoy/internal/cipher/natslogin"
''', '''	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
'''),
])
swap("internal/envoylogin/program.go", [('Log: log, Program: programName}', 'Log: log, Program: programName, Programs: settings.Programs}')])
