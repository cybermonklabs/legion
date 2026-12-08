package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

const resolutionLimit = 15 * time.Minute

var errResolutionLimit = fmt.Errorf("resolution exceeded its %s internal limit: %w", resolutionLimit, context.DeadlineExceeded)

type indexIdentity struct {
	URI          string       `json:"uri"`
	MetaKey      string       `json:"meta_key"`
	Identifier   string       `json:"identifier"`
	Architecture string       `json:"architecture,omitempty"`
	LocalFile    fileIdentity `json:"local_file"`
}

type packageLock struct {
	SchemaVersion      int                                   `json:"schema_version"`
	Comment            string                                `json:"comment"`
	Inputs             inputs                                `json:"inputs"`
	Revision           string                                `json:"revision"`
	RunURL             string                                `json:"run_url"`
	StartedAt          time.Time                             `json:"started_at"`
	CompletedAt        time.Time                             `json:"completed_at"`
	PreparationSeconds float64                               `json:"preparation_seconds"`
	BaseDpkgQuery      fileIdentity                          `json:"base_dpkg_query"`
	BaseDpkgStatus     fileIdentity                          `json:"base_dpkg_status"`
	Resolver           fileIdentity                          `json:"resolver"`
	Indexes            []indexIdentity                       `json:"indexes"`
	Metadata           []fileIdentity                        `json:"metadata"`
	ResolvedRequest    []requestedPackage                    `json:"resolved_request"`
	Removals           []installedPackage                    `json:"removals"`
	Packages           map[string]map[string][]lockedPackage `json:"packages"`
}

type recorder struct {
	out    string
	stdout io.Writer
}

func writeJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0644)
}

func (r recorder) command(ctx context.Context, path, name string, args ...string) (string, error) {
	file, err := os.Create(filepath.Join(r.out, path))
	if err != nil {
		return "", err
	}
	defer file.Close()
	stderr, err := os.Create(filepath.Join(r.out, path+".stderr.log"))
	if err != nil {
		return "", err
	}
	defer stderr.Close()
	fmt.Fprintf(r.stdout, "+ %s %s\n", name, strings.Join(args, " "))
	var output bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = io.MultiWriter(file, &output)
	cmd.Stderr = io.MultiWriter(stderr, r.stdout)
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("%s failed (see %s and its stderr log): %w: %w", name, path, context.Cause(ctx), err)
		}
		return "", fmt.Errorf("%s failed (see %s and its stderr log): %w", name, path, err)
	}
	return output.String(), nil
}

func copyFile(source, destination string) error {
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0755); err != nil {
		return err
	}
	return os.WriteFile(destination, data, 0644)
}

func copyOptionalTree(source, destination string) error {
	info, err := os.Stat(source)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return copyFile(source, destination)
	}
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		return copyFile(path, filepath.Join(destination, relative))
	})
}

func fetchKey(ctx context.Context, key keyInput, path string) error {
	client := &http.Client{Timeout: time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 || req.URL.Scheme != "https" {
			return fmt.Errorf("signing key redirect must stay on HTTPS, at most ten redirects")
		}
		return nil
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, key.URLs[0], nil)
	if err != nil {
		return err
	}
	response, err := client.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("signing key HTTP status %s", response.Status)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 65537))
	if err != nil {
		return err
	}
	digest := sha256.Sum256(data)
	if len(data) > 65536 || hex.EncodeToString(digest[:]) != key.SHA256 {
		return fmt.Errorf("PGDG signing key digest mismatch")
	}
	return os.WriteFile(path, data, 0644)
}

