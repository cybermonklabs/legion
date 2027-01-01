package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	seedWaitingFile = "waiting"
	seedReadyFile   = "ready"
)

type seedManifest struct {
	Schema *int `json:"schema"`
	Seed   *struct {
		DumpSHA256           string     `json:"dump_sha256"`
		CreatorEventPrepared *bool      `json:"creator_event_prepared"`
		UnindexedDocuments   *int64     `json:"unindexed_documents"`
		Parts                []seedPart `json:"parts"`
	} `json:"seed"`
	Window struct {
		To time.Time `json:"to"`
	} `json:"window"`
}

type seedPart struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

var seedPartFilePattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func readSeedManifest(path string) (*seedManifest, []byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var m seedManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, nil, fmt.Errorf("%s is not a replay manifest: %w", path, err)
	}
	switch {
	case m.Schema == nil || *m.Schema != 1:
		return nil, nil, fmt.Errorf("%s is not a schema 1 replay manifest", path)
	case m.Seed == nil:
		return nil, nil, fmt.Errorf("the manifest %s names no seed", path)
	case !restoreSHA256Pattern.MatchString(m.Seed.DumpSHA256):
		return nil, nil, fmt.Errorf("the manifest %s's seed.dump_sha256 %q is not a SHA-256", path, m.Seed.DumpSHA256)
	case len(m.Seed.Parts) == 0:
		return nil, nil, fmt.Errorf("the manifest %s's seed lists no part", path)
	case m.Window.To.IsZero():
		return nil, nil, fmt.Errorf("the manifest %s names no window.to, the end of its replay window", path)
	}
	for i, p := range m.Seed.Parts {
		if !seedPartFilePattern.MatchString(p.File) || !restoreSHA256Pattern.MatchString(p.SHA256) || p.Bytes <= 0 {
			return nil, nil, fmt.Errorf("the manifest %s's seed part %d (%q) lacks a plain file name, a SHA-256 or a size", path, i, p.File)
		}
	}
	return &m, raw, nil
}

func seedSource(m *seedManifest, raw []byte, name, issue string, start, restored time.Time) copySource {
	sum := sha256.Sum256(raw)
	return copySource{Kind: copySourceSeed, SnapshotTime: m.Window.To.UTC(), BuildStartedAt: start.UTC(), ManifestSHA256: hex.EncodeToString(sum[:]),
		SeedDumpSHA256: m.Seed.DumpSHA256, SeedManifest: name, SeedIssue: issue, UnindexedDocuments: m.Seed.UnindexedDocuments, RestoredAt: &restored}
}

type restoreSeedOptions struct {
	Manifest  string
	Issue     string
	Dir       string
	Wait      time.Duration
	Poll      time.Duration
	Start     time.Time
	Jobs      int
	OutputDir string
}

