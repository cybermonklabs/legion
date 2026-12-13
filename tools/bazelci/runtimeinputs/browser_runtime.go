package runtimeinputs

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The successful native capture consumed 226 distinct paths. Its hashed browser, font,
// fontconfig, loader, locale and timezone inputs totalled 312,660,242 bytes. Thirty-two
// times the path count rounds up to 8,192 entries; twice the bytes rounds up to 1 GiB.
// These are refusal bounds for the larger discovered closure, not a completeness claim.
const (
	browserRuntimeEntries int64 = 8192
	browserRuntimeBytes   int64 = 1073741824
	browserDiscoveryBytes       = 1 << 20
)

// The registry is the installed Playwright's own selector, including its default cache,
// PLAYWRIGHT_BROWSERS_PATH=0, relative paths and INIT_CWD. executablePath() alone would
// select full Chromium, not the headless shell that shots.ts launches without options.
const browserRuntimeProbe = `
const fs = require('node:fs');
const path = require('node:path');
const {createRequire} = require('node:module');
const sourceRequire = createRequire(path.resolve(sourceRoot, profile ? 'packages/dispatch/e2e/playwright.config.ts' : 'docs/site/media/shots.ts'));
const testRequire = createRequire(sourceRequire.resolve('@playwright/test/package.json'));
const playwrightRequire = createRequire(testRequire.resolve('playwright/package.json'));
const corePackage = playwrightRequire.resolve('playwright-core/package.json');
const core = createRequire(corePackage);
const bundle = core('playwright-core/lib/coreBundle');
const {registry, registryDirectory} = bundle.registry;
if (process.env.SELENIUM_REMOTE_URL) throw Error('Screenshot source selects a remote browser');
// The combined WebKit validator can hide collisions between its GTK and WPE payloads.
function libraryDirectories(executable) {
  let directories;
  const validate = registry._validateHostRequirements;
  try {
    registry._validateHostRequirements = (_sdk, root, linux) => { directories = linux.map(dir => path.join(root, dir)); };
    executable._validateHostRequirements('javascript');
  } finally {
    registry._validateHostRequirements = validate;
  }
  if (!directories || !directories.length) throw Error('No native browser library directories');
  return directories;
}
let browser;
const browsers = [];
if (!profile) {
  browser = registry.findExecutable(bundle.utils.debugMode() === 'inspector' ? 'chromium' : 'chromium-headless-shell');
  if (!browser || !browser.directory || !browser.executablePath()) throw Error('No headless Chromium payload');
} else {
  if (profile === 'multiprocess') process.env.DISPATCH_E2E_PROCESSES = '2';
  const config = sourceRequire(path.resolve(sourceRoot, 'packages/dispatch/e2e/playwright.config.ts')).default;
  let names;
  if (profile === 'multiprocess') names = config.projects.map(project => project.name);
  else if (profile === 'embedder' || profile === 'ask-card') {
    const manifest = sourceRequire(path.resolve(sourceRoot, 'packages/dispatch/package.json'));
    const command = manifest.scripts['e2e:' + profile + ':run'];
    names = [...command.matchAll(/--project(?:=|\s+)([^\s]+)/g)].map(match => match[1]);
  } else names = [profile];
  if (!names.length) throw Error('Browser command selects no project');
  for (const name of names) {
    const project = config.projects.find(project => project.name === name);
    if (!project) throw Error('Browser command selects unknown project ' + name);
    const use = {...config.use, ...project.use};
    const launch = use.launchOptions || {};
    if (use.channel || launch.channel || launch.executablePath || use.connectOptions)
      throw Error('Browser runtime requires the native registry launch selector');
    const engine = use.browserName || use.defaultBrowserType || 'chromium';
    const headless = bundle.utils.debugMode() === 'inspector' ? false : (use.headless ?? launch.headless ?? true);
    const selected = registry.findExecutable(engine === 'chromium' && headless ? 'chromium-headless-shell' : engine);
    if (!selected || !selected.directory || !selected.executablePath()) throw Error('No selected browser payload for ' + name);
    browsers.push({project:name, engine, executable:selected.executablePath(), directory:selected.directory, library_directories:libraryDirectories(selected)});
  }
  browser = {executablePath:() => browsers[0].executable, directory:browsers[0].directory};
}
const stylesheets = new Set();
const families = new Set(['sans-serif', 'serif', 'monospace', 'system-ui', 'emoji']);
function css(file) {
  file = fs.realpathSync(file);
  if (stylesheets.has(file)) return;
  stylesheets.add(file);
  const text = fs.readFileSync(file, 'utf8').replace(/\/\*[\s\S]*?\*\//g, '');
  for (const m of text.matchAll(/@import\s+(?:url\()?['"]([^'"]+)['"]/g)) {
    const name = m[1];
    let imported;
    if (name.startsWith('.')) imported = path.resolve(path.dirname(file), name);
    else {
      const req = createRequire(file);
      if (name.endsWith('.css')) imported = req.resolve(name);
      else {
        const manifest = req.resolve(name + '/package.json');
        stylesheets.add(manifest);
        const info = JSON.parse(fs.readFileSync(manifest, 'utf8'));
        if (!info.style) throw Error('CSS import has no style entry');
        imported = path.resolve(path.dirname(manifest), info.style);
      }
    }
    css(imported);
  }
  function splitTopLevel(value) {
    const parts = [];
    let depth = 0, quote = '', start = 0;
    for (let i = 0; i < value.length; i++) {
      const ch = value[i];
      if (quote) {
        if (ch === '\\') { i++; continue; }
        if (ch === quote) quote = '';
      } else if (ch === '\'' || ch === '"') quote = ch;
      else if (ch === '(') depth++;
      else if (ch === ')' && depth > 0) depth--;
      else if (ch === ',' && depth === 0) {
        parts.push(value.slice(start, i));
        start = i + 1;
      }
    }
    parts.push(value.slice(start));
    return parts;
  }
  function collectFamilies(value) {
    for (let item of splitTopLevel(value)) {
      item = item.trim();
      if (!item) continue;
      if (item.startsWith('--theme(') && item.endsWith(')')) {
        collectFamilies(item.slice(8, -1));
        continue;
      }
      if (item.startsWith('var(') && item.endsWith(')')) {
        for (const fallback of splitTopLevel(item.slice(4, -1)).slice(1)) collectFamilies(fallback);
        continue;
      }
      if (item.startsWith('--')) continue;
      const name = item.replace(/^(['"])([\s\S]*)\1$/, '$2');
      if (!name || ['inherit','initial','unset','revert','revert-layer'].includes(name)) continue;
      families.add(name);
    }
  }
  for (const m of text.matchAll(/(?:^|[;\s{])(?:font-family|--font-(?:sans|serif|mono))\s*:\s*([^;{}]+)/g)) {
    collectFamilies(m[1]);
  }
  for (const m of text.matchAll(/local\(\s*['"]([^'"]+)['"]\s*\)/g)) families.add(m[1]);
}
css(path.resolve(sourceRoot, 'packages/dispatch/web/src/styles.css'));
const appRequire = createRequire(path.resolve(sourceRoot, 'packages/dispatch/web/src/main.tsx'));
css(appRequire.resolve('@legion/proof-editor/style.css'));
const absolute = file => path.isAbsolute(file) ? file : process.cwd() + '/' + file;
const localeDirectories = ['/usr/lib/locale'];
if (process.env.LOCPATH) for (const dir of process.env.LOCPATH.split(':')) localeDirectories.push(absolute(dir || '.'));
const existing = paths => paths.filter(file => { try { fs.lstatSync(file); return true; } catch (e) { if (e.code === 'ENOENT') return false; throw e; } });
const localeFiles = existing(['/usr/lib/locale/locale-archive', '/usr/lib/locale/C.UTF-8/LC_CTYPE', '/usr/lib/locale/C.utf8/LC_CTYPE']);
const localeAliases = existing(['/usr/share/locale/locale.alias', '/etc/locale.alias']);
const gconvDirectories = existing(['/usr/lib/x86_64-linux-gnu/gconv', '/usr/lib/aarch64-linux-gnu/gconv']);
if (process.env.GCONV_PATH) for (const dir of process.env.GCONV_PATH.split(':')) gconvDirectories.push(absolute(dir || '.'));
if (!gconvDirectories.length) throw Error('No native encoding conversion directory');
const zoneRoot = process.env.TZDIR || '/usr/share/zoneinfo';
const timezoneFiles = existing(['/etc/localtime', '/etc/timezone', '/usr/share/zoneinfo/zone.tab', '/usr/share/zoneinfo/zone1970.tab', '/usr/share/zoneinfo/tzdata.zi']);
if (process.env.TZ === undefined) timezoneFiles.push('/etc/localtime');
else if (process.env.TZ !== '') {
  const zone = process.env.TZ.replace(/^:/, '');
  const file = path.isAbsolute(zone) ? zone : absolute(zoneRoot + '/' + zone);
  if (existing([file]).length) timezoneFiles.push(file);
  else if (/^[A-Za-z<][A-Za-z0-9+<>-]*[+-]?\d/.test(zone)) {
    timezoneFiles.push(absolute(zoneRoot + '/posixrules'));
  } else throw Error('Unresolved native timezone');
}
if (!timezoneFiles.length) throw Error('No timezone inputs');
const loaderFiles = ['/etc/ld.so.cache', ...existing(['/etc/ld.so.preload'])];
const triplet = process.arch === 'x64' ? 'x86_64-linux-gnu' : process.arch === 'arm64' ? 'aarch64-linux-gnu' : null;
if (!triplet) throw Error('Unresolved native loader search directories');
const loaderDirectories = ['/lib/' + triplet, '/usr/lib/' + triplet, '/lib', '/usr/lib'];
console.log(JSON.stringify({...(profile ? {browsers} : {}), engine:profile ? browsers[0].engine : browser.browserName,
  executable:browser.executablePath(), directory:browser.directory, registry:registryDirectory,
  library_directories:profile ? browsers[0].library_directories : libraryDirectories(browser),
  modules:[...new Set([...Object.entries(require.cache).filter(([key, loaded]) => path.isAbsolute(key) && loaded !== module).map(([key]) => key),corePackage,path.join(path.dirname(corePackage),'browsers.json')])],
  stylesheets:[...stylesheets],families:[...families],locale_directories:localeDirectories,locale_files:localeFiles,
  locale_aliases:localeAliases,gconv_directories:gconvDirectories,timezone_files:timezoneFiles,loader_files:loaderFiles,loader_directories:loaderDirectories}));
`

