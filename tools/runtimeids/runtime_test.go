package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// Each <name>-<arch>.txt is an unmodified capture from a GitHub-hosted amd64 or
// arm64 runner in https://github.com/cybermonklabs/legion/actions/runs/49078172634,
// whose first line is the probe's command; sudo-n-true-<arch>.status is the
// status of that probe's empty output.
func runtimeCommand(t *testing.T, name string) []string {
	t.Helper()
	switch name {
	case "python-sysconfig":
		return []string{"python3", "-B", "-c", pythonSysconfigScript}
	case "perl-config":
		return []string{"perl", "-MConfig", "-e", perlConfigScript}
	case "libpq-loaded-file":
		return []string{"python3", "-B", "-c", "exec(" + strconv.Quote(libpqScript) + ")"}
	case "uname":
		return []string{"uname", "-r", "-m"}
	case "clock-ticks":
		return []string{"getconf", "CLK_TCK"}
	case "kernel-pid-max":
		return []string{"cat", "/proc/sys/kernel/pid_max"}
	case "kernel-yama-ptrace-scope":
		return []string{"cat", "/proc/sys/kernel/yama/ptrace_scope"}
	case "kernel-apparmor-restrict-unprivileged-userns":
		return []string{"cat", "/proc/sys/kernel/apparmor_restrict_unprivileged_userns"}
	case "sudo-n-true":
		return []string{"sudo", "-n", "true"}
	}
	t.Fatalf("unknown capture %q", name)
	return nil
}

func runtimeCapture(t *testing.T, name, arch string) []byte {
	t.Helper()
	args := runtimeCommand(t, name)
	data, err := os.ReadFile(filepath.Join("testdata", name+"-"+arch+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	header, payload, ok := bytes.Cut(data, []byte("\n"))
	want := "# command:"
	for _, arg := range args {
		want += " '" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
	}
	if !ok || string(header) != want {
		t.Fatalf("capture has no original %s command: %q", name, header)
	}
	return payload
}

func testRuntimeFixtures(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			roots, err := pythonRoots(runtimeCapture(t, "python-sysconfig", arch))
			if err != nil || !reflect.DeepEqual(roots, []string{"/usr/lib/python3.12", "/usr/lib/python3.12"}) {
				t.Fatalf("Python roots = %v, %v", roots, err)
			}
			multiarch, machine := "x86_64", "x86_64"
			if arch == "arm64" {
				multiarch, machine = "aarch64", "aarch64"
			}
			roots, err = perlRoots(runtimeCapture(t, "perl-config", arch))
			wantRoots := []string{"/usr/share/perl/5.38", "/usr/lib/" + multiarch + "-linux-gnu/perl/5.38"}
			if err != nil || !reflect.DeepEqual(roots, wantRoots) {
				t.Fatalf("Perl roots = %v, %v; want %v", roots, err, wantRoots)
			}
			loaded, real, err := libpqPaths(runtimeCapture(t, "libpq-loaded-file", arch))
			if err != nil || loaded != "/lib/"+multiarch+"-linux-gnu/libpq.so.5" || real != "/usr/lib/"+multiarch+"-linux-gnu/libpq.so.5.19" {
				t.Fatalf("loaded libpq = %q, %q, %v", loaded, real, err)
			}
			kernel, err := kernelRecord(runtimeCapture(t, "uname", arch), runtimeCapture(t, "clock-ticks", arch), runtimeCapture(t, "kernel-pid-max", arch), runtimeCapture(t, "kernel-yama-ptrace-scope", arch))
			wantKernel := map[string]any{"release": "7.0.0-1020-azure", "machine": machine, "clock_ticks": 100, "pid_max": 4194304, "ptrace_scope": 1}
			if err != nil || !reflect.DeepEqual(kernel, wantKernel) {
				t.Fatalf("kernel = %#v, %v; want %#v", kernel, err, wantKernel)
			}
			dir := t.TempDir()
			runtimeFixture(t, dir, arch)
			m := runtimeMeasurement(t, dir)
			for _, name := range []string{"PYTHON", "PERL"} {
				value, err := m.measure(context.Background(), name)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				trees := value.(map[string]any)["trees"].([]any)
				want := 1
				if name == "PERL" {
					want = 2
				}
				if len(trees) != want {
					t.Fatalf("%s measured %d trees; want %d", name, len(trees), want)
				}
			}
			value, err := m.measure(context.Background(), "NAMESPACES")
			if err != nil || value.(map[string]any)["sudo_exit"] != 0 || value.(map[string]any)["apparmor_restrict_unprivileged_userns"] != 1 {
				t.Fatalf("namespace capability record = %#v, %v", value, err)
			}
		})
	}
}

