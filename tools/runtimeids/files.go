package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// digest is cached only for this invocation, by the real file rather than its
// symlink spelling. Shared loaders and libraries are streamed once.
func (m *measurement) digest(path string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	if digest, ok := m.digests[real]; ok {
		return digest, nil
	}
	file, err := os.Open(real)
	if err != nil {
		return "", err
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("not a regular file: %s", path)
	}
	hash := sha256.New()
	if err == nil {
		if m.buffer == nil {
			m.buffer = make([]byte, 32*1024)
		}
		// Hide File.WriteTo so CopyBuffer uses the invocation's buffer,
		// rather than allocating another buffer for every installed file.
		_, err = io.CopyBuffer(hash, struct{ io.Reader }{file}, m.buffer)
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return "", err
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	m.digests[real] = digest
	return digest, nil
}

func (m *measurement) fileRecord(path string) (map[string]any, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", path)
	}
	digest, err := m.digest(path)
	if err != nil {
		return nil, err
	}
	return map[string]any{"sha256": digest, "mode": int(info.Mode() & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky))}, nil
}

func (m *measurement) program(ctx context.Context, path string) (any, error) {
	return m.programChain(ctx, path, make(map[string]bool))
}

func (m *measurement) programChain(ctx context.Context, path string, active map[string]bool) (any, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	if active[real] {
		return nil, fmt.Errorf("executable interpreter cycle at %s", real)
	}
	active[real] = true
	defer delete(active, real)
	file, err := m.fileRecord(real)
	if err != nil {
		return nil, err
	}
	result := map[string]any{"file": file}
	input, err := os.Open(real)
	if err != nil {
		return nil, err
	}
	var prefix [256]byte
	n, readErr := input.Read(prefix[:])
	if err := errors.Join(input.Close(), nonEOF(readErr)); err != nil {
		return nil, err
	}
	if bytes.HasPrefix(prefix[:n], []byte("#!")) {
		line, _, _ := strings.Cut(string(prefix[2:n]), "\n")
		fields := strings.Fields(line)
		if len(fields) == 0 || !filepath.IsAbs(fields[0]) {
			return nil, fmt.Errorf("invalid executable shebang: %s", real)
		}
		interpreter, err := m.programChain(ctx, fields[0], active)
		if err != nil {
			return nil, err
		}
		result["interpreter"] = interpreter
		// env interpreters dispatch a second program. Refuse ambiguous option
		// syntax rather than claiming only env's own bytes identify the script.
		if filepath.Base(fields[0]) == "env" {
			if len(fields) != 2 || strings.HasPrefix(fields[1], "-") || strings.ContainsRune(fields[1], '=') {
				return nil, fmt.Errorf("unsupported env shebang: %s", real)
			}
			selected, err := m.resolve(ctx, fields[1])
			if err != nil {
				return nil, err
			}
			if selected == "" {
				return nil, fmt.Errorf("missing shebang program: %s", fields[1])
			}
			result["env_program"], err = m.programChain(ctx, selected, active)
			if err != nil {
				return nil, err
			}
		}
		return result, nil
	}
	if !bytes.HasPrefix(prefix[:n], []byte("\x7fELF")) {
		return nil, fmt.Errorf("executable is neither ELF nor a shebang script: %s", real)
	}
	binary, err := elf.Open(real)
	if err != nil {
		return nil, err
	}
	defer binary.Close()
	var loader string
	for _, segment := range binary.Progs {
		if segment.Type != elf.PT_INTERP {
			continue
		}
		data, err := io.ReadAll(segment.Open())
		if err != nil {
			return nil, err
		}
		loader = strings.TrimRight(string(data), "\x00")
		if !filepath.IsAbs(loader) {
			return nil, fmt.Errorf("ELF interpreter is not absolute: %s", real)
		}
	}
	if loader == "" {
		// A genuinely static ELF has no loader and needs no loader query.
		return result, nil
	}
	output, err := m.run(ctx, loader, "--list", real)
	if err != nil {
		return nil, err
	}
	paths, err := parseLoaderList(string(output))
	if err != nil {
		return nil, err
	}
	needed, err := binary.ImportedLibraries()
	if err != nil {
		return nil, err
	}
	for _, name := range needed {
		if paths[name] == "" {
			return nil, fmt.Errorf("loader did not resolve required library %s", name)
		}
	}
	libraries := make(map[string]any, len(paths))
	for name, path := range paths {
		record, err := m.fileRecord(path)
		if err != nil {
			return nil, err
		}
		libraries[name] = map[string]any{"path": path, "file": record}
	}
	result["libraries"] = libraries
	result["loader"], err = m.fileRecord(loader)
	if err != nil {
		return nil, err
	}
	return result, nil
}

func nonEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// parseLoaderList reads glibc's --list output, not ldd's wrapper diagnostics.
// Addresses are ASLR state; names, resolved paths and their bytes are inputs.
// The vDSO is kernel memory, not a file, so linux-vdso.so.1 (or linux-gate.so.1 on
// 32-bit x86) is no input. An unnamed entry has no path and names no file, so it
// is no input either. GitHub's arm64 runners print an unnamed `(0x<address>)`
// entry beside `linux-vdso.so.1`; both are skipped.
func parseLoaderList(output string) (map[string]string, error) {
	paths := make(map[string]string)
	lines := 0
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		lines++
		body, address, ok := strings.Cut(line, " (0x")
		if !ok && strings.HasPrefix(line, "(0x") {
			body, address, ok = "", strings.TrimPrefix(line, "(0x"), true
		}
		if !ok || !strings.HasSuffix(address, ")") || len(address) < 2 {
			return nil, fmt.Errorf("unrecognized dynamic-loader response line %q", line)
		}
		for _, digit := range strings.TrimSuffix(address, ")") {
			if !strings.ContainsRune("0123456789abcdefABCDEF", digit) {
				return nil, fmt.Errorf("invalid address in dynamic-loader response line %q", line)
			}
		}
		if body == "" || strings.HasPrefix(body, "linux-vdso.so.") || strings.HasPrefix(body, "linux-gate.so.") {
			continue
		}
		name, path, arrow := strings.Cut(body, " => ")
		if !arrow {
			path, name = body, filepath.Base(body)
		}
		if name == "" || !filepath.IsAbs(path) {
			return nil, fmt.Errorf("unresolved library in dynamic-loader response line %q", line)
		}
		if previous, ok := paths[name]; ok && previous != path {
			return nil, fmt.Errorf("ambiguous library in dynamic-loader response")
		}
		paths[name] = path
	}
	if lines == 0 || len(paths) == 0 {
		return nil, fmt.Errorf("empty dynamic-loader dependency set")
	}
	return paths, nil
}

// tree records a bounded installation, including empty directories, permissions
// and symlink semantics. Claude's dependencies may link within its node_modules,
// but a link outside the installation must not expand this into a home/tmp scan.
func (m *measurement) tree(root string) (any, error) {
	return m.treeWithTargets(root, nil)
}

// System libraries can link into other package-owned directories. Their target
// closure belongs to this measurement, but not to bounded installations.
func (m *measurement) systemTree(root string) (any, error) {
	targets := make(map[string]any)
	entries, err := m.treeWithTargets(root, targets)
	if err != nil {
		return nil, err
	}
	return map[string]any{"entries": entries, "targets": targets}, nil
}

func (m *measurement) treeWithTargets(root string, targets map[string]any) (any, error) {
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("installation is not a directory: %s", root)
	}
	entries := make(map[string]any)
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		var record map[string]any
		switch {
		case info.Mode().IsRegular():
			record, err = m.fileRecord(path)
			if err != nil {
				return err
			}
			record["kind"] = "file"
		case info.IsDir():
			record = map[string]any{"kind": "directory", "mode": int(info.Mode() & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky))}
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil {
				return err
			}
			kind := "relative"
			if !within(root, resolved) {
				if targets == nil {
					return fmt.Errorf("installation symlink leaves its tree: %s", path)
				}
				kind, target = "system", resolved
				if _, seen := targets[resolved]; !seen {
					targets[resolved] = nil
					info, err := os.Stat(resolved)
					if err != nil {
						return err
					}
					if info.IsDir() {
						targets[resolved], err = m.treeWithTargets(resolved, targets)
					} else {
						targets[resolved], err = m.fileRecord(resolved)
					}
					if err != nil {
						return err
					}
				}
			} else if filepath.IsAbs(target) {
				kind = "installation"
				target, err = filepath.Rel(root, resolved)
				if err != nil {
					return err
				}
			}
			record = map[string]any{"kind": "symlink", "target": filepath.ToSlash(target), "target_base": kind}
		default:
			return fmt.Errorf("unsupported installation file: %s", path)
		}
		entries[filepath.ToSlash(relative)] = record
		return nil
	})
	return entries, err
}

func within(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative)
}
