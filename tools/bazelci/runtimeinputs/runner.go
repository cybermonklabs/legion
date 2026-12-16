// Package runtimeinputs projects the inputs that a CI job's results depend on outside the
// repository into the values whose identities (inputidentity.Identity) key those results: the
// runner's tools, with the bytes of each program and of each library the loader resolves for it,
// Git's helpers and templates, GCC's named helpers and support files, the files the runner's
// python3 loads for PyYAML and libpq, and the PostgreSQL server programs installed off PATH with
// the locale data their initdb lists; and the images and settings of the job's services. No
// connection coordinate is an input: no container id, hostname, port, network or address reaches a
// value.
package runtimeinputs

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
)

// runnerTools are the programs whose bytes the runner's value holds, by the name each is run by,
// one to a line of runner_tools.txt: the host programs that a census of the call sites found a
// test whose result may be reused running, where no declared tool (bazel/tools/defs.bzl) supplies
// them, every program a PATH-shim observation of every cacheable test saw run, whether or not it
// could tie the call to a test (a test that starts a program with an environment of its own hides
// its name; Bazel's own test-setup.sh runs whoami and file in every test), and the ldd this code
// runs, less the named tools' programs (namedRunnerTools). A test that starts running another host
// program adds it there, or declares it as a tool. A program that is not on PATH is null, so a
// runner with it and one without it differ: a test that skips where the program is missing
// (workspace_test without codegraph) reuses no result across the two. setup-bazel's warm-up reads
// the same file (.github/actions/setup-bazel/warm-runner-inputs.sh).
var runnerTools = strings.Fields(runnerToolsList)

//go:embed runner_tools.txt
var runnerToolsList string

// NamedTool is a host program, or a few run together, that a runner image installs from its own
// release feed and moves in most weekly image updates (node with npm, gh, yq, pulumi with its
// language hosts, helm, docker), which few of the tests whose results may be reused run. Its bytes
// are not in LEGION_RUNNER_TOOLS, which every such test holds: each has an identity of its own
// (Variable), which only the tests that run it inherit (env_inherit), so an image update that
// moves node re-keys the tests that run node and no other. In a CI test leg a test that runs one
// without inheriting its variable fails (.github/scripts/runner-tool-shims.sh), unless it is
// external, whose result is never reused.
type NamedTool struct {
	// Name is the first word of its line of named_runner_tools.txt.
	Name string
	// Programs are the names it is run by, the other words of that line.
	Programs []string
}

// Variable is the environment variable whose value is the tool's identity: LEGION_RUNNER_TOOL_
// and its name in upper case.
func (t NamedTool) Variable() string {
	return "LEGION_RUNNER_TOOL_" + strings.ToUpper(t.Name)
}

// namedRunnerTools are the lines of named_runner_tools.txt, in their order: a tool's name, then
// the programs it is run by. setup-bazel's warm-up and runner-tool-shims.sh read the same file.
var namedRunnerTools = parseNamedTools(namedRunnerToolsList)

//go:embed named_runner_tools.txt
var namedRunnerToolsList string

func parseNamedTools(list string) []NamedTool {
	var tools []NamedTool
	for _, line := range strings.Split(strings.TrimSuffix(list, "\n"), "\n") {
		if words := strings.Fields(line); len(words) > 0 {
			tools = append(tools, NamedTool{Name: words[0], Programs: words[1:]})
		}
	}
	return tools
}

// NamedRunnerTools returns the named tools, in the order of named_runner_tools.txt.
func NamedRunnerTools() []NamedTool {
	return append([]NamedTool(nil), namedRunnerTools...)
}

