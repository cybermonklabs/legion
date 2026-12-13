// Package runtimeinputs projects the inputs that a CI job's results depend on outside the
// repository into the values whose identities (inputidentity.Identity) key those results: the
// runner's tools, with the bytes of each program and of each library the loader resolves for it,
// Git's helpers and templates and GCC's named helpers and support files; and the images and
// settings of the job's services. No connection coordinate is an input: no container id,
// hostname, port, network or address reaches a value.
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
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// runnerTools are the programs whose bytes the runner's value holds, by the name each is run by.
var runnerTools = [...]string{
	"ar", "as", "bash", "cc", "chmod", "cp", "curl", "dirname", "docker",
	"find", "flock", "gcc", "git", "grep", "jq", "ld", "ln", "mkdir", "mktemp", "mv",
	"pgrep", "pkg-config", "python3", "readlink", "rm", "sed", "seq", "sh",
	"sha256sum", "sort", "strace", "tar", "uname", "unzip", "xargs",
}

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
	return Host{Path: path, GitTemplateDir: templates, Machine: name}, nil
}

// Runner returns the runner's value, whose identity is LEGION_RUNNER_TOOLS. A tool, a Git
// directory or a GCC file that is not there is null. A tool's bytes and its libraries come from
// its real path, every symlink resolved; a library ldd cannot resolve is an error.
func Runner(host Host) (map[string]any, error) {
	defer DiagnosticTiming("runner_collection_inclusive")()
	otherDone := DiagnosticTiming("other_runner_prefix")
	r := &runner{
		host:      host,
		digests:   map[fileKey]fileDigest{},
		libraries: map[string]map[string]string{},
		hash:      sha256.New(),
		buf:       make([]byte, 64<<10),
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
	return map[string]any{
		"schema":        1,
		"machine":       host.Machine,
		"tools":         tools,
		"git_helpers":   helpers,
		"git_templates": templates,
		"compiler":      compiler,
	}, nil
}

// runner holds one computation's caches: no file is read twice, nor a program's libraries
// resolved twice.
type runner struct {
	host Host
	// digests are by the file's device, inode, size and modification time, so the hard links
	// of one file (Git's helpers are mostly links to git) are read once.
	digests map[fileKey]fileDigest
	// libraries are by the program's real path.
	libraries map[string]map[string]string
	hash      hash.Hash
	buf       []byte
	sum       [sha256.Size]byte
}

type fileKey struct {
	dev, ino    uint64
	size, mtime int64
}

type fileDigest struct {
	sum string
	elf bool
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
	if libraries, ok := r.libraries[program]; ok {
		return libraries, nil
	}
	libraries := map[string]string{}
	if elf {
		ldd := lookPath("ldd", r.host.Path)
		if ldd == "" {
			return nil, fmt.Errorf("%s: no ldd on PATH to resolve its runtime libraries", program)
		}
		// ldd exits nonzero for a program that is not dynamic, and prints no library for it.
		out, err := exec.Command(ldd, program).Output()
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
	}
	r.libraries[program] = libraries
	return libraries, nil
}

// compiler returns GCC's named helper programs and support files. GCC prints each one's path, or
// its bare name when it has none; a bare name is searched for on PATH and otherwise taken from
// the working directory. A file that is not a regular file there is null.
func (r *runner) compiler(gcc string) (any, error) {
	defer DiagnosticTiming("compiler_named_support")()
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
	if info == nil {
		var err error
		if info, err = os.Stat(path); err != nil {
			return fileDigest{}, err
		}
	}
	stat := info.Sys().(*syscall.Stat_t)
	key := fileKey{dev: uint64(stat.Dev), ino: stat.Ino, size: info.Size(), mtime: info.ModTime().UnixNano()}
	if digest, ok := r.digests[key]; ok {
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
	for {
		k, err := file.Read(r.buf)
		n += copy(head[n:], r.buf[:k])
		r.hash.Write(r.buf[:k])
		if err == io.EOF {
			break
		}
		if err != nil {
			return fileDigest{}, err
		}
	}
	digest := fileDigest{sum: hex.EncodeToString(r.hash.Sum(r.sum[:0])), elf: n == len(head) && head == elfMagic}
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

func DiagnosticTiming(component string) func() {
	if os.Getenv("LEGION_STALL_DIAGNOSTIC") != "true" {
		return func() {}
	}
	started := time.Now()
	return func() {
		fmt.Fprintf(os.Stderr, "STALL_DIAGNOSTIC {\"schema\":1,\"diagnostic\":true,\"kind\":\"runtime-component\",\"component\":%q,\"elapsed_ns\":%d,\"scope\":\"wall time; inclusive only where named; failure may leave a partial span\"}\n", component, time.Since(started).Nanoseconds())
	}
}
