package notes

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
)

type Set struct {
	Files    map[string][]byte
	Rejected []Rejected
}

type Rejected struct {
	Path string
	Kind Kind
}

var ErrNoDirectory = errors.New("does not exist")

type SizeRefusal struct {
	Held     int
	Problems []error
}

func (r *SizeRefusal) Error() string   { return errors.Join(r.Problems...).Error() }
func (r *SizeRefusal) Unwrap() []error { return r.Problems }

func ReadSet(fsys fs.FS, dir string, keep func(name string, kind Kind) bool) (Set, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if errors.Is(err, fs.ErrNotExist) {
		return Set{}, ErrNoDirectory
	}
	if err != nil {
		return Set{}, cannotRead(dir, err)
	}
	var set Set
	var names []string
	var refusals []error
	var listed int64
	for _, entry := range entries {
		kind := FileKind(entry.Type())
		if !keep(entry.Name(), kind) {
			set.Rejected = append(set.Rejected, Rejected{Path: filepath.Join(dir, entry.Name()), Kind: kind})
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return set, cannotRead(dir, err)
		}
		if err := CheckSize(filepath.Join(dir, entry.Name()), info.Size()); err != nil {
			refusals = append(refusals, err)
		}
		listed += info.Size()
		names = append(names, entry.Name())
	}
	if err := CheckSet(dir, len(names), listed); err != nil {
		return set, &SizeRefusal{Held: len(names), Problems: []error{err}}
	}
	if len(refusals) > 0 {
		return set, &SizeRefusal{Held: len(names), Problems: refusals}
	}
	files := make(map[string][]byte, len(names))
	var read int64
	for _, name := range names {
		content, err := fs.ReadFile(fsys, name)
		if err != nil {
			return set, cannotRead(dir, err)
		}
		if err := CheckSize(filepath.Join(dir, name), int64(len(content))); err != nil {
			refusals = append(refusals, err)
		}
		files[name] = content
		read += int64(len(content))
	}
	if err := CheckSet(dir, len(names), read); err != nil {
		return set, &SizeRefusal{Held: len(names), Problems: []error{err}}
	}
	if len(refusals) > 0 {
		return set, &SizeRefusal{Held: len(names), Problems: refusals}
	}
	set.Files = files
	return set, nil
}

func cannotRead(dir string, err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) && !filepath.IsAbs(pathErr.Path) {
		pathErr.Path = filepath.Join(dir, filepath.FromSlash(pathErr.Path))
	}
	return fmt.Errorf("cannot be read: %w", err)
}