type browserRuntimeSelection struct {
	Engine             string                  `json:"engine"`
	LibraryDirectories []string                `json:"library_directories"`
	Executable         string                  `json:"executable"`
	Directory          string                  `json:"directory"`
	Registry           string                  `json:"registry"`
	Modules            []string                `json:"modules"`
	Stylesheets        []string                `json:"stylesheets"`
	Families           []string                `json:"families"`
	LocaleDirectories  []string                `json:"locale_directories"`
	LocaleFiles        []string                `json:"locale_files"`
	LocaleAliases      []string                `json:"locale_aliases"`
	GconvDirectories   []string                `json:"gconv_directories"`
	TimezoneFiles      []string                `json:"timezone_files"`
	LoaderFiles        []string                `json:"loader_files"`
	LoaderDirectories  []string                `json:"loader_directories"`
	Browsers           []browserRuntimePayload `json:"browsers"`
}

type browserRuntimePayload struct {
	Project            string   `json:"project"`
	Engine             string   `json:"engine"`
	Executable         string   `json:"executable"`
	Directory          string   `json:"directory"`
	LibraryDirectories []string `json:"library_directories"`
}

func (r *runner) browserRuntime() (any, error) {
	return r.browserRuntimeFor("", "")
}

func (r *runner) browserRuntimeFor(root, profile string) (any, error) {
	directory := root
	if profile != "" {
		absolute, err := filepath.Abs(root)
		if err != nil {
			return nil, err
		}
		root = absolute
		directory = filepath.Join(root, "packages/dispatch")
	}
	c := newBrowserClosure(r, browserRuntimeEntries, browserRuntimeBytes)
	inspections := map[string]any{}
	inspect := func(name, dir string, args ...string) (string, error) {
		if profile != "" && dir == "" {
			dir = directory
		}
		path := lookPath(name, r.host.Path)
		if path == "" && name == "ldconfig" {
			path = lookPath(name, "/usr/sbin:/sbin")
		}
		if path == "" {
			return "", fmt.Errorf("browser runtime inspection tool is missing: %s", name)
		}
		if err := c.inspection(path); err != nil {
			return "", err
		}
		out, _, err := commandWithinLimit(commandTimeout, browserDiscoveryBytes, dir, nil, path, args...)
		if errors.Is(err, errInspectionOutputLimit) {
			return "", fmt.Errorf("browser runtime %s discovery byte limit exceeded (%d bytes)", name, browserDiscoveryBytes)
		}
		if err != nil {
			return "", inspectionError(err)
		}
		inspections[name] = path
		return string(out), nil
	}
	encoded, _ := json.Marshal(profile)
	encodedRoot, _ := json.Marshal(root)
	probe := "const profile = " + string(encoded) + "; const sourceRoot = " + string(encodedRoot) + ";\n" + browserRuntimeProbe
	report, err := inspect("bun", directory, "--eval", probe)
	if err != nil {
		return nil, err
	}
	ldd := lookPath("ldd", r.host.Path)
	if ldd == "" {
		return nil, errors.New("browser runtime inspection tool is missing: ldd")
	}
	if err := c.inspection(ldd); err != nil {
		return nil, err
	}
	inspections["ldd"] = ldd
	var selected browserRuntimeSelection
	if err := json.Unmarshal([]byte(report), &selected); err != nil {
		return nil, errors.New("cannot resolve the host browser runtime")
	}
	if !filepath.IsAbs(selected.Executable) || !filepath.IsAbs(selected.Directory) || !filepath.IsAbs(selected.Registry) ||
		len(selected.Modules) == 0 || len(selected.Stylesheets) == 0 || len(selected.Families) == 0 ||
		len(selected.LocaleDirectories) == 0 || len(selected.GconvDirectories) == 0 || len(selected.TimezoneFiles) == 0 || len(selected.LoaderFiles) == 0 || len(selected.LoaderDirectories) == 0 {
		return nil, errors.New("incomplete host browser runtime discovery")
	}
	if profile != "" && len(selected.Browsers) == 0 {
		return nil, errors.New("profile discovery selected no browser payloads")
	}
	payloads := selected.Browsers
	if profile == "" {
		payloads = []browserRuntimePayload{{
			Engine: selected.Engine, Executable: selected.Executable, Directory: selected.Directory,
			LibraryDirectories: selected.LibraryDirectories,
		}}
	}
	for _, payload := range payloads {
		if err := c.prepareBrowserPayload(payload); err != nil {
			return nil, err
		}
	}
	for _, payload := range payloads {
		if err := c.add(payload.Directory, false); err != nil {
			return nil, err
		}
		if err := c.inspection(payload.Executable); err != nil {
			return nil, err
		}
	}
	for _, paths := range [][]string{selected.Modules, selected.Stylesheets, selected.LocaleDirectories, selected.LocaleFiles, selected.LocaleAliases, selected.GconvDirectories, selected.TimezoneFiles, selected.LoaderFiles} {
		for _, path := range paths {
			if !filepath.IsAbs(path) {
				return nil, fmt.Errorf("browser runtime discovery returned a relative input: %s", path)
			}
			if err := c.add(path, false); err != nil {
				return nil, err
			}
		}
	}
	configs, err := inspect("fc-conflist", "")
	if err != nil {
		return nil, err
	}
	var configurationFiles []string
	for line := range strings.SplitSeq(configs, "\n") {
		if line == "" {
			continue
		}
		if len(line) < 3 || line[0] != '+' && line[0] != '-' || line[1] != ' ' {
			return nil, errors.New("cannot parse fontconfig configuration discovery")
		}
		path, _, ok := strings.Cut(line[2:], ": ")
		if !ok || !filepath.IsAbs(path) {
			return nil, errors.New("fontconfig returned an unresolved configuration file")
		}
		configurationFiles = append(configurationFiles, path)
	}
	if len(configurationFiles) == 0 {
		return nil, errors.New("fontconfig resolved no configuration files")
	}
	catalog, err := inspect("fc-list", "", "--format", "%{file}\n")
	if err != nil {
		return nil, err
	}
	resolutions := map[string]any{}
	fontPaths := map[string]bool{}
	addFonts := func(text string) ([]string, error) {
		paths := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
		for _, path := range paths {
			if !filepath.IsAbs(path) {
				return nil, errors.New("fontconfig resolved a missing or relative font file")
			}
			fontPaths[path] = true
		}
		return paths, nil
	}
	if _, err := addFonts(catalog); err != nil {
		return nil, err
	}
	for _, family := range selected.Families {
		if family == "" || strings.ContainsAny(family, "\x00\r\n") {
			return nil, errors.New("invalid screenshot font family")
		}
		fonts, err := inspect("fc-match", "", "--all", "--format", "%{file}\n", "--", escapeFontPattern(family))
		if err != nil {
			return nil, err
		}
		paths, err := addFonts(fonts)
		if err != nil {
			return nil, err
		}
		resolutions[family] = paths
	}
	// Fontconfig's own configuration list includes inactive files it inspected. The XML
	// roots also retain optional includes, font-directory membership and existing caches,
	// so changing lookup inputs cannot hide behind unchanged fc-match output.
	for _, path := range configurationFiles {
		if err := c.fontConfiguration(path); err != nil {
			return nil, err
		}
	}
	for path := range fontPaths {
		if err := c.add(path, false); err != nil {
			return nil, err
		}
	}
	locale, err := inspect("locale", "")
	if err != nil {
		return nil, err
	}
	dynamic, err := inspect("ldconfig", "", "-p")
	if err != nil {
		return nil, err
	}
	requireDocsCapture := profile == ""
	libraries, err := c.browserDynamicLibraries(dynamic, selected.LoaderDirectories, requireDocsCapture, selected.LoaderFiles...)
	if err != nil {
		return nil, err
	}
	for _, source := range slices.Sorted(maps.Keys(c.loaders)) {
		loader := c.loaders[source]
		c.loader = loader
		contextLibraries, err := c.browserDynamicLibraries(dynamic, selected.LoaderDirectories, requireDocsCapture, selected.LoaderFiles...)
		c.loader = nil
		if err != nil {
			return nil, err
		}
		loader.value["dynamic_libraries"] = contextLibraries
	}
	value := map[string]any{
		"engine": selected.Engine, "executable": selected.Executable, "directory": selected.Directory, "registry": selected.Registry,
		"library_directories": selected.LibraryDirectories,
		"closure":             c.value(), "inspections": inspections, "environment": browserRuntimeEnvironment(),
		"font_configurations": configs, "font_catalog": catalog, "font_resolutions": resolutions,
		"locale_selection": locale, "dynamic_libraries": libraries,
	}
	if profile != "" {
		payloads := make([]any, len(selected.Browsers))
		for index, payload := range selected.Browsers {
			payloads[index] = map[string]any{
				"project": payload.Project, "engine": payload.Engine,
				"executable": payload.Executable, "directory": payload.Directory,
				"library_directories": payload.LibraryDirectories,
			}
		}
		value["browsers"] = payloads
	}
	return value, nil
}

