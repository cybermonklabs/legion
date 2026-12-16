package main

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// unpackContext writes the context tar at tarPath (oci_context's, bazel/oci/defs.bzl) into dir,
// which it makes when it is missing. It creates each directory and regular file with the mode its
// header gives, set with os.Chmod once it is created, so the umask changes none of them: the
// header is where a mode-only change of a source reaches the build. It refuses a link, a device,
// any other kind of entry, an absolute path, a path with "..", and a path given twice.
func unpackContext(tarPath, dir string) error {
	file, err := os.Open(tarPath)
	if err != nil {
		return fmt.Errorf("the context tar: %w", err)
	}
	defer file.Close()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	reader := tar.NewReader(file)
	seen := map[string]bool{}
	// A directory takes its mode after every file under it is written, deepest first, so a
	// directory without write permission is no obstacle to its own files.
	type dirMode struct {
		path string
		mode fs.FileMode
	}
	var dirs []dirMode
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil && !errors.Is(err, tar.ErrInsecurePath) {
			return fmt.Errorf("the context tar %s: %w", tarPath, err)
		}
		name := strings.TrimSuffix(header.Name, "/")
		if name == "" || !filepath.IsLocal(name) || filepath.Clean(name) != name || strings.Contains(name, "\\") {
			return fmt.Errorf("the context tar %s holds %q, which is no clean path inside the context", tarPath, header.Name)
		}
		if seen[name] {
			return fmt.Errorf("the context tar %s holds %s twice", tarPath, name)
		}
		seen[name] = true
		target := filepath.Join(dir, filepath.FromSlash(name))
		mode := fs.FileMode(header.Mode) & fs.ModePerm
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
			dirs = append(dirs, dirMode{target, mode})
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return err
			}
			_, err = io.Copy(out, reader)
			if err = errors.Join(err, out.Close()); err != nil {
				return fmt.Errorf("unpack %s: %w", name, err)
			}
			if err := os.Chmod(target, mode); err != nil {
				return err
			}
		default:
			return fmt.Errorf("the context tar %s holds %q of type %q, and a context holds only directories and regular files", tarPath, header.Name, header.Typeflag)
		}
	}
	slices.SortFunc(dirs, func(a, b dirMode) int { return strings.Compare(b.path, a.path) })
	for _, d := range dirs {
		if err := os.Chmod(d.path, d.mode); err != nil {
			return err
		}
	}
	return nil
}
