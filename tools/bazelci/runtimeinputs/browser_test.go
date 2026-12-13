package runtimeinputs

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestBrowserPreparedInputs(t *testing.T) {
	t.Run("profiles", testBrowserPreparedProfiles)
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
	digest := func(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }
	binaries, modes := map[string]string{}, map[string]any{}
	for _, name := range []string{"dispatch", "dev-oidc-issuer", "broker", "requestseed", "natsd"} {
		binaries[name], modes[name] = digest("prepared "+name), 0o755
	}
	artifacts := map[string]any{
		"binary_modes": modes, "binaries": binaries,
		"dashboard":        map[string]string{"index.html": digest("prepared packages/dispatch/web/dist/index.html")},
		"contracts":        map[string]string{"index.js": digest("prepared packages/contracts/dist/index.js")},
		"generated_api":    digest("prepared packages/contracts/src/dispatch-api.generated.ts"),
		"openapi":          digest("prepared packages/contracts/schemas/dispatch-openapi.json"),
		"legacy_dashboard": map[string]string{"index.html": digest("prepared legacy/web/index.html")},
		"legacy_commit":    digest("prepared legacy/COMMIT"),
	}
	wantTools := map[string]any{}
	for _, name := range []string{"node", "openssl", "weed", "wget", "timeout", "setsid", "env", "tee", "mkfifo", "awk", "tail", "cat", "tr", "cut", "basename", "date", "ls", "ps", "sleep"} {
		text, libraries := "tool "+name, map[string]string{}
		if name == "weed" {
			text, libraries = "\x7fELF weed", map[string]string{root + "/library.so": digest("native dependency")}
		}
		wantTools[name] = map[string]any{"bytes": digest(text), "libraries": libraries}
	}
	wantSettings := map[string]any{"dispatch-browser": map[string]any{
		"artifacts": identityOf(t, artifacts), "tools": wantTools,
		"container_options": "--user 1001 --ipc=host --init",
		"postgresql": map[string]any{
			"connections": json.Number("72"),
			"server_binaries": identityOf(t, map[string]string{
				"postgres": digest("prepared postgres/bin/postgres"), "initdb": digest("prepared postgres/bin/initdb"),
			}),
		},
	}}
	if !reflect.DeepEqual(settings, wantSettings) {
		t.Fatalf("shard projection changed:\n%#v\nwant:\n%#v", settings, wantSettings)
	}
	prepared.Profile = "shard"
	explicitImages, explicitSettings := compute(t)
	if !reflect.DeepEqual(images, explicitImages) || !reflect.DeepEqual(settings, explicitSettings) {
		t.Fatal("explicit shard profile changed the original projection")
	}
	prepared.Profile = ""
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

func browserPreparedProfileFixture(t *testing.T, profile string) (Host, Browser) {
	t.Helper()
	root := t.TempDir()
	for name, text := range map[string]string{
		"packages/dispatch/web/dist/index.html":            "dashboard",
		"packages/contracts/dist/index.js":                 "contracts",
		"packages/contracts/src/dispatch-api.generated.ts": "generated API",
		"packages/contracts/schemas/dispatch-openapi.json": "OpenAPI",
		"selected/dispatch":                                "static Dispatch", "selected/issuer": "static issuer", "selected/natsd": "static natsd",
		"browser/chrome": "browser", "browser/resources.pak": "browser resources",
		"native/library.so":     "native library",
		"postgres/bin/postgres": "PostgreSQL", "postgres/bin/initdb": "initdb", "postgres/bin/pg_ctl": "pg_ctl",
		"previous/web/index.html": "previous dashboard", "previous/COMMIT": "previous commit",
		"retained/web/index.html": "retained dashboard", "retained/COMMIT": "retained commit",
	} {
		writeFixture(t, root+"/"+name, text, 0o755)
	}
	writeFixture(t, root+"/.github/workflows/dispatch-browser.yaml",
		"jobs:\n  shard:\n    container:\n      image: example/unused-shard\n  alone:\n    container:\n      image: example/browser@sha256:"+strings.Repeat("a", 64)+"\n      options: --user 1001 --ipc=host --init\n", 0o644)
	writeFixture(t, root+"/image.json", `{"Id":"sha256:`+strings.Repeat("b", 64)+`","Architecture":"amd64","Os":"linux","Config":{"Env":["LANG=en_US.utf8","PGDATA=/data"],"Entrypoint":["docker-entrypoint.sh"],"Cmd":["postgres"],"User":"postgres","WorkingDir":"/"}}`, 0o644)
	writeFixture(t, root+"/version.json", `{"Version":"27.5.1","ApiVersion":"1.47","GitCommit":"engine-one","Os":"linux","Arch":"amd64"}`, 0o644)
	writeFixture(t, root+"/info.json", `{"ServerVersion":"27.5.1","Architecture":"x86_64","OSType":"linux","Driver":"overlay2","SecurityOptions":[],"Runtimes":{}}`, 0o644)
	writeFixture(t, root+"/bin/docker", "#!/bin/sh\ncase \"$1\" in\nimage) printf '['; /bin/cat '"+root+"/image.json'; printf ']' ;;\nversion) /bin/cat '"+root+"/version.json' ;;\ninfo) /bin/cat '"+root+"/info.json' ;;\n*) exit 9 ;;\nesac\n", 0o755)
	t.Setenv("PATH", root+"/bin")
	phases := []string{"default"}
	if profile == "multiprocess" {
		phases = []string{"two-builds", "multiprocess", "oidc"}
	}
	settings := map[string]any{}
	for _, phase := range phases {
		settings[phase] = map[string]any{
			"server_settings": []string{"max_connections=75", "pg_textsearch.compress_segments=off", "fsync=off"},
			"run":             map[string]any{"user": "postgres", "socket_mount": "stack-owned", "published_ports": []string{}},
		}
	}
	prepared := Browser{
		Root: root, Profile: profile, Connections: "72",
		DispatchBin: root + "/selected/dispatch", IssuerBin: root + "/selected/issuer", NATSD: root + "/selected/natsd",
		BrowserPaths: []string{root + "/browser", root + "/browser/chrome", root + "/browser/resources.pak"}, NativePaths: []string{root + "/native/library.so"},
		PostgreSQLBin: root + "/postgres/bin", PostgreSQLImage: "example/postgres@sha256:" + strings.Repeat("c", 64),
		PostgreSQLSettings: settings, PreviousWebDist: root + "/previous/web",
	}
	if !strings.HasSuffix(profile, "-alone") && profile != "chromium-bus" {
		prepared.PostgreSQLBin = ""
	} else {
		prepared.PostgreSQLImage = ""
	}
	return Host{Path: root + "/bin"}, prepared
}

func testBrowserPreparedProfiles(t *testing.T) {
	for _, profile := range []string{"chromium-alone", "chromium-bus", "firefox-alone", "webkit-alone", "multiprocess", "embedder", "ask-card"} {
		t.Run(profile, func(t *testing.T) {
			host, prepared := browserPreparedProfileFixture(t, profile)
			root := prepared.Root
			compute := func() string {
				t.Helper()
				images, settings, err := BrowserInputs(host, prepared)
				if err != nil {
					t.Fatal(err)
				}
				return identityOf(t, map[string]any{"images": images, "settings": settings})
			}
			baseline := compute()
			alone := strings.HasSuffix(profile, "-alone") || profile == "chromium-bus"
			consumed := []string{
				"selected/dispatch", "browser/chrome", "browser/resources.pak", "native/library.so",
				"packages/dispatch/web/dist/index.html", "packages/contracts/dist/index.js",
				"packages/contracts/src/dispatch-api.generated.ts", "packages/contracts/schemas/dispatch-openapi.json",
			}
			unused := []string{"unrelated/file", "native/unread.so", "selected/broker", "packages/envoy/out/dispatch-e2e-broker/broker", "bin/weed", "legacy/COMMIT"}
			if alone {
				consumed = append(consumed, "postgres/bin/postgres", "postgres/bin/initdb", "postgres/bin/pg_ctl", ".github/workflows/dispatch-browser.yaml")
				unused = append(unused, "image.json", "info.json")
			} else {
				consumed = append(consumed, "image.json", "version.json", "info.json")
				unused = append(unused, "postgres/bin/postgres", ".github/workflows/dispatch-browser.yaml")
			}
			if profile == "chromium-bus" {
				consumed = append(consumed, "selected/natsd")
			} else {
				unused = append(unused, "selected/natsd")
			}
			if profile == "multiprocess" {
				consumed = append(consumed, "selected/issuer", "previous/web/index.html", "previous/COMMIT")
			} else {
				unused = append(unused, "selected/issuer", "previous/web/index.html", "previous/COMMIT")
			}
			for _, name := range consumed {
				t.Run("mutation/"+name, func(t *testing.T) {
					path := root + "/" + name
					old, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					text := string(old) + " changed"
					switch name {
					case "image.json":
						text = strings.Replace(string(old), "PGDATA=/data", "PGDATA=/changed", 1)
					case "version.json":
						text = strings.Replace(string(old), "engine-one", "engine-two", 1)
					case "info.json":
						text = strings.Replace(string(old), "overlay2", "btrfs", 1)
					case ".github/workflows/dispatch-browser.yaml":
						text = strings.Replace(string(old), "--ipc=host", "--ipc=private", 1)
					}
					writeFixture(t, path, text, 0o755)
					if compute() == baseline {
						t.Fatal("consumed prepared bytes did not change the declaration")
					}
					writeFixture(t, path, string(old), 0o755)
					missing := filepath.Join(t.TempDir(), "removed-input")
					if err := os.Rename(path, missing); err != nil {
						t.Fatal(err)
					}
					images, settings, err := BrowserInputs(host, prepared)
					if restoreErr := os.Rename(missing, path); restoreErr != nil {
						t.Fatal(restoreErr)
					}
					if err == nil || images != nil || settings != nil {
						t.Fatal("missing consumed path produced a declaration")
					}
				})
			}
			if alone {
				path := root + "/.github/workflows/dispatch-browser.yaml"
				old, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				writeFixture(t, path, strings.Replace(string(old), strings.Repeat("a", 64), strings.Repeat("d", 64), 1), 0o644)
				if compute() == baseline {
					t.Fatal("alone image digest mutation omitted")
				}
				writeFixture(t, path, string(old), 0o644)
			} else {
				previous := prepared.PostgreSQLImage
				prepared.PostgreSQLImage = "example/postgres@sha256:" + strings.Repeat("d", 64)
				if compute() == baseline {
					t.Fatal("PostgreSQL reference digest mutation omitted")
				}
				prepared.PostgreSQLImage = previous
				path := root + "/image.json"
				old, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				writeFixture(t, path, strings.Replace(string(old), strings.Repeat("b", 64), strings.Repeat("e", 64), 1), 0o644)
				if compute() == baseline {
					t.Fatal("PostgreSQL platform digest mutation omitted")
				}
				writeFixture(t, path, string(old), 0o644)
			}
			for _, name := range unused {
				writeFixture(t, root+"/"+name, "unrelated bytes", 0o755)
			}
			if compute() != baseline {
				t.Fatal("unconsumed shard, historical or provider files changed the declaration")
			}
			prepared.Connections = "73"
			if compute() == baseline {
				t.Fatal("requested connections omitted")
			}
			prepared.Connections = "72"
			phase := "default"
			if profile == "multiprocess" {
				phase = "oidc"
			}
			native := prepared.PostgreSQLSettings[phase].(map[string]any)
			native["server_settings"] = []string{"max_connections=75", "pg_textsearch.compress_segments=on"}
			if compute() == baseline {
				t.Fatal("native server settings omitted")
			}
			native["server_settings"] = []string{"max_connections=75", "pg_textsearch.compress_segments=off", "fsync=off"}
			native["run"].(map[string]any)["user"] = "changed"
			if compute() == baseline {
				t.Fatal("native provider run settings omitted")
			}
		})
	}
	t.Run("retention", func(t *testing.T) {
		host, prepared := browserPreparedProfileFixture(t, "multiprocess")
		compute := func() string {
			t.Helper()
			images, settings, err := BrowserInputs(host, prepared)
			if err != nil {
				t.Fatal(err)
			}
			return identityOf(t, map[string]any{"images": images, "settings": settings})
		}
		absent := compute()
		if err := os.Symlink("retained", prepared.Root+"/retention"); err != nil {
			t.Fatal(err)
		}
		prepared.RetentionWebDist = prepared.Root + "/retention/web"
		present := compute()
		if present == absent {
			t.Fatal("retention transition omitted")
		}
		for _, name := range []string{"retained/web/index.html", "retained/COMMIT"} {
			path := prepared.Root + "/" + name
			old, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			writeFixture(t, path, string(old)+" changed", 0o755)
			if compute() == present {
				t.Fatal("retention symlink target mutation omitted")
			}
			writeFixture(t, path, string(old), 0o755)
		}
		if err := os.Remove(prepared.Root + "/retained/COMMIT"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := BrowserInputs(host, prepared); err == nil {
			t.Fatal("accepted a selected retention build without COMMIT")
		}
		prepared.RetentionWebDist = ""
		if compute() != absent {
			t.Fatal("absent retention required fabricated build bytes")
		}
	})
	t.Run("overlapping payload roots", func(t *testing.T) {
		host, prepared := browserPreparedProfileFixture(t, "ask-card")
		prepared.BrowserPaths = []string{prepared.Root + "/browser/chrome", prepared.Root + "/browser"}
		prepared.NativePaths = []string{prepared.Root + "/native/library.so", prepared.Root + "/native"}
		compute := func() string {
			t.Helper()
			_, settings, err := BrowserInputs(host, prepared)
			if err != nil {
				t.Fatal(err)
			}
			return identityOf(t, settings)
		}
		before := compute()
		writeFixture(t, prepared.Root+"/native/loaded.so", "new selected payload member", 0o644)
		if compute() == before {
			t.Fatal("overlapping directory omitted a payload member")
		}
	})
	t.Run("required metadata", func(t *testing.T) {
		for _, missing := range []string{"profile", "dispatch", "nonexecutable", "browser", "browser path", "native", "native path", "connections", "settings", "phase", "server settings", "run settings", "image", "engine", "engine metadata", "image defaults", "platform", "postgres", "natsd", "issuer", "previous"} {
			t.Run(missing, func(t *testing.T) {
				profile := "ask-card"
				if missing == "postgres" {
					profile = "chromium-alone"
				} else if missing == "natsd" {
					profile = "chromium-bus"
				} else if missing == "issuer" || missing == "previous" || missing == "phase" {
					profile = "multiprocess"
				}
				host, prepared := browserPreparedProfileFixture(t, profile)
				switch missing {
				case "profile":
					prepared.Profile = "unknown"
				case "nonexecutable":
					if err := os.Chmod(prepared.DispatchBin, 0o644); err != nil {
						t.Fatal(err)
					}
				case "browser path":
					prepared.BrowserPaths = []string{""}
				case "native path":
					prepared.NativePaths = []string{prepared.Root + "/missing"}
				case "dispatch":
					prepared.DispatchBin = ""
				case "browser":
					prepared.BrowserPaths = nil
				case "native":
					prepared.NativePaths = nil
				case "connections":
					prepared.Connections = "0"
				case "settings":
					prepared.PostgreSQLSettings = nil
				case "phase":
					delete(prepared.PostgreSQLSettings, "oidc")
				case "server settings":
					delete(prepared.PostgreSQLSettings["default"].(map[string]any), "server_settings")
				case "run settings":
					delete(prepared.PostgreSQLSettings["default"].(map[string]any), "run")
				case "image":
					prepared.PostgreSQLImage = ""
				case "engine":
					writeFixture(t, prepared.Root+"/version.json", "null", 0o644)
				case "engine metadata":
					writeFixture(t, prepared.Root+"/info.json", "{}", 0o644)
				case "image defaults":
					writeFixture(t, prepared.Root+"/image.json", `{"Id":"sha256:`+strings.Repeat("b", 64)+`","Architecture":"amd64","Os":"linux"}`, 0o644)
				case "platform":
					writeFixture(t, prepared.Root+"/image.json", `{"Id":"sha256:`+strings.Repeat("b", 64)+`","Config":{}}`, 0o644)
				case "postgres":
					prepared.PostgreSQLBin = ""
				case "natsd":
					prepared.NATSD = ""
				case "issuer":
					prepared.IssuerBin = ""
				case "previous":
					prepared.PreviousWebDist = ""
				}
				images, settings, err := BrowserInputs(host, prepared)
				if err == nil || images != nil || settings != nil {
					t.Fatal("missing required input produced a declaration")
				}
			})
		}
	})
}

func browserPreparedDiscoveredFixture(t *testing.T, profile string) (Host, Browser, string) {
	t.Helper()
	host, prepared := browserPreparedProfileFixture(t, profile)
	runtimeRoot, runtimeHost := fixtureBrowserRuntime(t, profile)
	host.Path += ":" + runtimeHost.Path
	t.Setenv("PATH", host.Path)
	prepared.DiscoverRuntime = true
	prepared.BrowserPaths, prepared.NativePaths = nil, nil
	if strings.HasSuffix(profile, "-alone") || profile == "chromium-bus" {
		support := prepared.Root + "/postgres/support"
		writeFixture(t, support+"/lib/vector.so", "native extension", 0o644)
		writeFixture(t, support+"/share/postgresql.conf.sample", "native defaults", 0o644)
		writeFixture(t, prepared.PostgreSQLBin+"/pg_config",
			"#!/bin/sh\ncase \"$1\" in\n--pkglibdir) printf '%s\\n' '"+support+"/lib' ;;\n--sharedir) printf '%s\\n' '"+support+"/share' ;;\n*) exit 2 ;;\nesac\n", 0o755)
	}
	return host, prepared, runtimeRoot
}

func TestBrowserPreparedDiscoveredInputs(t *testing.T) {
	for _, profile := range []string{"firefox-alone", "ask-card"} {
		t.Run(profile, func(t *testing.T) {
			host, prepared, runtimeRoot := browserPreparedDiscoveredFixture(t, profile)
			alone := strings.HasSuffix(profile, "-alone") || profile == "chromium-bus"
			compute := func() string {
				t.Helper()
				images, settings, err := BrowserInputs(host, prepared)
				if err != nil {
					t.Fatal(err)
				}
				return identityOf(t, map[string]any{"images": images, "settings": settings})
			}
			before := compute()
			writeFixture(t, runtimeRoot+"/selected/"+profile, "\x7fELF changed selected profile", 0o755)
			changed := compute()
			if changed == before {
				t.Fatal("discovered browser bytes did not reach the canonical browser outputs")
			}
			if alone {
				writeFixture(t, prepared.Root+"/postgres/support/share/postgresql.conf.sample", "changed native defaults", 0o644)
				if compute() == changed {
					t.Fatal("provider-selected PostgreSQL support bytes were omitted")
				}
			}
			if err := os.Remove(runtimeRoot + "/selected/" + profile); err != nil {
				t.Fatal(err)
			}
			if _, _, err := BrowserInputs(host, prepared); err == nil {
				t.Fatal("missing discovered browser payload produced canonical inputs")
			}
		})
	}
}

func TestBrowserPreparedSelectionCapture(t *testing.T) {
	host, prepared, runtimeRoot := browserPreparedDiscoveredFixture(t, "firefox-alone")
	output := filepath.Join(t.TempDir(), "selection.json")
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("LEGION_HOST_INPUTS_CAPTURE", "")
	t.Setenv("LEGION_HOST_INPUTS_BROWSER_SELECTION", output)
	t.Setenv("GITHUB_SHA", strings.Repeat("a", 40))
	t.Setenv("GITHUB_RUN_ID", "42")
	t.Setenv("GITHUB_RUN_ATTEMPT", "1")
	probes := filepath.Join(t.TempDir(), "probes")
	probePath := runtimeRoot + "/bin1/bun"
	probe, err := os.ReadFile(probePath)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, probePath, "#!/bin/sh\nprintf 'probe\\n' >> '"+probes+"'\n"+strings.TrimPrefix(string(probe), "#!/bin/sh\n"), 0o755)
	calls := 0
	compute := func(t *testing.T) (map[string]any, map[string]any) {
		t.Helper()
		images, settings, err := BrowserInputs(host, prepared)
		if err != nil {
			t.Fatal(err)
		}
		calls++
		data, err := os.ReadFile(probes)
		if err != nil || string(data) != strings.Repeat("probe\n", calls) {
			t.Fatalf("browser selection was not computed once per preparation: %q, %v", data, err)
		}
		return images, settings
	}
	images, settings := compute(t)
	unchanged := func(t *testing.T) {
		t.Helper()
		gotImages, gotSettings := compute(t)
		if !reflect.DeepEqual(gotImages, images) || !reflect.DeepEqual(gotSettings, settings) {
			t.Fatal("capture changed normal prepared browser inputs")
		}
	}
	absent := func(t *testing.T, path string) {
		t.Helper()
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("unexpected capture output at %q: %v", path, err)
		}
	}
	absent(t, output)
	t.Setenv("LEGION_HOST_INPUTS_CAPTURE", "1")
	for _, control := range []struct{ name, variable, value string }{
		{"absent Actions opt-in", "GITHUB_ACTIONS", ""},
		{"wrong Actions opt-in", "GITHUB_ACTIONS", "1"},
		{"absent capture opt-in", "LEGION_HOST_INPUTS_CAPTURE", ""},
		{"wrong capture opt-in", "LEGION_HOST_INPUTS_CAPTURE", "true"},
		{"absent output", "LEGION_HOST_INPUTS_BROWSER_SELECTION", ""},
		{"relative output", "LEGION_HOST_INPUTS_BROWSER_SELECTION", "selection.json"},
		{"missing head", "GITHUB_SHA", ""},
		{"invalid head", "GITHUB_SHA", strings.Repeat("x", 40)},
		{"missing run", "GITHUB_RUN_ID", ""},
		{"invalid run", "GITHUB_RUN_ID", "42\n"},
		{"missing attempt", "GITHUB_RUN_ATTEMPT", ""},
		{"invalid attempt", "GITHUB_RUN_ATTEMPT", "0"},
	} {
		t.Run(control.name, func(t *testing.T) {
			t.Setenv(control.variable, control.value)
			unchanged(t)
			absent(t, output)
			if control.name == "relative output" {
				absent(t, "selection.json")
			}
		})
	}
	for _, binding := range []struct{ head, run, attempt string }{
		{strings.Repeat("a", 40), "42", "1"},
		{strings.Repeat("b", 40), "43", "2"},
	} {
		t.Run("binding/"+binding.run, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "selection.json")
			t.Setenv("LEGION_HOST_INPUTS_BROWSER_SELECTION", path)
			t.Setenv("GITHUB_SHA", binding.head)
			t.Setenv("GITHUB_RUN_ID", binding.run)
			t.Setenv("GITHUB_RUN_ATTEMPT", binding.attempt)
			unchanged(t)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			want := map[string]any{
				"schema": "scratch-browser-selection-1", "profile": "firefox-alone",
				"head": binding.head, "run_id": binding.run, "run_attempt": binding.attempt,
				"runtime_identity": settings["dispatch-browser"].(map[string]any)["browser_runtime"],
				"browsers": []any{map[string]any{
					"project": "firefox-alone", "engine": "firefox",
					"executable": runtimeRoot + "/selected/firefox-alone", "directory": runtimeRoot + "/selected",
				}},
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("selection carrier = %#v, want %#v", got, want)
			}
			info, err := os.Stat(path)
			if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
				t.Fatalf("selection output is not a private regular file: %v, %v", info, err)
			}
		})
	}
	t.Run("no overwrite", func(t *testing.T) {
		writeFixture(t, output, "existing observation", 0o600)
		unchanged(t)
		data, err := os.ReadFile(output)
		if err != nil || string(data) != "existing observation" {
			t.Fatalf("existing output was changed: %q, %v", data, err)
		}
	})
	t.Run("no symlink overwrite", func(t *testing.T) {
		target := filepath.Join(t.TempDir(), "target")
		link := filepath.Join(t.TempDir(), "selection.json")
		writeFixture(t, target, "existing target", 0o600)
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		t.Setenv("LEGION_HOST_INPUTS_BROWSER_SELECTION", link)
		unchanged(t)
		data, err := os.ReadFile(target)
		if err != nil || string(data) != "existing target" {
			t.Fatalf("symlink target was changed: %q, %v", data, err)
		}
	})
	t.Run("observer I/O failure", func(t *testing.T) {
		parent := filepath.Join(t.TempDir(), "missing")
		t.Setenv("LEGION_HOST_INPUTS_BROWSER_SELECTION", filepath.Join(parent, "selection.json"))
		unchanged(t)
		absent(t, parent)
	})
	t.Run("explicit paths remain unobserved", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "selection.json")
		t.Setenv("LEGION_HOST_INPUTS_BROWSER_SELECTION", path)
		prepared.DiscoverRuntime = false
		prepared.BrowserPaths = []string{prepared.Root + "/browser"}
		prepared.NativePaths = []string{prepared.Root + "/native"}
		if _, _, err := BrowserInputs(host, prepared); err != nil {
			t.Fatal(err)
		}
		absent(t, path)
	})
}

