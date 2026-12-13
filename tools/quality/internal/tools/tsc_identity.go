package tools

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// tscSnapshot copies the prepared filesystem, including ignored/generated inputs and installed
// dependencies, preserving symlinks verbatim, file modes, and modification times. It makes no
// hard link, which would let a compiler output overwrite the original. The sibling placement
// preserves ancestor resolution and relative paths that leave the root. No Git repository or
// second package install is needed. A nonempty return belongs to this call, even when copying
// fails partway through it.
func tscSnapshot(ctx context.Context, root string) (string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return "", &run.Unreadable{Reason: fmt.Sprintf("tsc snapshot absolute root: %v", err)}
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", &run.Unreadable{Reason: fmt.Sprintf("tsc snapshot root %s: %v", root, err)}
	}
	if filepath.Dir(resolved) == resolved {
		return "", &run.Unreadable{Reason: fmt.Sprintf("tsc snapshot of %s has no sibling directory", root)}
	}
	twin, err := os.MkdirTemp(filepath.Dir(resolved), ".quality-tsc-twin-")
	if err != nil {
		return "", &run.Unreadable{Reason: fmt.Sprintf("tsc snapshot beside %s: %v", root, err)}
	}
	if err := tscCopyTree(ctx, root, twin); err != nil {
		return twin, &run.Unreadable{Reason: fmt.Sprintf("tsc snapshot of %s: %v", root, err)}
	}
	return twin, nil
}

type tscCopyFile struct {
	src, dst string
	mode     fs.FileMode
	mtime    time.Time
}

type tscCopyDirMeta struct {
	path  string
	mode  fs.FileMode
	mtime time.Time
}

// tscCopyTree mirrors root into dst using parallel workers for regular files while creating
// directories and symlinks in walk order. Directory modes and timestamps are restored in reverse
// walk order after all files land so read-only directories stay writable during the copy.
func tscCopyTree(ctx context.Context, root, dst string) error {
	topEntries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	copyCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	workers := max(4, runtime.GOMAXPROCS(0)*2)
	files := make(chan tscCopyFile, workers*8)
	var (
		errMu    sync.Mutex
		firstErr error
	)
	recordErr := func(e error) {
		if e == nil {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = e
		}
		errMu.Unlock()
		cancel()
	}

	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range files {
				if copyCtx.Err() != nil {
					return
				}
				if err := tscCopyRegular(job); err != nil {
					recordErr(err)
					return
				}
			}
		}()
	}

	var dirs []tscCopyDirMeta
	walkOne := func(topName string) error {
		topSrc := filepath.Join(root, topName)
		return filepath.WalkDir(topSrc, func(srcPath string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if err := copyCtx.Err(); err != nil {
				return err
			}
			rel, err := filepath.Rel(root, srcPath)
			if err != nil {
				return err
			}
			dstPath := filepath.Join(dst, rel)
			typ := d.Type()
			if typ&fs.ModeSymlink != 0 {
				target, err := os.Readlink(srcPath)
				if err != nil {
					return err
				}
				return os.Symlink(target, dstPath)
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if d.IsDir() {
				if err := os.Mkdir(dstPath, info.Mode().Perm()|0o700); err != nil {
					return err
				}
				dirs = append(dirs, tscCopyDirMeta{path: dstPath, mode: info.Mode().Perm(), mtime: info.ModTime()})
				return nil
			}
			if !typ.IsRegular() {
				return fmt.Errorf("unsupported file type %s for %s", info.Mode(), srcPath)
			}
			select {
			case files <- tscCopyFile{src: srcPath, dst: dstPath, mode: info.Mode().Perm(), mtime: info.ModTime()}:
				return nil
			case <-copyCtx.Done():
				return copyCtx.Err()
			}
		})
	}

	for _, entry := range topEntries {
		// Version-control administration is not a compiler input. A program that explicitly
		// reaches into it is refused by the reached-file comparison, not silently shortened.
		if entry.Name() == ".git" || entry.Name() == ".jj" {
			continue
		}
		if err := walkOne(entry.Name()); err != nil {
			recordErr(err)
			break
		}
	}
	close(files)
	wg.Wait()

	if firstErr != nil {
		return firstErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		dir := dirs[i]
		if err := os.Chtimes(dir.path, dir.mtime, dir.mtime); err != nil {
			return err
		}
		if err := os.Chmod(dir.path, dir.mode); err != nil {
			return err
		}
	}
	return nil
}

