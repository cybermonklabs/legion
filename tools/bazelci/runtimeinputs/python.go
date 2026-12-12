package runtimeinputs

import (
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// This is introspection only. Go reads and hashes all reported bytes and inputidentity is
// the sole identity encoder. -I selects the interpreter's own paths, not the invoking checkout.
const pythonProbe = `
import ctypes
import ctypes.util
import importlib
import json
import os
import sys
import sysconfig
names = ("ctypes", "_ctypes", "hashlib", "json", "re", "shutil", "socket", "ssl", "subprocess", "urllib.parse", "yaml")
modules = {}
for name in names:
    try:
        module = importlib.import_module(name)
    except ModuleNotFoundError as error:
        if name != "yaml" or error.name != "yaml":
            raise
        modules[name] = None
    else:
        modules[name] = getattr(module, "__file__", None)
libpq = None
found = ctypes.util.find_library("pq")
if found:
    try:
        library = ctypes.CDLL(found)
    except OSError:
        pass
    else:
        class DlInfo(ctypes.Structure):
            _fields_ = [("dli_fname", ctypes.c_char_p), ("dli_fbase", ctypes.c_void_p), ("dli_sname", ctypes.c_char_p), ("dli_saddr", ctypes.c_void_p)]
        loader = ctypes.CDLL(None)
        if not hasattr(loader, "dladdr"):
            loader = ctypes.CDLL(ctypes.util.find_library("dl"))
        loader.dladdr.argtypes = [ctypes.c_void_p, ctypes.POINTER(DlInfo)]
        loader.dladdr.restype = ctypes.c_int
        info = DlInfo()
        address = ctypes.cast(library.PQconninfoParse, ctypes.c_void_p)
        if not loader.dladdr(address, ctypes.byref(info)) or not info.dli_fname:
            raise ValueError("cannot resolve the loaded libpq")
        libpq = os.path.realpath(os.fsdecode(info.dli_fname))
for name, module in tuple(sys.modules.items()):
    path = getattr(module, "__file__", None)
    if path:
        if path.endswith((".pyc", ".pyo")) or not os.path.isfile(path):
            raise ValueError("Python runtime inputs require unpacked source modules")
        modules[name] = path
stdlib_roots = sorted({os.path.realpath(path) for path in (sysconfig.get_path("stdlib"), sysconfig.get_path("platstdlib"), sysconfig.get_config_var("DESTSHARED")) if path})
stdlib_roots = [root for root in stdlib_roots if not any(root != other and os.path.commonpath((root, other)) == other for other in stdlib_roots)]
yaml_module = sys.modules.get("yaml")
yaml_roots = list(getattr(yaml_module, "__path__", ()))
def path_bytes(path):
    return os.fsencode(path).hex() if path else None
print(json.dumps({
    "executable": path_bytes(sys.executable),
    "version_info": dict(zip(("major", "minor", "micro", "releaselevel", "serial"), sys.version_info)),
    "libpq": path_bytes(libpq),
    "modules": {name: path_bytes(os.path.realpath(path)) if path else None for name, path in modules.items()},
    "stdlib_roots": [path_bytes(path) for path in stdlib_roots],
    "site_roots": sorted({path_bytes(os.path.realpath(path)) for path in (sysconfig.get_path("purelib"), sysconfig.get_path("platlib")) if path}),
    "yaml_roots": [path_bytes(os.path.realpath(path)) for path in yaml_roots],
}))
`

func (r *runner) python(binary string) (any, error) {
	if binary == "" {
		return nil, nil
	}
	text, err := output(binary, "-I", "-c", pythonProbe)
	if err != nil {
		return nil, err
	}
	runtime, err := ParseObject(text)
	if err != nil {
		return nil, errors.New("cannot inspect the selected Python runtime")
	}
	// Paths cross the probe boundary as filesystem bytes, not JSON's replacement of
	// unpaired surrogate escapes. The projection keeps the original path bytes.
	if err := decodePythonPaths(runtime); err != nil {
		return nil, err
	}
	return r.pythonRuntime(runtime)
}

func decodePythonPaths(runtime map[string]any) error {
	path := func(value any) (any, error) {
		if value == nil {
			return nil, nil
		}
		text, ok := value.(string)
		if !ok {
			return nil, errors.New("Python probe reported an invalid filesystem path")
		}
		decoded, err := hex.DecodeString(text)
		if err != nil {
			return nil, errors.New("Python probe reported an invalid filesystem path")
		}
		return string(decoded), nil
	}
	var err error
	for _, key := range []string{"executable", "libpq"} {
		runtime[key], err = path(runtime[key])
		if err != nil {
			return err
		}
	}
	modules, ok := runtime["modules"].(map[string]any)
	if !ok {
		return errors.New("Python runtime probe did not report modules")
	}
	for name, value := range modules {
		modules[name], err = path(value)
		if err != nil {
			return err
		}
	}
	for _, key := range []string{"stdlib_roots", "site_roots", "yaml_roots"} {
		paths, ok := runtime[key].([]any)
		if !ok {
			return errors.New("Python runtime probe did not report payload paths")
		}
		for i, value := range paths {
			paths[i], err = path(value)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func stringList(value any) ([]string, error) {
	list, ok := value.([]any)
	if !ok {
		return nil, errors.New("runtime probe did not report a path list")
	}
	result := make([]string, len(list))
	for i, item := range list {
		if result[i], ok = item.(string); !ok || result[i] == "" {
			return nil, errors.New("runtime probe reported an invalid path")
		}
	}
	return result, nil
}

func (r *runner) pythonRuntime(runtime map[string]any) (any, error) {
	file := func(value any) (any, error) {
		if value == nil {
			return nil, nil
		}
		path, ok := value.(string)
		if !ok || path == "" || strings.HasSuffix(path, ".pyc") || strings.HasSuffix(path, ".pyo") || !isRegular(path) {
			return nil, errors.New("Python runtime inputs require unpacked source modules")
		}
		return r.executableInputs(path)
	}
	executable, err := file(runtime["executable"])
	if err != nil || executable == nil {
		return nil, errors.New("cannot resolve the selected Python executable")
	}
	libpq, err := file(runtime["libpq"])
	if err != nil {
		return nil, err
	}
	reported, ok := runtime["modules"].(map[string]any)
	if !ok {
		return nil, errors.New("Python runtime probe did not report modules")
	}
	modules := make(map[string]any, len(reported))
	for name, path := range reported {
		modules[name], err = file(path)
		if err != nil {
			return nil, err
		}
	}
	sites, err := stringList(runtime["site_roots"])
	if err != nil {
		return nil, err
	}
	payloads := map[string]any{}
	for _, kind := range []string{"stdlib", "yaml"} {
		roots, err := stringList(runtime[kind+"_roots"])
		if err != nil {
			return nil, err
		}
		values := make([]any, 0, len(roots))
		for _, root := range roots {
			var excluded []string
			if kind == "stdlib" {
				excluded = sites
			}
			value, err := r.pythonTree(root, excluded)
			if err != nil {
				return nil, err
			}
			values = append(values, value)
		}
		if kind == "yaml" && len(values) == 0 {
			payloads[kind] = nil
		} else {
			payloads[kind] = values
		}
	}
	return map[string]any{"executable": executable, "version_info": runtime["version_info"], "libpq": libpq, "modules": modules, "payloads": payloads}, nil
}

func (r *runner) pythonTree(root string, sites []string) (map[string]any, error) {
	root, err := resolve(root)
	if err != nil {
		return nil, err
	}
	excluded := make(map[string]bool, len(sites))
	for _, site := range sites {
		excluded[normalizedPath(site)] = true
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() || r.broadRoot(root) || excluded[root] {
		return nil, errors.New("Python runtime inputs require a dedicated, unpacked runtime directory")
	}
	files := map[string]any{}
	var visit func(string, string) error
	visit = func(dir, prefix string) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return errors.New("cannot read the complete Python runtime payload")
		}
		for _, entry := range entries {
			name := entry.Name()
			path := filepath.Join(dir, name)
			info, err := os.Stat(path)
			if err != nil {
				if strings.HasSuffix(name, ".pyc") || strings.HasSuffix(name, ".pyo") {
					continue
				}
				return errors.New("cannot read the complete Python runtime payload")
			}
			if info.IsDir() {
				if name == "__pycache__" || name == "site-packages" || name == "dist-packages" || excluded[normalizedPath(path)] {
					continue
				}
				if entry.Type()&os.ModeSymlink != 0 {
					return errors.New("Python runtime payload directory symlinks are unsupported")
				}
				if err := visit(path, prefix+name+"/"); err != nil {
					return err
				}
			} else {
				if strings.HasSuffix(name, ".pyc") || strings.HasSuffix(name, ".pyo") {
					continue
				}
				if !info.Mode().IsRegular() {
					return errors.New("Python runtime payload contains an unsupported file")
				}
				files[prefix+name], err = r.executableInputs(path)
				if err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := visit(root, ""); err != nil {
		return nil, err
	}
	return files, nil
}
