package runtimeinputs

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
)

const browserImage = "example/browser@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// browserFixture makes the layout the old Python encoder (.github/scripts/
// dispatch-browser-runtime-inputs.py over runtime_inputs.py) read for the digests in
// TestBrowserServiceMatchesPython: the five programs with three different modes and a file
// beside them, a dashboard with a hidden directory, the contracts and the two generated files,
// the historical dashboard with its COMMIT, a PostgreSQL directory, and each tool, one of them
// a symlink to another.
func browserFixture(t *testing.T) Browser {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []struct {
		name, contents string
		mode           os.FileMode
	}{
		{"packages/envoy/out/dispatch-e2e-broker/dispatch", "#!/bin/sh\necho dispatch\n", 0o755},
		{"packages/envoy/out/dispatch-e2e-broker/dev-oidc-issuer", "issuer\n", 0o750},
		{"packages/envoy/out/dispatch-e2e-broker/broker", "broker\n", 0o755},
		{"packages/envoy/out/dispatch-e2e-broker/requestseed", "requestseed\n", 0o711},
		{"packages/envoy/out/dispatch-e2e-broker/natsd", "natsd\n", 0o755},
		{"packages/envoy/out/dispatch-e2e-broker/notes/readme.txt", "notes\n", 0o644},
		{"packages/dispatch/web/dist/index.html", "<html></html>\n", 0o644},
		{"packages/dispatch/web/dist/assets/app.js", "app\n", 0o644},
		{"packages/dispatch/web/dist/.vite/manifest.json", "{}\n", 0o644},
		{"packages/contracts/dist/index.js", "contracts\n", 0o644},
		{"packages/contracts/src/dispatch-api.generated.ts", "export {}\n", 0o644},
		{"packages/contracts/schemas/dispatch-openapi.json", "{\"openapi\":\"3.1.0\"}\n", 0o644},
		{"legacy/web/index.html", "legacy\n", 0o644},
		{"legacy/web/assets/old.js", "old\n", 0o644},
		{"legacy/COMMIT", "0123abcd\n", 0o644},
		{"pg/bin/postgres", "postgres\n", 0o755},
		{"pg/bin/initdb", "initdb\n", 0o755},
	} {
		writeFixture(t, root+"/"+file.name, file.contents, file.mode)
		// The mode is an input, so it is set exactly, whatever the umask.
		if err := os.Chmod(root+"/"+file.name, file.mode); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range browserTools {
		if name != "tail" {
			writeFixture(t, root+"/tools/"+name, "#!/bin/sh\n# "+name+"\n", 0o755)
		}
	}
	if err := os.Symlink("cat", root+"/tools/tail"); err != nil {
		t.Fatal(err)
	}
	return Browser{
		Lane:             "references",
		Root:             root,
		Path:             root + "/tools",
		Image:            browserImage,
		ContainerOptions: "--user 1001 --ipc=host --init",
		Connections:      100,
		LegacyDashboard:  root + "/legacy/web",
		PostgreSQLBin:    root + "/pg/bin",
	}
}

// browserLines writes the two values as runtime-inputs browser prints them.
func browserLines(t *testing.T, images, settings map[string]any) string {
	t.Helper()
	imagesJSON, err := inputidentity.Canonical(images)
	if err != nil {
		t.Fatal(err)
	}
	settingsJSON, err := inputidentity.Canonical(settings)
	if err != nil {
		t.Fatal(err)
	}
	return "images=" + string(imagesJSON) + "\nsettings=" + string(settingsJSON) + "\n"
}

func TestBrowserServiceMatchesPython(t *testing.T) {
	// The SHA-256 of what the old Python encoder appended to GITHUB_OUTPUT for this fixture, run
	// from its root with PATH its tools directory, CONNECTIONS=100, its PostgreSQL directory in
	// place of the image's and, on the full lane, DISPATCH_E2E_LEGACY_WEB_DIST its legacy/web.
	for lane, want := range map[string]string{
		"full":       "2a7c54b92ddacc936d601b11350c56e1262c001940f98a5b91b4a2f0dfe69c07",
		"references": "ccb92ae959bf020439ee1d02673cb4e043108a972ab20b636f4bcf645b978607",
	} {
		b := browserFixture(t)
		b.Lane = lane
		images, settings, err := BrowserService(b)
		if err != nil {
			t.Fatalf("%s: %v", lane, err)
		}
		lines := browserLines(t, images, settings)
		sum := sha256.Sum256([]byte(lines))
		if got := hex.EncodeToString(sum[:]); got != want {
			t.Errorf("%s: output sha256 %s, Python's %s; output:\n%s", lane, got, want, lines)
		}
		if !strings.HasPrefix(lines, `images={"dispatch-browser":"`+browserImage+`"}`+"\n") {
			t.Errorf("%s: images line %q", lane, lines)
		}
	}
}

func TestBrowserServiceLanesDifferOnlyInTheHistoricalDashboard(t *testing.T) {
	b := browserFixture(t)
	_, references, err := BrowserService(b)
	if err != nil {
		t.Fatal(err)
	}
	b.Lane = "pull-request"
	b.LegacyDashboard = ""
	_, pullRequest, err := BrowserService(b)
	if err != nil {
		t.Fatal(err)
	}
	if browserLines(t, nil, references) != browserLines(t, nil, pullRequest) {
		t.Error("the pull-request and references lanes read different inputs")
	}
}

func TestBrowserServiceRefusesMissingInputs(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(t *testing.T, b *Browser)
		want   string
	}{
		{"unknown lane", func(t *testing.T, b *Browser) { b.Lane = "nightly" }, `unknown browser lane "nightly"`},
		{"missing program", func(t *testing.T, b *Browser) {
			removeFixture(t, b.Root+"/packages/envoy/out/dispatch-e2e-broker/natsd")
		}, "browser executable is missing or not executable: packages/envoy/out/dispatch-e2e-broker/natsd"},
		{"program not executable", func(t *testing.T, b *Browser) {
			if err := os.Chmod(b.Root+"/packages/envoy/out/dispatch-e2e-broker/broker", 0o644); err != nil {
				t.Fatal(err)
			}
		}, "browser executable is missing or not executable: packages/envoy/out/dispatch-e2e-broker/broker"},
		{"empty dashboard", func(t *testing.T, b *Browser) {
			removeFixture(t, b.Root+"/packages/dispatch/web/dist")
			if err := os.Mkdir(b.Root+"/packages/dispatch/web/dist", 0o755); err != nil {
				t.Fatal(err)
			}
		}, "browser runtime input is missing or empty: packages/dispatch/web/dist"},
		{"missing contracts", func(t *testing.T, b *Browser) {
			removeFixture(t, b.Root+"/packages/contracts/dist")
		}, "browser runtime input is missing or empty: packages/contracts/dist"},
		{"missing OpenAPI document", func(t *testing.T, b *Browser) {
			removeFixture(t, b.Root+"/packages/contracts/schemas/dispatch-openapi.json")
		}, "dispatch-openapi.json"},
		{"full lane without the historical dashboard", func(t *testing.T, b *Browser) {
			b.Lane, b.LegacyDashboard = "full", ""
		}, "the full lane needs the historical dashboard's directory"},
		{"historical dashboard without COMMIT", func(t *testing.T, b *Browser) {
			b.Lane = "full"
			removeFixture(t, b.Root+"/legacy/COMMIT")
		}, "COMMIT"},
		{"missing tool", func(t *testing.T, b *Browser) { removeFixture(t, b.Root+"/tools/weed") }, "browser runtime tool is missing: weed"},
		{"missing PostgreSQL server", func(t *testing.T, b *Browser) {
			b.PostgreSQLBin = b.Root + "/pg/missing"
		}, "/pg/missing"},
	} {
		b := browserFixture(t)
		c.change(t, &b)
		images, settings, err := BrowserService(b)
		if err == nil || !strings.Contains(err.Error(), c.want) || images != nil || settings != nil {
			t.Errorf("%s: images %v, settings %v, error %v; want an error containing %q", c.name, images, settings, err, c.want)
		}
	}
}

func TestPermissionBitsKeepSpecialBits(t *testing.T) {
	path := t.TempDir() + "/program"
	writeFixture(t, path, "program\n", 0o755)
	if err := os.Chmod(path, 0o755|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	if mode, err := permissionBits(path); err != nil || mode != 0o1755 {
		t.Errorf("mode %o, error %v; want 1755", mode, err)
	}
}

func removeFixture(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
}