// python3ImportsScript is the script the runner's python3 runs, isolated (-I: no user site and no
// PYTHON* variable, as a test's environment holds neither), to name the files the tests' imports
// beyond the standard library load. For `import yaml`, each module's source by its name, and as
// "<name> bytecode" the cached bytecode python3 runs in its place whenever its header matches the
// source. For libpq, the file ctypes loads as scripts/e2e/lib/loopback-dsn.py loads it: the mapping
// that holds PQconninfoParse, whatever the file behind the library's name is called. It prints
// {"yaml": {label: file} or null, "libpq": file or null}.
const python3ImportsScript = `import json, os, sys
found = {"yaml": None, "libpq": None}
try:
    import yaml
except ImportError:
    pass
else:
    found["yaml"] = {}
    for name, module in sys.modules.items():
        if not (name in ("yaml", "_yaml") or name.startswith(("yaml.", "_yaml."))):
            continue
        if getattr(module, "__file__", None):
            found["yaml"][name] = module.__file__
        cached = getattr(module, "__cached__", None)
        if cached and os.path.isfile(cached):
            found["yaml"][name + " bytecode"] = cached
try:
    import ctypes, ctypes.util
    library = ctypes.util.find_library("pq")
    if library:
        address = ctypes.cast(ctypes.CDLL(library).PQconninfoParse, ctypes.c_void_p).value
        with open("/proc/self/maps") as maps:
            for line in maps:
                fields = line.rstrip("\n").split(None, 5)
                low, high = (int(end, 16) for end in fields[0].split("-"))
                if low <= address < high and len(fields) == 6:
                    found["libpq"] = fields[5]
                    break
except (ImportError, OSError, AttributeError):
    pass
json.dump(found, sys.stdout)
`

// compilerFiles are the files GCC names for each option: its helper programs, then its support
// objects and libraries.
var compilerFiles = [...]struct {
	option string
	names  []string
}{
	{"-print-prog-name=", []string{"cc1", "collect2", "lto-wrapper", "lto1"}},
	{"-print-file-name=", []string{
		"crtbegin.o", "crtbeginS.o", "crtend.o", "crtendS.o",
		"libgcc.a", "libgcc_s.so.1", "liblto_plugin.so", "specs",
	}},
}

// libraryPath finds the path the loader resolved on one line of ldd's output, whether the line
// names the library first ("libc.so.6 => /lib/libc.so.6 (0x…)") or is the path itself
// ("/lib64/ld-linux-x86-64.so.2 (0x…)"). Its white space is Python's: \t to \r, \x1c to \x1f,
// \x85 and the Unicode separators.
var libraryPath = regexp.MustCompile(`(?:=>[\t-\r\x1c-\x1f\x85\pZ]+)?(/[^\t-\r\x1c-\x1f\x85\pZ]+)[\t-\r\x1c-\x1f\x85\pZ]+\(`)

var elfMagic = [4]byte{0x7f, 'E', 'L', 'F'}

// Host is what the runner's value reads from the process that computes it.
type Host struct {
	// Path is the list of directories searched for each program, as PATH.
	Path string
	// GitTemplateDir is the directory of Git's init templates.
	GitTemplateDir string
	// Machine is the kernel's machine name, as uname -m prints it.
	Machine string
	// PostgreSQLPrefix is where Debian's and Ubuntu's postgresql-<major> packages install, off
	// PATH: lib/postgresql/<major>/{bin,lib} and share/postgresql/<major>/extension, and where
	// glibc keeps the locale data their initdb lists, lib/locale; empty for none.
	PostgreSQLPrefix string
}

// CurrentHost reads Host from this process: PATH, or /bin:/usr/bin when it is unset;
// GIT_TEMPLATE_DIR, or /usr/share/git-core/templates when it is unset; the machine name from
// uname; and /usr as the PostgreSQL prefix.
func CurrentHost() (Host, error) {
	path, ok := os.LookupEnv("PATH")
	if !ok {
		path = "/bin:/usr/bin"
	}
	templates, ok := os.LookupEnv("GIT_TEMPLATE_DIR")
	if !ok {
		templates = "/usr/share/git-core/templates"
	}
	name, err := machine()
	if err != nil {
		return Host{}, err
	}
	return Host{Path: path, GitTemplateDir: templates, Machine: name, PostgreSQLPrefix: "/usr"}, nil
}

