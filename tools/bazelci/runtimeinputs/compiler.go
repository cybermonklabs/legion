package runtimeinputs

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
)

// compiler hashes named support files, the ordered include roots and the driver's selected link inputs.
func (r *runner) compiler(gcc string) (any, error) {
	defer DiagnosticTiming("compiler_total_inclusive")()
	if gcc == "" {
		return nil, nil
	}
	inputs := map[string]any{}
	var support []string
	supportDone := DiagnosticTiming("compiler_named_support")
	for _, files := range compilerFiles {
		for _, name := range files.names {
			found, err := output(gcc, files.option+name)
			if err != nil {
				return nil, err
			}
			if !filepath.IsAbs(found) {
				if path := lookPath(found, r.host.Path); path != "" {
					found = path
				}
			}
			if !isRegular(found) {
				inputs[name] = nil
				continue
			}
			inputs[name], err = r.executableInputs(found)
			if err != nil {
				return nil, err
			}
			support = append(support, found)
		}
	}
	supportDone()
	probe := func(args ...string) (string, error) {
		_, stderr, err := command("", environmentWith("LC_ALL", "C"), gcc, args...)
		if err != nil {
			return "", inspectionError(err)
		}
		return string(stderr), nil
	}
	headers, err := probe("-E", "-v", "-x", "c", "-")
	if err != nil {
		return nil, err
	}
	var roots []string
	collecting := false
	for line := range strings.SplitSeq(headers, "\n") {
		if strings.HasSuffix(line, "search starts here:") {
			collecting = true
		} else if strings.TrimSpace(line) == "End of search list." {
			collecting = false
			break
		} else if collecting {
			roots = append(roots, strings.TrimSpace(line))
		}
	}
	if len(roots) == 0 || collecting {
		return nil, errors.New("cannot resolve the compiler's system header search payload")
	}
	inputs["headers"], err = r.compilerHeaders(roots)
	if err != nil {
		return nil, err
	}
	link, err := probe("-###", "-x", "c", "/dev/null", "-o", "/dev/null")
	if err != nil {
		return nil, err
	}
	var selected []string
	for line := range strings.SplitSeq(link, "\n") {
		words, err := shellWords(line, false)
		if err != nil {
			return nil, errors.New("cannot parse the compiler-selected linker command")
		}
		if len(words) != 0 {
			switch filepath.Base(words[0]) {
			case "collect2", "ld", "ld.bfd", "ld.gold", "ld.lld":
				selected = words
			}
		}
	}
	if selected == nil {
		return nil, errors.New("cannot resolve the compiler-selected linker command")
	}
	inputs["link_inputs"], err = r.compilerLinks(gcc, selected, support)
	if err != nil {
		return nil, err
	}
	return inputs, nil
}

// The production bounds for one compiler header closure, across every include root: at least
// eight times the baseline traversal of a captured runner layout, rounded up to powers of two.
// Entries count each visited directory, file and link, so they also bound the file count.
const (
	compilerHeaderEntries int64 = 131072
	compilerHeaderBytes   int64 = 2147483648
)

// errByteLimit marks a file whose actual bytes exceed the allowance digestWithin was given.
var errByteLimit = errors.New("byte limit exceeded")

func (r *runner) compilerHeaders(paths []string) ([]any, error) {
	defer DiagnosticTiming("compiler_header_walk_inclusive")()
	return r.compilerHeadersWithin(paths, compilerHeaderEntries, compilerHeaderBytes)
}

// compilerHeadersWithin keeps reported roots in order and spelling, with their resolved
// directories, logical file-byte digests and absolute logical link paths. Each link records
// exactly its readlink text and its resolved target, or null when dangling. Tests pass small
// bounds to exercise refusal on real trees.
func (r *runner) compilerHeadersWithin(paths []string, entryLimit, byteLimit int64) ([]any, error) {
	w := &headerWalk{r: r, entryLimit: entryLimit, byteLimit: byteLimit, ancestors: map[string]bool{}, resolving: map[string]bool{}}
	inputs := make([]any, 0, len(paths))
	for _, root := range paths {
		w.root, w.files, w.links = root, map[string]string{}, map[string]any{}
		start := "/"
		if !filepath.IsAbs(root) {
			var err error
			if start, err = resolve("."); err != nil {
				return nil, err
			}
			w.root = start + "/" + root
		}
		real, info, err := w.resolve(start, root, start)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", root, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%s: compiler headers require dedicated include directories", root)
		}
		if err := w.walk(real, info, "."); err != nil {
			return nil, err
		}
		inputs = append(inputs, map[string]any{"directory": real, "reported_directory": root, "files": w.files, "links": w.links})
	}
	return inputs, nil
}

// headerWalk is one compiler header closure. Its counters span every include root; files and
// links belong to the root being walked.
type headerWalk struct {
	r                     *runner
	entryLimit, byteLimit int64
	entries, bytes        int64
	pending               int64
	root                  string
	files                 map[string]string
	links                 map[string]any
	// ancestors are the real directories being walked; resolving are the links being followed.
	ancestors, resolving map[string]bool
}

