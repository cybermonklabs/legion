package main

import (
	"bufio"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const jobTreeListFile = "files.json"

type jobTree struct {
	dir, prefix, run, heldFile string
	maxBytes                   int64
	maxTime                    time.Duration
}

type jobTreeFile struct {
	Name    string `json:"name"`
	Bytes   int64  `json:"bytes"`
	SHA256  string `json:"sha256,omitempty"`
	HeldAs  string `json:"held_as,omitempty"`
	LeftOut string `json:"left_out,omitempty"`
	rel     string
}

type jobTreeList struct {
	MaxBytes int64         `json:"max_bytes"`
	MaxTimeS float64       `json:"max_time_s"`
	Files    []jobTreeFile `json:"files"`
}

func writeJobTree(out io.Writer, lg *log.Logger, t jobTree) error {
	deadline := time.Now().Add(t.maxTime)
	held, err := t.held()
	if err != nil {
		return fmt.Errorf("-held %s: %w", t.heldFile, err)
	}
	files, err := t.files()
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(out, 1<<20)
	left := t.maxBytes
	var framed, inLog int
	var leftOut []string
	var keptBack []*jobTreeFile
	late := fmt.Errorf("-max-time %s had passed", t.maxTime)
	for i := range files {
		f := &files[i]
		if f.LeftOut == "" {
			if why := stepFileKeptBack(f.Name); why != "" {
				f.LeftOut = why
				keptBack = append(keptBack, f)
				continue
			}
			if !time.Now().Before(deadline) {
				f.LeftOut = late.Error()
			} else if err := t.frame(w, f, held, &left); err != nil {
				return err
			}
		}
		switch {
		case f.LeftOut != "":
			leftOut = append(leftOut, f.Name+": "+f.LeftOut)
		case f.HeldAs != "":
			inLog++
		default:
			framed++
		}
	}
	for _, f := range keptBack {
		if err := t.sum(f, deadline, late); err != nil {
			f.LeftOut += "; its sha256 is not known: " + err.Error()
		}
	}
	list, err := json.MarshalIndent(jobTreeList{MaxBytes: t.maxBytes, MaxTimeS: t.maxTime.Seconds(), Files: files}, "", "  ")
	if err != nil {
		return err
	}
	list = append(list, '\n')
	if err := frameFile(w, t.run, path.Join(t.prefix, jobTreeListFile), list, sha256Hex(list)); err != nil {
		return err
	}
	if err := w.Flush(); err != nil {
		return err
	}
	lg.Printf("%s: wrote %d files, %d bytes; the log holds %d already; %d files are not on the list of files that may go to it; left out %d more%s", t.dir, framed, t.maxBytes-left, inLog, len(keptBack), len(leftOut),
		strings.Join(append([]string{""}, leftOut...), "\n  "))
	return nil
}

func (t jobTree) files() ([]jobTreeFile, error) {
	files := []jobTreeFile{}
	err := filepath.WalkDir(t.dir, func(name string, d fs.DirEntry, err error) error {
		if name == t.dir && err != nil {
			return err
		}
		rel, relErr := filepath.Rel(t.dir, name)
		if relErr != nil {
			return relErr
		}
		f := jobTreeFile{Name: path.Join(t.prefix, filepath.ToSlash(rel)), rel: rel}
		if err == nil && !d.Type().IsRegular() {
			return nil
		}
		if err == nil {
			var info fs.FileInfo
			if info, err = d.Info(); err == nil {
				f.Bytes = info.Size()
				_, err = stepFilePath(t.dir, rel)
			}
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			f.LeftOut = err.Error()
		}
		files = append(files, f)
		return nil
	})
	slices.SortFunc(files, func(a, b jobTreeFile) int { return cmp.Or(cmp.Compare(a.Bytes, b.Bytes), cmp.Compare(a.Name, b.Name)) })
	return files, err
}

func (t jobTree) frame(w io.Writer, f *jobTreeFile, held heldJobFiles, left *int64) error {
	over := func() string {
		return fmt.Sprintf("its %d bytes are over the %d left of -max-bytes %d", f.Bytes, *left, t.maxBytes)
	}
	if f.Bytes > *left && !held.sizes[f.Bytes] {
		f.LeftOut = over()
		return nil
	}
	b, err := os.ReadFile(filepath.Join(t.dir, f.rel))
	if err != nil {
		f.LeftOut = err.Error()
		return nil
	}
	f.Bytes, f.SHA256 = int64(len(b)), sha256Hex(b)
	if f.HeldAs = held.names[f.SHA256]; f.HeldAs != "" {
		return nil
	}
	if f.Bytes > *left {
		f.LeftOut = over()
		return nil
	}
	*left -= f.Bytes
	return frameFile(w, t.run, f.Name, b, f.SHA256)
}

type readerUntil struct {
	io.Reader
	deadline time.Time
	late     error
}

func (r readerUntil) Read(b []byte) (int, error) {
	if !time.Now().Before(r.deadline) {
		return 0, r.late
	}
	return r.Reader.Read(b)
}

func (t jobTree) sum(f *jobTreeFile, deadline time.Time, late error) error {
	file, err := os.Open(filepath.Join(t.dir, f.rel))
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	sum := sha256.New()
	n, err := io.Copy(sum, readerUntil{file, deadline, late})
	if err != nil {
		return err
	}
	f.Bytes, f.SHA256 = n, hex.EncodeToString(sum.Sum(nil))
	return nil
}

type heldJobFiles struct {
	names map[string]string
	sizes map[int64]bool
}

func (t jobTree) held() (heldJobFiles, error) {
	held := heldJobFiles{names: map[string]string{}, sizes: map[int64]bool{}}
	var r io.Reader = os.Stdin
	switch t.heldFile {
	case "":
		return held, nil
	case "-":
	default:
		f, err := os.Open(t.heldFile)
		if err != nil {
			return held, err
		}
		defer func() { _ = f.Close() }()
		r = f
	}
	begun, whole := map[string][]string{}, map[string][]string{}
	lines := bufio.NewScanner(r)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		switch {
		case len(fields) < 4 || fields[0] != loadtestFilePrefix:
		case fields[3] == "begin" && len(fields) == 7:
			begun[fields[2]] = fields
			delete(whole, fields[2])
		case fields[3] == "end" && begun[fields[2]] != nil:
			whole[fields[2]] = begun[fields[2]]
		}
	}
	for _, name := range sortedKeys(whole) {
		bytes, err := strconv.ParseInt(whole[name][4], 10, 64)
		if err != nil {
			return held, fmt.Errorf("the header of %s: %w", name, err)
		}
		held.names[whole[name][5]], held.sizes[bytes] = name, true
	}
	return held, lines.Err()
}
