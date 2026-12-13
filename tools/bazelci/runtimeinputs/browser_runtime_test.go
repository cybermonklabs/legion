package runtimeinputs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
)

func TestBrowserRuntimeLibraryReadsRespectRemainingBound(t *testing.T) {
	for _, test := range []struct {
		name      string
		first     string
		sibling   string
		nested    string
		limit     int64
		wantCache int
	}{
		{name: "oversized", first: "12345", limit: 8, wantCache: 1},
		{name: "cumulative", first: "1234", sibling: "5678", limit: 11, wantCache: 2},
		{name: "nested", first: "\x7fELF", sibling: "5678", nested: "1234", limit: 15, wantCache: 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, host := fixtureRunner(t)
			writeFixture(t, root+"/program", "\x7fELF", 0o755)
			writeFixture(t, root+"/first.so", test.first, 0o644)
			report := "first.so => " + root + "/first.so (0x1)\n"
			if test.sibling != "" {
				writeFixture(t, root+"/sibling.so", test.sibling, 0o644)
				report += "sibling.so => " + root + "/sibling.so (0x2)\n"
			}
			nestedReport := ""
			if test.nested != "" {
				writeFixture(t, root+"/nested.so", test.nested, 0o644)
				nestedReport = "nested.so => " + root + "/nested.so (0x3)\n"
			}
			writeFixture(t, root+"/bin1/ldd", "#!/bin/sh\ncase \"$1\" in\n'"+root+"/program') printf '%s' '"+report+"' ;;\n'"+root+"/first.so') printf '%s' '"+nestedReport+"' ;;\nesac\n", 0o755)
			r := newRunner(host)
			c := newBrowserClosure(r, 100, test.limit)
			if err := c.add(root+"/program", false); err == nil || !strings.Contains(err.Error(), "byte limit exceeded") {
				t.Fatalf("loader closure exceeded its remaining allowance: %v", err)
			}
			if len(r.digests) != test.wantCache {
				t.Fatalf("hashed %d files before refusal, want %d", len(r.digests), test.wantCache)
			}
			if _, cached := r.libraries[root+"/program"]; cached {
				t.Fatal("failed loader closure was cached as complete")
			}
		})
	}
}