func (c *browserClosure) prepareBrowserPayload(payload browserRuntimePayload) error {
	if !filepath.IsAbs(payload.Executable) || !filepath.IsAbs(payload.Directory) || !isExecutable(payload.Executable) {
		return fmt.Errorf("browser runtime discovery returned an invalid browser payload: %s", payload.Executable)
	}
	directory, err := resolve(payload.Directory)
	if err != nil {
		return err
	}
	executable, err := resolve(payload.Executable)
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(directory, executable)
	if err != nil || relative == ".." || strings.HasPrefix(relative, "../") {
		return errors.New("browser runtime executable is outside its selected payload")
	}
	switch payload.Engine {
	case "chromium":
		return nil
	case "firefox":
		if len(payload.LibraryDirectories) != 1 || !filepath.IsAbs(payload.LibraryDirectories[0]) {
			return errors.New("browser runtime has no Firefox loader directory")
		}
		libraries := payload.LibraryDirectories[0]
		real, err := resolve(libraries)
		if err != nil {
			return err
		}
		if real != filepath.Dir(executable) {
			return errors.New("browser runtime Firefox loader directory does not contain its launcher")
		}
		// Plugins reuse Firefox's preloaded SONAMEs instead of the host's colliding NSS libraries.
		libraryPath := libraries
		if ambient := os.Getenv("LD_LIBRARY_PATH"); ambient != "" {
			libraryPath += ":" + ambient
		}
		if err := c.loaderContext(libraries, payload.Executable, libraryPath); err != nil {
			return err
		}
		manifest := libraries + "/dependentlibs.list"
		text, err := c.browserSource(manifest)
		if err != nil {
			return err
		}
		preloaded := strings.Fields(text)
		if len(preloaded) == 0 {
			return errors.New("browser runtime Firefox loader manifest is empty")
		}
		for _, name := range preloaded {
			if name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
				return fmt.Errorf("browser runtime %s: unresolved preloaded library %s", manifest, name)
			}
			if err := c.add(libraries+"/"+name, false); err != nil {
				return err
			}
		}
		loader := c.loaders[payload.Executable]
		loader.value["manifest"] = manifest
		loader.value["preloaded_libraries"] = preloaded
		return nil
	case "webkit":
		return c.webkitLoaderContexts(payload)
	default:
		return fmt.Errorf("browser runtime discovery selected an unsupported engine: %s", payload.Engine)
	}
}

