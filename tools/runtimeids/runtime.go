package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const pythonSysconfigScript = `import json, sysconfig; print(json.dumps({key: sysconfig.get_path(key) for key in ("stdlib", "platstdlib")}, sort_keys=True))`
const perlConfigScript = `print "$_\t$Config{$_}\n" for qw(privlibexp archlibexp);`

// When the ldconfig cache misses, find_library falls back to a compiler link
// that writes a temporary file; the audit hook refuses that write, so a miss fails.
// dlinfo and /proc/self/maps name the file the loader mapped, which a SONAME does
// not. The text is the native capture's probe, whose argv the tests replay.
const libpqScript = `import ctypes
import ctypes.util
import json
import os
import stat
import sys

refused = []

def read_only(event, args):
    if event == "open" and args[0] != os.devnull and args[2] & (os.O_WRONLY | os.O_RDWR | os.O_CREAT | os.O_TRUNC | os.O_APPEND):
        refused.append([event, str(args[0])])
        raise PermissionError("read-only libpq probe refused a file write")
    if event == "subprocess.Popen" and (args[0] != "/sbin/ldconfig" or list(args[1]) != ["/sbin/ldconfig", "-p"]):
        refused.append([event, str(args[0])])
        raise PermissionError("read-only libpq probe refused a discovery subprocess")

sys.addaudithook(read_only)
try:
    name = ctypes.util.find_library("pq")
finally:
    print(json.dumps({"refused": refused}), flush=True)
print(json.dumps({"find_library": name}), flush=True)
if name is None:
    sys.exit("ctypes.util.find_library returned None for pq")
library = ctypes.CDLL(name)

class LinkMap(ctypes.Structure):
    _fields_ = [("l_addr", ctypes.c_void_p), ("l_name", ctypes.c_char_p)]

link = ctypes.POINTER(LinkMap)()
dlinfo = ctypes.CDLL(None).dlinfo
dlinfo.argtypes = [ctypes.c_void_p, ctypes.c_int, ctypes.c_void_p]
dlinfo.restype = ctypes.c_int
if dlinfo(library._handle, 2, ctypes.byref(link)) != 0 or not link:
    sys.exit("dlinfo RTLD_DI_LINKMAP failed for the loaded pq handle")
loaded = os.fsdecode(link.contents.l_name)
print(json.dumps({"loader_path": loaded}), flush=True)
real = os.path.realpath(loaded, strict=True)
print(json.dumps({"realpath": real, "regular_file": stat.S_ISREG(os.stat(real).st_mode)}), flush=True)
with open("/proc/self/maps") as maps:
    mapped = sorted({fields[5] for fields in (line.rstrip("\n").split(maxsplit=5) for line in maps) if len(fields) == 6 and "libpq" in os.path.basename(fields[5])})
print(json.dumps({"mapped_paths": mapped}), flush=True)
if not os.path.isabs(loaded) or real not in mapped:
    sys.exit("the loader path of pq is not absolute or its real file is not mapped")
`

func pythonRoots(output []byte) ([]string, error) {
	value, err := decodeObject(output)
	if err != nil {
		return nil, fmt.Errorf("Python sysconfig: %w", err)
	}
	roots := make([]string, 0, 2)
	for _, key := range []string{"stdlib", "platstdlib"} {
		root, ok := value[key].(string)
		if !ok || !filepath.IsAbs(root) {
			return nil, fmt.Errorf("Python sysconfig has no absolute %s root", key)
		}
		roots = append(roots, root)
	}
	return roots, nil
}

func perlRoots(output []byte) ([]string, error) {
	paths := make(map[string]string, 2)
	for _, line := range strings.Split(strings.TrimSuffix(string(output), "\n"), "\n") {
		key, path, ok := strings.Cut(line, "\t")
		if !ok || (key != "privlibexp" && key != "archlibexp") || !filepath.IsAbs(path) || paths[key] != "" {
			return nil, fmt.Errorf("invalid Perl Config library root")
		}
		paths[key] = path
	}
	if len(paths) != 2 {
		return nil, fmt.Errorf("Perl Config has no core or architecture library root")
	}
	return []string{paths["privlibexp"], paths["archlibexp"]}, nil
}

func (m *measurement) language(ctx context.Context, name string) (any, error) {
	path, err := m.resolve(ctx, name)
	if err != nil {
		return nil, err
	}
	if path == "" {
		return "absent", nil
	}
	var output []byte
	var roots []string
	if name == "python3" {
		output, err = m.run(ctx, path, "-B", "-c", pythonSysconfigScript)
		if err == nil {
			roots, err = pythonRoots(output)
		}
	} else {
		output, err = m.run(ctx, path, "-MConfig", "-e", perlConfigScript)
		if err == nil {
			roots, err = perlRoots(output)
		}
	}
	if err != nil {
		return nil, err
	}
	program, err := m.program(ctx, path)
	if err != nil {
		return nil, err
	}
	trees := make([]any, 0, len(roots))
	seen := make(map[string]bool, len(roots))
	for _, root := range roots {
		real, err := filepath.EvalSymlinks(root)
		if err != nil {
			return nil, err
		}
		if seen[real] {
			continue
		}
		seen[real] = true
		tree, err := m.systemTree(real)
		if err != nil {
			return nil, err
		}
		trees = append(trees, tree)
	}
	return map[string]any{"program": program, "trees": trees}, nil
}