// Runner returns the runner's value, whose identity is LEGION_RUNNER_TOOLS. A tool, a Git
// directory, a GCC file or a python3 import that is not there is null, and so are the host's
// PostgreSQL and locale data where the host names no prefix. A tool's bytes and its libraries come
// from its real path, every symlink resolved; a library ldd cannot resolve is an error.
func Runner(host Host) (map[string]any, error) {
	r := newRunner(host)
	var tools, helpers, templates, compiler, imports, postgresql, locales any
	sections := [...]func() error{
		func() (err error) { tools, err = r.programs(runnerTools); return err },
		func() (err error) { helpers, err = r.gitHelpers(); return err },
		func() (err error) { templates, err = r.tree(host.GitTemplateDir); return err },
		func() (err error) { compiler, err = r.compiler(lookPath("gcc", host.Path)); return err },
		func() (err error) { imports, err = r.python3Imports(lookPath("python3", host.Path)); return err },
		func() (err error) { postgresql, err = r.hostPostgreSQL(host.PostgreSQLPrefix); return err },
		func() (err error) { locales, err = r.hostLocales(host.PostgreSQLPrefix); return err },
	}
	if err := each(len(sections), func(i int) error { return sections[i]() }); err != nil {
		return nil, err
	}
	return map[string]any{
		"schema":          1,
		"machine":         host.Machine,
		"tools":           tools,
		"git_helpers":     helpers,
		"git_templates":   templates,
		"compiler":        compiler,
		"python3_imports": imports,
		"host_postgresql": postgresql,
		"host_locales":    locales,
	}, nil
}

// RunnerTool returns the value of one named tool, whose identity is its Variable: each of its
// programs by name, executableInputs of the one first on PATH or null, as Runner keys each of
// runnerTools; and the machine, as Runner holds it.
func RunnerTool(host Host, tool NamedTool) (map[string]any, error) {
	programs, err := newRunner(host).programs(tool.Programs)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"schema":   1,
		"machine":  host.Machine,
		"tool":     tool.Name,
		"programs": programs,
	}, nil
}

// hostLocales returns the tree of prefix/lib/locale, glibc's locale-archive and each locale's own
// directory: what `locale -a` lists, which a host initdb turns into one collation for each locale.
// So which collations a test's database has, and how it sorts with them, is in the value. An empty
// prefix, or one with no lib/locale, is null. The magic database `file` reads is not keyed: Bazel's
// test-setup.sh runs file only for the MIME column of a test's undeclared-outputs manifest, which
// decides no result.
func (r *runner) hostLocales(prefix string) (any, error) {
	if prefix == "" {
		return nil, nil
	}
	return r.tree(prefix + "/lib/locale")
}

// runnerSlots is how many files the runner reads, and ldd runs it starts, at once. On a fresh
// runner the first read of each file waits on the disk rather than the CPU, so reading many at
// once takes about the time of reading a few.
const runnerSlots = 32

// newRunner returns a runner for one computation, its caches empty.
func newRunner(host Host) *runner {
	r := &runner{
		host:      host,
		slots:     make(chan struct{}, runnerSlots),
		digests:   map[fileKey]*once[fileDigest]{},
		libraries: map[string]*once[map[string]string]{},
	}
	r.buffers.New = func() any {
		buf := make([]byte, 64<<10)
		return &buf
	}
	return r
}

// runner holds one computation's caches: no file is read twice, nor a program's libraries
// resolved twice, though its goroutines ask for them at once.
type runner struct {
	host Host
	// slots holds one token for each file read or ldd run in progress.
	slots   chan struct{}
	buffers sync.Pool
	mu      sync.Mutex
	// digests are by the file's device, inode, size and modification time, so the hard links
	// of one file (Git's helpers are mostly links to git) are read once.
	digests map[fileKey]*once[fileDigest]
	// libraries are by the program's real path.
	libraries map[string]*once[map[string]string]
}

type fileKey struct {
	dev, ino    uint64
	size, mtime int64
}

type fileDigest struct {
	sum string
	elf bool
}

// once is a value the first goroutine to ask for it computes while the others wait.
type once[T any] struct {
	done  chan struct{}
	value T
	err   error
}

