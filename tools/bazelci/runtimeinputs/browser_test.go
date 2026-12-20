package runtimeinputs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
)

const browserImage = "example/browser@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// browserFixture makes the checkout a shard job leaves before its run: the contracts it builds and
// the two generated files, a PostgreSQL directory and each tool, one of them a symlink to another.
// It also holds what a job built outside Bazel before this layout, a web dist and the stacks'
// binaries, which no identity may read.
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
		{"packages/contracts/dist/index.js", "contracts\n", 0o644},
		{"packages/contracts/generated/dispatch-api-v1/types.ts", "export {}\n", 0o644},
		{"packages/contracts/generated/dispatch-api-v1/openapi.json", "{\"openapi\":\"3.1.0\"}\n", 0o644},
		{"packages/dispatch/web/dist/index.html", "<html></html>\n", 0o644},
		{"packages/envoy/out/dispatch-e2e-broker/dispatch", "#!/bin/sh\necho dispatch\n", 0o755},
		{"pg/bin/postgres", "postgres\n", 0o755},
		{"pg/bin/initdb", "initdb\n", 0o755},
	} {
		writeFixture(t, root+"/"+file.name, file.contents, file.mode)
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
		Lane:             "full",
		Root:             root,
		Path:             root + "/tools",
		Image:            browserImage,
		ContainerOptions: "--user 1001 --ipc=host --init",
		PostgreSQLBin:    root + "/pg/bin",
	}
}

// browserIdentity is the service's images and settings as runtime-inputs browser prints them.
func browserIdentity(t *testing.T, b Browser) string {
	t.Helper()
	images, settings, err := BrowserService(b)
	if err != nil {
		t.Fatal(err)
	}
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

func TestBrowserServiceIsTheSameOnEveryLane(t *testing.T) {
	b := browserFixture(t)
	want := browserIdentity(t, b)
	for _, lane := range BrowserLanes {
		b.Lane = lane
		if got := browserIdentity(t, b); got != want {
			t.Errorf("lane %s reads other inputs than full:\n%s\nfull:\n%s", lane, got, want)
		}
	}
}

// The web dist and the stacks' binaries are Bazel outputs the targets declare. A copy a job left
// in the checkout is no input of the service, so its bytes, which carried each commit's stamp,
// move no key, and its absence is no error.
func TestBrowserServiceReadsNoBuildBazelMakes(t *testing.T) {
	b := browserFixture(t)
	want := browserIdentity(t, b)
	writeFixture(t, b.Root+"/packages/dispatch/web/dist/index.html", "<html>another commit</html>\n", 0o644)
	writeFixture(t, b.Root+"/packages/envoy/out/dispatch-e2e-broker/dispatch", "another build\n", 0o755)
	if got := browserIdentity(t, b); got != want {
		t.Errorf("a web dist or a binary in the checkout changed the identity:\n%s\nbefore:\n%s", got, want)
	}
	removeFixture(t, b.Root+"/packages/dispatch/web")
	removeFixture(t, b.Root+"/packages/envoy/out")
	if got := browserIdentity(t, b); got != want {
		t.Errorf("a checkout with no web dist and no binaries changed the identity:\n%s\nbefore:\n%s", got, want)
	}
}

func TestBrowserServiceFollowsEachInput(t *testing.T) {
	base := browserIdentity(t, browserFixture(t))
	for _, c := range []struct {
		name   string
		change func(t *testing.T, b *Browser)
	}{
		{"contracts", func(t *testing.T, b *Browser) {
			writeFixture(t, b.Root+"/packages/contracts/dist/index.js", "other contracts\n", 0o644)
		}},
		{"generated API types", func(t *testing.T, b *Browser) {
			writeFixture(t, b.Root+"/packages/contracts/generated/dispatch-api-v1/types.ts", "export const x = 1\n", 0o644)
		}},
		{"OpenAPI document", func(t *testing.T, b *Browser) {
			writeFixture(t, b.Root+"/packages/contracts/generated/dispatch-api-v1/openapi.json", "{}\n", 0o644)
		}},
		{"tool", func(t *testing.T, b *Browser) {
			writeFixture(t, b.Root+"/tools/weed", "#!/bin/sh\n# another weed\n", 0o755)
		}},
		{"PostgreSQL server", func(t *testing.T, b *Browser) {
			writeFixture(t, b.Root+"/pg/bin/postgres", "another postgres\n", 0o755)
		}},
		{"image", func(t *testing.T, b *Browser) { b.Image = strings.Replace(browserImage, "aaaa", "bbbb", 1) }},
		{"container options", func(t *testing.T, b *Browser) { b.ContainerOptions = "--user 1001" }},
	} {
		b := browserFixture(t)
		c.change(t, &b)
		if browserIdentity(t, b) == base {
			t.Errorf("a change to the %s left the identity as it was", c.name)
		}
	}
}

// The shard jobs' container names its image ghcr.io:443/… so that the runner pulls it with no
// login; the identity is the one the bare host gives, so no browser test's key moves with it.
func TestBrowserImageIsKeyedWithoutAnExplicitHTTPSPort(t *testing.T) {
	b := browserFixture(t)
	b.Image = "ghcr.io/cybermonklabs/legion/ci@sha256:" + strings.Repeat("a", 64)
	want := browserIdentity(t, b)
	b.Image = "ghcr.io:443/cybermonklabs/legion/ci@sha256:" + strings.Repeat("a", 64)
	if got := browserIdentity(t, b); got != want {
		t.Errorf("ghcr.io:443 gave another identity:\n%s\nghcr.io:\n%s", got, want)
	}
}

func TestBrowserServiceRefusesMissingInputs(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(t *testing.T, b *Browser)
		want   string
	}{
		{"unknown lane", func(t *testing.T, b *Browser) { b.Lane = "nightly" }, `unknown browser lane "nightly"`},
		{"obsolete lane", func(t *testing.T, b *Browser) { b.Lane = "references" }, `unknown browser lane "references": want full or pull-request`},
		{"missing contracts", func(t *testing.T, b *Browser) {
			removeFixture(t, b.Root+"/packages/contracts/dist")
		}, "browser runtime input is missing or empty: packages/contracts/dist"},
		{"missing OpenAPI document", func(t *testing.T, b *Browser) {
			removeFixture(t, b.Root+"/packages/contracts/generated/dispatch-api-v1/openapi.json")
		}, "packages/contracts/generated/dispatch-api-v1/openapi.json"},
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

func removeFixture(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
}
