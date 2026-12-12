package runtimeinputs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBrowserPreparedInputs(t *testing.T) {
	root := t.TempDir()
	workflow := "jobs:\n  shard:\n    container:\n      image: example/browser@sha256:" + strings.Repeat("a", 64) + "\n      options: --user 1001 --ipc=host --init\n  unrelated:\n    container:\n      image: example/unrelated\n"
	for _, name := range []string{"dispatch", "dev-oidc-issuer", "broker", "requestseed", "natsd"} {
		writeFixture(t, root+"/packages/envoy/out/dispatch-e2e-broker/"+name, "prepared "+name, 0o755)
	}
	for _, name := range []string{
		"packages/dispatch/web/dist/index.html", "packages/contracts/dist/index.js",
		"packages/contracts/src/dispatch-api.generated.ts", "packages/contracts/schemas/dispatch-openapi.json",
		"legacy/web/index.html", "legacy/COMMIT", "postgres/bin/postgres", "postgres/bin/initdb",
	} {
		writeFixture(t, root+"/"+name, "prepared "+name, 0o644)
	}
	writeFixture(t, root+"/.github/workflows/dispatch-browser.yaml", workflow, 0o644)
	for _, name := range []string{"node", "openssl", "weed", "wget", "timeout", "setsid", "env", "tee", "mkfifo", "awk", "tail", "cat", "tr", "cut", "basename", "date", "ls", "ps", "sleep"} {
		writeFixture(t, root+"/tools/"+name, "tool "+name, 0o755)
	}
	writeFixture(t, root+"/tools/weed", "\x7fELF weed", 0o755)
	writeFixture(t, root+"/library.so", "native dependency", 0o644)
	writeFixture(t, root+"/tools/ldd", "#!/bin/sh\nprintf '%s\\n' 'libfixture.so => "+root+"/library.so (0x1234)'\n", 0o755)
	host := Host{Path: root + "/tools"}
	prepared := Browser{Root: root, Lane: "full", LegacyWebDist: root + "/legacy/web", PostgreSQLBin: root + "/postgres/bin", Connections: "72"}
	compute := func(t *testing.T) (map[string]any, map[string]any) {
		t.Helper()
		images, settings, err := BrowserInputs(host, prepared)
		if err != nil {
			t.Fatal(err)
		}
		return images, settings
	}
	images, settings := compute(t)
	if images["dispatch-browser"] != "example/browser@sha256:"+strings.Repeat("a", 64) {
		t.Fatal("workflow image omitted")
	}
	projection := settings["dispatch-browser"].(map[string]any)
	if projection["container_options"] != "--user 1001 --ipc=host --init" {
		t.Fatal("workflow container options omitted")
	}
	before := identityOf(t, settings)
	imageID := identityOf(t, images)
	for _, unrelated := range []string{
		"  unrelated:\n    container: example/unrelated:latest\n",
		"  unrelated:\n    container:\n      image: example/changed\n      options: --user 2000\n",
		"",
	} {
		shard, _, _ := strings.Cut(workflow, "  unrelated:")
		writeFixture(t, root+"/.github/workflows/dispatch-browser.yaml", shard+unrelated, 0o644)
		otherImages, otherSettings := compute(t)
		if identityOf(t, otherImages) != imageID || identityOf(t, otherSettings) != before {
			t.Fatal("unrelated job container changed shard inputs")
		}
	}
	writeFixture(t, root+"/.github/workflows/dispatch-browser.yaml", workflow, 0o644)
	for _, name := range []string{
		"packages/envoy/out/dispatch-e2e-broker/dispatch", "packages/dispatch/web/dist/index.html", "packages/contracts/dist/index.js",
		"packages/contracts/src/dispatch-api.generated.ts", "packages/contracts/schemas/dispatch-openapi.json",
		"legacy/web/index.html", "legacy/COMMIT", "postgres/bin/postgres", "postgres/bin/initdb", "tools/node", "library.so",
	} {
		t.Run("mutation/"+name, func(t *testing.T) {
			previous := before
			path := filepath.Join(root, name)
			contents, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			writeFixture(t, path, string(contents)+" changed", 0o755)
			_, after := compute(t)
			before = identityOf(t, after)
			if before == previous {
				t.Fatal("prepared payload mutation omitted")
			}
		})
	}
	if err := os.Chmod(root+"/packages/envoy/out/dispatch-e2e-broker/dispatch", 0o711); err != nil {
		t.Fatal(err)
	}
	_, settings = compute(t)
	if identityOf(t, settings) == before {
		t.Fatal("executable mode omitted")
	}
	before = identityOf(t, settings)
	prepared.Connections = "73"
	_, settings = compute(t)
	if identityOf(t, settings) == before {
		t.Fatal("PostgreSQL connections omitted")
	}
	before = identityOf(t, settings)
	writeFixture(t, root+"/.github/workflows/dispatch-browser.yaml", strings.Replace(workflow, "--ipc=host", "--ipc=private", 1), 0o644)
	_, settings = compute(t)
	if identityOf(t, settings) == before {
		t.Fatal("container options mutation omitted")
	}
	prepared.Lane = "pull-request"
	_, settings = compute(t)
	before = identityOf(t, settings)
	writeFixture(t, root+"/legacy/COMMIT", "unrelated for pull-request", 0o644)
	_, settings = compute(t)
	if identityOf(t, settings) != before {
		t.Fatal("pull-request lane read full-only legacy payload")
	}
	prepared.Lane = "references"
	_, settings = compute(t)
	if identityOf(t, settings) != before {
		t.Fatal("references lane changed identical prepared inputs")
	}
	if err := os.Chmod(root+"/packages/envoy/out/dispatch-e2e-broker/dispatch", 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := BrowserInputs(host, prepared); err == nil {
		t.Fatal("accepted nonexecutable prepared binary")
	}
	if err := os.Chmod(root+"/packages/envoy/out/dispatch-e2e-broker/dispatch", 0o755); err != nil {
		t.Fatal(err)
	}
	prepared.Lane, prepared.LegacyWebDist = "full", ""
	if _, _, err := BrowserInputs(host, prepared); err == nil {
		t.Fatal("accepted full lane without its historical dashboard")
	}
	prepared.Lane, prepared.LegacyWebDist = "references", root+"/legacy/web"
	if err := os.Remove(root + "/packages/contracts/dist/index.js"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := BrowserInputs(host, prepared); err == nil {
		t.Fatal("accepted empty prepared contracts tree")
	}
	writeFixture(t, root+"/packages/contracts/dist/index.js", "restored contracts", 0o644)
	if err := os.Remove(root + "/tools/weed"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := BrowserInputs(host, prepared); err == nil {
		t.Fatal("accepted missing supplemental tool")
	}
}