// memo returns the value m holds for key, computing it with compute when no goroutine has asked
// for it yet, and waiting for that goroutine when one has. mu guards m.
func memo[K comparable, T any](mu *sync.Mutex, m map[K]*once[T], key K, compute func() (T, error)) (T, error) {
	mu.Lock()
	o, asked := m[key]
	if !asked {
		o = &once[T]{done: make(chan struct{})}
		m[key] = o
	}
	mu.Unlock()
	if !asked {
		o.value, o.err = compute()
		close(o.done)
	}
	<-o.done
	return o.value, o.err
}

// each runs f for every index below n at once, and returns the error of the lowest index that
// failed, as running them in order would.
func each(n int, f func(i int) error) error {
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { errs[i] = f(i) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// programs returns each of names: executableInputs of the one first on PATH, or null.
func (r *runner) programs(names []string) (map[string]any, error) {
	inputs := make([]map[string]any, len(names))
	if err := each(len(names), func(i int) error {
		found := lookPath(names[i], r.host.Path)
		if found == "" {
			return nil
		}
		var err error
		inputs[i], err = r.executableInputs(found)
		return err
	}); err != nil {
		return nil, err
	}
	programs := make(map[string]any, len(names))
	for i, name := range names {
		if inputs[i] == nil {
			programs[name] = nil
		} else {
			programs[name] = inputs[i]
		}
	}
	return programs, nil
}

// gitHelpers returns the tree of the directory git --exec-path names, or null with no git.
func (r *runner) gitHelpers() (any, error) {
	git := lookPath("git", r.host.Path)
	if git == "" {
		return nil, nil
	}
	dir, err := output(git, "--exec-path")
	if err != nil {
		return nil, err
	}
	return r.tree(dir)
}

// executableInputs returns a program's bytes and the bytes of each library the loader resolves
// for it, by the library's real path.
func (r *runner) executableInputs(path string) (map[string]any, error) {
	real, err := resolve(path)
	if err != nil {
		return nil, err
	}
	digest, err := r.digest(real, nil)
	if err != nil {
		return nil, err
	}
	libraries, err := r.resolvedLibraries(real, digest.elf)
	if err != nil {
		return nil, err
	}
	return map[string]any{"bytes": digest.sum, "libraries": libraries}, nil
}

// resolvedLibraries returns the libraries ldd resolves for an ELF program, by their real paths:
// the loader's actual files, not a package version. A program that is not ELF has none.
func (r *runner) resolvedLibraries(program string, elf bool) (map[string]string, error) {
	return memo(&r.mu, r.libraries, program, func() (map[string]string, error) {
		libraries := map[string]string{}
		if !elf {
			return libraries, nil
		}
		ldd := lookPath("ldd", r.host.Path)
		if ldd == "" {
			return nil, fmt.Errorf("%s: no ldd on PATH to resolve its runtime libraries", program)
		}
		// ldd exits nonzero for a program that is not dynamic, and prints no library for it.
		r.slots <- struct{}{}
		out, err := exec.Command(ldd, program).Output()
		<-r.slots
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			return nil, fmt.Errorf("%s %s: %w", ldd, program, err)
		}
		for line := range bytes.SplitSeq(out, []byte("\n")) {
			if bytes.Contains(line, []byte("=> not found")) {
				return nil, fmt.Errorf("%s: unresolved runtime library: %s", program, bytes.TrimSpace(line))
			}
			match := libraryPath.FindSubmatch(line)
			if match == nil {
				continue
			}
			real, err := resolve(string(match[1]))
			if err != nil {
				return nil, err
			}
			digest, err := r.digest(real, nil)
			if err != nil {
				return nil, err
			}
			libraries[real] = digest.sum
		}
		return libraries, nil
	})
}

// compiler returns GCC's named helper programs and support files. GCC prints each one's path, or
// its bare name when it has none; a bare name is searched for on PATH and otherwise taken from
// the working directory. A file that is not a regular file there is null.
func (r *runner) compiler(gcc string) (any, error) {
	if gcc == "" {
		return nil, nil
	}
	inputs := map[string]any{}
	for _, files := range compilerFiles {
		for _, name := range files.names {
			found, err := output(gcc, files.option+name)
			if err != nil {
				return nil, err
			}
			path := found
			if !filepath.IsAbs(path) {
				if onPath := lookPath(found, r.host.Path); onPath != "" {
					path = onPath
				}
			}
			if !isRegular(path) {
				inputs[name] = nil
				continue
			}
			file, err := r.executableInputs(path)
			if err != nil {
				return nil, err
			}
			inputs[name] = file
		}
	}
	return inputs, nil
}

// python3Imports returns the files python3 loads for PyYAML, each module's source and cached
// bytecode, and for libpq, each as executableInputs gives it (a module that is an extension carries
// its libraries). Either is null where that python3 cannot load it, and the whole is null where
// there is no python3.
func (r *runner) python3Imports(python string) (any, error) {
	if python == "" {
		return nil, nil
	}
	out, err := output(python, "-I", "-B", "-c", python3ImportsScript)
	if err != nil {
		return nil, err
	}
	var named struct {
		YAML  map[string]string `json:"yaml"`
		LibPQ string            `json:"libpq"`
	}
	if err := json.Unmarshal([]byte(out), &named); err != nil {
		return nil, fmt.Errorf("%s: the files its imports load: %w", python, err)
	}
	var yaml, libpq map[string]any
	if named.YAML != nil {
		yaml = make(map[string]any, len(named.YAML))
		for module, file := range named.YAML {
			if yaml[module], err = r.executableInputs(file); err != nil {
				return nil, err
			}
		}
	}
	if named.LibPQ != "" {
		if libpq, err = r.executableInputs(named.LibPQ); err != nil {
			return nil, err
		}
	}
	return map[string]any{"yaml": yaml, "libpq": libpq}, nil
}

// hostPostgreSQL returns, for each major that Debian's and Ubuntu's postgresql-<major> packages put
// under prefix/lib/postgresql, what a test that takes that major reads: the programs of its bin
// directory (a symlink to one counts as that program) as executableInputs gives them, and the trees
// of its lib directory, the modules its server loads, and of share/postgresql/<major>/extension,
// each null where it is not there. The API's restore takes the newest major, and /usr/bin/psql is
// postgresql-common's wrapper that runs the newest major's psql: whichever major a test takes, and
// whether it finds one, is in the value. An empty prefix is null,
// and a prefix with no lib/postgresql holds nothing.
func (r *runner) hostPostgreSQL(prefix string) (any, error) {
	if prefix == "" {
		return nil, nil
	}
	majors, err := os.ReadDir(prefix + "/lib/postgresql")
	if err != nil {
		return map[string]any{}, nil
	}
	postgresql := map[string]any{}
	for _, major := range majors {
		dir := prefix + "/lib/postgresql/" + major.Name()
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			continue
		}
		var bin any
		if entries, err := os.ReadDir(dir + "/bin"); err == nil {
			inputs := make([]map[string]any, len(entries))
			if err := each(len(entries), func(i int) error {
				path := dir + "/bin/" + entries[i].Name()
				if !isRegular(path) {
					return nil
				}
				var err error
				inputs[i], err = r.executableInputs(path)
				return err
			}); err != nil {
				return nil, err
			}
			programs := map[string]any{}
			for i, entry := range entries {
				if inputs[i] != nil {
					programs[entry.Name()] = inputs[i]
				}
			}
			bin = programs
		}
		lib, err := r.tree(dir + "/lib")
		if err != nil {
			return nil, err
		}
		extension, err := r.tree(prefix + "/share/postgresql/" + major.Name() + "/extension")
		if err != nil {
			return nil, err
		}
		postgresql[major.Name()] = map[string]any{"bin": bin, "lib": lib, "extension": extension}
	}
	return postgresql, nil
}

