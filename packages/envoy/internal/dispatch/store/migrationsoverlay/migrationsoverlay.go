// Package migrationsoverlay layers an overlay directory over one directory of a base file system:
// the store's embedded migrations, which a test-hooked Dispatch server serves with files planted,
// edited or left out (store.UseMigrationsOverlay).
//
// Each file of the overlay is added to the directory, or replaces the file of its name there. The
// overlay's file LeftOut names, separated by white space, the files of the directory it hides. A
// left-out name the directory lacks, or one the overlay also holds, refuses the overlay.
//
// The digest is the SHA-256 over the overlay's files in name order, each name and length before its
// text, then the sorted left-out names, so two overlays share a digest only where they serve the
// same set.
package migrationsoverlay

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"
)

// LeftOut is the name of the overlay's file that lists the names it hides.
const LeftOut = "left-out"

// FS is a base file system with one of its directories layered: a complete fs.FS whose ReadDir,
// Glob and WalkDir list that directory sorted, with the overlay's files and without the hidden ones.
type FS struct {
	base     fs.FS
	dir      string
	files    map[string]*file
	hidden   map[string]bool
	digest   string
	added    int
	replaced int
}

// New layers the files of overlay over the directory dir of base.
func New(base fs.FS, dir string, overlay fs.FS) (*FS, error) {
	entries, err := fs.ReadDir(overlay, ".")
	if err != nil {
		return nil, fmt.Errorf("read the migrations overlay: %w", err)
	}
	o := &FS{base: base, dir: dir, files: map[string]*file{}, hidden: map[string]bool{}}
	sum := sha256.New()
	for _, entry := range entries {
		name := entry.Name()
		if name == LeftOut {
			continue
		}
		data, err := fs.ReadFile(overlay, name)
		if err != nil {
			return nil, fmt.Errorf("read the migrations overlay's %s: %w", name, err)
		}
		switch _, err := fs.Stat(base, dir+"/"+name); {
		case err == nil:
			o.replaced++
		case errors.Is(err, fs.ErrNotExist):
			o.added++
		default:
			return nil, fmt.Errorf("look for the overlay's %s in %s: %w", name, dir, err)
		}
		o.files[name] = &file{name: name, data: data}
		fmt.Fprintf(sum, "%s\x00%d\x00", name, len(data))
		sum.Write(data)
	}
	listed, err := fs.ReadFile(overlay, LeftOut)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read the migrations overlay's %s: %w", LeftOut, err)
	}
	leftOut := strings.Fields(string(listed))
	slices.Sort(leftOut)
	leftOut = slices.Compact(leftOut)
	fmt.Fprintf(sum, "%s\x00%d\x00", LeftOut, len(leftOut))
	for _, name := range leftOut {
		if o.files[name] != nil {
			return nil, fmt.Errorf("the migrations overlay both holds %s and leaves it out", name)
		}
		if _, err := fs.Stat(base, dir+"/"+name); err != nil {
			return nil, fmt.Errorf("the migrations overlay leaves out %s, which %s does not hold: %w", name, dir, err)
		}
		o.hidden[name] = true
		fmt.Fprintf(sum, "%s\x00", name)
	}
	o.digest = hex.EncodeToString(sum.Sum(nil))
	return o, nil
}

// Digest answers the overlay's digest, as the package comment defines it.
func (o *FS) Digest() string { return o.digest }

// Counts answers how many files the overlay added to the directory, replaced in it and hid.
func (o *FS) Counts() (added, replaced, hidden int) {
	return o.added, o.replaced, len(o.hidden)
}

func (o *FS) layered(name string) (f *file, hidden bool) {
	if !fs.ValidPath(name) || path.Dir(name) != o.dir {
		return nil, false
	}
	base := path.Base(name)
	return o.files[base], o.hidden[base]
}

// Open opens name, the overlay's file where it holds one of the directory's names.
func (o *FS) Open(name string) (fs.File, error) {
	f, hidden := o.layered(name)
	switch {
	case hidden:
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	case f != nil:
		return &openFile{file: f, reader: bytes.NewReader(f.data)}, nil
	case name != o.dir:
		return o.base.Open(name)
	}
	entries, err := o.ReadDir(name)
	if err != nil {
		return nil, err
	}
	dir, err := o.base.Open(name)
	if err != nil {
		return nil, err
	}
	return &dirFile{File: dir, entries: entries}, nil
}

// ReadDir lists name sorted, the layered set where name is the directory.
func (o *FS) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(o.base, name)
	if err != nil || name != o.dir {
		return entries, err
	}
	entries = slices.DeleteFunc(entries, func(entry fs.DirEntry) bool {
		return o.hidden[entry.Name()] || o.files[entry.Name()] != nil
	})
	for _, f := range o.files {
		entries = append(entries, f)
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, nil
}

// ReadFile reads name, the overlay's text where it holds one of the directory's names.
func (o *FS) ReadFile(name string) ([]byte, error) {
	f, hidden := o.layered(name)
	switch {
	case hidden:
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrNotExist}
	case f != nil:
		return slices.Clone(f.data), nil
	}
	return fs.ReadFile(o.base, name)
}

// Stat describes name, the overlay's file where it holds one of the directory's names.
func (o *FS) Stat(name string) (fs.FileInfo, error) {
	f, hidden := o.layered(name)
	switch {
	case hidden:
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
	case f != nil:
		return f, nil
	}
	return fs.Stat(o.base, name)
}

type file struct {
	name string
	data []byte
}

func (f *file) Name() string               { return f.name }
func (f *file) Size() int64                { return int64(len(f.data)) }
func (f *file) Mode() fs.FileMode          { return 0o444 }
func (f *file) ModTime() time.Time         { return time.Time{} }
func (f *file) IsDir() bool                { return false }
func (f *file) Sys() any                   { return nil }
func (f *file) Type() fs.FileMode          { return 0 }
func (f *file) Info() (fs.FileInfo, error) { return f, nil }

type openFile struct {
	file   *file
	reader *bytes.Reader
}

func (f *openFile) Stat() (fs.FileInfo, error) { return f.file, nil }
func (f *openFile) Read(p []byte) (int, error) { return f.reader.Read(p) }
func (f *openFile) Close() error               { return nil }

type dirFile struct {
	fs.File
	entries []fs.DirEntry
}

func (d *dirFile) ReadDir(n int) ([]fs.DirEntry, error) {
	if n <= 0 {
		entries := d.entries
		d.entries = nil
		return entries, nil
	}
	if len(d.entries) == 0 {
		return nil, io.EOF
	}
	n = min(n, len(d.entries))
	entries := d.entries[:n:n]
	d.entries = d.entries[n:]
	return entries, nil
}