func (w *headerWalk) name(logical string) string { return filepath.Join(w.root, logical) }

func (w *headerWalk) count() error {
	if w.entries+w.pending >= w.entryLimit {
		return fmt.Errorf("compiler header entry limit exceeded (%d entries)", w.entryLimit)
	}
	w.entries++
	return nil
}

// resolve follows rest from dir, a real directory, as Path.resolve(strict=True) does: each
// symlink is followed where it is met, so a ".." after one goes up from its target. logical is
// the original absolute directory path used to reach dir, before directory aliases resolve.
func (w *headerWalk) resolve(dir, rest, logical string) (string, fs.FileInfo, error) {
	var info fs.FileInfo
	if filepath.IsAbs(rest) {
		dir, logical = "/", "/"
	}
	for part := range strings.SplitSeq(rest, "/") {
		if info != nil && !info.IsDir() {
			return "", nil, &os.PathError{Op: "resolve", Path: dir, Err: syscall.ENOTDIR}
		}
		switch part {
		case "", ".":
			continue
		case "..":
			dir, logical, info = filepath.Dir(dir), filepath.Dir(logical), nil
			continue
		}
		path := filepath.Join(dir, part)
		logicalPath := filepath.Join(logical, part)
		var err error
		if info, err = os.Lstat(path); err != nil {
			return "", nil, err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			dir, logical = path, logicalPath
			continue
		}
		if err := w.count(); err != nil {
			return "", nil, fmt.Errorf("link %s: %w", path, err)
		}
		if w.resolving[path] {
			return "", nil, fmt.Errorf("compiler header link cycle at %s", path)
		}
		text, err := os.Readlink(path)
		if err != nil {
			return "", nil, err
		}
		record := map[string]any{"text": text, "target": nil}
		w.links[logicalPath] = record
		w.resolving[path] = true
		// A link met inside this text is recorded at its own path, whose parent is resolved.
		dir, info, err = w.resolve(dir, text, dir)
		delete(w.resolving, path)
		if err != nil {
			return "", nil, fmt.Errorf("link %s: %w", path, err)
		}
		record["target"] = dir
		logical = logicalPath
	}
	if info == nil {
		var err error
		if info, err = os.Lstat(dir); err != nil {
			return "", nil, err
		}
	}
	return dir, info, nil
}

// walk records the regular file or walks the directory real, reached by logical.
func (w *headerWalk) walk(real string, info fs.FileInfo, logical string) error {
	if err := w.count(); err != nil {
		return fmt.Errorf("%s: %w", w.name(logical), err)
	}
	if info.Mode().IsRegular() {
		digest, err := w.r.digestWithin(real, info, w.byteLimit-w.bytes)
		if errors.Is(err, errByteLimit) {
			return fmt.Errorf("%s: compiler header byte limit exceeded (%d bytes)", w.name(logical), w.byteLimit)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", w.name(logical), err)
		}
		w.bytes += digest.size
		w.files[logical] = digest.sum
		return nil
	}
	if !info.IsDir() {
		return fmt.Errorf("%s: unsupported compiler header input %s", w.name(logical), real)
	}
	// The include root and every linked directory being walked meet the broad-root policy.
	if (logical == "." || w.links[w.name(logical)] != nil) && w.r.broadRoot(real) {
		return fmt.Errorf("%s: compiler headers require dedicated include directories, not the broad root %s", w.name(logical), real)
	}
	if w.ancestors[real] {
		return fmt.Errorf("%s: compiler header directory cycle at %s", w.name(logical), real)
	}
	names, err := w.list(real, logical)
	if err != nil {
		return err
	}
	w.ancestors[real] = true
	defer delete(w.ancestors, real)
	logicalParent := w.name(logical)
	for _, name := range names {
		w.pending--
		child := name
		if logical != "." {
			child = logical + "/" + name
		}
		path, info, err := w.resolve(real, name, logicalParent)
		if err != nil {
			// A link whose target does not exist keeps its record and has no bytes.
			if w.links[w.name(child)] != nil && (errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)) {
				continue
			}
			return fmt.Errorf("%s: %w", w.name(child), err)
		}
		if err := w.walk(path, info, child); err != nil {
			return err
		}
	}
	return nil
}

// list returns the sorted names a directory walk visits, derived caches left out. It reserves
// an entry per pending name, bounding all retained directory lists, including ancestor siblings.
func (w *headerWalk) list(dir, logical string) ([]string, error) {
	file, err := os.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", w.name(logical), err)
	}
	defer file.Close()
	var names []string
	for {
		batch, err := file.Readdirnames(256)
		for _, name := range batch {
			if name == "__pycache__" || name == ".cache" || strings.HasSuffix(name, ".pyc") || strings.HasSuffix(name, ".pyo") {
				continue
			}
			// Each name takes at least one more entry when it is visited.
			if w.entries+w.pending >= w.entryLimit {
				return nil, fmt.Errorf("%s: compiler header entry limit exceeded (%d entries)", w.name(filepath.Join(logical, name)), w.entryLimit)
			}
			names = append(names, name)
			w.pending++
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", w.name(logical), err)
		}
	}
	slices.Sort(names)
	return names, nil
}