func TestBrowserSelectionCaptureUnavailable(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("LEGION_HOST_INPUTS_CAPTURE", "1")
	t.Setenv("GITHUB_SHA", strings.Repeat("a", 40))
	t.Setenv("GITHUB_RUN_ID", "42")
	t.Setenv("GITHUB_RUN_ATTEMPT", "1")
	for _, control := range []struct {
		name  string
		value any
	}{
		{"missing runtime", nil},
		{"missing browsers", map[string]any{}},
		{"empty browsers", map[string]any{"browsers": []any{}}},
		{"unsupported browsers", map[string]any{"browsers": "firefox"}},
		{"missing browser", map[string]any{"browsers": []any{nil}}},
		{"incomplete browser", map[string]any{"browsers": []any{map[string]any{"engine": "firefox"}}}},
		{"unsupported engine", map[string]any{"browsers": []any{map[string]any{
			"project": "firefox-alone", "engine": "remote", "executable": "/payload/firefox", "directory": "/payload",
		}}}},
		{"relative executable", map[string]any{"browsers": []any{map[string]any{
			"project": "firefox-alone", "engine": "firefox", "executable": "firefox", "directory": "/payload",
		}}}},
		{"relative directory", map[string]any{"browsers": []any{map[string]any{
			"project": "firefox-alone", "engine": "firefox", "executable": "/payload/firefox", "directory": "payload",
		}}}},
		{"outside payload", map[string]any{"browsers": []any{map[string]any{
			"project": "firefox-alone", "engine": "firefox", "executable": "/other/firefox", "directory": "/payload",
		}}}},
		{"broad payload", map[string]any{"browsers": []any{map[string]any{
			"project": "firefox-alone", "engine": "firefox", "executable": "/payload/firefox", "directory": "/",
		}}}},
		{"missing project", map[string]any{"browsers": []any{map[string]any{
			"engine": "firefox", "executable": "/payload/firefox", "directory": "/payload",
		}}}},
		{"unencodable browser", map[string]any{"browsers": []any{map[string]any{
			"project": "firefox-alone", "engine": "firefox", "executable": "/payload/firefox", "directory": "/payload", "unsupported": make(chan int),
		}}}},
		{"oversized browser", map[string]any{"browsers": []any{map[string]any{
			"project": strings.Repeat("x", browserDiscoveryBytes), "engine": "firefox", "executable": "/payload/firefox", "directory": "/payload",
		}}}},
	} {
		t.Run(control.name, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "selection.json")
			t.Setenv("LEGION_HOST_INPUTS_BROWSER_SELECTION", output)
			captureBrowserSelection("firefox-alone", control.value, "v1:sha256:"+strings.Repeat("a", 64))
			if _, err := os.Lstat(output); !os.IsNotExist(err) {
				t.Fatalf("invalid selection produced a carrier: %v", err)
			}
		})
	}
}