// tree returns the digest of each regular file under root, by its slash-separated name relative
// to root: every entry at any depth, hidden ones included, and none inside a symlinked directory.
// A symlink to a file counts as that file; a directory that cannot be read has no entries. A root
// that is not a directory is null; an empty root is the working directory.
func (r *runner) tree(root string) (any, error) {
	if root == "" {
		root = "."
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return nil, nil
	}
	var found []treeFile
	walk(root, "", &found)
	sums := make([]string, len(found))
	if err := each(len(found), func(i int) error {
		digest, err := r.digest(found[i].path, found[i].info)
		sums[i] = digest.sum
		return err
	}); err != nil {
		return nil, err
	}
	files := make(map[string]string, len(found))
	for i, file := range found {
		files[file.name] = sums[i]
	}
	return files, nil
}

// treeFile is a regular file walk found: its path, its name relative to the tree's root, and its
// os.Stat.
type treeFile struct {
	path, name string
	info       fs.FileInfo
}

func walk(dir, prefix string, found *[]treeFile) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		path, name := dir+"/"+entry.Name(), prefix+entry.Name()
		var info fs.FileInfo
		var err error
		switch kind := entry.Type(); {
		case kind.IsDir():
			walk(path, name+"/", found)
			continue
		case kind.IsRegular():
			info, err = entry.Info()
		case kind&fs.ModeSymlink != 0:
			info, err = os.Stat(path)
		default:
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		*found = append(*found, treeFile{path: path, name: name, info: info})
	}
}