func restoreSeed(ctx context.Context, dsn string, opts restoreSeedOptions, logger *log.Logger) (copySource, error) {
	m, raw, err := readSeedManifest(opts.Manifest)
	if err != nil {
		return copySource{}, err
	}
	if err := waitSeedParts(ctx, opts, logger); err != nil {
		return copySource{}, err
	}
	dir, err := os.MkdirTemp(opts.Dir, "loadgen-seed-")
	if err != nil {
		return copySource{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	dump := filepath.Join(dir, "seed.dump")
	if err := joinSeedDump(opts.Dir, m, dump, logger); err != nil {
		return copySource{}, err
	}
	target, err := newRestoreTarget(dsn)
	if err != nil {
		return copySource{}, err
	}
	target.outputDir = opts.OutputDir
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return copySource{}, fmt.Errorf("connect to the target: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var tables int
	if err := conn.QueryRow(ctx, `select count(*) from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p')`).Scan(&tables); err != nil {
		return copySource{}, fmt.Errorf("read the target's tables: %w", err)
	}
	if tables > 0 {
		return copySource{}, fmt.Errorf("the target database holds %d tables in public; the restore loads an empty database", tables)
	}
	toc, err := readDumpTOC(ctx, dump, filepath.Join(dir, "toc"))
	if err != nil {
		return copySource{}, fmt.Errorf("the seed's dump: %w", err)
	}
	extensions := slices.Compact(slices.Sorted(slices.Values(toc.extensions)))
	missing, err := missingExtensions(ctx, conn, extensions)
	if err != nil {
		return copySource{}, err
	}
	if len(missing) > 0 {
		return copySource{}, fmt.Errorf("the target's server offers no extension %s, which the seed's dump creates", strings.Join(missing, ", "))
	}
	if err := makeRequestRoles(ctx, conn); err != nil {
		return copySource{}, err
	}
	if len(extensions) > 0 {
		if err := target.run(ctx, logger, "pg_restore", "--use-list="+toc.extensionList, "--no-owner", "--no-privileges",
			"--exit-on-error", "--dbname="+target.database, dump); err != nil {
			return copySource{}, fmt.Errorf("create the seed's extensions: %w", err)
		}
		logger.Printf("created the seed's extensions: %s", strings.Join(extensions, ", "))
	}
	started := time.Now()
	args := []string{"--use-list=" + toc.restList, "--no-owner", "--no-privileges", "--exit-on-error"}
	if opts.Jobs > 1 {
		args = append(args, fmt.Sprintf("--jobs=%d", opts.Jobs))
	}
	if err := target.run(ctx, logger, "pg_restore", append(args, "--dbname="+target.database, dump)...); err != nil {
		return copySource{}, fmt.Errorf("load the seed's dump: %w", err)
	}
	logger.Printf("loaded the seed's dump in %s", time.Since(started).Round(time.Millisecond))
	rights, err := restoreRights(ctx, conn, logger)
	if err != nil {
		return copySource{}, err
	}
	if _, err := conn.Exec(ctx, `analyze`); err != nil {
		return copySource{}, fmt.Errorf("analyze the restored database: %w", err)
	}
	src := seedSource(m, raw, filepath.Base(opts.Manifest), opts.Issue, opts.Start, time.Now().UTC())
	src.Rights = rights
	if err := writeRestoreSource(ctx, conn, src); err != nil {
		return copySource{}, err
	}
	return src, nil
}

func waitSeedParts(ctx context.Context, opts restoreSeedOptions, logger *log.Logger) error {
	if err := os.MkdirAll(opts.Dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(opts.Dir, seedWaitingFile), nil, 0o644); err != nil {
		return err
	}
	ready := filepath.Join(opts.Dir, seedReadyFile)
	logger.Printf("waiting at most %s for the seed's parts in %s, until %s is there", opts.Wait, opts.Dir, ready)
	deadline := time.Now().Add(opts.Wait)
	for {
		_, err := os.Stat(ready)
		switch {
		case err == nil:
			return nil
		case !errors.Is(err, fs.ErrNotExist):
			return err
		case !time.Now().Before(deadline):
			return fmt.Errorf("no carrier finished the seed's parts: %s was not there within the restore's -seed-wait %s", ready, opts.Wait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(opts.Poll, time.Until(deadline))):
		}
	}
}

func joinSeedDump(dir string, m *seedManifest, out string, logger *log.Logger) error {
	f, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	joined := sha256.New()
	for _, p := range m.Seed.Parts {
		path := filepath.Join(dir, p.File)
		part, err := os.Open(path)
		if err != nil {
			return fmt.Errorf("part %s: %w", p.File, err)
		}
		h := sha256.New()
		n, err := io.Copy(io.MultiWriter(f, h, joined), part)
		_ = part.Close()
		if err != nil {
			return fmt.Errorf("part %s: %w", p.File, err)
		}
		if n != p.Bytes {
			return fmt.Errorf("part %s holds %d bytes; the manifest says %d", p.File, n, p.Bytes)
		}
		if sum := hex.EncodeToString(h.Sum(nil)); sum != p.SHA256 {
			return fmt.Errorf("part %s has SHA-256 %s; the manifest says %s", p.File, sum, p.SHA256)
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		logger.Printf("part %s: %d bytes, SHA-256 matches", p.File, n)
	}
	if sum := hex.EncodeToString(joined.Sum(nil)); sum != m.Seed.DumpSHA256 {
		return fmt.Errorf("the joined parts' SHA-256 is %s; the manifest's seed.dump_sha256 is %s", sum, m.Seed.DumpSHA256)
	}
	logger.Printf("the seed's dump, its %d parts joined, has the manifest's SHA-256 %s", len(m.Seed.Parts), m.Seed.DumpSHA256)
	return f.Close()
}
