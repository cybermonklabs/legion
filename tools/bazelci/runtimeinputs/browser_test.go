package runtimeinputs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
)

const browserImage = "example/browser@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// browserFixture makes the machine a shard job runs on: a PostgreSQL directory and each tool, one
// of them a symlink to another, under root, which it returns beside the service's inputs. root
// also holds a checkout with what jobs built outside Bazel before this layout: the contracts bundle,
// the two generated files, a web dist and the stacks' binaries, which no identity may read.
func browserFixture(t *testing.T) (Browser, string) {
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
		{"packages/contracts/src/dispatch-api.generated.ts", "export {}\n", 0o644},
		{"packages/contracts/schemas/dispatch-openapi.json", "{\"openapi\":\"3.1.0\"}\n", 0o644},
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
		Path:             root + "/tools",
		Image:            browserImage,
		ContainerOptions: "--user 1001 --ipc=host --init",
		PostgreSQLBin:    root + "/pg/bin",
	}, root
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
	b, _ := browserFixture(t)
	want := browserIdentity(t, b)
	for _, lane := range BrowserLanes {
		b.Lane = lane
		if got := browserIdentity(t, b); got != want {
			t.Errorf("lane %s reads other inputs than full:\n%s\nfull:\n%s", lane, got, want)
		}
	}
}

// The web dist, the stacks' binaries, the contracts bundle and the generated API documents are
// Bazel outputs the targets declare. A copy a job left in the checkout is no input of the service,
// so its bytes, which carried each commit's stamp, move no key, and its absence is no error. The
// service runs from the checkout's root, as ci-leg.sh runs it, so a read of a path from its
// working directory, the way it read the contracts before the targets declared them, is caught.
func TestBrowserServiceReadsNoBuildBazelMakes(t *testing.T) {
	b, root := browserFixture(t)
	t.Chdir(root)
	want := browserIdentity(t, b)
	writeFixture(t, root+"/packages/dispatch/web/dist/index.html", "<html>another commit</html>\n", 0o644)
	writeFixture(t, root+"/packages/envoy/out/dispatch-e2e-broker/dispatch", "another build\n", 0o755)
	writeFixture(t, root+"/packages/contracts/dist/index.js", "other contracts\n", 0o644)
	writeFixture(t, root+"/packages/contracts/src/dispatch-api.generated.ts", "export const x = 1\n", 0o644)
	writeFixture(t, root+"/packages/contracts/schemas/dispatch-openapi.json", "{}\n", 0o644)
	if got := browserIdentity(t, b); got != want {
		t.Errorf("a build of the checkout changed the identity:\n%s\nbefore:\n%s", got, want)
	}
	removeFixture(t, root+"/packages")
	if got := browserIdentity(t, b); got != want {
		t.Errorf("a checkout with no builds changed the identity:\n%s\nbefore:\n%s", got, want)
	}
}

func TestBrowserServiceFollowsEachInput(t *testing.T) {
	base, _ := browserFixture(t)
	baseIdentity := browserIdentity(t, base)
	for _, c := range []struct {
		name   string
		change func(t *testing.T, b *Browser, root string)
	}{
		{"tool", func(t *testing.T, b *Browser, root string) {
			writeFixture(t, root+"/tools/weed", "#!/bin/sh\n# another weed\n", 0o755)
		}},
		{"PostgreSQL server", func(t *testing.T, b *Browser, root string) {
			writeFixture(t, root+"/pg/bin/postgres", "another postgres\n", 0o755)
		}},
		{"image", func(t *testing.T, b *Browser, root string) {
			b.Image = strings.Replace(browserImage, "aaaa", "bbbb", 1)
		}},
		{"container options", func(t *testing.T, b *Browser, root string) { b.ContainerOptions = "--user 1001" }},
	} {
		b, root := browserFixture(t)
		c.change(t, &b, root)
		if browserIdentity(t, b) == baseIdentity {
			t.Errorf("a change to the %s left the identity as it was", c.name)
		}
	}
}

// The shard jobs' container names its image ghcr.io:443/… so that the runner pulls it with no
// login; the identity is the one the bare host gives, so no browser test's key moves with it.
func TestBrowserImageIsKeyedWithoutAnExplicitHTTPSPort(t *testing.T) {
	b, _ := browserFixture(t)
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
		change func(t *testing.T, b *Browser, root string)
		want   string
	}{
		{"unknown lane", func(t *testing.T, b *Browser, root string) { b.Lane = "nightly" }, `unknown browser lane "nightly"`},
		{"obsolete lane", func(t *testing.T, b *Browser, root string) { b.Lane = "references" }, `unknown browser lane "references": want full or pull-request`},
		{"missing tool", func(t *testing.T, b *Browser, root string) { removeFixture(t, root+"/tools/weed") }, "browser runtime tool is missing: weed"},
		{"missing PostgreSQL server", func(t *testing.T, b *Browser, root string) {
			b.PostgreSQLBin = root + "/pg/missing"
		}, "/pg/missing"},
	} {
		b, root := browserFixture(t)
		c.change(t, &b, root)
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