// digest returns the SHA-256 of a file's bytes, and whether it is ELF. info is the file's
// os.Stat, or nil to stat it here.
func (r *runner) digest(path string, info fs.FileInfo) (fileDigest, error) {
	if info == nil {
		var err error
		if info, err = os.Stat(path); err != nil {
			return fileDigest{}, err
		}
	}
	stat := info.Sys().(*syscall.Stat_t)
	key := fileKey{dev: uint64(stat.Dev), ino: stat.Ino, size: info.Size(), mtime: info.ModTime().UnixNano()}
	return memo(&r.mu, r.digests, key, func() (fileDigest, error) { return r.read(path) })
}

// read hashes a file's bytes, holding one of the runner's slots while it reads.
func (r *runner) read(path string) (fileDigest, error) {
	r.slots <- struct{}{}
	defer func() { <-r.slots }()
	file, err := os.Open(path)
	if err != nil {
		return fileDigest{}, err
	}
	defer file.Close()
	buf := r.buffers.Get().(*[]byte)
	defer r.buffers.Put(buf)
	hash := sha256.New()
	var head [4]byte
	n := 0
	for {
		k, err := file.Read(*buf)
		n += copy(head[n:], (*buf)[:k])
		hash.Write((*buf)[:k])
		if err == io.EOF {
			break
		}
		if err != nil {
			return fileDigest{}, err
		}
	}
	var sum [sha256.Size]byte
	return fileDigest{sum: hex.EncodeToString(hash.Sum(sum[:0])), elf: n == len(head) && head == elfMagic}, nil
}

// lookPath finds a program as Python's shutil.which does: a name with a slash is checked as it
// is; any other in each directory of path in order, an empty directory being the working
// directory. The first that exists, is no directory and that this process may execute is the
// one. It returns "" for none.
func lookPath(name, path string) string {
	if strings.Contains(name, "/") {
		if isExecutable(name) {
			return name
		}
		return ""
	}
	if path == "" {
		return ""
	}
	for dir := range strings.SplitSeq(path, ":") {
		if dir == "" {
			dir = "."
		}
		if candidate := dir + "/" + name; isExecutable(candidate) {
			return candidate
		}
	}
	return ""
}

func isExecutable(path string) bool {
	const xOK = 1 // access(2)'s X_OK
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && syscall.Access(path, xOK) == nil
}

func isRegular(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// resolve returns a path's real, absolute form, as Python's Path.resolve(strict=True) does: every
// symlink followed, a ".." after one going up from where it points, and an error for a part that
// is not there.
func resolve(path string) (string, error) {
	if !filepath.IsAbs(path) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		// Not filepath.Join, which would remove a ".." before the symlink it follows is resolved.
		path = wd + "/" + path
	}
	return filepath.EvalSymlinks(path)
}

// output runs a program and returns its standard output, white space trimmed.
func output(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			return "", fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, bytes.TrimSpace(exit.Stderr))
		}
		return "", fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}
