// Package runtimeinputs projects the inputs that a CI job's tests depend on outside the repository
// into the values whose identities (inputidentity.Identity) key those tests: the images and
// settings of the job's services (Services), and of the service a Dispatch browser shard starts
// itself (BrowserService), whose files it hashes, each program with the bytes of each library the
// loader resolves for it. No connection coordinate is an input: no container id, hostname, port,
// network or address reaches a value.
package runtimeinputs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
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

// libraryPath finds the path the loader resolved on one line of ldd's output, whether the line
// names the library first ("libc.so.6 => /lib/libc.so.6 (0x…)") or is the path itself
// ("/lib64/ld-linux-x86-64.so.2 (0x…)"). Its white space is Python's: \t to \r, \x1c to \x1f,
// \x85 and the Unicode separators.
var libraryPath = regexp.MustCompile(`(?:=>[\t-\r\x1c-\x1f\x85\pZ]+)?(/[^\t-\r\x1c-\x1f\x85\pZ]+)[\t-\r\x1c-\x1f\x85\pZ]+\(`)

var elfMagic = [4]byte{0x7f, 'E', 'L', 'F'}

// runnerSlots is how many files a runner reads, and ldd runs it starts, at once. On a fresh CI
// runner the first read of each file waits on the disk rather than the CPU, so reading many at
// once takes about the time of reading a few.
const runnerSlots = 32

// newRunner returns a runner for one computation, its caches empty, that resolves a program's
// libraries with the ldd first on path, a list of directories as PATH.
func newRunner(path string) *runner {
	r := &runner{
		path:      path,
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
	path string
	// slots holds one token for each file read or ldd run in progress.
	slots   chan struct{}
	buffers sync.Pool
	mu      sync.Mutex
	// digests are by the file's device, inode, size and modification time, so the hard links
	// of one file are read once.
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

// executableInputs returns a program's bytes and the bytes of each library the loader resolves
// for it, by the library's real path. The bytes come from the program's real path, every symlink
// resolved.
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
// the loader's actual files, not a package version. A program that is not ELF has none, and a
// library ldd cannot resolve is an error.
func (r *runner) resolvedLibraries(program string, elf bool) (map[string]string, error) {
	return memo(&r.mu, r.libraries, program, func() (map[string]string, error) {
		libraries := map[string]string{}
		if !elf {
			return libraries, nil
		}
		ldd := lookPath("ldd", r.path)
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