func (c *browserClosure) browserSource(path string) (string, error) {
	if err := c.add(path, false); err != nil {
		return "", err
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	data, readErr := io.ReadAll(io.LimitReader(file, browserDiscoveryBytes+1))
	closeErr := file.Close()
	if readErr != nil {
		return "", readErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	if len(data) > browserDiscoveryBytes {
		return "", fmt.Errorf("browser runtime %s: configuration byte limit exceeded (%d bytes)", path, browserDiscoveryBytes)
	}
	return string(data), nil
}

func (c *browserClosure) webkitLoaderContexts(payload browserRuntimePayload) error {
	if err := c.inspection(payload.Executable); err != nil {
		return err
	}
	dispatcher, err := c.browserSource(payload.Executable)
	if err != nil {
		return err
	}
	var folders []string
	var launcher string
	for line := range strings.SplitSeq(dispatcher, "\n") {
		line = strings.TrimSpace(line)
		if value, ok := strings.CutPrefix(line, `MINIBROWSER_FOLDER="`); ok {
			value = strings.TrimSuffix(value, ";")
			value, ok = strings.CutSuffix(value, `"`)
			if !ok || value == "" || value == "." || value == ".." || strings.ContainsAny(value, "/\\$\"`") {
				return errors.New("browser runtime cannot resolve WebKit payload selection")
			}
			if !slices.Contains(folders, value) {
				folders = append(folders, value)
			}
		}
		if value, ok := strings.CutPrefix(line, `MINIBROWSER="$SCRIPT_PATH/$MINIBROWSER_FOLDER/`); ok {
			value, ok = strings.CutSuffix(value, `"`)
			if !ok || value == "" || value == "." || value == ".." || strings.ContainsAny(value, "/\\$\"`") {
				return errors.New("browser runtime cannot resolve the WebKit payload wrapper")
			}
			if launcher != "" && launcher != value {
				return errors.New("browser runtime has conflicting WebKit payload wrappers")
			}
			launcher = value
		}
	}
	if len(folders) == 0 || launcher == "" {
		return errors.New("browser runtime has no installed WebKit payload wrappers")
	}
	tools := map[string]any{}
	for _, name := range []string{"dirname", "readlink", "uname"} {
		path := lookPath(name, c.walk.r.host.Path)
		if path == "" {
			return fmt.Errorf("browser runtime wrapper tool is missing: %s", name)
		}
		if err := c.inspection(path); err != nil {
			return err
		}
		tools[name] = path
	}
	for _, folder := range folders {
		directory := pathParent(payload.Executable) + "/" + folder
		if !slices.Contains(payload.LibraryDirectories, directory) {
			return fmt.Errorf("browser runtime %s: WebKit wrapper is outside the installed registry's library directories", directory)
		}
		source := directory + "/" + launcher
		if err := c.inspection(source); err != nil {
			return err
		}
		text, err := c.browserSource(source)
		if err != nil {
			return err
		}
		real, err := resolve(source)
		if err != nil {
			return err
		}
		origin := filepath.Dir(real)
		environment := map[string]any{}
		initialized, executable := false, ""
		expand := func(value string) (string, error) {
			value, ok := strings.CutPrefix(value, `"`)
			if ok {
				value, ok = strings.CutSuffix(value, `"`)
			}
			if !ok || !initialized {
				return "", fmt.Errorf("browser runtime %s: unresolved WebKit wrapper expression", source)
			}
			value = strings.ReplaceAll(value, "${MYDIR}", origin)
			if strings.ContainsAny(value, "$\\\"`") {
				return "", fmt.Errorf("browser runtime %s: unsupported WebKit wrapper expansion", source)
			}
			return value, nil
		}
		for line := range strings.SplitSeq(text, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if executable != "" {
				return fmt.Errorf("browser runtime %s: unexpected command after WebKit exec", source)
			}
			switch {
			case line == `MYDIR="$(dirname $(readlink -f $0))"`:
				initialized = true
			case strings.HasPrefix(line, "export "):
				name, expression, ok := strings.Cut(strings.TrimPrefix(line, "export "), "=")
				if !ok || name == "" || name == "MYDIR" || name[0] >= '0' && name[0] <= '9' || strings.IndexFunc(name, func(ch rune) bool {
					return ch != '_' && (ch < 'A' || ch > 'Z') && (ch < '0' || ch > '9')
				}) >= 0 || strings.HasPrefix(name, "LD_") && name != "LD_LIBRARY_PATH" {
					return fmt.Errorf("browser runtime %s: unsupported WebKit wrapper environment", source)
				}
				value, err := expand(expression)
				if err != nil {
					return err
				}
				environment[name] = value
			case strings.HasPrefix(line, "exec "):
				expression, ok := strings.CutSuffix(strings.TrimPrefix(line, "exec "), ` "$@"`)
				if !ok {
					return fmt.Errorf("browser runtime %s: unsupported WebKit wrapper exec", source)
				}
				executable, err = expand(expression)
				if err != nil {
					return err
				}
			default:
				return fmt.Errorf("browser runtime %s: unsupported WebKit wrapper command", source)
			}
		}
		libraryPath, ok := environment["LD_LIBRARY_PATH"].(string)
		if !ok || libraryPath == "" || !filepath.IsAbs(executable) || !isExecutable(executable) {
			return fmt.Errorf("browser runtime %s: incomplete WebKit wrapper context", source)
		}
		if err := c.loaderContext(directory, source, libraryPath); err != nil {
			return err
		}
		loader := c.loaders[source]
		loader.value["dispatcher"] = payload.Executable
		loader.value["environment"] = environment
		loader.value["executable"] = executable
		loader.value["tools"] = tools
		if err := c.inspection(executable); err != nil {
			return err
		}
	}
	return nil
}

func escapeFontPattern(family string) string {
	return strings.NewReplacer("\\", "\\\\", ":", "\\:", ",", "\\,", "-", "\\-").Replace(family)
}

func browserRuntimeEnvironment() map[string]any {
	value := map[string]any{}
	for _, name := range []string{
		"HOME", "PATH", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_CONFIG_DIRS", "XDG_DATA_HOME", "XDG_DATA_DIRS",
		"PLAYWRIGHT_BROWSERS_PATH", "npm_config_playwright_browsers_path", "npm_package_config_playwright_browsers_path", "INIT_CWD",
		"PWDEBUG", "npm_config_pwdebug", "npm_package_config_pwdebug", "SELENIUM_REMOTE_URL",
		"FONTCONFIG_FILE", "FONTCONFIG_PATH", "FONTCONFIG_SYSROOT", "FC_LANG", "FC_DEBUG", "FREETYPE_PROPERTIES",
		"LANG", "LANGUAGE", "LC_ALL", "LOCPATH", "GCONV_PATH", "TZ", "TZDIR",
	} {
		value[name] = nil
		if text, ok := os.LookupEnv(name); ok {
			value[name] = text
		}
	}
	for _, entry := range os.Environ() {
		name, text, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "LC_") || strings.HasPrefix(name, "LD_") || strings.HasPrefix(name, "FONTCONFIG_") || strings.HasPrefix(name, "FC_") || strings.HasPrefix(name, "FREETYPE_") {
			value[name] = text
		}
	}
	return value
}

type browserClosure struct {
	walk        headerWalk
	files       map[string]any
	directories map[string]string
	missing     map[string]any
	links       map[string]any
	added       map[string]bool
	loaders     map[string]*browserLoaderContext
	loader      *browserLoaderContext
}

type browserLoaderContext struct {
	directory   string
	real        string
	source      string
	libraryPath string
	runner      *runner
	value       map[string]any
}

func newBrowserClosure(r *runner, entries, bytes int64) *browserClosure {
	if r.libraryPaths == nil {
		r.libraryPaths = map[string][]string{}
	}
	return &browserClosure{
		walk:  headerWalk{r: r, root: "/", entryLimit: entries, byteLimit: bytes, links: map[string]any{}, ancestors: map[string]bool{}, resolving: map[string]bool{}},
		files: map[string]any{}, directories: map[string]string{}, missing: map[string]any{}, links: map[string]any{}, added: map[string]bool{}, loaders: map[string]*browserLoaderContext{},
	}
}

func (c *browserClosure) value() map[string]any {
	contexts := map[string]any{}
	for source, loader := range c.loaders {
		contexts[source] = loader.value
	}
	return map[string]any{"files": c.files, "directories": c.directories, "links": c.links, "missing": c.missing, "loader_contexts": contexts}
}

func (c *browserClosure) loaderContext(directory, source, libraryPath string) error {
	real, err := resolve(directory)
	if err != nil {
		return err
	}
	if previous := c.loaders[source]; previous != nil {
		if previous.directory != directory || previous.libraryPath != libraryPath {
			return fmt.Errorf("browser runtime %s: conflicting loader contexts", source)
		}
		return nil
	}
	for _, previous := range c.loaders {
		if previous.directory == directory && previous.libraryPath != libraryPath {
			return fmt.Errorf("browser runtime %s: conflicting loader contexts", directory)
		}
	}
	if err := c.count(source); err != nil {
		return err
	}
	// Only byte digests can be shared when the same ELF binds different SONAMEs in different processes.
	scoped := *c.walk.r
	scoped.libraries = map[string]map[string]string{}
	scoped.libraryPaths = map[string][]string{}
	scoped.libraryEnvironment = environmentWith("LD_LIBRARY_PATH", libraryPath)
	c.loaders[source] = &browserLoaderContext{
		directory: directory, real: real, source: source, libraryPath: libraryPath, runner: &scoped,
		value: map[string]any{"directory": directory, "path": real, "source": source, "LD_LIBRARY_PATH": libraryPath},
	}
	return c.inspection(source)
}

func (c *browserClosure) runtime(logical, real string, digest fileDigest, value map[string]any) error {
	if !digest.elf {
		return nil
	}
	loader := c.loader
	if loader == nil {
		for pass := 0; pass < 2 && loader == nil; pass++ {
			longest := -1
			for _, candidate := range c.loaders {
				path, directory := logical, candidate.directory
				if pass == 1 {
					path, directory = real, candidate.real
				}
				if path == directory || strings.HasPrefix(path, directory+"/") {
					if loader == nil || len(directory) > longest || len(directory) == longest && candidate.source < loader.source {
						loader, longest = candidate, len(directory)
					}
				}
			}
		}
	}
	r := c.walk.r
	runtimes, key := value, "runtime"
	if loader != nil {
		r = loader.runner
		key = loader.source
		runtimes, _ = value["runtime_contexts"].(map[string]any)
		if runtimes == nil {
			runtimes = map[string]any{}
			value["runtime_contexts"] = runtimes
		}
	}
	if _, exists := runtimes[key]; exists {
		return nil
	}
	previous := c.loader
	c.loader = loader
	defer func() { c.loader = previous }()
	runtimes[key] = nil
	libraries, err := r.resolvedLibrariesVisiting(real, true, func(path string) error { return c.add(path, false) })
	if err != nil {
		delete(runtimes, key)
		return err
	}
	runtimes[key] = map[string]any{"bytes": digest.sum, "libraries": libraries}
	for _, path := range r.libraryPaths[real] {
		if err := c.add(path, false); err != nil {
			return err
		}
	}
	return nil
}

func (c *browserClosure) lookup(path, dir, rest, logicalParent string) (string, fs.FileInfo, error) {
	if c.walk.links == nil {
		c.walk.links = map[string]any{}
	}
	real, info, err := c.walk.resolve(dir, rest, logicalParent)
	if len(c.walk.links) != 0 {
		c.links[path] = c.walk.links
		c.walk.links = nil
	}
	return real, info, err
}

// The kernel follows the absolute shebang even when PATH selects another shell.
func (c *browserClosure) inspection(path string) error {
	if err := c.add(path, false); err != nil {
		return err
	}
	real, err := resolve(path)
	if err != nil {
		return err
	}
	digest, err := c.walk.r.digest(real, nil)
	if err != nil || digest.elf {
		return err
	}
	file, err := os.Open(real)
	if err != nil {
		return err
	}
	defer file.Close()
	var prefix [256]byte
	n, err := io.ReadFull(file, prefix[:])
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return err
	}
	if n < 2 || prefix[0] != '#' || prefix[1] != '!' {
		return nil
	}
	end := bytes.IndexByte(prefix[:n], '\n')
	if end < 0 {
		if n == len(prefix) {
			return errors.New("browser runtime inspection shebang exceeds the native limit")
		}
		end = n
	}
	fields := strings.Fields(string(prefix[2:end]))
	if len(fields) == 0 || !filepath.IsAbs(fields[0]) {
		return errors.New("browser runtime inspection has an unresolved interpreter")
	}
	interpreter := fields[0]
	if err := c.add(interpreter, false); err != nil {
		return err
	}
	if filepath.Base(interpreter) == "env" {
		if len(fields) != 2 || strings.HasPrefix(fields[1], "-") {
			return errors.New("browser runtime cannot declare a compound env shebang")
		}
		interpreter = lookPath(fields[1], c.walk.r.host.Path)
		if interpreter == "" {
			return errors.New("browser runtime inspection has a missing env interpreter")
		}
		if err := c.add(interpreter, false); err != nil {
			return err
		}
	} else if len(fields) != 1 {
		return errors.New("browser runtime cannot declare inspection shebang arguments")
	}
	real, err = resolve(interpreter)
	if err != nil {
		return err
	}
	digest, err = c.walk.r.digest(real, nil)
	if err != nil {
		return err
	}
	if !digest.elf {
		return errors.New("browser runtime cannot declare nested inspection interpreters")
	}
	return nil
}

