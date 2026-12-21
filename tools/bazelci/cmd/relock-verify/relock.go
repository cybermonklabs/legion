package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const securityArchive = "debian-security"

// relock runs the whole command and gives the date the marked lines hold after it, or nothing
// under `committed`. Every file it may write is restored to its first bytes when it refuses.
func relock(o options, d deps, log io.Writer) (date string, err error) {
	var entries []*entry
	markers := map[string]string{}
	for _, rel := range o.entries {
		e, err := readEntry(d.root, rel)
		if err != nil {
			return "", err
		}
		if other, ok := markers[e.Marker]; ok {
			return "", fmt.Errorf("the entries %s and %s share the marker %s", other, rel, e.Marker)
		}
		markers[e.Marker] = rel
		entries = append(entries, e)
	}
	if o.recordDir == "" {
		for _, e := range entries {
			if e.Rows != nil {
				return "", fmt.Errorf("the entry %s names rows, so it needs --record-dir for its rows record", e.path)
			}
		}
	}

	module, err := readText(d.root, "MODULE.bazel")
	if err != nil {
		return "", err
	}
	var committedDates []string
	var archives []string
	seenArchive := map[string]bool{}
	for _, e := range entries {
		sources, err := markedSources(module, e.Marker)
		if err != nil {
			return "", fmt.Errorf("the entry %s: %w", e.path, err)
		}
		security := false
		for _, s := range sources {
			if s.date != sources[0].date {
				return "", fmt.Errorf("the lines marked # relock:%s hold two dates, %s and %s", e.Marker, sources[0].date, s.date)
			}
			security = security || s.archive == securityArchive
			if !seenArchive[s.archive] {
				seenArchive[s.archive] = true
				archives = append(archives, s.archive)
			}
		}
		if !security {
			return "", fmt.Errorf("the lines marked # relock:%s name no %s snapshot, so the lock of %s would read no security suite", e.Marker, securityArchive, e.path)
		}
		committedDates = append(committedDates, sources[0].date)
	}
	if err := checkMarks(module, markers); err != nil {
		return "", err
	}

	files := []string{"MODULE.bazel"}
	for _, e := range entries {
		files = append(files, e.LockFiles...)
		if e.Rows != nil {
			files = append(files, e.Rows.File)
		}
	}
	saved := map[string][]byte{}
	for _, f := range files {
		if _, ok := saved[f]; ok {
			continue
		}
		data, err := os.ReadFile(filepath.Join(d.root, f))
		if err != nil {
			return "", fmt.Errorf("reading %s: %w", f, err)
		}
		saved[f] = data
	}
	defer func() {
		if err == nil {
			return
		}
		for _, f := range sortedKeys(saved) {
			if werr := os.WriteFile(filepath.Join(d.root, f), saved[f], 0o644); werr != nil {
				err = fmt.Errorf("%w; and restoring %s failed: %v", err, f, werr)
			}
		}
	}()

	debianKeyring, err := loadKeyring(d.root, debianKeys)
	if err != nil {
		return "", err
	}
	debian := keyringRef{keys: debianKeyring, dir: debianKeys}

	if o.snapshot == "committed" {
		for _, e := range entries {
			if err := verifyLock(d, e, module, saved[mainLock], debian); err != nil {
				return "", err
			}
			if e.Rows != nil {
				if _, err := pgdgRows(d, e, string(saved[e.Rows.File]), false); err != nil {
					return "", err
				}
			}
		}
		if err := d.relock(d.root, log); err != nil {
			return "", err
		}
		for _, f := range sortedKeys(saved) {
			now, err := os.ReadFile(filepath.Join(d.root, f))
			if err != nil {
				return "", err
			}
			if !bytes.Equal(now, saved[f]) {
				return "", fmt.Errorf("the relock at the committed snapshot did not give %s back byte for byte", f)
			}
		}
		return "", writeRecords(o.recordDir, entries, nil)
	}

	date = o.snapshot
	if date == "next" {
		if date, err = nextDate(d.fetch, archives, committedDates); err != nil {
			return "", err
		}
	}
	for _, e := range entries {
		if module, err = writeDate(module, e.Marker, date); err != nil {
			return "", err
		}
	}
	rowsTexts := map[string]string{}
	moves := map[string][]rowMove{}
	for _, e := range entries {
		if e.Rows == nil {
			continue
		}
		text, ok := rowsTexts[e.Rows.File]
		if !ok {
			text = string(saved[e.Rows.File])
		}
		if e.Rows.File == "MODULE.bazel" {
			text = module
		}
		m, err := pgdgRows(d, e, text, o.snapshot == "next")
		if err != nil {
			return "", err
		}
		if text, err = writeRows(text, e.Rows.File, m); err != nil {
			return "", err
		}
		if e.Rows.File == "MODULE.bazel" {
			module = text
		}
		rowsTexts[e.Rows.File] = text
		moves[e.name] = m
	}
	if err := os.WriteFile(filepath.Join(d.root, "MODULE.bazel"), []byte(module), 0o644); err != nil {
		return "", err
	}
	for _, f := range sortedKeys(rowsTexts) {
		if f == "MODULE.bazel" {
			continue
		}
		if err := os.WriteFile(filepath.Join(d.root, f), []byte(rowsTexts[f]), 0o644); err != nil {
			return "", err
		}
	}
	if err := d.relock(d.root, log); err != nil {
		return "", err
	}
	lock, err := os.ReadFile(filepath.Join(d.root, mainLock))
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if err := verifyLock(d, e, module, lock, debian); err != nil {
			return "", err
		}
	}
	if err := writeRecords(o.recordDir, entries, moves); err != nil {
		return "", err
	}
	return date, nil
}