func tscCopyRegular(job tscCopyFile) error {
	in, err := os.Open(job.src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(job.dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, job.mode|0o200)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Chtimes(job.dst, job.mtime, job.mtime); err != nil {
		return err
	}
	// Always chmod so process umask (e.g. 022) cannot strip group/other bits on owner-writable files.
	if err := os.Chmod(job.dst, job.mode); err != nil {
		return err
	}
	return nil
}

type tscExecution struct {
	Diagnostics []tscDiagnostic
	Files       []tscInput
}

type tscInput struct {
	Path string
	Sum  [sha256.Size]byte
}

// tscRunAt uses the same steps in each root. --listFiles only reports the reached files; it
// changes neither the program nor its checking options. Taking the list from the check itself
// avoids a second resolution pass that might read a different set of files. Digests are retained
// before final cleanup removes referenced declarations. The caller owns that cleanup for both
// roots under one independent bound. Runs are sequential, so tscParallel is not doubled.
func tscRunAt(ctx context.Context, compiler, root string, steps tscSteps) ([]tscExecution, error) {
	if err := tscBuild(ctx, compiler, root, true, steps.Clean); err != nil {
		return nil, err
	}
	if err := tscBuild(ctx, compiler, root, false, steps.Build); err != nil {
		return nil, err
	}
	executions := make([]tscExecution, len(steps.Check))
	var inputMu sync.Mutex
	digests := map[string][sha256.Size]byte{}
	var buffer [32 * 1024]byte
	err := tscEach(steps.Check, func(i int, check tscCheck) error {
		args := append([]string{compiler, "-p", check.Program}, check.Flags...)
		out, err := command(ctx, root, nil, "bun", append(args, "--listFiles")...)
		if err != nil {
			return err
		}
		diagnostics, files, err := tscCheckOutput(out)
		if err != nil {
			return &run.Unreadable{Reason: check.Program + ": " + err.Error()}
		}
		execution := tscExecution{Diagnostics: diagnostics}
		for _, file := range files {
			if err := ctx.Err(); err != nil {
				return err
			}
			// Most programs share the compiler libraries and workspace dependencies. Hash each
			// reached file once per root, with one reusable buffer, rather than reading it whole.
			inputMu.Lock()
			sum, ok := digests[file]
			if !ok {
				sum, err = tscDigest(ctx, file, buffer[:])
				if err == nil {
					digests[file] = sum
				}
			}
			inputMu.Unlock()
			if err != nil {
				return &run.Unreadable{Reason: fmt.Sprintf("%s: tsc reached input %s: %v", check.Program, file, err)}
			}
			execution.Files = append(execution.Files, tscInput{Path: file, Sum: sum})
		}
		executions[i] = execution
		return nil
	})
	return executions, err
}

// tscCheckOutput separates the trailing --listFiles list from unmodified diagnostic text. Both
// parsers keep their existing refusal rules; a non-file in the list fails when its digest is read.
func tscCheckOutput(out output) ([]tscDiagnostic, []string, error) {
	text := string(out.Stdout)
	start := 0
	for line := range strings.Lines(text) {
		file := strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if filepath.IsAbs(file) && !tscFileLine.MatchString(file) {
			break
		}
		start += len(line)
	}
	diagnosticOut := out
	diagnosticOut.Stdout = out.Stdout[:start]
	diagnostics, err := tscParse(diagnosticOut)
	if err != nil {
		return nil, nil, err
	}
	files, err := tscListParse(out.Stdout[start:])
	if err != nil {
		return nil, nil, &run.Unreadable{Reason: "tsc check's reached files: " + err.Error()}
	}
	return diagnostics, files, nil
}

func tscDigest(ctx context.Context, file string, buffer []byte) (sum [sha256.Size]byte, err error) {
	f, err := os.Open(file)
	if err != nil {
		return sum, err
	}
	defer func() {
		if closeErr := f.Close(); err == nil && closeErr != nil {
			sum, err = [sha256.Size]byte{}, closeErr
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return sum, err
	}
	if !info.Mode().IsRegular() {
		return sum, fmt.Errorf("not a regular file (%s)", info.Mode())
	}
	hash := sha256.New()
	for {
		if err := ctx.Err(); err != nil {
			return sum, err
		}
		n, err := f.Read(buffer)
		hash.Write(buffer[:n])
		if err == io.EOF {
			break
		}
		if err != nil {
			return sum, err
		}
	}
	hash.Sum(sum[:0])
	return sum, nil
}

type tscRootPair struct{ Original, Twin string }

type tscRelocation struct {
	Roots        []tscRootPair
	Printed      []tscRootPair
	CompilerDirs []string
}

// tscIdentity asks the pinned compiler for its own string encodings rather than copying an
// escaping table. These forms are candidates, not a classifier: only an actual corresponding
// root change in the same-side output authorizes a replacement. Every other difference refuses
// the pair, including an encoding that the compiler does not expose here.
func tscIdentity(ctx context.Context, compiler, root, twin string) (tscRelocation, error) {
	identity := tscRelocation{}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return identity, &run.Unreadable{Reason: fmt.Sprintf("tsc identity root %s: %v", root, err)}
	}
	realTwin, err := filepath.EvalSymlinks(twin)
	if err != nil {
		return identity, &run.Unreadable{Reason: fmt.Sprintf("tsc identity twin %s: %v", twin, err)}
	}
	identity.Roots = []tscRootPair{{filepath.Clean(root), filepath.Clean(twin)}, {realRoot, realTwin}}
	identity.Roots = slices.Compact(identity.Roots)
	compilerDir := filepath.Dir(compiler)
	realCompilerDir, err := filepath.EvalSymlinks(compilerDir)
	if err != nil {
		return identity, &run.Unreadable{Reason: fmt.Sprintf("tsc compiler library directory %s: %v", compilerDir, err)}
	}
	identity.CompilerDirs = []string{compilerDir, realCompilerDir}
	var roots []string
	for _, pair := range identity.Roots {
		roots = append(roots, filepath.ToSlash(pair.Original), filepath.ToSlash(pair.Twin))
	}
	encodedRoots, err := json.Marshal(roots)
	if err != nil {
		return identity, err
	}
	const encode = `const ts = require(process.env.QUALITY_TSC_LIBRARY);
const roots = JSON.parse(process.env.QUALITY_TSC_ROOTS);
console.log(JSON.stringify(roots.map(root => [root, ...[34, 39, 96].flatMap(quote => [ts.escapeString(root, quote), ts.escapeNonAsciiString(root, quote)])])));`
	out, err := command(ctx, root, []string{
		"QUALITY_TSC_LIBRARY=" + filepath.Join(compilerDir, "typescript.js"),
		"QUALITY_TSC_ROOTS=" + string(encodedRoots),
	}, "bun", "-e", encode)
	if err != nil {
		return identity, err
	}
	if out.Exit != 0 {
		return identity, &run.Unreadable{Reason: fmt.Sprintf("tsc root encodings exited %d: %s", out.Exit, lastLines(out.Stderr, 20))}
	}
	var forms [][]string
	if err := json.Unmarshal(out.Stdout, &forms); err != nil {
		return identity, &run.Unreadable{Reason: fmt.Sprintf("tsc root encodings: %v", err)}
	}
	if len(forms) != len(roots) {
		return identity, &run.Unreadable{Reason: "tsc root encodings returned a different root count"}
	}
	for i := 0; i < len(forms); i += 2 {
		if len(forms[i]) != 7 || len(forms[i+1]) != 7 {
			return identity, &run.Unreadable{Reason: "tsc root encodings returned a different encoding count"}
		}
		for j := range forms[i] {
			identity.Printed = append(identity.Printed, tscRootPair{forms[i][j] + "/", forms[i+1][j] + "/"})
		}
	}
	slices.SortFunc(identity.Printed, func(a, b tscRootPair) int {
		return cmp.Or(
			cmp.Compare(len(b.Original), len(a.Original)),
			strings.Compare(a.Original, b.Original),
			strings.Compare(a.Twin, b.Twin),
		)
	})
	identity.Printed = slices.Compact(identity.Printed)
	return identity, nil
}

// message walks identical-input output, never BASE/HEAD output. Unchanged literals, even ones
// spelled like quoted paths or import types, are copied verbatim. A root is removed only when
// its corresponding twin occurs at that exact position. Root-prefix neighbours do not match.
func (r tscRelocation) message(original, twin string) (string, bool) {
	if original == twin {
		return original, true
	}
	var relative strings.Builder
	relative.Grow(len(original))
	for len(original) > 0 || len(twin) > 0 {
		relocated := false
		for _, pair := range r.Printed {
			if strings.HasPrefix(original, pair.Original) && strings.HasPrefix(twin, pair.Twin) {
				original, twin = original[len(pair.Original):], twin[len(pair.Twin):]
				relocated = true
				break
			}
		}
		if relocated {
			continue
		}
		if len(original) == 0 || len(twin) == 0 || original[0] != twin[0] {
			return "", false
		}
		relative.WriteByte(original[0])
		original, twin = original[1:], twin[1:]
	}
	return relative.String(), true
}

// files compares reached paths before their bytes. Equal absolute paths are shared external
// inputs, notably the head compiler's libraries, not relocated source files. A twin reaching back
// into the original source tree cannot establish root independence and is refused explicitly.
func (r tscRelocation) files(original, twin []tscInput) (map[string]string, error) {
	if len(original) != len(twin) {
		return nil, fmt.Errorf("reached-file count differs: original %d, twin %d", len(original), len(twin))
	}
	paths := make(map[string]string, len(original))
	for i, a := range original {
		b := twin[i]
		same := a.Path == b.Path
		if same {
			compilerInput := slices.ContainsFunc(r.CompilerDirs, func(dir string) bool { return tscUnder(dir, a.Path) })
			for _, roots := range r.Roots {
				if tscUnder(roots.Original, a.Path) && !compilerInput {
					return nil, fmt.Errorf("twin still reaches original-root input %s (an absolute link or path did not relocate)", a.Path)
				}
			}
		} else {
			for _, roots := range r.Roots {
				if tscUnder(roots.Original, a.Path) && roots.Twin+strings.TrimPrefix(a.Path, roots.Original) == b.Path {
					same = true
					break
				}
			}
		}
		if !same {
			return nil, fmt.Errorf("reached file %d differs: original %q, twin %q", i+1, a.Path, b.Path)
		}
		if a.Sum != b.Sum {
			return nil, fmt.Errorf("input bytes differ: original %s, twin %s", a.Path, b.Path)
		}
		paths[a.Path] = b.Path
	}
	return paths, nil
}

func tscUnder(root, file string) bool {
	return file == root || len(file) > len(root) && strings.HasPrefix(file, root) && file[len(root)] == filepath.Separator
}

func (r tscRelocation) pair(checks []tscCheck, original, twin []tscExecution) ([][]tscDiagnostic, error) {
	type position struct {
		Line, Column int
		Rule         string
	}
	paired := make([][]tscDiagnostic, len(checks))
	for i, check := range checks {
		paths, err := r.files(original[i].Files, twin[i].Files)
		if err != nil {
			return nil, &run.Unreadable{Reason: check.Program + ": tsc twin " + err.Error()}
		}
		before, after := original[i].Diagnostics, twin[i].Diagnostics
		if len(before) != len(after) {
			return nil, &run.Unreadable{Reason: fmt.Sprintf("%s: tsc twin diagnostic count differs: original %d, twin %d", check.Program, len(before), len(after))}
		}
		byPosition := make(map[position][]int, len(after))
		for j, diagnostic := range after {
			key := position{diagnostic.Line, diagnostic.Column, diagnostic.Rule}
			byPosition[key] = append(byPosition[key], j)
		}
		used := make([]bool, len(after))
		for _, a := range before {
			matched := false
			for _, j := range byPosition[position{a.Line, a.Column, a.Rule}] {
				b := after[j]
				if used[j] || !r.diagnosticPath(a.Path, b.Path, paths) {
					continue
				}
				message, ok := r.message(a.Message, b.Message)
				if !ok {
					continue
				}
				a.Message = message
				paired[i] = append(paired[i], a)
				used[j], matched = true, true
				break
			}
			if !matched {
				return nil, &run.Unreadable{Reason: fmt.Sprintf("%s: tsc twin has no identical-input counterpart for %s(%d,%d) %s: %s", check.Program, a.Path, a.Line, a.Column, a.Rule, a.Message)}
			}
		}
	}
	return paired, nil
}

func (r tscRelocation) diagnosticPath(original, twin string, paths map[string]string) bool {
	if original == "" || twin == "" {
		return original == twin
	}
	original, twin = filepath.FromSlash(original), filepath.FromSlash(twin)
	for _, roots := range r.Roots {
		a, b := original, twin
		if !filepath.IsAbs(a) {
			a = filepath.Join(roots.Original, a)
		}
		if !filepath.IsAbs(b) {
			b = filepath.Join(roots.Twin, b)
		}
		if paths[a] == b {
			return true
		}
	}
	return false
}
