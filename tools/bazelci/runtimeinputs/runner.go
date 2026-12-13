// Package runtimeinputs projects runtime inputs into the values whose identities
// (inputidentity.Identity) key CI results: executable and loader-resolved library bytes,
// Git helpers/templates, compiler support and header closure, OMP and Python payloads,
// Docker engine and service settings, checkout provenance and prepared browser artifacts.
// Service connection coordinates never identify an input.
package runtimeinputs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// runnerTools are the programs whose bytes the runner's value holds, by the name each is run by.
var runnerTools = [...]string{
	"ar", "as", "awk", "base64", "basename", "bash", "cat", "cc", "chmod", "cmp", "cp", "curl", "cut",
	"date", "dirname", "docker", "env", "find", "flock", "gcc", "getent", "git", "grep", "gzip", "head", "id",
	"jj", "jq", "ld", "ln", "ls", "mkdir", "mkfifo", "mktemp", "mv", "node", "openssl", "paste",
	"pgrep", "pkg-config", "printenv", "ps", "python3", "readlink", "realpath", "rm", "rmdir", "sed", "seq",
	"setsid", "sh", "sha256sum", "sleep", "sort", "stat", "strace", "tail", "tar", "tee",
	"timeout", "tmux", "touch", "tr", "uname", "unzip", "wc", "wget", "xargs", "yes",
}