// captureIndexes hashes the actual index files apt accepted, records their remote identities,
// and keeps the small signed Release documents. Large Packages files stay out of the metadata
// artifact: their digests and the exact selected apt-cache records suffice to review the pins.
func captureIndexes(out string, rows []map[string]string) ([]indexIdentity, error) {
	identities := map[string]fileIdentity{}
	var indexes []indexIdentity
	for _, row := range rows {
		if row["Trusted"] != "yes" {
			return nil, fmt.Errorf("index %s is not authenticated", row["URI"])
		}
		filename := row["Filename"]
		if !strings.HasPrefix(filename, "/var/lib/apt/lists/") || row["URI"] == "" {
			return nil, fmt.Errorf("index lacks a local filename or URI")
		}
		id, ok := identities[filename]
		if !ok {
			var err error
			id, err = identify("/", strings.TrimPrefix(filename, "/"))
			if err != nil {
				return nil, err
			}
			identities[filename] = id
		}
		indexes = append(indexes, indexIdentity{URI: row["URI"], MetaKey: row["MetaKey"], Identifier: row["Identifier"], Architecture: row["Architecture"], LocalFile: id})
	}
	if len(indexes) == 0 {
		return nil, fmt.Errorf("apt reports no authenticated index files")
	}
	entries, err := os.ReadDir("/var/lib/apt/lists")
	if err != nil {
		return nil, err
	}
	signed := 0
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, "InRelease") || strings.HasSuffix(name, "Release") || strings.HasSuffix(name, "Release.gpg") {
			if err := copyFile(filepath.Join("/var/lib/apt/lists", name), filepath.Join(out, "metadata/releases", name)); err != nil {
				return nil, err
			}
			if strings.HasSuffix(name, "InRelease") || strings.HasSuffix(name, "Release.gpg") {
				signed++
			}
		}
	}
	if signed == 0 {
		return nil, fmt.Errorf("apt retained no signed Release documents")
	}
	sort.Slice(indexes, func(i, j int) bool { return indexes[i].URI < indexes[j].URI })
	return indexes, nil
}

func metadataFiles(out string, identities map[string]fileIdentity) ([]fileIdentity, error) {
	var files []fileIdentity
	err := filepath.WalkDir(filepath.Join(out, "metadata"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Name() == "packages.lock.json" || entry.Name() == "result.json" {
			return nil
		}
		relative, err := filepath.Rel(out, path)
		if err != nil {
			return err
		}
		id, ok := identities[relative]
		if !ok {
			id, err = identify(out, relative)
			if err != nil {
				return err
			}
			identities[relative] = id
		}
		files = append(files, id)
		return nil
	})
	return files, err
}

