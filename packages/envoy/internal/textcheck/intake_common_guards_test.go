package textcheck

import (
	"go/ast"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func intakeGuardFixture(t *testing.T, source string) (*ast.File, *sourcePackage) {
	t.Helper()
	at := writeFile(t, "fixture.go", source)
	var file *ast.File
	_, err := goFiles([]string{filepath.Dir(at)}, true, func(_ string, parsed *ast.File, _ *token.FileSet) { file = parsed })
	if err != nil {
		t.Fatal(err)
	}
	pkg := &sourcePackage{files: []sourceFile{{path: at, file: file}}, funcs: map[string]*funcDecl{}}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil {
			pkg.funcs[fn.Name.Name] = &funcDecl{decl: fn, file: file}
		}
	}
	return file, pkg
}

func TestTheIntakeCommonInventoriesFindTheirNamedFaults(t *testing.T) {
	t.Parallel()
	t.Run("private declarations", func(t *testing.T) {
		for _, row := range []struct{ source, want string }{
			{`package receiver; type Setting struct { Name, Description string }`, "private setting type"},
			{`package receiver; import boot "github.com/sjawhar/envoy/internal/serviceboot"; type Row = boot.Setting`, "private setting type"},
			{`package main; type Body struct { Status, Error string; Google, OIDC *bool }`, "private health type"},
			{"package main; type Body struct { State string `json:\"status\"`; Reason string `json:\"error\"` }", "private health type"},
			{`package main; import sig "os/signal"; func install() { sig.Notify(nil) }`, "private signal handler"},
			{`package main; func parsePort(s string) (int, error) { return 0, nil }`, "private port or duration parser"},
			{`package main; import "time"; func value(s string) { time.ParseDuration(s) }`, "private duration parse"},
			{`package main; import ("context"; "time"); func run(ctx context.Context, limit time.Duration, drain func(context.Context) error) error { return nil }`, "private drain runner"},
			// A hook-list parser and a delivery-processing Run are not common boot rules.
			{`package hooks; func Parse(data []byte) ([]string, error) { return nil, nil }`, ""},
			{`package processor; import "context"; type Processor struct{}; func (*Processor) Run(ctx context.Context) error { return nil }`, ""},
		} {
			file, _ := intakeGuardFixture(t, row.source)
			findings := privateBootDeclarations(file)
			if row.want == "" && len(findings) != 0 || row.want != "" && !strings.Contains(strings.Join(findings, "\n"), row.want) {
				t.Errorf("source %s: findings %q, want %q", row.source, findings, row.want)
			}
		}
	})
	t.Run("settings result", func(t *testing.T) {
		for _, row := range []struct {
			result string
			want   bool
		}{
			{"[]boot.Setting", true}, {"[]Setting", false}, {"[]receiver.Setting", false},
		} {
			file, pkg := intakeGuardFixture(t, `package receiver; import boot "github.com/sjawhar/envoy/internal/serviceboot"; func Settings() `+row.result+` { return nil }`)
			if got := sharedSettingsResult(file, pkg.funcs["Settings"].decl); got != row.want {
				t.Errorf("Settings() %s accepted=%t, want %t", row.result, got, row.want)
			}
		}
	})
	t.Run("installed JSON logger", func(t *testing.T) {
		for _, row := range []struct {
			body string
			want bool
		}{
			{`s.SetDefault(s.New(s.NewJSONHandler(nil, nil)))`, true},
			{`handler := s.NewJSONHandler(nil, nil); logger := s.New(handler).With("service", "intake"); s.SetDefault(logger)`, true},
			{`s.SetDefault(s.New(s.NewTextHandler(nil, nil)))`, false},
			{`_ = s.NewJSONHandler(nil, nil); s.SetDefault(s.Default())`, false},
		} {
			file, pkg := intakeGuardFixture(t, `package main; import s "log/slog"; func main() { `+row.body+` }`)
			fn := pkg.funcs["main"].decl
			got := false
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok && packageSelector(file, call.Fun, "log/slog", "SetDefault") {
					got = jsonLogger(file, fn, call.Args[0], call.Pos(), 0)
				}
				return true
			})
			if got != row.want {
				t.Errorf("%s: JSON default=%t, want %t", row.body, got, row.want)
			}
		}
	})
	t.Run("port parsing rather than parsing in general", func(t *testing.T) {
		for _, row := range []struct {
			body, helper string
			want         bool
		}{
			{`_, port, _ := n.SplitHostPort(address); _, _ = s.Atoi(port)`, "", true},
			{`_, port, _ := n.SplitHostPort(address); copy := port; _, _ = local(copy)`, `func local(value string) (int, error) { return s.Atoi(value) }`, true},
			{`_, port, _ := n.SplitHostPort(address); _, _ = boot.ParsePort("ENVOY_INTAKE_LISTEN", port)`, "", false},
			{`_, _ = s.ParseInt(address, 10, 64)`, "", false},
		} {
			file, pkg := intakeGuardFixture(t, `package receiver; import (n "net"; s "strconv"; boot "github.com/sjawhar/envoy/internal/serviceboot"); func read(address string) { `+row.body+` }; `+row.helper)
			got := len((sourcePackages{}).privatePortParses(pkg, file)) != 0
			if got != row.want {
				t.Errorf("%s: private port parse=%t, want %t", row.body, got, row.want)
			}
		}
	})
	t.Run("signal before bus from main", func(t *testing.T) {
		for _, row := range []struct {
			main, helper string
			want         bool
		}{
			{`boot.SignalContext(nil); b.Connect()`, "", true},
			{`b.Connect(); boot.SignalContext(nil)`, "", false},
			{`b.Connect()`, `func unused() { boot.SignalContext(nil) }`, false},
			{`run()`, `func run() { boot.SignalContext(nil); b.Connect() }`, true},
		} {
			_, pkg := intakeGuardFixture(t, `package main; import (boot "github.com/sjawhar/envoy/internal/serviceboot"; b "github.com/sjawhar/envoy/internal/bus"); func main() { `+row.main+` }; `+row.helper)
			got := (sourcePackages{}).signalBeforeBus(pkg, pkg.funcs["main"], map[*funcDecl]bool{})
			if got != row.want {
				t.Errorf("main {%s}, helper {%s}: signal before bus=%t, want %t", row.main, row.helper, got, row.want)
			}
		}
	})
	t.Run("drain limit", func(t *testing.T) {
		for _, seconds := range []string{"13", "30", "60"} {
			file, _ := intakeGuardFixture(t, `package processor; import "time"; const DrainLimit = `+seconds+` * time.Second`)
			decl := file.Decls[1].(*ast.GenDecl).Specs[0].(*ast.ValueSpec)
			got := durationConstant(file, decl.Values[0])
			if (got == 30*time.Second) != (seconds == "30") {
				t.Errorf("processor DrainLimit %s accepted as 30s: %s", seconds, got)
			}
		}
	})
}