func readText(root, rel string) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", rel, err)
	}
	return string(data), nil
}

// writeRecords writes <dir>/<entry>.rows.json for each entry that names rows: its moves, sorted by
// row name, an empty list when none moved.
func writeRecords(dir string, entries []*entry, moves map[string][]rowMove) error {
	for _, e := range entries {
		if e.Rows == nil {
			continue
		}
		data, err := recordBytes(moves[e.name])
		if err != nil {
			return err
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, e.name+".rows.json"), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func recordBytes(moves []rowMove) ([]byte, error) {
	sorted := append([]rowMove{}, moves...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	data, err := json.MarshalIndent(sorted, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// verifyLock checks an entry's part of the lock: every index MODULE.bazel.lock keeps of the
// sources the entry's marked lines name, against the SHA256 lines of its suite's InRelease,
// verified with the Debian keys, and every package the lock fetches from those sources against
// the verified Packages indexes.
func verifyLock(d deps, e *entry, module string, lock []byte, debian keyringRef) error {
	sources, err := markedSources(module, e.Marker)
	if err != nil {
		return err
	}
	marked := map[string]bool{}
	for _, s := range sources {
		marked[s.uri()] = true
	}
	facts, debs, err := readLock(lock)
	if err != nil {
		return err
	}
	type suiteKey struct{ uri, dist string }
	releases := map[suiteKey]*release{}
	files := map[string]map[string]string{}
	security := false
	matched := 0
	for _, f := range facts {
		ours := false
		for _, u := range f.urls {
			ours = ours || marked[u]
		}
		if !ours {
			continue
		}
		for _, u := range f.urls {
			if !marked[u] {
				return fmt.Errorf("%s's index %s reads %s, which no line marked # relock:%s names", mainLock, f.key, u, e.Marker)
			}
		}
		matched++
		uri := f.urls[0]
		key := suiteKey{uri, f.dist}
		rel, ok := releases[key]
		if !ok {
			where := uri + " " + f.dist
			data, err := d.fetch(uri + "/dists/" + f.dist + "/InRelease")
			if err != nil {
				return fmt.Errorf("fetching the InRelease of %s: %w", where, err)
			}
			if rel, err = verifyRelease(data, debian.keys, debian.dir, where, f.dist); err != nil {
				return err
			}
			releases[key] = rel
		}
		signed, ok := rel.sha256[f.path()]
		if !ok {
			return fmt.Errorf("%s keeps the index %s, which the verified InRelease of %s does not list", mainLock, f.key, rel.where)
		}
		if signed != f.sha256 {
			return fmt.Errorf("%s keeps the digest %s of %s of %s, and its verified InRelease gives %s", mainLock, f.sha256, f.path(), rel.where, signed)
		}
		if f.kind != "Packages" {
			continue
		}
		if strings.HasSuffix(f.dist, "-security") && strings.Contains(uri, "/archive/"+securityArchive+"/") {
			security = true
		}
		stanzas, err := fetchIndex(d.fetch, uri, f.dist, f.component, f.arch, f.ext, rel)
		if err != nil {
			return err
		}
		for _, u := range f.urls {
			if files[u] == nil {
				files[u] = map[string]string{}
			}
			if err := byFilename(stanzas, "the indexes of "+u, files[u]); err != nil {
				return err
			}
		}
	}
	if matched == 0 {
		return fmt.Errorf("%s keeps no index of the sources marked # relock:%s", mainLock, e.Marker)
	}
	if !security {
		return fmt.Errorf("%s keeps no Packages index of a -security suite of the sources marked # relock:%s, so the lock of %s reads no security suite", mainLock, e.Marker, e.path)
	}
	bound := 0
	for _, deb := range debs {
		ours := false
		for _, u := range deb.urls {
			for uri := range marked {
				ours = ours || strings.HasPrefix(u, uri+"/")
			}
		}
		if !ours {
			continue
		}
		bound++
		for _, u := range deb.urls {
			found := false
			for uri := range marked {
				file, ok := strings.CutPrefix(u, uri+"/")
				if !ok {
					continue
				}
				found = true
				signed, ok := files[uri][file]
				if !ok {
					return fmt.Errorf("%s's package %s is %s, which no verified index of %s lists", mainLock, deb.repo, file, uri)
				}
				if signed != deb.sha256 {
					return fmt.Errorf("%s's package %s has the sha256 %s, and the verified index of %s gives %s %s", mainLock, deb.repo, deb.sha256, uri, file, signed)
				}
			}
			if !found {
				return fmt.Errorf("%s's package %s is fetched from %s, which no line marked # relock:%s names", mainLock, deb.repo, u, e.Marker)
			}
		}
	}
	if bound == 0 {
		return fmt.Errorf("%s locks no package of the sources marked # relock:%s", mainLock, e.Marker)
	}
	return nil
}