func (c *browserClosure) add(path string, optional bool) error {
	if !filepath.IsAbs(path) {
		absolute, err := os.Getwd()
		if err != nil {
			return err
		}
		path = absolute + "/" + path
	}
	if c.added[path] {
		if value, ok := c.files[path].(map[string]any); ok {
			real := value["path"].(string)
			digest, err := c.walk.r.digest(real, nil)
			if err != nil {
				return err
			}
			return c.runtime(path, real, digest, value)
		}
		return nil
	}
	real, info, err := c.lookup(path, "/", path, "/")
	if optional && errors.Is(err, fs.ErrNotExist) {
		if err := c.count(path); err != nil {
			return err
		}
		c.missing[path] = nil
		c.added[path] = true
		return nil
	}
	if err != nil {
		return fmt.Errorf("browser runtime %s: %w", path, err)
	}
	return c.visit(path, real, info)
}

func (c *browserClosure) count(path string) error {
	if c.walk.entries+c.walk.pending >= c.walk.entryLimit {
		return fmt.Errorf("browser runtime %s: entry limit exceeded (%d entries)", path, c.walk.entryLimit)
	}
	c.walk.entries++
	return nil
}

func (c *browserClosure) visit(logical, real string, info fs.FileInfo) error {
	if c.added[logical] {
		if info.Mode().IsRegular() {
			digest, err := c.walk.r.digest(real, info)
			if err != nil {
				return err
			}
			return c.runtime(logical, real, digest, c.files[logical].(map[string]any))
		}
		return nil
	}
	if err := c.count(logical); err != nil {
		return err
	}
	if info.Mode().IsRegular() {
		digest, err := c.walk.r.digestWithin(real, info, c.walk.byteLimit-c.walk.bytes)
		if errors.Is(err, errByteLimit) {
			return fmt.Errorf("browser runtime %s: byte limit exceeded (%d bytes)", logical, c.walk.byteLimit)
		}
		if err != nil {
			return err
		}
		c.walk.bytes += digest.size
		value := map[string]any{"bytes": digest.sum, "mode": int(info.Mode()), "path": real}
		c.files[logical], c.added[logical] = value, true
		if err := c.runtime(logical, real, digest, value); err != nil {
			return err
		}
		return nil
	}
	if !info.IsDir() {
		return fmt.Errorf("browser runtime %s: unsupported input %s", logical, real)
	}
	if c.walk.r.broadRoot(real) || slices.Contains([]string{"/etc", "/var", "/home", "/usr/lib", "/usr/share", "/usr/local/share", "/var/cache"}, real) {
		return fmt.Errorf("browser runtime %s: dedicated input directory required, not %s", logical, real)
	}
	if c.walk.ancestors[real] {
		return fmt.Errorf("browser runtime %s: directory cycle at %s", logical, real)
	}
	c.walk.ancestors[real] = true
	defer delete(c.walk.ancestors, real)
	file, err := os.Open(real)
	if err != nil {
		return err
	}
	var names []string
	for {
		batch, readErr := file.Readdirnames(256)
		for _, name := range batch {
			if c.walk.entries+c.walk.pending >= c.walk.entryLimit {
				file.Close()
				return fmt.Errorf("browser runtime %s: entry limit exceeded (%d entries)", logical+"/"+name, c.walk.entryLimit)
			}
			c.walk.pending++
			names = append(names, name)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			file.Close()
			return readErr
		}
	}
	if err := file.Close(); err != nil {
		return err
	}
	slices.Sort(names)
	c.directories[logical] = real
	for _, name := range names {
		c.walk.pending--
		path := logical + "/" + name
		child, childInfo, err := c.lookup(path, real, name, logical)
		if err != nil {
			return fmt.Errorf("browser runtime %s: %w", path, err)
		}
		if err := c.visit(path, child, childInfo); err != nil {
			return err
		}
	}
	c.added[logical] = true
	return nil
}

