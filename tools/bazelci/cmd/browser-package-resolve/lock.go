package main

import (
	"bufio"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type archiveURI struct {
	URL      string
	File     string
	Size     int64
	HashType string
	Hash     string
}

type installedPackage struct {
	Name         string `json:"name"`
	Version      string `json:"version"`
	Architecture string `json:"architecture"`
}

type lockedPackage struct {
	Name            string   `json:"name"`
	Version         string   `json:"version"`
	Architecture    string   `json:"architecture"`
	URLs            []string `json:"urls"`
	SHA256          string   `json:"sha256"`
	Size            int64    `json:"size"`
	File            string   `json:"file"`
	IndexFilename   string   `json:"index_filename"`
	IndexURIs       []string `json:"index_uris"`
	Action          string   `json:"action"`
	PreviousVersion string   `json:"previous_version,omitempty"`
}

type requestedPackage struct {
	Name             string `json:"name"`
	Version          string `json:"version"`
	Architecture     string `json:"architecture"`
	AlreadyInstalled bool   `json:"already_installed"`
}

func identify(root, path string) (fileIdentity, error) {
	f, err := os.Open(filepath.Join(root, path))
	if err != nil {
		return fileIdentity{}, err
	}
	defer f.Close()
	h := sha256.New()
	size, err := io.Copy(h, f)
	return fileIdentity{Path: filepath.ToSlash(path), SHA256: hex.EncodeToString(h.Sum(nil)), Size: size}, err
}

// deb822 keeps package records separate, including duplicate versions from different indexes.
func deb822(text string) ([]map[string]string, error) {
	var records []map[string]string
	row := map[string]string{}
	last := ""
	scanner := bufio.NewScanner(strings.NewReader(text))
	scanner.Buffer(make([]byte, 4096), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			if len(row) != 0 {
				records = append(records, row)
				row = map[string]string{}
				last = ""
			}
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if last == "" {
				return nil, fmt.Errorf("deb822 continuation without a field")
			}
			row[last] += "\n" + line
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok || key == "" {
			return nil, fmt.Errorf("malformed deb822 line %q", line)
		}
		if _, exists := row[key]; exists {
			return nil, fmt.Errorf("duplicate deb822 field %s", key)
		}
		row[key] = strings.TrimSpace(value)
		last = key
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(row) != 0 {
		records = append(records, row)
	}
	return records, nil
}

var uriLine = regexp.MustCompile(`^'([^']+)' ([^ ]+) ([0-9]+) (SHA256|SHA512):([0-9a-f]+)$`)

func parseURIs(text string) ([]archiveURI, error) {
	var entries []archiveURI
	seen := map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "'") {
			continue
		} // apt's human-readable summary is not an entry.
		m := uriLine.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("malformed archive URI entry %q (SHA256 or SHA512 required)", line)
		}
		u, err := url.Parse(m[1])
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("invalid archive URL %q", m[1])
		}
		if filepath.Base(m[2]) != m[2] || strings.ContainsAny(m[2], `\\`) || !strings.HasSuffix(m[2], ".deb") || seen[m[2]] {
			return nil, fmt.Errorf("invalid or duplicate archive filename %q", m[2])
		}
		size, err := strconv.ParseInt(m[3], 10, 64)
		length := 64
		if m[4] == "SHA512" {
			length = 128
		}
		if err != nil || size <= 0 || len(m[5]) != length {
			return nil, fmt.Errorf("invalid size or digest for %s", m[2])
		}
		seen[m[2]] = true
		entries = append(entries, archiveURI{URL: m[1], File: m[2], Size: size, HashType: m[4], Hash: m[5]})
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("transaction names no archive URI entries")
	}
	return entries, nil
}

func basePackages(text string) (map[string]installedPackage, error) {
	base := map[string]installedPackage{}
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 4 {
			return nil, fmt.Errorf("malformed dpkg-query row %q", line)
		}
		if fields[3] != "installed" {
			continue
		}
		if !packageName.MatchString(fields[0]) || fields[1] == "" || (fields[2] != "amd64" && fields[2] != "all") {
			return nil, fmt.Errorf("invalid base package row %q", line)
		}
		if _, exists := base[fields[0]]; exists {
			return nil, fmt.Errorf("duplicate base package %s", fields[0])
		}
		base[fields[0]] = installedPackage{Name: fields[0], Version: fields[1], Architecture: fields[2]}
	}
	if len(base) == 0 {
		return nil, fmt.Errorf("base has no installed packages")
	}
	return base, nil
}