func libpqPaths(output []byte) (string, string, error) {
	lines := strings.Split(strings.TrimSuffix(string(output), "\n"), "\n")
	if len(lines) != 5 {
		return "", "", fmt.Errorf("incomplete libpq loaded-file response")
	}
	values := make([]map[string]any, len(lines))
	for i, line := range lines {
		value, err := decodeObject([]byte(line))
		if err != nil {
			return "", "", fmt.Errorf("libpq loaded-file response: %w", err)
		}
		values[i] = value
	}
	refused, refusedOK := values[0]["refused"].([]any)
	name, nameOK := values[1]["find_library"].(string)
	loaded, loadedOK := values[2]["loader_path"].(string)
	real, realOK := values[3]["realpath"].(string)
	mapped, mappedOK := values[4]["mapped_paths"].([]any)
	if !refusedOK || len(refused) != 0 || !nameOK || name == "" || !loadedOK || !filepath.IsAbs(loaded) || !realOK || !filepath.IsAbs(real) || values[3]["regular_file"] != true || !mappedOK || !slices.Contains(mapped, any(real)) {
		return "", "", fmt.Errorf("libpq response does not identify an unrefused mapped regular file")
	}
	return loaded, real, nil
}

func (m *measurement) libpq(ctx context.Context) (any, error) {
	python, err := m.resolve(ctx, "python3")
	if err != nil {
		return nil, err
	}
	if python == "" {
		return nil, fmt.Errorf("python3 is required to measure libpq")
	}
	output, err := m.run(ctx, python, "-B", "-c", "exec("+strconv.Quote(libpqScript)+")")
	if err != nil {
		return nil, err
	}
	loaded, real, err := libpqPaths(output)
	if err != nil {
		return nil, err
	}
	file, err := m.fileRecord(real)
	if err != nil {
		return nil, err
	}
	return map[string]any{"loader_path": loaded, "realpath": real, "file": file}, nil
}

func probeInteger(output []byte) (int, error) {
	value := strings.TrimSpace(string(output))
	if value == "" || strings.IndexFunc(value, func(r rune) bool { return r < '0' || r > '9' }) != -1 {
		return 0, fmt.Errorf("expected a nonnegative integer probe result")
	}
	number, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("integer probe result: %w", err)
	}
	return number, nil
}

func (m *measurement) sysctl(name string, optional bool) ([]byte, error) {
	path := filepath.Join(m.procSys, "kernel", name)
	if _, err := os.Lstat(path); err != nil {
		if optional && errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("sysctl is not a regular file: %s", path)
	}
	return os.ReadFile(path)
}

func kernelRecord(uname, clock, pid, yama []byte) (any, error) {
	fields := strings.Fields(string(uname))
	if len(fields) != 2 {
		return nil, fmt.Errorf("unrecognized uname -r -m output")
	}
	ticks, err := probeInteger(clock)
	if err != nil || ticks == 0 {
		return nil, fmt.Errorf("invalid getconf CLK_TCK result")
	}
	pidMax, err := probeInteger(pid)
	if err != nil || pidMax == 0 {
		return nil, fmt.Errorf("invalid kernel.pid_max result")
	}
	var ptrace any = "absent"
	if yama != nil {
		ptrace, err = probeInteger(yama)
		if err != nil {
			return nil, fmt.Errorf("kernel.yama.ptrace_scope: %w", err)
		}
	}
	return map[string]any{"release": fields[0], "machine": fields[1], "clock_ticks": ticks, "pid_max": pidMax, "ptrace_scope": ptrace}, nil
}

func (m *measurement) kernel(ctx context.Context) (any, error) {
	outputs := make([][]byte, 0, 2)
	for _, probe := range []struct {
		name string
		args []string
	}{
		{"uname", []string{"-r", "-m"}}, {"getconf", []string{"CLK_TCK"}},
	} {
		path, err := m.resolve(ctx, probe.name)
		if err != nil {
			return nil, err
		}
		if path == "" {
			return nil, fmt.Errorf("%s is required to measure the kernel", probe.name)
		}
		output, err := m.run(ctx, path, probe.args...)
		if err != nil {
			return nil, err
		}
		outputs = append(outputs, output)
	}
	pid, err := m.sysctl("pid_max", false)
	if err != nil {
		return nil, err
	}
	yama, err := m.sysctl("yama/ptrace_scope", true)
	if err != nil {
		return nil, err
	}
	return kernelRecord(outputs[0], outputs[1], pid, yama)
}

func (m *measurement) namespaces(ctx context.Context) (any, error) {
	programs := make(map[string]any, 4)
	var sudoExit any = "absent"
	for _, name := range []string{"setpriv", "unshare", "mount", "sudo"} {
		path, err := m.resolve(ctx, name)
		if err != nil {
			return nil, err
		}
		if path == "" {
			programs[name] = "absent"
			continue
		}
		programs[name], err = m.program(ctx, path)
		if err != nil {
			return nil, err
		}
		if name == "sudo" {
			sudoExit = 0
			if _, err := m.run(ctx, path, "-n", "true"); err != nil {
				var exited *exec.ExitError
				if !errors.As(err, &exited) || exited.ExitCode() < 0 || ctx.Err() != nil {
					return nil, err
				}
				sudoExit = exited.ExitCode()
			}
		}
	}
	var apparmor any = "absent"
	output, err := m.sysctl("apparmor_restrict_unprivileged_userns", true)
	if err != nil {
		return nil, err
	}
	if output != nil {
		apparmor, err = probeInteger(output)
		if err != nil {
			return nil, fmt.Errorf("kernel.apparmor_restrict_unprivileged_userns: %w", err)
		}
	}
	return map[string]any{"programs": programs, "sudo_exit": sudoExit, "apparmor_restrict_unprivileged_userns": apparmor}, nil
}