// compilerFiles are the files GCC names for each option: its helper programs, then its support
// objects and libraries.
var compilerFiles = [...]struct {
	option string
	names  []string
}{
	{"-print-prog-name=", []string{"as", "cc1", "cc1plus", "collect2", "ld", "lto-wrapper", "lto1"}},
	{"-print-file-name=", []string{
		"crt1.o", "Scrt1.o", "rcrt1.o", "gcrt1.o", "crti.o", "crtn.o",
		"crtbegin.o", "crtbeginS.o", "crtbeginT.o", "crtend.o", "crtendS.o",
		"libgcc.a", "libgcc_eh.a", "libgcc_s.so", "libgcc_s.so.1", "liblto_plugin.so",
		"libc.so", "libc.so.6", "libc.a", "libc_nonshared.a",
		"libpthread.so", "libpthread.so.0", "libpthread.a",
		"libresolv.so", "libresolv.so.2", "libresolv.a",
		"libdl.so", "libdl.so.2", "libdl.a", "librt.so", "librt.so.1", "librt.a",
		"libm.so", "libm.so.6", "libm.a", "libmvec.so.1",
		"libatomic.so", "libatomic.so.1", "libatomic.a", "specs",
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
	// OMP selects the optional dedicated installation; Home supplies ~ and shared-root exclusions.
	OMP  string
	Home string
	// Required selects expensive declarations that must not affect other jobs' identities.
	Required []string
}

// CurrentHost reads Host from this process: PATH, or /bin:/usr/bin when it is unset;
// GIT_TEMPLATE_DIR, or /usr/share/git-core/templates when it is unset; and the machine name
// from uname.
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
	home, _ := os.UserHomeDir()
	return Host{Path: path, GitTemplateDir: templates, Machine: name, OMP: os.Getenv("LEGION_TEST_OMP"), Home: home}, nil
}

// Runner returns the runner's value, whose identity is LEGION_RUNNER_TOOLS. A tool, a Git
// directory or a GCC file that is not there is null. A tool's bytes and its libraries come from
// its real path, every symlink resolved; a library ldd cannot resolve is an error.
func Runner(host Host) (map[string]any, error) {
	defer DiagnosticTiming("runner_collection_inclusive")()
	otherDone := DiagnosticTiming("other_runner_prefix")
	r := newRunner(host)
	browser := slices.Contains(host.Required, "browser_runtime")
	if browser {
		r.libraryPaths = map[string][]string{}
	}
	omp, err := r.omp(host.OMP)
	if err != nil {
		return nil, err
	}
	tools := make(map[string]any, len(runnerTools))
	for _, name := range runnerTools {
		found := lookPath(name, host.Path)
		if found == "" {
			tools[name] = nil
			continue
		}
		inputs, err := r.executableInputs(found)
		if err != nil {
			return nil, err
		}
		tools[name] = inputs
	}
	var helpers any
	if git := lookPath("git", host.Path); git != "" {
		dir, err := output(git, "--exec-path")
		if err != nil {
			return nil, err
		}
		if helpers, err = r.tree(dir); err != nil {
			return nil, err
		}
	}
	templates, err := r.tree(host.GitTemplateDir)
	if err != nil {
		return nil, err
	}
	otherDone()
	compiler, err := r.compiler(lookPath("gcc", host.Path))
	if err != nil {
		return nil, err
	}
	pythonDone := DiagnosticTiming("python_inclusive")
	python, err := r.python(lookPath("python3", host.Path))
	pythonDone()
	if err != nil {
		return nil, err
	}
	otherTailDone := DiagnosticTiming("other_runner_tail")
	defer otherTailDone()
	daemon, err := r.dockerDaemon(lookPath("docker", host.Path))
	if err != nil {
		return nil, err
	}
	value := map[string]any{
		"schema":        1,
		"machine":       host.Machine,
		"tools":         tools,
		"git_helpers":   helpers,
		"git_templates": templates,
		"omp":           omp,
		"python":        python,
		"docker_daemon": daemon,
		"compiler":      compiler,
	}
	if browser {
		value["browser_runtime"], err = r.browserRuntime()
		if err != nil {
			return nil, err
		}
	}
	return value, nil
}

// Sharing caches avoids rehashing files or resolving a program's libraries for each declaration.
type runner struct {
	host Host
	// digests are by the file's device, inode, size and modification time, so the hard links
	// of one file (Git's helpers are mostly links to git) are read once.
	digests map[fileKey]fileDigest
	// libraries are by the program's real path.
	libraries map[string]map[string]string
	// Preserve loader spellings in the original selected scan, before resolution erases aliases.
	libraryPaths map[string][]string
	hash         hash.Hash
	buf          []byte
	sum          [sha256.Size]byte
	// emptyLibraries is the one read-only library value of every program that is not ELF.
	emptyLibraries map[string]string
}

func newRunner(host Host) *runner {
	return &runner{
		host: host, digests: map[fileKey]fileDigest{}, libraries: map[string]map[string]string{},
		emptyLibraries: map[string]string{}, hash: sha256.New(), buf: make([]byte, 64<<10),
	}
}

type fileKey struct {
	dev, ino    uint64
	size, mtime int64
}

type fileDigest struct {
	size    int64
	sum     string
	elf     bool
	archive bool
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
	return r.resolvedLibrariesVisiting(program, elf, nil)
}

func (r *runner) resolvedLibrariesVisiting(program string, elf bool, visit func(string) error) (libraries map[string]string, err error) {
	if !elf {
		return r.emptyLibraries, nil
	}
	if libraries, ok := r.libraries[program]; ok {
		return libraries, nil
	}
	ldd := lookPath("ldd", r.host.Path)
	if ldd == "" {
		return nil, fmt.Errorf("%s: no ldd on PATH to resolve its runtime libraries", program)
	}
	// ldd exits nonzero for a program that is not dynamic, and prints no library for it.
	var out []byte
	if visit == nil {
		out, _, err = command("", nil, ldd, program)
	} else {
		out, _, err = commandWithinLimit(commandTimeout, browserDiscoveryBytes, "", nil, ldd, program)
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return nil, inspectionError(err)
	}
	libraries = map[string]string{}
	if visit != nil {
		// A dependency can lead back to this program through a different loader alias.
		// Share the in-progress map so that cycle reuses this scan and its final value.
		r.libraries[program] = libraries
		defer func() {
			if err != nil {
				delete(r.libraries, program)
			}
		}()
	}
	for line := range bytes.SplitSeq(out, []byte("\n")) {
		if bytes.Contains(line, []byte("=> not found")) {
			return nil, fmt.Errorf("%s: unresolved runtime library: %s", program, bytes.TrimSpace(line))
		}
		match := libraryPath.FindSubmatch(line)
		if match == nil {
			continue
		}
		reported := string(match[1])
		real, err := resolve(reported)
		if err != nil {
			return nil, err
		}
		if visit != nil {
			if err := visit(reported); err != nil {
				return nil, err
			}
		}
		digest, err := r.digest(real, nil)
		if err != nil {
			return nil, err
		}
		libraries[real] = digest.sum
		if r.libraryPaths != nil {
			r.libraryPaths[program] = append(r.libraryPaths[program], reported)
		}
	}
	r.libraries[program] = libraries
	return libraries, nil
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
	files := map[string]string{}
	if err := r.walk(root, "", files); err != nil {
		return nil, err
	}
	return files, nil
}

func (r *runner) walk(dir, prefix string, files map[string]string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	for _, entry := range entries {
		path, name := dir+"/"+entry.Name(), prefix+entry.Name()
		var info fs.FileInfo
		var err error
		switch kind := entry.Type(); {
		case kind.IsDir():
			if err := r.walk(path, name+"/", files); err != nil {
				return err
			}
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
		digest, err := r.digest(path, info)
		if err != nil {
			return err
		}
		files[name] = digest.sum
	}
	return nil
}

// digest returns the SHA-256 of a file's bytes, and whether it is ELF. info is the file's
// os.Stat, or nil to stat it here.
func (r *runner) digest(path string, info fs.FileInfo) (fileDigest, error) {
	return r.digestWithin(path, info, math.MaxInt64)
}

// digestWithin is digest refusing, with errByteLimit, a file of more than limit bytes: by its
// stat size, by a cached digest's size, or by the bytes actually read, which can exceed the stat.
func (r *runner) digestWithin(path string, info fs.FileInfo, limit int64) (fileDigest, error) {
	if info == nil {
		var err error
		if info, err = os.Stat(path); err != nil {
			return fileDigest{}, err
		}
	}
	if info.Size() > limit {
		return fileDigest{}, fmt.Errorf("%s: %w", path, errByteLimit)
	}
	stat := info.Sys().(*syscall.Stat_t)
	key := fileKey{dev: uint64(stat.Dev), ino: stat.Ino, size: info.Size(), mtime: info.ModTime().UnixNano()}
	if digest, ok := r.digests[key]; ok {
		if digest.size > limit {
			return fileDigest{}, fmt.Errorf("%s: %w", path, errByteLimit)
		}
		return digest, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return fileDigest{}, err
	}
	defer file.Close()
	r.hash.Reset()
	var head [4]byte
	n := 0
	var size int64
	for {
		// Read at most one byte past the allowance, so a larger file is refused without
		// reading or holding the rest of it.
		buf := r.buf
		if remaining := limit - size; remaining < int64(len(buf)) {
			buf = buf[:remaining+1]
		}
		k, err := file.Read(buf)
		if size += int64(k); size > limit {
			return fileDigest{}, fmt.Errorf("%s: %w", path, errByteLimit)
		}
		n += copy(head[n:], buf[:k])
		r.hash.Write(buf[:k])
		if err == io.EOF {
			break
		}
		if err != nil {
			return fileDigest{}, err
		}
	}
	digest := fileDigest{
		size:    size,
		sum:     hex.EncodeToString(r.hash.Sum(r.sum[:0])),
		elf:     n == len(head) && head == elfMagic,
		archive: n == len(head) && (head == [4]byte{'!', '<', 'a', 'r'} || head == [4]byte{'!', '<', 't', 'h'}),
	}
	r.digests[key] = digest
	return digest, nil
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
	out, _, err := command("", nil, name, args...)
	if err != nil {
		return "", inspectionError(err)
	}
	return strings.TrimSpace(string(out)), nil
}

func DiagnosticTiming(component string) func() {
	if os.Getenv("LEGION_STALL_DIAGNOSTIC") != "true" {
		return func() {}
	}
	started := time.Now()
	return func() {
		fmt.Fprintf(os.Stderr, "STALL_DIAGNOSTIC {\"schema\":1,\"diagnostic\":true,\"kind\":\"runtime-component\",\"component\":%q,\"elapsed_ns\":%d,\"scope\":\"wall time; inclusive only where named; failure may leave a partial span\"}\n", component, time.Since(started).Nanoseconds())
	}
}