func resolve(ctx context.Context, root, out, revision, runURL string, in inputs, stdout io.Writer) (resultErr error) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" || os.Geteuid() != 0 {
		return fmt.Errorf("resolve must run as root inside the pinned linux/amd64 container")
	}
	ctx, cancel := context.WithTimeoutCause(ctx, resolutionLimit, errResolutionLimit)
	defer cancel()
	started := time.Now().UTC()
	for _, dir := range []string{"metadata", "metadata/base", "metadata/keys", "metadata/releases", "metadata/source"} {
		if err := os.MkdirAll(filepath.Join(out, dir), 0755); err != nil {
			return err
		}
	}
	// A failed run must not leave a previous run's valid-looking lock or archives.
	if _, err := os.Stat(filepath.Join(out, "metadata/packages.lock.json")); !os.IsNotExist(err) {
		return fmt.Errorf("output must not contain an earlier lock")
	}
	if err := os.Mkdir(filepath.Join(out, "archives"), 0755); err != nil {
		return fmt.Errorf("archive directory must be new: %w", err)
	}
	if err := os.Mkdir(filepath.Join(out, "archives/partial"), 0755); err != nil {
		return err
	}
	defer func() {
		if cause := context.Cause(ctx); resultErr != nil && cause != nil && !errors.Is(resultErr, cause) {
			resultErr = fmt.Errorf("%w: %w", cause, resultErr)
		}
		status := "success"
		message := ""
		if resultErr != nil {
			status, message = "failure", resultErr.Error()
		}
		err := writeJSON(filepath.Join(out, "metadata/result.json"), map[string]any{"status": status, "error": message, "started_at": started, "completed_at": time.Now().UTC(), "preparation_seconds": time.Since(started).Seconds(), "revision": revision, "run_url": runURL})
		if resultErr == nil {
			resultErr = err
		}
	}()
	r := recorder{out: out, stdout: stdout}
	if err := writeJSON(filepath.Join(out, "metadata/inputs.json"), in); err != nil {
		return err
	}
	for _, source := range in.Sources {
		if err := copyFile(filepath.Join(root, source.Path), filepath.Join(out, "metadata/source", source.Path)); err != nil {
			return err
		}
	}
	arch, err := r.command(ctx, "metadata/base/architecture.txt", "dpkg", "--print-architecture")
	if err != nil {
		return err
	}
	foreign, err := r.command(ctx, "metadata/base/foreign-architectures.txt", "dpkg", "--print-foreign-architectures")
	if err != nil {
		return err
	}
	if strings.TrimSpace(arch) != "amd64" || strings.TrimSpace(foreign) != "" {
		return fmt.Errorf("base must be native amd64 with no foreign architectures")
	}
	baseText, err := r.command(ctx, "metadata/base/dpkg-query.tsv", "dpkg-query", "-W", "-f=${Package}\t${Version}\t${Architecture}\t${db:Status-Status}\n")
	if err != nil {
		return err
	}
	base, err := basePackages(baseText)
	if err != nil {
		return err
	}
	if err := copyFile("/var/lib/dpkg/status", filepath.Join(out, "metadata/base/dpkg-status")); err != nil {
		return err
	}
	before, err := identify("/", "var/lib/dpkg/status")
	if err != nil {
		return err
	}
	// Copy only public apt configuration and trust roots, never auth.conf or auth.conf.d.
	for _, name := range []string{"sources.list", "sources.list.d", "preferences", "preferences.d", "apt.conf", "apt.conf.d", "trusted.gpg", "trusted.gpg.d"} {
		if err := copyOptionalTree(filepath.Join("/etc/apt", name), filepath.Join(out, "metadata/base/etc-apt", name)); err != nil {
			return err
		}
	}
	if err := copyFile("/usr/share/keyrings/ubuntu-archive-keyring.gpg", filepath.Join(out, "metadata/base/ubuntu-archive-keyring.gpg")); err != nil {
		return err
	}
	if _, err := r.command(ctx, "metadata/base/apt-config.txt", "apt-config", "dump"); err != nil {
		return err
	}
	keyPath := filepath.Join(out, in.Key.File)
	if err := fetchKey(ctx, in.Key, keyPath); err != nil {
		return err
	}
	keyID, err := identify(out, in.Key.File)
	if err != nil {
		return fmt.Errorf("verify saved signing key: %w", err)
	}
	if keyID.SHA256 != in.Key.SHA256 {
		return fmt.Errorf("saved signing key SHA256 %s does not match pin %s", keyID.SHA256, in.Key.SHA256)
	}
	if err := copyFile(keyPath, "/usr/share/postgresql-common/pgdg/apt.postgresql.org.asc"); err != nil {
		return err
	}
	if err := os.WriteFile("/etc/apt/sources.list.d/pgdg.list", []byte("deb [signed-by=/usr/share/postgresql-common/pgdg/apt.postgresql.org.asc] https://apt.postgresql.org/pub/repos/apt noble-pgdg main\n"), 0644); err != nil {
		return err
	}
	if err := copyOptionalTree("/etc/apt/sources.list.d", filepath.Join(out, "metadata/effective-sources.list.d")); err != nil {
		return err
	}
	// No stale lists may turn an unavailable source into a successful partial update.
	lists, err := os.ReadDir("/var/lib/apt/lists")
	if err != nil {
		return err
	}
	for _, entry := range lists {
		if err := os.RemoveAll(filepath.Join("/var/lib/apt/lists", entry.Name())); err != nil {
			return err
		}
	}
	aptOptions := []string{"-o", "APT::Architecture=amd64", "-o", "Acquire::Retries=0", "-o", "Acquire::ForceHash=SHA256", "-o", "APT::Get::AllowUnauthenticated=false", "-o", "Acquire::AllowInsecureRepositories=false", "-o", "Acquire::AllowDowngradeToInsecureRepositories=false", "-o", "Dir::Cache::archives=" + filepath.Join(out, "archives")}
	if _, err := r.command(ctx, "metadata/apt-update.log", "apt-get", append(append([]string{}, aptOptions...), "-o", "APT::Update::Error-Mode=any", "-o", "Debug::Acquire::gpgv=true", "update")...); err != nil {
		return err
	}
	targetText, err := r.command(ctx, "metadata/index-targets.deb822", "apt-get", "indextargets")
	if err != nil {
		return err
	}
	targets, err := deb822(targetText)
	if err != nil {
		return err
	}
	indexes, err := captureIndexes(out, targets)
	if err != nil {
		return err
	}
	if _, err := r.command(ctx, "metadata/apt-policy.txt", "apt-cache", "policy"); err != nil {
		return err
	}
	install := append(append([]string{}, aptOptions...), "--yes", "--no-install-recommends")
	simArgs := append(append([]string{}, install...), "--simulate", "install")
	simulation, err := r.command(ctx, "metadata/transaction.txt", "apt-get", append(simArgs, in.Request...)...)
	if err != nil {
		return err
	}
	uriArgs := append(append([]string{}, install...), "--download-only", "--print-uris", "install")
	uriText, err := r.command(ctx, "metadata/archive-uris.txt", "apt-get", append(uriArgs, in.Request...)...)
	if err != nil {
		return err
	}
	uris, err := parseURIs(uriText)
	if err != nil {
		return err
	}
	downloadArgs := append(append([]string{}, install...), "--download-only", "install")
	if _, err := r.command(ctx, "metadata/apt-download.log", "apt-get", append(downloadArgs, in.Request...)...); err != nil {
		return err
	}
	var controls strings.Builder
	var selectors []string
	for i, entry := range uris {
		control, err := r.command(ctx, fmt.Sprintf("metadata/archive-control-%03d.tsv", i), "dpkg-deb", "--show", "--showformat=${Package}\t${Version}\t${Architecture}\n", filepath.Join(out, "archives", entry.File))
		if err != nil {
			return err
		}
		fields := strings.Split(strings.TrimSpace(control), "\t")
		if len(fields) != 3 || !packageName.MatchString(fields[0]) || fields[1] == "" {
			return fmt.Errorf("malformed dpkg-deb control for %s", entry.File)
		}
		fmt.Fprintf(&controls, "%s\t%s", entry.File, control)
		selectors = append(selectors, fields[0]+"="+fields[1])
	}
	records, err := r.command(ctx, "metadata/package-records.deb822", "apt-cache", append([]string{"show"}, selectors...)...)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "metadata/archive-controls.tsv"), []byte(controls.String()), 0644); err != nil {
		return err
	}
	packages, removed, err := lockPackages(filepath.Join(out, "archives"), simulation, controls.String(), records, uris, base, targets)
	if err != nil {
		return err
	}
	requests, err := resolvedRequests(in.Request, base, packages, removed)
	if err != nil {
		return err
	}
	after, err := identify("/", "var/lib/dpkg/status")
	if err != nil {
		return err
	}
	if before.SHA256 != after.SHA256 {
		return fmt.Errorf("download-only resolution changed the base dpkg state")
	}
	if err := prepareArchiveOutput(filepath.Join(out, "archives"), packages); err != nil {
		return err
	}
	lock := packageLock{SchemaVersion: 1, Comment: "Complete original apt transaction against the independent Playwright base; original archives, not an extracted root or final browser image. apt authenticated indexes and downloads normally. Preparation is not candidate timing proof.", Inputs: in, Revision: revision, RunURL: runURL, StartedAt: started, Indexes: indexes, ResolvedRequest: requests, Removals: removed, Packages: map[string]map[string][]lockedPackage{"browser": {"amd64": packages}}}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	lock.Resolver, err = identify(filepath.Dir(executable), filepath.Base(executable))
	if err != nil {
		return err
	}
	identities := map[string]fileIdentity{in.Key.File: keyID}
	lock.Metadata, err = metadataFiles(out, identities)
	if err != nil {
		return err
	}
	lock.BaseDpkgQuery = identities["metadata/base/dpkg-query.tsv"]
	lock.BaseDpkgStatus = identities["metadata/base/dpkg-status"]
	if lock.BaseDpkgQuery.Path == "" || lock.BaseDpkgStatus.Path == "" {
		return fmt.Errorf("base dpkg metadata is missing from the output")
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	lock.CompletedAt = time.Now().UTC()
	lock.PreparationSeconds = time.Since(started).Seconds()
	if err := writeJSON(filepath.Join(out, "metadata/packages.lock.json"), lock); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Resolved %d archives (%d removals) for %s; lock: metadata/packages.lock.json; preparation %.3fs\n", len(packages), len(removed), in.Base, lock.PreparationSeconds)
	return nil
}