func testRuntimeMalformedCaptures(t *testing.T) {
	python := runtimeCapture(t, "python-sysconfig", "amd64")
	perl := runtimeCapture(t, "perl-config", "amd64")
	pq := runtimeCapture(t, "libpq-loaded-file", "amd64")
	for _, test := range []struct {
		name string
		read func([]byte) error
		data []byte
	}{
		{"python-truncated", func(b []byte) error { _, err := pythonRoots(b); return err }, python[:len(python)/2]},
		{"python-missing-root", func(b []byte) error { _, err := pythonRoots(b); return err }, bytes.ReplaceAll(python, []byte(`"platstdlib"`), []byte(`"other"`))},
		{"python-relative", func(b []byte) error { _, err := pythonRoots(b); return err }, bytes.ReplaceAll(python, []byte("/usr/lib/"), []byte("relative/"))},
		{"python-extra-json", func(b []byte) error { _, err := pythonRoots(b); return err }, append(bytes.Clone(python), []byte("{}")...)},
		{"perl-missing-root", func(b []byte) error { _, err := perlRoots(b); return err }, bytes.SplitN(perl, []byte("\n"), 2)[0]},
		{"perl-relative", func(b []byte) error { _, err := perlRoots(b); return err }, bytes.ReplaceAll(perl, []byte("/usr/"), []byte("relative/"))},
		{"perl-duplicate", func(b []byte) error { _, err := perlRoots(b); return err }, append(bytes.Clone(perl), perl...)},
		{"pq-truncated", func(b []byte) error { _, _, err := libpqPaths(b); return err }, pq[:len(pq)/2]},
		{"pq-relative", func(b []byte) error { _, _, err := libpqPaths(b); return err }, bytes.ReplaceAll(pq, []byte(`"/lib/`), []byte(`"relative/`))},
		{"pq-not-regular", func(b []byte) error { _, _, err := libpqPaths(b); return err }, bytes.ReplaceAll(pq, []byte("true"), []byte("false"))},
		{"pq-not-mapped", func(b []byte) error { _, _, err := libpqPaths(b); return err }, bytes.ReplaceAll(pq, []byte(`"mapped_paths"`), []byte(`"other"`))},
		{"pq-only-soname", func(b []byte) error { _, _, err := libpqPaths(b); return err }, []byte(strings.SplitN(string(pq), "\n", 3)[1])},
		{"pq-refused-fallback", func(b []byte) error { _, _, err := libpqPaths(b); return err }, bytes.ReplaceAll(pq, []byte(`"refused": []`), []byte(`"refused": [["subprocess.Popen", "gcc"]]`))},
		{"pq-extra-json", func(b []byte) error { _, _, err := libpqPaths(b); return err }, append(bytes.Clone(pq), []byte("{}\n")...)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := test.read(test.data); err == nil {
				t.Fatal("accepted malformed captured output")
			}
		})
	}
	uname := runtimeCapture(t, "uname", "amd64")
	clock := runtimeCapture(t, "clock-ticks", "amd64")
	pid := runtimeCapture(t, "kernel-pid-max", "amd64")
	yama := runtimeCapture(t, "kernel-yama-ptrace-scope", "amd64")
	for i := range 4 {
		inputs := [][]byte{uname, clock, pid, yama}
		inputs[i] = append(bytes.Clone(inputs[i]), []byte("invalid\n")...)
		if _, err := kernelRecord(inputs[0], inputs[1], inputs[2], inputs[3]); err == nil {
			t.Fatalf("accepted malformed kernel probe %d", i)
		}
	}
}

