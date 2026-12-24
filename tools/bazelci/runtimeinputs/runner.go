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

var runnerTools = strings.Fields(runnerToolsList)

//go:embed runner_tools.txt
var runnerToolsList string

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

var libraryPath = regexp.MustCompile(`(?:=>[\t-\r\x1c-\x1f\x85\pZ]+)?(/[^\t-\r\x1c-\x1f\x85\pZ]+)[\t-\r\x1c-\x1f\x85\pZ]+\(`)

var elfMagic = [4]byte{0x7f, 'E', 'L', 'F'}

// Host is what the runner's value reads from the process that computes it.
type Host struct {
	Path             string
	GitTemplateDir   string
	Machine          string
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
		func() (err error) { tools, err = r.tools(); return err },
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

func (r *runner) hostLocales(prefix string) (any, error) {
	if prefix == "" {
		return nil, nil
	}
	return r.tree(prefix + "/lib/locale")
}

const runnerSlots = 32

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

type runner struct {
	host      Host
	slots     chan struct{}
	buffers   sync.Pool
	mu        sync.Mutex
	digests   map[fileKey]*once[fileDigest]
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

type once[T any] struct {
	done  chan struct{}
	value T
	err   error
}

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

func (r *runner) tools() (map[string]any, error) {
	inputs := make([]map[string]any, len(runnerTools))
	if err := each(len(runnerTools), func(i int) error {
		found := lookPath(runnerTools[i], r.host.Path)
		if found == "" {
			return nil
		}
		var err error
		inputs[i], err = r.executableInputs(found)
		return err
	}); err != nil {
		return nil, err
	}
	tools := make(map[string]any, len(runnerTools))
	for i, name := range runnerTools {
		if inputs[i] == nil {
			tools[name] = nil
		} else {
			tools[name] = inputs[i]
		}
	}
	return tools, nil
}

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
	const xOK = 1
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && syscall.Access(path, xOK) == nil
}

func isRegular(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func resolve(path string) (string, error) {
	if !filepath.IsAbs(path) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		path = wd + "/" + path
	}
	return filepath.EvalSymlinks(path)
}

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