func (c *browserClosure) fontConfiguration(path string) error {
	if err := c.add(path, false); err != nil {
		return err
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Size() > browserDiscoveryBytes {
		return fmt.Errorf("browser runtime %s: configuration byte limit exceeded (%d bytes)", path, browserDiscoveryBytes)
	}
	limited := &io.LimitedReader{R: file, N: browserDiscoveryBytes + 1}
	decoder := xml.NewDecoder(limited)
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			if limited.N == 0 {
				return fmt.Errorf("browser runtime %s: configuration byte limit exceeded (%d bytes)", path, browserDiscoveryBytes)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("browser runtime font configuration %s: %w", path, err)
		}
		start, ok := token.(xml.StartElement)
		if !ok || start.Name.Local != "dir" && start.Name.Local != "cachedir" && start.Name.Local != "include" {
			continue
		}
		var element struct {
			Prefix        string `xml:"prefix,attr"`
			IgnoreMissing string `xml:"ignore_missing,attr"`
			Text          string `xml:",chardata"`
		}
		if err := decoder.DecodeElement(&element, &start); err != nil {
			return err
		}
		name := strings.TrimSpace(element.Text)
		if name == "" {
			return fmt.Errorf("browser runtime %s: empty fontconfig input", path)
		}
		if strings.HasPrefix(name, "~") {
			if name != "~" && !strings.HasPrefix(name, "~/") {
				return fmt.Errorf("browser runtime %s: unsupported fontconfig home lookup", path)
			}
			name = c.walk.r.home() + strings.TrimPrefix(name, "~")
		}
		switch element.Prefix {
		case "":
			if !filepath.IsAbs(name) {
				base := "/etc/fonts"
				if search := os.Getenv("FONTCONFIG_PATH"); search != "" {
					paths := filepath.SplitList(search)
					if len(paths) != 1 {
						return errors.New("browser runtime cannot resolve a relative fontconfig include against multiple search paths")
					}
					base = paths[0]
				}
				name = base + "/" + name
			}
		case "relative":
			name = pathParent(path) + "/" + name
		case "cwd":
			if !filepath.IsAbs(name) {
				wd, err := os.Getwd()
				if err != nil {
					return err
				}
				name = wd + "/" + name
			}
		case "xdg":
			variable, fallback := "XDG_DATA_HOME", "/.local/share"
			if start.Name.Local == "cachedir" {
				variable, fallback = "XDG_CACHE_HOME", "/.cache"
			} else if start.Name.Local == "include" {
				variable, fallback = "XDG_CONFIG_HOME", "/.config"
			}
			base := os.Getenv(variable)
			if base == "" {
				base = c.walk.r.home() + fallback
			}
			name = base + "/" + name
		default:
			return fmt.Errorf("browser runtime %s: unsupported fontconfig prefix %s", path, element.Prefix)
		}
		if sysroot := os.Getenv("FONTCONFIG_SYSROOT"); sysroot != "" {
			name = strings.TrimRight(sysroot, "/") + "/" + strings.TrimLeft(name, "/")
		}
		optional := start.Name.Local != "include" || element.IgnoreMissing == "yes" || element.IgnoreMissing == "true"
		if err := c.add(name, optional); err != nil {
			return err
		}
	}
}