func runtimeFixture(t *testing.T, directory, arch string) map[string]string {
	t.Helper()
	cat, err := exec.LookPath("cat")
	if err != nil {
		t.Fatal(err)
	}
	paths := make(map[string]string)
	for _, name := range []string{"gh", "openssl", "busybox", "setpriv", "unshare", "mount"} {
		paths[strings.ToUpper(name)] = filepath.Join(directory, name)
		fixtureFile(t, paths[strings.ToUpper(name)], "#!/bin/sh\n# synthetic "+name+" bytes\nexit 0\n", 0o755)
	}
	paths["PYTHON"] = filepath.Join(directory, "stdlib", "os.py")
	paths["PLATSTDLIB"] = filepath.Join(directory, "platstdlib", "_fixture.so")
	paths["PERL"] = filepath.Join(directory, "privlib", "strict.pm")
	paths["ARCHLIB"] = filepath.Join(directory, "archlib", "Config.pm")
	paths["LIBPQ"] = filepath.Join(directory, "libpq.so.5.19")
	paths["DISPATCH_WEB_DIST"] = filepath.Join(directory, "packages", "dispatch", "web", "dist", "assets", "app.js")
	for _, name := range []string{"PYTHON", "PLATSTDLIB", "PERL", "ARCHLIB", "LIBPQ", "DISPATCH_WEB_DIST"} {
		fixtureFile(t, paths[name], "synthetic "+name+" filesystem bytes", 0o644)
	}
	libpqLink := filepath.Join(directory, "libpq.so.5")
	if err := os.Symlink(filepath.Base(paths["LIBPQ"]), libpqLink); err != nil {
		t.Fatal(err)
	}
	python := bytes.ReplaceAll(runtimeCapture(t, "python-sysconfig", arch), []byte("/usr/lib/python3.12"), []byte(filepath.Dir(paths["PYTHON"])))
	perl := runtimeCapture(t, "perl-config", arch)
	roots := strings.Split(strings.TrimSpace(string(perl)), "\n")
	for i, root := range roots {
		_, old, _ := strings.Cut(root, "\t")
		next := filepath.Dir(paths["PERL"])
		if i == 1 {
			next = filepath.Dir(paths["ARCHLIB"])
		}
		perl = bytes.ReplaceAll(perl, []byte(old), []byte(next))
	}
	pq := runtimeCapture(t, "libpq-loaded-file", arch)
	multiarch := "x86_64"
	if arch == "arm64" {
		multiarch = "aarch64"
	}
	pq = bytes.ReplaceAll(pq, []byte("/usr/lib/"+multiarch+"-linux-gnu/libpq.so.5.19"), []byte(paths["LIBPQ"]))
	pq = bytes.ReplaceAll(pq, []byte("/lib/"+multiarch+"-linux-gnu/libpq.so.5"), []byte(libpqLink))
	for name, data := range map[string][]byte{"python-sysconfig": python, "perl-config": perl, "libpq-loaded-file": pq, "uname": runtimeCapture(t, "uname", arch), "clock-ticks": runtimeCapture(t, "clock-ticks", arch)} {
		paths[name] = filepath.Join(directory, "responses", name)
		fixtureFile(t, paths[name], string(data), 0o644)
	}
	for _, tool := range []struct {
		name      string
		responses []string
	}{
		{"python3", []string{"python-sysconfig", "libpq-loaded-file"}},
		{"perl", []string{"perl-config"}},
		{"uname", []string{"uname"}},
		{"getconf", []string{"clock-ticks"}},
	} {
		script := "#!/bin/sh\n"
		for _, response := range tool.responses {
			argv := runtimeCommand(t, response)
			script += "if " + replayArguments(argv[1:]...) + "; then exec " + shellWord(cat) + " " + shellWord(paths[response]) + "; fi\n"
		}
		script += "exit 89\n"
		fixtureFile(t, filepath.Join(directory, tool.name), script, 0o755)
	}
	runtimeCapture(t, "sudo-n-true", arch)
	status, err := os.ReadFile(filepath.Join("testdata", "sudo-n-true-"+arch+".status"))
	if err != nil {
		t.Fatal(err)
	}
	paths["sudo-status"] = filepath.Join(directory, "responses", "sudo-status")
	fixtureFile(t, paths["sudo-status"], string(status), 0o644)
	fixtureFile(t, filepath.Join(directory, "sudo"), "#!/bin/sh\n"+replayArguments(runtimeCommand(t, "sudo-n-true")[1:]...)+" || exit 89\nexit \"$("+shellWord(cat)+" "+shellWord(paths["sudo-status"])+")\"\n", 0o755)
	for _, sysctl := range []struct{ name, capture string }{
		{"pid_max", "kernel-pid-max"}, {"yama/ptrace_scope", "kernel-yama-ptrace-scope"}, {"apparmor_restrict_unprivileged_userns", "kernel-apparmor-restrict-unprivileged-userns"},
	} {
		path := filepath.Join(directory, "proc-sys", "kernel", sysctl.name)
		fixtureFile(t, path, string(runtimeCapture(t, sysctl.capture, arch)), 0o644)
		paths[sysctl.name] = path
	}
	return paths
}

func runtimeMeasurement(t *testing.T, directory string) *measurement {
	t.Helper()
	m := fixtureMeasurement(t, directory)
	m.procSys = filepath.Join(directory, "proc-sys")
	return m
}

func TestRuntimeRequiredContentErrors(t *testing.T) {
	for _, test := range []struct{ name, path string }{
		{"PYTHON", "PYTHON"}, {"PERL", "PERL"}, {"LIBPQ", "LIBPQ"}, {"NAMESPACES", "apparmor_restrict_unprivileged_userns"}, {"KERNEL", "pid_max"}, {"DISPATCH_WEB_DIST", "DISPATCH_WEB_DIST"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			paths := runtimeFixture(t, dir, "amd64")
			if err := os.Remove(paths[test.path]); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("missing-required-content", paths[test.path]); err != nil {
				t.Fatal(err)
			}
			if _, err := runtimeMeasurement(t, dir).measure(context.Background(), test.name); err == nil {
				t.Fatal("required unreadable content became successful or absent")
			}
		})
	}
}