var installLine = regexp.MustCompile(`^Inst ([^ ]+)(?: \[[^]]+\])? \(([^ ]+) `)

func transaction(text string, base map[string]installedPackage) (map[string]string, []installedPackage, error) {
	selected := map[string]string{}
	var removed []installedPackage
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "Remv ") {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				return nil, nil, fmt.Errorf("malformed simulated removal %q", line)
			}
			name := strings.TrimSuffix(fields[1], ":amd64")
			previous, ok := base[name]
			if !ok {
				return nil, nil, fmt.Errorf("removal %s is not installed in the base", name)
			}
			removed = append(removed, previous)
		}
		if !strings.HasPrefix(line, "Inst ") {
			continue
		}
		m := installLine.FindStringSubmatch(line)
		if m == nil {
			return nil, nil, fmt.Errorf("malformed simulated install %q", line)
		}
		name := strings.TrimSuffix(m[1], ":amd64")
		if !packageName.MatchString(name) || selected[name] != "" {
			return nil, nil, fmt.Errorf("invalid or duplicate simulated package %s", name)
		}
		selected[name] = m[2]
	}
	if len(selected) == 0 {
		return nil, nil, fmt.Errorf("simulation selected no packages")
	}
	return selected, removed, nil
}

// lockPackages consumes apt's URI list, its exact simulated transaction, the base's package state,
// dpkg-deb's control identities, and records read by apt-cache from the verified indexes. Every
// selected package must have one original archive; neither the twelve requests alone nor a host
// PostgreSQL lock can stand in for this transaction.
func lockPackages(dir, simulation, controlText, recordText string, uris []archiveURI, base map[string]installedPackage, targets []map[string]string) ([]lockedPackage, []installedPackage, error) {
	selected, removed, err := transaction(simulation, base)
	if err != nil {
		return nil, nil, err
	}
	control := map[string]installedPackage{}
	for _, line := range strings.Split(strings.TrimSpace(controlText), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 4 || !packageName.MatchString(fields[1]) || fields[2] == "" || (fields[3] != "amd64" && fields[3] != "all") {
			return nil, nil, fmt.Errorf("malformed archive control entry %q", line)
		}
		if _, exists := control[fields[0]]; exists {
			return nil, nil, fmt.Errorf("duplicate archive control entry %s", fields[0])
		}
		control[fields[0]] = installedPackage{Name: fields[1], Version: fields[2], Architecture: fields[3]}
	}
	records, err := deb822(recordText)
	if err != nil {
		return nil, nil, err
	}
	if len(uris) != len(selected) || len(uris) != len(control) {
		return nil, nil, fmt.Errorf("missing archive entries: URI=%d simulated=%d control=%d", len(uris), len(selected), len(control))
	}
	expected := map[string]bool{}
	var packages []lockedPackage
	for _, entry := range uris {
		identity, ok := control[entry.File]
		if !ok || selected[identity.Name] != identity.Version {
			return nil, nil, fmt.Errorf("missing or inconsistent transaction/control entry for %s", entry.File)
		}
		if expected[identity.Name] {
			return nil, nil, fmt.Errorf("multiple archives for %s", identity.Name)
		}
		expected[identity.Name] = true
		path := filepath.Join(dir, entry.File)
		info, err := os.Lstat(path)
		if err != nil {
			return nil, nil, fmt.Errorf("missing archive %s: %w", entry.File, err)
		}
		if !info.Mode().IsRegular() {
			return nil, nil, fmt.Errorf("archive %s is not a regular file", entry.File)
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, nil, err
		}
		h256 := sha256.New()
		uriHash := h256
		writer := io.Writer(h256)
		if entry.HashType == "SHA512" {
			uriHash = sha512.New()
			writer = io.MultiWriter(h256, uriHash)
		}
		size, copyErr := io.Copy(writer, f)
		closeErr := f.Close()
		if copyErr != nil {
			return nil, nil, copyErr
		}
		if closeErr != nil {
			return nil, nil, closeErr
		}
		digest := hex.EncodeToString(h256.Sum(nil))
		uriDigest := digest
		if entry.HashType == "SHA512" {
			uriDigest = hex.EncodeToString(uriHash.Sum(nil))
		}
		if size != entry.Size || uriDigest != entry.Hash {
			return nil, nil, fmt.Errorf("size or digest mismatch for archive %s", entry.File)
		}
		var filename string
		for _, row := range records {
			if row["Package"] != identity.Name || row["Version"] != identity.Version || row["Architecture"] != identity.Architecture {
				continue
			}
			if row["SHA256"] != digest || row["Size"] != strconv.FormatInt(size, 10) || row["Filename"] == "" {
				continue
			}
			u, _ := url.Parse(entry.URL)
			if strings.HasSuffix(u.Path, "/"+row["Filename"]) {
				filename = row["Filename"]
				break
			}
		}
		if filename == "" {
			return nil, nil, fmt.Errorf("no signed-index SHA256/size/filename record matches %s", entry.File)
		}
		var indexes []string
		archiveURL, _ := url.Parse(entry.URL)
		for _, row := range targets {
			root, _, ok := strings.Cut(row["URI"], "/dists/")
			indexURL, err := url.Parse(root + "/" + filename)
			if ok && err == nil && row["Trusted"] == "yes" && row["Identifier"] == "Packages" &&
				indexURL.Scheme == archiveURL.Scheme && indexURL.Host == archiveURL.Host &&
				indexURL.Path == archiveURL.Path && row["Architecture"] == "amd64" {
				indexes = append(indexes, row["URI"])
			}
		}
		if len(indexes) == 0 {
			return nil, nil, fmt.Errorf("no trusted amd64 Packages index supplies %s", entry.URL)
		}
		sort.Strings(indexes)
		p := lockedPackage{Name: identity.Name, Version: identity.Version, Architecture: identity.Architecture, URLs: []string{entry.URL}, SHA256: digest, Size: size, File: "archives/" + entry.File, IndexFilename: filename, IndexURIs: indexes, Action: "install"}
		if old, ok := base[p.Name]; ok {
			p.Action, p.PreviousVersion = "upgrade", old.Version
			if p.Version == old.Version {
				p.Action = "reinstall"
			}
		}
		packages = append(packages, p)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	files := map[string]bool{}
	for _, entry := range uris {
		files[entry.File] = true
	}
	for _, entry := range entries {
		if entry.Name() == "partial" && entry.IsDir() {
			partial, err := os.ReadDir(filepath.Join(dir, "partial"))
			if err != nil {
				return nil, nil, err
			}
			if len(partial) != 0 {
				return nil, nil, fmt.Errorf("incomplete archive downloads remain in partial")
			}
			continue
		}
		if entry.Name() == "lock" && entry.Type().IsRegular() {
			continue
		}
		if !files[entry.Name()] {
			return nil, nil, fmt.Errorf("unlisted archive entry %s", entry.Name())
		}
	}
	sort.Slice(packages, func(i, j int) bool { return packages[i].Name < packages[j].Name })
	return packages, removed, nil
}

func resolvedRequests(request []string, base map[string]installedPackage, packages []lockedPackage, removed []installedPackage) ([]requestedPackage, error) {
	state := make(map[string]requestedPackage, len(base)+len(packages))
	for name, p := range base {
		state[name] = requestedPackage{Name: name, Version: p.Version, Architecture: p.Architecture, AlreadyInstalled: true}
	}
	for _, p := range removed {
		delete(state, p.Name)
	}
	for _, p := range packages {
		state[p.Name] = requestedPackage{Name: p.Name, Version: p.Version, Architecture: p.Architecture}
	}
	var result []requestedPackage
	for _, name := range request {
		p, ok := state[name]
		if !ok {
			return nil, fmt.Errorf("direct request %s is absent from both base and transaction", name)
		}
		result = append(result, p)
	}
	return result, nil
}

// prepareArchiveOutput runs only after apt has exited and lockPackages has validated every
// archive. Remove never recurses: a nonempty partial directory must fail, not lose a download.
func prepareArchiveOutput(dir string, packages []lockedPackage) error {
	for _, entry := range []struct {
		name      string
		directory bool
	}{{"partial", true}, {"lock", false}} {
		path := filepath.Join(dir, entry.name)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect apt %s: %w", entry.name, err)
		}
		if (entry.directory && !info.IsDir()) || (!entry.directory && !info.Mode().IsRegular()) {
			return fmt.Errorf("apt bookkeeping %s has an unexpected file type", entry.name)
		}
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("remove apt %s: %w", entry.name, err)
		}
	}
	if err := os.Chmod(dir, 0755); err != nil {
		return fmt.Errorf("make archive directory runner-readable: %w", err)
	}
	for _, p := range packages {
		if err := os.Chmod(filepath.Join(dir, filepath.Base(p.File)), 0644); err != nil {
			return fmt.Errorf("make verified archive %s runner-readable: %w", p.File, err)
		}
	}
	return nil
}