var linkerComments = regexp.MustCompile(`(?s)/\*.*?\*/`)
var linkerGroup = regexp.MustCompile(`\b(?:GROUP|INPUT)\s*\(`)
var linkerUnsupported = regexp.MustCompile(`\b(?:INCLUDE|SEARCH_DIR)\b`)
var linkerFile = regexp.MustCompile(`\.(?:o|a|so(?:\.[0-9]+)*)$`)

func (r *runner) compilerLinks(gcc string, selected, support []string) (map[string]any, error) {
	defer DiagnosticTiming("compiler_link_closure_inclusive")()
	inputs := map[string]any{}
	visiting := map[string]bool{}
	lookups := map[string]string{}
	lookup := func(name string) (string, error) {
		if path, ok := lookups[name]; ok {
			return path, nil
		}
		path, err := output(gcc, "-print-file-name="+name)
		if err != nil {
			return "", err
		}
		if !isRegular(path) {
			path = ""
		}
		lookups[name] = path
		return path, nil
	}
	library := func(name string) (string, error) {
		names := []string{"lib" + name + ".so", "lib" + name + ".a"}
		if strings.HasPrefix(name, ":") {
			names = []string{name[1:]}
		}
		for _, name := range names {
			found, err := lookup(name)
			if err != nil || found != "" {
				return found, err
			}
		}
		return "", nil
	}
	var add func(string) error
	add = func(path string) error {
		path, err := resolve(path)
		if err != nil {
			return err
		}
		if visiting[path] {
			return errors.New("compiler runtime linker scripts form a cycle")
		}
		if _, ok := inputs[path]; ok {
			return nil
		}
		visiting[path] = true
		defer delete(visiting, path)
		inputs[path], err = r.executableInputs(path)
		if err != nil {
			return err
		}
		// The digest cache already read the magic; ELF and archives are not linker scripts.
		digest, err := r.digest(path, nil)
		if err != nil {
			return err
		}
		if digest.elf || digest.archive {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text := linkerComments.ReplaceAllString(string(data), " ")
		if !linkerGroup.MatchString(text) {
			return nil
		}
		if linkerUnsupported.MatchString(text) {
			return errors.New("compiler runtime linker scripts with INCLUDE or SEARCH_DIR are unsupported")
		}
		tokens, err := shellWords(text, true)
		if err != nil {
			return errors.New("cannot parse compiler runtime linker script")
		}
		for _, token := range tokens {
			var dependency string
			if strings.HasPrefix(token, "-l") {
				dependency, err = library(token[2:])
			} else if filepath.IsAbs(token) || linkerFile.MatchString(token) {
				dependency = token
				if !filepath.IsAbs(dependency) {
					dependency = filepath.Join(filepath.Dir(path), dependency)
				}
				if !isRegular(dependency) {
					dependency, err = lookup(token)
				}
			} else {
				continue
			}
			if err != nil {
				return err
			}
			if dependency == "" {
				inputs[token] = nil
			} else if err := add(dependency); err != nil {
				return err
			}
		}
		return nil
	}
	for _, path := range support {
		if err := add(path); err != nil {
			return nil, err
		}
	}
	for _, token := range selected {
		if strings.HasPrefix(token, "-l") {
			path, err := library(token[2:])
			if err != nil {
				return nil, err
			}
			if path == "" {
				inputs[token] = nil
			} else if err := add(path); err != nil {
				return nil, err
			}
		} else if filepath.IsAbs(token) && isRegular(token) {
			if err := add(token); err != nil {
				return nil, err
			}
		}
	}
	return inputs, nil
}

// shellWords parses the quoting emitted by GCC and GNU linker scripts, without running a shell.
// Script punctuation separates nested GROUP, INPUT and AS_NEEDED arguments.
func shellWords(text string, punctuation bool) ([]string, error) {
	var words []string
	var word strings.Builder
	var quote byte
	active := false
	flush := func() {
		if active {
			words = append(words, word.String())
			word.Reset()
			active = false
		}
	}
	for i := 0; i < len(text); i++ {
		c := text[i]
		if quote == '\'' {
			if c == quote {
				quote = 0
			} else {
				word.WriteByte(c)
			}
			continue
		}
		if c == '\\' {
			if i+1 == len(text) {
				return nil, errors.New("unfinished escape")
			}
			next := text[i+1]
			if quote == '"' && next != '"' && next != '\\' {
				word.WriteByte(c)
			} else {
				i++
				word.WriteByte(next)
			}
			active = true
		} else if quote != 0 {
			if c == quote {
				quote = 0
			} else {
				word.WriteByte(c)
			}
		} else if c == '\'' || c == '"' {
			quote, active = c, true
		} else if strings.IndexByte(" \t\r\n", c) >= 0 || punctuation && strings.IndexByte("(),;", c) >= 0 {
			flush()
		} else if punctuation && c == '#' {
			for i < len(text) && text[i] != '\n' {
				i++
			}
			flush()
		} else {
			word.WriteByte(c)
			active = true
		}
	}
	if quote != 0 {
		return nil, errors.New("unfinished quote")
	}
	flush()
	return words, nil
}