// Docs' Chromium capture mapped PCI, Wayland and XCB shared-memory libraries;
// it established no required-extra-library set for the prepared browser profiles.
// VA produced only negative lookups.
var browserDynamicSONAMEs = [...]string{"libpci.so.3", "libwayland-client.so.0", "libxcb-shm.so.0", "libva.so.2"}

func (c *browserClosure) browserDynamicLibraries(report string, directories []string, requireDocsCapture bool, loaderFiles ...string) (map[string]any, error) {
	for _, dir := range directories {
		if !filepath.IsAbs(dir) {
			return nil, errors.New("browser runtime discovery returned a relative loader directory")
		}
	}
	requests := map[string]bool{}
	for _, name := range browserDynamicSONAMEs {
		requests[name] = requireDocsCapture && name != "libva.so.2"
	}
	candidates := map[string]any{}
	addRequests := func(text string) error {
		for _, name := range strings.FieldsFunc(text, func(ch rune) bool { return ch == ':' || ch == ' ' || ch == '\t' || ch == '\n' }) {
			if strings.ContainsAny(name, "${}") {
				return errors.New("browser runtime cannot resolve dynamic loader tokens")
			}
			if strings.Contains(name, "/") {
				if err := c.add(name, false); err != nil {
					return err
				}
				candidates[name] = name
			} else {
				requests[name] = true
			}
		}
		return nil
	}
	for _, name := range []string{"LD_PRELOAD", "LD_AUDIT"} {
		if err := addRequests(os.Getenv(name)); err != nil {
			return nil, err
		}
	}
	for _, path := range loaderFiles {
		if filepath.Base(path) != "ld.so.preload" {
			continue
		}
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(file, browserDiscoveryBytes+1))
		closeErr := file.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if len(data) > browserDiscoveryBytes {
			return nil, fmt.Errorf("browser runtime %s: loader configuration byte limit exceeded (%d bytes)", path, browserDiscoveryBytes)
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			line, _, _ = strings.Cut(line, "#")
			if err := addRequests(line); err != nil {
				return nil, err
			}
		}
	}
	for name, required := range requests {
		paths := []string{}
		search := slices.Clone(directories)
		libraryPath := os.Getenv("LD_LIBRARY_PATH")
		if c.loader != nil {
			libraryPath = c.loader.libraryPath
		}
		if value := libraryPath; value != "" {
			if strings.ContainsAny(value, "${}") {
				return nil, errors.New("browser runtime cannot resolve dynamic loader search tokens")
			}
			search = append(strings.Split(strings.ReplaceAll(value, ";", ":"), ":"), search...)
		}
		for line := range strings.SplitSeq(report, "\n") {
			fields := strings.Fields(line)
			if len(fields) < 4 || fields[0] != name || fields[len(fields)-2] != "=>" {
				continue
			}
			path := fields[len(fields)-1]
			if !filepath.IsAbs(path) {
				return nil, fmt.Errorf("browser runtime unresolved loader candidate for %s", name)
			}
			if err := c.add(path, true); err != nil {
				return nil, err
			}
			if isRegular(path) {
				paths = append(paths, path)
			}
			search = append(search, filepath.Dir(path))
		}
		for _, dir := range search {
			if dir == "" {
				dir = "."
			}
			for _, suffix := range []string{"", "/glibc-hwcaps/x86-64-v2", "/glibc-hwcaps/x86-64-v3", "/glibc-hwcaps/x86-64-v4"} {
				path := dir + suffix + "/" + name
				if err := c.add(path, true); err != nil {
					return nil, err
				}
				if isRegular(path) && !slices.Contains(paths, path) {
					paths = append(paths, path)
				}
			}
		}
		if required && len(paths) == 0 {
			return nil, fmt.Errorf("browser runtime missing native loader family %s", name)
		}
		candidates[name] = paths
	}
	return candidates, nil
}