func TestBrowserRuntimeLibraryCyclesReuseScanAndAccountAliases(t *testing.T) {
	for _, cached := range []bool{false, true} {
		for _, limit := range []int64{15, 16} {
			t.Run(fmt.Sprintf("cached=%t/bytes=%d", cached, limit), func(t *testing.T) {
				root, host := fixtureRunner(t)
				writeFixture(t, root+"/program", "\x7fELF", 0o755)
				writeFixture(t, root+"/library.so", "\x7fELF", 0o644)
				if err := os.Symlink("program", root+"/alias"); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(root+"/library.so", root+"/hardlink.so"); err != nil {
					t.Fatal(err)
				}
				writeFixture(t, root+"/bin1/ldd", "#!/bin/sh\nif [ -e \"$1.scanned\" ]; then printf 'repeated => not found\\n'; exit 1; fi\n: > \"$1.scanned\"\ncase \"$1\" in\n'"+root+"/program') printf 'library.so => "+root+"/library.so (0x1)\\nhardlink.so => "+root+"/hardlink.so (0x2)\\n' ;;\n'"+root+"/library.so'|'"+root+"/hardlink.so') printf 'program => "+root+"/alias (0x3)\\n' ;;\nesac\n", 0o755)
				r := newRunner(host)
				c := newBrowserClosure(r, 100, limit)
				if cached {
					if _, err := r.executableInputs(root + "/program"); err != nil {
						t.Fatal(err)
					}
				}
				err := c.add(root+"/program", false)
				if limit == 15 {
					if err == nil || !strings.Contains(err.Error(), "byte limit exceeded") {
						t.Fatalf("cached or hardlinked library bypassed logical byte accounting: %v", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if c.walk.bytes != 16 || len(c.files) != 4 || len(r.digests) != 2 || len(r.libraries) != 3 {
					t.Fatalf("closure bytes=%d files=%d digests=%d library sets=%d", c.walk.bytes, len(c.files), len(r.digests), len(r.libraries))
				}
				if c.links[root+"/alias"] == nil {
					t.Fatal("loader alias lost its symlink provenance")
				}
				for _, path := range []string{root + "/program", root + "/alias"} {
					inputs := c.files[path].(map[string]any)["runtime"].(map[string]any)
					if len(inputs["libraries"].(map[string]string)) != 2 {
						t.Fatalf("cycle retained an incomplete runtime library value for %s: %#v", path, inputs)
					}
				}
			})
		}
	}
}

func TestBrowserRuntimeLibraryContextsKeepCollisionsAndCyclesSeparate(t *testing.T) {
	root, host := fixtureRunner(t)
	writeFixture(t, root+"/shared.so", "\x7fELF shared plugin", 0o755)
	writeFixture(t, root+"/ambient/libcollision.so", "ambient library", 0o644)
	for _, name := range []string{"firefox", "gtk", "wpe"} {
		writeFixture(t, root+"/"+name+"/launcher", "#!/bin/sh\nexit 0\n", 0o755)
		writeFixture(t, root+"/"+name+"/libcollision.so", "\x7fELF "+name+" library", 0o644)
		if err := os.Symlink("../shared.so", root+"/"+name+"/plugin.so"); err != nil {
			t.Fatal(err)
		}
	}
	writeFixture(t, root+"/bin1/ldd", `#!/bin/sh
case "$1" in
  '`+root+`/shared.so')
    directory="${LD_LIBRARY_PATH:-`+root+`/ambient}"
    if [ ! -f "$directory/libcollision.so" ]; then
      printf 'libcollision.so => not found\n'
      exit 1
    fi
    printf 'libcollision.so => %s/libcollision.so (0x1)\n' "$directory"
    ;;
  '`+root+`/'*'/libcollision.so')
    printf 'shared.so => `+root+`/shared.so (0x2)\n'
    ;;
esac
`, 0o755)
	t.Setenv("LD_LIBRARY_PATH", "")
	compute := func() (*browserClosure, error) {
		r := newRunner(host)
		if _, err := r.executableInputs(root + "/shared.so"); err != nil {
			return nil, err
		}
		c := newBrowserClosure(r, 100, 1<<20)
		for _, name := range []string{"firefox", "gtk", "wpe"} {
			directory := root + "/" + name
			if err := c.loaderContext(directory, directory+"/launcher", directory); err != nil {
				return nil, err
			}
			if err := c.add(directory, false); err != nil {
				return nil, err
			}
		}
		return c, nil
	}
	closure, err := compute()
	if err != nil {
		t.Fatal(err)
	}
	contexts := closure.files[root+"/shared.so"].(map[string]any)["runtime_contexts"].(map[string]any)
	if len(contexts) != 3 {
		t.Fatalf("shared cyclic dependency retained %d loader contexts, want 3", len(contexts))
	}
	for _, name := range []string{"firefox", "gtk", "wpe"} {
		libraries := contexts[root+"/"+name+"/launcher"].(map[string]any)["libraries"].(map[string]string)
		if len(libraries) != 1 || libraries[root+"/"+name+"/libcollision.so"] == "" {
			t.Fatalf("%s reused another payload's colliding library: %#v", name, libraries)
		}
	}
	before := identityOf(t, closure.value())
	writeFixture(t, root+"/wpe/libcollision.so", "\x7fELF changed WPE library", 0o644)
	closure, err = compute()
	if err != nil || identityOf(t, closure.value()) == before {
		t.Fatalf("context-specific library bytes were omitted: %v", err)
	}
	before = identityOf(t, closure.value())
	writeFixture(t, root+"/gtk/launcher", "#!/bin/sh\nexit 2\n", 0o755)
	closure, err = compute()
	if err != nil || identityOf(t, closure.value()) == before {
		t.Fatalf("loader context source bytes were omitted: %v", err)
	}
	if err := os.Remove(root + "/wpe/libcollision.so"); err != nil {
		t.Fatal(err)
	}
	if _, err := compute(); err == nil || !strings.Contains(err.Error(), "unresolved runtime library") {
		t.Fatalf("missing library reused a successful colliding context: %v", err)
	}
}

func fixtureBrowserWebKitWrapper(order string) string {
	return "#!/bin/sh\n" + `MYDIR="$(dirname $(readlink -f $0))"` + "\n" +
		`export WEBKIT_EXEC_PATH="${MYDIR}/bin"` + "\n" +
		`export WEBKIT_INJECTED_BUNDLE_PATH="${MYDIR}/lib"` + "\n" +
		`export LD_LIBRARY_PATH="` + order + "\"\n" +
		`exec "${MYDIR}/bin/MiniBrowser" "$@"` + "\n"
}

func fixtureBrowserWebKit(t *testing.T, root string) browserRuntimePayload {
	t.Helper()
	directory := root + "/webkit"
	dispatcher := directory + "/pw_run.sh"
	writeFixture(t, dispatcher, `#!/bin/sh
SCRIPT_PATH="$(cd "$(dirname "$0")" ; pwd -P)"
MINIBROWSER_FOLDER="gtk";
if [ "$*" = "--headless" ]; then
  MINIBROWSER_FOLDER="wpe";
fi
MINIBROWSER="$SCRIPT_PATH/$MINIBROWSER_FOLDER/MiniBrowser"
exec "$MINIBROWSER" "$@"
`, 0o755)
	writeFixture(t, root+"/shared.so", "\x7fELF shared browser process", 0o755)
	writeFixture(t, root+"/ambient/libcollision.so", "\x7fELF ambient collision", 0o644)
	for _, name := range []string{"gtk", "wpe"} {
		base := directory + "/" + name
		writeFixture(t, base+"/MiniBrowser", fixtureBrowserWebKitWrapper("${MYDIR}/lib:${MYDIR}/sys/lib"), 0o755)
		for _, subdir := range []string{"lib", "sys/lib"} {
			writeFixture(t, base+"/"+subdir+"/libcollision.so", "\x7fELF "+name+" "+subdir+" library", 0o644)
		}
		if err := os.Mkdir(base+"/bin", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../../../shared.so", base+"/bin/MiniBrowser"); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"dirname", "readlink", "uname"} {
		writeFixture(t, root+"/bin1/"+name, "\x7fELF "+name, 0o755)
	}
	writeFixture(t, root+"/bin1/ldd", `#!/bin/sh
if [ "$1" = '`+root+`/shared.so' ]; then
  first="${LD_LIBRARY_PATH%%:*}/libcollision.so"
  second="${LD_LIBRARY_PATH#*:}/libcollision.so"
  if [ -f "$first" ]; then
    printf 'libcollision.so => %s (0x1)\n' "$first"
  elif [ -f "$second" ]; then
    printf 'libcollision.so => %s (0x2)\n' "$second"
  else
    printf 'libcollision.so => not found\n'
    exit 1
  fi
fi
`, 0o755)
	return browserRuntimePayload{
		Engine: "webkit", Directory: directory, Executable: dispatcher,
		LibraryDirectories: []string{directory + "/gtk", directory + "/wpe"},
	}
}

func TestBrowserRuntimeWebKitWrapperLibraryContexts(t *testing.T) {
	root, host := fixtureRunner(t)
	payload := fixtureBrowserWebKit(t, root)
	directory := payload.Directory
	t.Setenv("LD_LIBRARY_PATH", root+"/ambient")
	compute := func() (*browserClosure, error) {
		c := newBrowserClosure(newRunner(host), 200, 1<<20)
		if err := c.prepareBrowserPayload(payload); err != nil {
			return nil, err
		}
		if err := c.add(directory, false); err != nil {
			return nil, err
		}
		return c, nil
	}
	closure, err := compute()
	if err != nil {
		t.Fatal(err)
	}
	assertLibrary := func(c *browserClosure, name, subdir string) {
		t.Helper()
		source := directory + "/" + name + "/MiniBrowser"
		file := c.files[directory+"/"+name+"/bin/MiniBrowser"].(map[string]any)
		runtime := file["runtime_contexts"].(map[string]any)[source].(map[string]any)
		libraries := runtime["libraries"].(map[string]string)
		if len(libraries) != 1 || libraries[directory+"/"+name+"/"+subdir+"/libcollision.so"] == "" {
			t.Fatalf("%s resolved in another wrapper's loader context: %#v", name, libraries)
		}
	}
	assertLibrary(closure, "gtk", "lib")
	assertLibrary(closure, "wpe", "lib")
	before := identityOf(t, closure.value())
	writeFixture(t, directory+"/wpe/MiniBrowser", fixtureBrowserWebKitWrapper("${MYDIR}/sys/lib:${MYDIR}/lib"), 0o755)
	closure, err = compute()
	if err != nil {
		t.Fatal(err)
	}
	assertLibrary(closure, "gtk", "lib")
	assertLibrary(closure, "wpe", "sys/lib")
	if identityOf(t, closure.value()) == before {
		t.Fatal("changed native wrapper library order did not change the declaration")
	}
	for _, subdir := range []string{"lib", "sys/lib"} {
		if err := os.Remove(directory + "/wpe/" + subdir + "/libcollision.so"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := compute(); err == nil || !strings.Contains(err.Error(), "unresolved runtime library") {
		t.Fatalf("missing wrapper library fell back to the ambient collision: %v", err)
	}
	if err := os.Remove(directory + "/gtk/MiniBrowser"); err != nil {
		t.Fatal(err)
	}
	if _, err := compute(); err == nil || !strings.Contains(err.Error(), directory+"/gtk/MiniBrowser") {
		t.Fatalf("missing installed native wrapper was omitted: %v", err)
	}
}

func fixtureBrowserRuntime(t *testing.T, profile ...string) (string, Host) {
	t.Helper()
	root, host := fixtureRunner(t)
	for name, text := range map[string]string{
		"browser/chrome": "\x7fELF browser", "browser/resources/data.pak": "browser resource",
		"browser/hidden/.payload": "hidden resource", "modules/registry.js": "registry selection",
		"styles/app.css":    "body { font-family: Fixture, sans-serif; }",
		"fonts/regular.ttf": "regular font", "fonts/fallback.ttf": "fallback font",
		"fontconfig/fonts.conf":           "<fontconfig><dir>" + root + "/fonts</dir><cachedir>" + root + "/font-cache</cachedir><include ignore_missing=\"yes\">" + root + "/fontconfig/conf.d</include></fontconfig>",
		"fontconfig/conf.d/fallback.conf": "<fontconfig/>", "font-cache/catalog.cache": "font catalog",
		"locales/locale-archive": "locale archive", "locales/C.utf8/LC_CTYPE": "locale category",
		"locale.alias": "locale alias", "gconv/gconv-modules.cache": "encoding lookup",
		"zones/Etc/UTC": "timezone bytes", "timezone": "Etc/UTC",
		"loader/cache": "loader selection", "dynamic/libpci.so.3": "\x7fELF dynamically opened library",
		"dynamic/libwayland-client.so.0": "wayland", "dynamic/libxcb-shm.so.0": "xcb", "dynamic/libva.so.2": "va",
	} {
		writeFixture(t, root+"/"+name, text, 0o755)
	}
	if err := os.MkdirAll(root+"/docs/site", 0o755); err != nil {
		t.Fatal(err)
	}
	selection := map[string]any{
		"engine": "chromium", "library_directories": []string{root + "/browser"},
		"executable": root + "/browser/chrome", "directory": root + "/browser", "registry": root + "/browser-registry",
		"modules": []string{root + "/modules/registry.js"}, "stylesheets": []string{root + "/styles/app.css"},
		"families":           []string{"Fixture", "sans-serif"},
		"locale_directories": []string{root + "/locales"}, "locale_aliases": []string{root + "/locale.alias"},
		"locale_files":      []string{root + "/locales/locale-archive"},
		"gconv_directories": []string{root + "/gconv"}, "timezone_files": []string{root + "/zones/Etc/UTC", root + "/timezone"},
		"loader_files":       []string{root + "/loader/cache"},
		"loader_directories": []string{root + "/dynamic"},
	}
	if len(profile) != 0 {
		if err := os.MkdirAll(root+"/packages/dispatch", 0o755); err != nil {
			t.Fatal(err)
		}
		engine := strings.TrimSuffix(profile[0], "-alone")
		if engine != "firefox" && engine != "webkit" {
			engine = "chromium"
		}
		payload := browserRuntimePayload{
			Project: profile[0], Engine: engine,
			Executable: root + "/selected/" + profile[0], Directory: root + "/selected",
			LibraryDirectories: []string{root + "/selected"},
		}
		if engine == "webkit" {
			payload = fixtureBrowserWebKit(t, root)
			payload.Project = profile[0]
		} else {
			writeFixture(t, payload.Executable, "\x7fELF selected browser", 0o755)
		}
		selection["browsers"] = []browserRuntimePayload{payload}
		if engine == "firefox" {
			writeFixture(t, root+"/selected/dependentlibs.list", "libfixture.so\n", 0o644)
			writeFixture(t, root+"/selected/libfixture.so", "bundled Firefox library", 0o644)
		}
	}
	data, err := json.Marshal(selection)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, root+"/bin1/bun", "#!/bin/sh\nprintf '%s\\n' '"+string(data)+"'\n", 0o755)
	writeFixture(t, root+"/bin1/fc-conflist", "#!/bin/sh\nprintf '+ %s: fixture\\n' '"+root+"/fontconfig/fonts.conf' '"+root+"/fontconfig/conf.d/fallback.conf'\n", 0o755)
	for _, name := range []string{"fc-list", "fc-match"} {
		writeFixture(t, root+"/bin1/"+name, "#!/bin/sh\nprintf '%s\\n' '"+root+"/fonts/regular.ttf' '"+root+"/fonts/fallback.ttf'\n", 0o755)
	}
	writeFixture(t, root+"/bin1/locale", "#!/bin/sh\nprintf 'LANG=C.UTF-8\\nLC_CTYPE=C.UTF-8\\n'\n", 0o755)
	writeFixture(t, root+"/bin1/ldconfig", "#!/bin/sh\nprintf '4 libs found in cache\\n'; printf '%s (libc6) => %s/%s\\n' libpci.so.3 '"+root+"/dynamic' libpci.so.3 libwayland-client.so.0 '"+root+"/dynamic' libwayland-client.so.0 libxcb-shm.so.0 '"+root+"/dynamic' libxcb-shm.so.0 libva.so.2 '"+root+"/dynamic' libva.so.2\n", 0o755)
	t.Chdir(root)
	host.Required = []string{"browser_runtime"}
	return root, host
}

func TestBrowserRuntimeIdentityKinds(t *testing.T) {
	root, host := fixtureBrowserRuntime(t)
	compute := func() map[string]any {
		t.Helper()
		value, err := Runner(host)
		if err != nil {
			t.Fatal(err)
		}
		if err := Require(value, host.Required); err != nil {
			t.Fatal(err)
		}
		return value
	}
	id := identityOf(t, compute())
	for _, path := range []string{
		"browser/chrome", "browser/resources/data.pak", "browser/hidden/.payload", "lib/libfake.so.1.2",
		"dynamic/libpci.so.3", "fontconfig/fonts.conf", "fontconfig/conf.d/fallback.conf",
		"fonts/regular.ttf", "fonts/fallback.ttf", "font-cache/catalog.cache", "locales/locale-archive",
		"locales/C.utf8/LC_CTYPE", "locale.alias", "gconv/gconv-modules.cache", "zones/Etc/UTC", "timezone",
		"loader/cache", "modules/registry.js", "styles/app.css", "bin1/fc-match", "bin1/ldconfig", "bin1/bun",
	} {
		t.Run(path, func(t *testing.T) {
			data, err := os.ReadFile(root + "/" + path)
			if err != nil {
				t.Fatal(err)
			}
			writeFixture(t, root+"/"+path, string(data)+"\n", 0o755)
			next := identityOf(t, compute())
			if next == id {
				t.Fatal("consumed byte mutation did not change runner identity")
			}
			id = next
		})
	}
	writeFixture(t, root+"/unrelated-host-file", "unrelated", 0o644)
	if identityOf(t, compute()) != id {
		t.Fatal("unrelated host file changed the browser declaration")
	}
	t.Setenv("TZ", "UTC0")
	if identityOf(t, compute()) == id {
		t.Fatal("timezone lookup environment was omitted")
	}
}

func TestBrowserRuntimeOptInPreservesUnselectedIdentity(t *testing.T) {
	root, host := fixtureBrowserRuntime(t)
	selected, err := Runner(host)
	if err != nil {
		t.Fatal(err)
	}
	host.Required = nil
	baseline, err := Runner(host)
	if err != nil {
		t.Fatal(err)
	}
	if _, present := baseline["browser_runtime"]; present {
		t.Fatal("unselected browser field was not omitted")
	}
	delete(selected, "browser_runtime")
	if identityOf(t, selected) != identityOf(t, baseline) {
		t.Fatal("selection changed the existing runner value")
	}
	writeFixture(t, root+"/browser/resources/data.pak", "changed browser-only resource", 0o755)
	t.Setenv("PLAYWRIGHT_BROWSERS_PATH", root+"/not-installed")
	host.Required = []string{"git"}
	after, err := Runner(host)
	if err != nil || identityOf(t, after) != identityOf(t, baseline) {
		t.Fatalf("unselected call inspected ambient browser inputs: %v", err)
	}
	if err := Require(baseline, []string{"browser_runtime"}); err == nil {
		t.Fatal("missing browser runtime satisfied Require")
	}
}

func TestBrowserRuntimeMissingInputsRefuse(t *testing.T) {
	for _, name := range []string{"browser/chrome", "fonts/fallback.ttf", "fontconfig/fonts.conf", "locales/locale-archive", "zones/Etc/UTC", "loader/cache", "modules/registry.js", "bin1/fc-conflist", "bin1/locale", "bin1/bun", "dynamic/libpci.so.3", "dynamic/libwayland-client.so.0", "dynamic/libxcb-shm.so.0"} {
		t.Run(name, func(t *testing.T) {
			root, host := fixtureBrowserRuntime(t)
			if err := os.Remove(root + "/" + name); err != nil {
				t.Fatal(err)
			}
			if value, err := Runner(host); err == nil || value != nil {
				t.Fatalf("missing required input returned %#v, %v", value, err)
			}
		})
	}
}

func TestBrowserRuntimeClosureLinksAndBounds(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root+"/payload/file", "1234", 0o644)
	compute := func(entries, bytes int64) (any, error) {
		c := newBrowserClosure(newRunner(Host{}), entries, bytes)
		if err := c.add(root+"/payload", false); err != nil {
			return nil, err
		}
		return c.value(), nil
	}
	if _, err := compute(2, 4); err != nil {
		t.Fatal(err)
	}
	for _, limits := range [][2]int64{{1, 4}, {2, 3}} {
		if _, err := compute(limits[0], limits[1]); err == nil || !strings.Contains(err.Error(), "limit exceeded") {
			t.Fatalf("closure silently exceeded its bound: %v", err)
		}
	}
	writeFixture(t, root+"/external/other", "5678", 0o644)
	if err := os.Symlink("../external", root+"/payload/link"); err != nil {
		t.Fatal(err)
	}
	before, err := compute(20, 100)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, root+"/external/other", "changed", 0o644)
	after, err := compute(20, 100)
	if err != nil || identityOf(t, before) == identityOf(t, after) {
		t.Fatalf("external directory link truncated closure: %v", err)
	}
	if err := os.Remove(root + "/payload/link"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../external/.", root+"/payload/link"); err != nil {
		t.Fatal(err)
	}
	relinked, err := compute(20, 100)
	if err != nil || identityOf(t, relinked) == identityOf(t, after) {
		t.Fatalf("link text lost: %v", err)
	}
	if err := os.Symlink("..", root+"/external/cycle"); err != nil {
		t.Fatal(err)
	}
	if _, err := compute(100, 100); err == nil {
		t.Fatal("directory cycle accepted")
	}
	if err := os.Remove(root + "/external/cycle"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing", root+"/payload/dangling"); err != nil {
		t.Fatal(err)
	}
	if _, err := compute(100, 100); err == nil {
		t.Fatal("dangling browser payload silently omitted")
	}
	if err := os.Remove(root + "/payload/dangling"); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(root+"/payload/fifo", 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := compute(100, 100); err == nil {
		t.Fatal("unsupported payload input accepted")
	}
	for _, dir := range []string{"/", root} {
		c := newBrowserClosure(newRunner(Host{Home: root}), 100, 100)
		if err := c.add(dir, false); err == nil {
			t.Fatal("broad root accepted")
		}
	}
}

func TestBrowserRuntimeMalformedDiscoveryRefuses(t *testing.T) {
	root, host := fixtureBrowserRuntime(t)
	for _, body := range []string{"{}", `{"executable":"relative"}`, "not JSON"} {
		writeFixture(t, root+"/bin1/bun", "#!/bin/sh\nprintf '%s\\n' '"+body+"'\n", 0o755)
		if _, err := Runner(host); err == nil {
			t.Fatal("incomplete browser discovery accepted")
		}
	}
}

func TestBrowserRuntimeClosureSharedAndCachedBounds(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root+"/one/file", "1234", 0o644)
	if err := os.Mkdir(root+"/two", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(root+"/one/file", root+"/two/file"); err != nil {
		t.Fatal(err)
	}
	for _, limits := range [][2]int64{{4, 8}, {3, 8}, {4, 7}} {
		c := newBrowserClosure(newRunner(Host{}), limits[0], limits[1])
		err := c.add(root+"/one", false)
		if err == nil {
			err = c.add(root+"/two", false)
		}
		if limits == [2]int64{4, 8} && err != nil {
			t.Fatalf("exact combined bound: %v", err)
		}
		if limits != [2]int64{4, 8} && (err == nil || !strings.Contains(err.Error(), "limit exceeded")) {
			t.Fatalf("combined roots or cached inode bypassed bound: %v", err)
		}
	}
}

func TestBrowserRuntimeMissingLookupAliases(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"one", "two"} {
		if err := os.Mkdir(root+"/"+dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	compute := func() any {
		t.Helper()
		c := newBrowserClosure(newRunner(Host{}), 20, 100)
		if err := c.add(root+"/alias/absent", true); err != nil {
			t.Fatal(err)
		}
		return c.value()
	}
	if err := os.Symlink("one", root+"/alias"); err != nil {
		t.Fatal(err)
	}
	before := identityOf(t, compute())
	if err := os.Remove(root + "/alias"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("two", root+"/alias"); err != nil {
		t.Fatal(err)
	}
	if identityOf(t, compute()) == before {
		t.Fatal("missing lookup lost its parent symlink provenance")
	}
}

func TestBrowserRuntimeConfigurationBound(t *testing.T) {
	root := t.TempDir()
	path := root + "/fonts.conf"
	writeFixture(t, path, "<fontconfig/>"+strings.Repeat(" ", browserDiscoveryBytes), 0o644)
	c := newBrowserClosure(newRunner(Host{}), 10, browserRuntimeBytes)
	if err := c.fontConfiguration(path); err == nil || !strings.Contains(err.Error(), "limit exceeded") {
		t.Fatalf("configuration parser truncated a valid XML prefix: %v", err)
	}
}

func TestBrowserRuntimeExecutableModes(t *testing.T) {
	root, host := fixtureBrowserRuntime(t)
	before, err := Runner(host)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root+"/browser/chrome", 0o744); err != nil {
		t.Fatal(err)
	}
	after, err := Runner(host)
	if err != nil || identityOf(t, before) == identityOf(t, after) {
		t.Fatalf("executable permissions were omitted: %v", err)
	}
}

func TestBrowserRuntimeNegativeVALookup(t *testing.T) {
	root, host := fixtureBrowserRuntime(t)
	if err := os.Remove(root + "/dynamic/libva.so.2"); err != nil {
		t.Fatal(err)
	}
	report := ""
	for _, name := range []string{"libpci.so.3", "libwayland-client.so.0", "libxcb-shm.so.0"} {
		report += name + " (libc6) => " + root + "/dynamic/" + name + "\n"
	}
	c := newBrowserClosure(newRunner(host), 100, 1<<20)
	libraries, err := c.browserDynamicLibraries(report, []string{root + "/dynamic"}, true)
	if err != nil || libraries["libva.so.2"] == nil {
		t.Fatalf("native negative VA lookup became a required library: %#v, %v", libraries, err)
	}
	before := identityOf(t, c.value())
	writeFixture(t, root+"/dynamic/libva.so.2", "new VA library", 0o644)
	c = newBrowserClosure(newRunner(host), 100, 1<<20)
	if _, err := c.browserDynamicLibraries(report, []string{root + "/dynamic"}, true); err != nil {
		t.Fatal(err)
	}
	if identityOf(t, c.value()) == before {
		t.Fatal("newly resolvable VA library did not invalidate the declaration")
	}
}

func TestBrowserRuntimeInspectionInterpreterBytes(t *testing.T) {
	root, host := fixtureRunner(t)
	writeFixture(t, root+"/interpreter", "\x7fELF interpreter", 0o755)
	writeFixture(t, root+"/inspection", "#!"+root+"/interpreter\ninspection body\n", 0o755)
	compute := func() any {
		t.Helper()
		c := newBrowserClosure(newRunner(host), 100, 1<<20)
		if err := c.inspection(root + "/inspection"); err != nil {
			t.Fatal(err)
		}
		return c.value()
	}
	before := identityOf(t, compute())
	writeFixture(t, root+"/interpreter", "\x7fELF changed interpreter", 0o755)
	if identityOf(t, compute()) == before {
		t.Fatal("absolute inspection interpreter bytes were omitted")
	}
}

func TestBrowserRuntimeLoaderAliasProvenance(t *testing.T) {
	root, host := fixtureBrowserRuntime(t)
	before, err := Runner(host)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(root + "/lib/libfake.so.1"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("./libfake.so.1.2", root+"/lib/libfake.so.1"); err != nil {
		t.Fatal(err)
	}
	after, err := Runner(host)
	if err != nil || identityOf(t, before) == identityOf(t, after) {
		t.Fatalf("loader alias spelling was normalized away: %v", err)
	}
}

func TestBrowserRuntimePhysicalParentsKeepDistinctInputs(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root+"/base/value", "module bytes", 0o644)
	writeFixture(t, root+"/external/value", "browser bytes", 0o644)
	if err := os.Mkdir(root+"/external/inner", 0o755); err != nil {
		t.Fatal(err)
	}
	for _, link := range [][2]string{{"base/link", "../external/inner"}, {"base/alias", "value"}, {"external/alias", "value"}} {
		if err := os.Symlink(link[1], root+"/"+link[0]); err != nil {
			t.Fatal(err)
		}
	}
	compute := func() any {
		t.Helper()
		c := newBrowserClosure(newRunner(Host{}), 100, 1<<20)
		for _, path := range []string{root + "/base/link/..", root + "/base/value", root + "/base/alias"} {
			if err := c.add(path, false); err != nil {
				t.Fatal(err)
			}
		}
		return c.value()
	}
	before := identityOf(t, compute())
	writeFixture(t, root+"/base/value", "changed module", 0o644)
	after := identityOf(t, compute())
	if after == before {
		t.Fatal("lexical parent cleanup hid a different consumed file")
	}
	if err := os.Remove(root + "/external/alias"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("./value", root+"/external/alias"); err != nil {
		t.Fatal(err)
	}
	if identityOf(t, compute()) == after {
		t.Fatal("two lookups overwrote one another's link provenance")
	}
}

func TestBrowserRuntimeDiscoveryBound(t *testing.T) {
	for _, redirect := range []string{"", " >&2"} {
		t.Run("redirect="+redirect, func(t *testing.T) {
			root, host := fixtureBrowserRuntime(t)
			writeFixture(t, root+"/bin1/bun", "#!/bin/sh\nprintf '%s' '"+strings.Repeat("x", browserDiscoveryBytes+1)+"'"+redirect+"\n", 0o755)
			if value, err := Runner(host); err == nil || value != nil || !strings.Contains(err.Error(), "discovery byte limit exceeded") {
				t.Fatalf("oversized discovery was truncated or accepted: %#v, %v", value, err)
			}
		})
	}
}

func TestBrowserRuntimeLoaderDiscoveryOutputBound(t *testing.T) {
	root, host := fixtureRunner(t)
	writeFixture(t, root+"/program", "\x7fELF", 0o755)
	writeFixture(t, root+"/bin1/ldd", "#!/bin/sh\nprintf '%s' '"+strings.Repeat("x", browserDiscoveryBytes+1)+"'\n", 0o755)
	c := newBrowserClosure(newRunner(host), 100, browserRuntimeBytes)
	if err := c.add(root+"/program", false); !errors.Is(err, errInspectionOutputLimit) {
		t.Fatalf("loader discovery bypassed the selected response bound: %v", err)
	}
}

func TestBrowserRuntimeProfilePayloads(t *testing.T) {
	t.Run("additional selected payload", func(t *testing.T) {
		const profile = "firefox-alone"
		root, host := fixtureBrowserRuntime(t, profile)
		compute := func() string {
			t.Helper()
			value, err := newRunner(host).browserRuntimeFor(root, profile)
			if err != nil {
				t.Fatal(err)
			}
			return identityOf(t, value)
		}
		before := compute()
		writeFixture(t, root+"/selected/"+profile, "\x7fELF changed selected browser", 0o755)
		if compute() == before {
			t.Fatal("profile omitted a registry-selected executable beyond its primary payload")
		}
		if err := os.Remove(root + "/selected/" + profile); err != nil {
			t.Fatal(err)
		}
		if _, err := newRunner(host).browserRuntimeFor(root, profile); err == nil {
			t.Fatal("missing selected browser produced runtime inputs")
		}
	})
	for _, name := range []string{"dependentlibs.list", "libfixture.so"} {
		t.Run("missing Firefox preload/"+name, func(t *testing.T) {
			const profile = "firefox-alone"
			root, host := fixtureBrowserRuntime(t, profile)
			path := root + "/selected/" + name
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if value, err := newRunner(host).browserRuntimeFor(root, profile); err == nil || value != nil || !strings.Contains(err.Error(), path) {
				t.Fatalf("missing Firefox preloaded input returned %#v, %v", value, err)
			}
		})
	}
	t.Run("missing profile selection", func(t *testing.T) {
		root, host := fixtureBrowserRuntime(t)
		if _, err := newRunner(host).browserRuntimeFor(root, "firefox-alone"); err == nil {
			t.Fatal("docs-only discovery satisfied a Firefox profile")
		}
	})
}

func TestBrowserRuntimePreparedDynamicLibraryCandidates(t *testing.T) {
	for _, profile := range []string{"chromium-alone", "firefox-alone", "webkit-alone"} {
		t.Run(profile, func(t *testing.T) {
			root, host := fixtureBrowserRuntime(t, profile)
			t.Setenv("LD_LIBRARY_PATH", "")
			t.Setenv("LD_PRELOAD", "")
			t.Setenv("LD_AUDIT", "")
			names := []string{"libpci.so.3", "libwayland-client.so.0", "libxcb-shm.so.0", "libva.so.2"}
			for _, name := range names {
				if err := os.Remove(root + "/dynamic/" + name); err != nil {
					t.Fatal(err)
				}
			}
			compute := func() map[string]any {
				t.Helper()
				value, err := newRunner(host).browserRuntimeFor(root, profile)
				if err != nil {
					t.Fatal(err)
				}
				return value.(map[string]any)
			}
			assertCandidate := func(value map[string]any, name string, present bool) {
				t.Helper()
				path := root + "/dynamic/" + name
				closure := value["closure"].(map[string]any)
				missing := closure["missing"].(map[string]any)
				assert := func(candidates map[string]any) {
					t.Helper()
					paths, ok := candidates[name].([]string)
					if !ok || !present && len(paths) != 0 || present && (len(paths) != 1 || paths[0] != path) {
						t.Fatalf("dynamic candidate %s, present=%t: %#v", name, present, candidates[name])
					}
				}
				assert(value["dynamic_libraries"].(map[string]any))
				for _, raw := range closure["loader_contexts"].(map[string]any) {
					context := raw.(map[string]any)
					assert(context["dynamic_libraries"].(map[string]any))
					for _, directory := range strings.Split(context["LD_LIBRARY_PATH"].(string), ":") {
						if _, exists := missing[directory+"/"+name]; !exists {
							t.Fatalf("context-specific negative candidate was omitted: %s/%s", directory, name)
						}
					}
				}
				if !present {
					if _, exists := missing[path]; !exists {
						t.Fatalf("negative native candidate was omitted: %s", path)
					}
				}
			}
			value := compute()
			for _, name := range names {
				assertCandidate(value, name, false)
			}
			absent := identityOf(t, value)
			before := absent
			for _, name := range names {
				target := root + "/library-data/" + name
				writeFixture(t, target, "\x7fELF optional "+name, 0o644)
				path := root + "/dynamic/" + name
				if err := os.Symlink("../library-data/"+name, path); err != nil {
					t.Fatal(err)
				}
				value = compute()
				assertCandidate(value, name, true)
				appeared := identityOf(t, value)
				if appeared == before {
					t.Fatalf("new optional candidate did not change identity: %s", name)
				}
				writeFixture(t, target, "\x7fELF changed optional "+name, 0o644)
				changed := identityOf(t, compute())
				if changed == appeared {
					t.Fatalf("optional candidate bytes were omitted: %s", name)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("../library-data/./"+name, path); err != nil {
					t.Fatal(err)
				}
				before = identityOf(t, compute())
				if before == changed {
					t.Fatalf("optional candidate alias spelling was omitted: %s", name)
				}
			}
			for _, name := range names {
				if err := os.Remove(root + "/dynamic/" + name); err != nil {
					t.Fatal(err)
				}
			}
			if identityOf(t, compute()) != absent {
				t.Fatal("absent candidates retained unconsumed library bytes")
			}
		})
	}
}

func TestBrowserRuntimePreparedDynamicLibraryRequirements(t *testing.T) {
	for _, source := range []string{"LD_PRELOAD", "LD_AUDIT", "ld.so.preload", "absolute preload"} {
		t.Run(source, func(t *testing.T) {
			root, host := fixtureRunner(t)
			t.Setenv("LD_LIBRARY_PATH", "")
			t.Setenv("LD_PRELOAD", "")
			t.Setenv("LD_AUDIT", "")
			c := newBrowserClosure(newRunner(host), 100, 1<<20)
			var loaderFiles []string
			expected := "missing native loader family libpci.so.3"
			switch source {
			case "ld.so.preload":
				path := root + "/loader/ld.so.preload"
				writeFixture(t, path, "libpci.so.3\n", 0o644)
				if err := c.add(path, false); err != nil {
					t.Fatal(err)
				}
				loaderFiles = []string{path}
			case "absolute preload":
				expected = root + "/missing/libpci.so.3"
				t.Setenv("LD_PRELOAD", expected)
			default:
				t.Setenv(source, "libpci.so.3")
			}
			if value, err := c.browserDynamicLibraries("", []string{root + "/dynamic"}, false, loaderFiles...); err == nil || value != nil || !strings.Contains(err.Error(), expected) {
				t.Fatalf("missing explicit loader input returned %#v, %v", value, err)
			}
		})
	}
	for _, source := range []string{"browser", "optional candidate"} {
		t.Run("ELF dependency/"+source, func(t *testing.T) {
			const profile = "firefox-alone"
			root, host := fixtureBrowserRuntime(t, profile)
			t.Setenv("LD_LIBRARY_PATH", "")
			t.Setenv("LD_PRELOAD", "")
			t.Setenv("LD_AUDIT", "")
			for _, name := range []string{"libpci.so.3", "libwayland-client.so.0", "libxcb-shm.so.0", "libva.so.2"} {
				if err := os.Remove(root + "/dynamic/" + name); err != nil {
					t.Fatal(err)
				}
			}
			program := root + "/selected/" + profile
			if source == "optional candidate" {
				program = root + "/dynamic/libpci.so.3"
				writeFixture(t, program, "\x7fELF optional candidate", 0o644)
			}
			writeFixture(t, root+"/bin1/ldd", "#!/bin/sh\nif [ \"$1\" = '"+program+"' ]; then printf 'libwayland-client.so.0 => not found\\n'; exit 1; fi\nprintf '%s' \"$FAKE_LDD_OUTPUT\"\n", 0o755)
			if value, err := newRunner(host).browserRuntimeFor(root, profile); err == nil || value != nil || !strings.Contains(err.Error(), "unresolved runtime library") {
				t.Fatalf("missing ELF dependency returned %#v, %v", value, err)
			}
		})
	}
}