func TestSystemLibraryTreesBindExternalTargetsWithoutWeakeningInstallations(t *testing.T) {
	dir := t.TempDir()
	paths := runtimeFixture(t, dir, "arm64")
	root := filepath.Dir(paths["PYTHON"])
	outside := filepath.Join(dir, "outside", "shared.py")
	directoryOnly := filepath.Join(dir, "external-directory", "only.py")
	fixtureFile(t, outside, "external standard library dependency", 0o644)
	fixtureFile(t, directoryOnly, "directory target dependency", 0o644)
	for name, target := range map[string]string{"file-link": outside, "directory-link": filepath.Dir(directoryOnly)} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	measure := func() string {
		value, err := runtimeMeasurement(t, dir).measure(context.Background(), "PYTHON")
		if err != nil {
			t.Fatal(err)
		}
		return identityOf(t, value)
	}
	before := measure()
	appendFileByte(t, outside)
	if before == measure() {
		t.Fatal("external standard-library file target bytes were excluded")
	}
	before = measure()
	appendFileByte(t, directoryOnly)
	if before == measure() {
		t.Fatal("external standard-library directory target bytes were excluded")
	}
	if _, err := runtimeMeasurement(t, dir).tree(root); err == nil {
		t.Fatal("installation tree accepted a system-library escape")
	}
	fifo := filepath.Join(dir, "special", "fifo")
	if err := os.MkdirAll(filepath.Dir(fifo), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(fifo, filepath.Join(root, "fifo-link")); err != nil {
		t.Fatal(err)
	}
	if _, err := runtimeMeasurement(t, dir).measure(context.Background(), "PYTHON"); err == nil {
		t.Fatal("a special-file target of the standard library was excluded")
	}
}

func testNamespaceAndKernelCapabilities(t *testing.T) {
	m := runtimeMeasurement(t, t.TempDir())
	if value, err := m.measure(context.Background(), "LIBPQ"); err == nil {
		t.Fatalf("LIBPQ without python3 = %#v; want an error", value)
	}
	value, err := m.measure(context.Background(), "NAMESPACES")
	if err != nil {
		t.Fatal(err)
	}
	record := value.(map[string]any)
	if record["sudo_exit"] != "absent" || record["apparmor_restrict_unprivileged_userns"] != "absent" {
		t.Fatalf("absent namespace features = %#v", record)
	}
	for name, value := range record["programs"].(map[string]any) {
		if value != "absent" {
			t.Fatalf("missing namespace program %s = %#v", name, value)
		}
	}
	dir := t.TempDir()
	paths := runtimeFixture(t, dir, "amd64")
	fixtureFile(t, paths["sudo-status"], "1\n", 0o644)
	value, err = runtimeMeasurement(t, dir).measure(context.Background(), "NAMESPACES")
	if err != nil || value.(map[string]any)["sudo_exit"] != 1 {
		t.Fatalf("sudo denial was not a measured capability result: %#v, %v", value, err)
	}
	if err := os.Remove(paths["yama/ptrace_scope"]); err != nil {
		t.Fatal(err)
	}
	value, err = runtimeMeasurement(t, dir).measure(context.Background(), "KERNEL")
	if err != nil || value.(map[string]any)["ptrace_scope"] != "absent" {
		t.Fatalf("kernel without Yama = %#v, %v", value, err)
	}
	if err := os.Remove(paths["pid_max"]); err != nil {
		t.Fatal(err)
	}
	if _, err := runtimeMeasurement(t, dir).measure(context.Background(), "KERNEL"); err == nil {
		t.Fatal("a missing kernel.pid_max became successful or absent")
	}
}

func TestExecuteRuntimeNamesAndFailedBatch(t *testing.T) {
	dir := t.TempDir()
	paths := runtimeFixture(t, dir, "amd64")
	t.Setenv("PATH", dir)
	t.Chdir(dir)
	m := runtimeMeasurement(t, dir)
	m.env = os.Environ()
	var want strings.Builder
	for _, name := range []string{"BUSYBOX", "DISPATCH_WEB_DIST", "GH", "LIBPQ", "OPENSSL", "PERL", "PYTHON"} {
		value, err := m.measure(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&want, "LEGION_ID_%s=%s\n", name, identityOf(t, value))
	}
	assertCommand(t, []string{"PYTHON", "LIBPQ", "GH", "BUSYBOX", "DISPATCH_WEB_DIST", "OPENSSL", "PERL", "GH"}, 0, want.String(), "")
	fixtureFile(t, paths["python-sysconfig"], "malformed sysconfig", 0o644)
	assertCommand(t, []string{"GH", "PYTHON"}, 1, "", "runtimeids: PYTHON: Python sysconfig: expected a JSON object\n")
}
