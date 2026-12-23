package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"
)

// The seed restore loads a replay manifest's seed, the dump it names by seed.dump_sha256, into an
// empty database, and records the seed as the copy's source, with the restore's start as the start
// of the copy's build. The seed's parts are file artifacts, which the file store keeps in its
// bucket under files/sha256/<the part's SHA-256>; the restore reads each, in the manifest's order,
// with its process's Google identity, and refuses before it loads anything a part that the bucket
// will not give, a part whose size or SHA-256 differs from the manifest's, and joined parts whose
// SHA-256 is not the seed's. It then loads the dump as the masked dump's custom-format parts are
// loaded: its extensions first, their comments left out, then every other entry.

// seedObjectEndpoint is the Cloud Storage JSON API the seed's parts are read from.
const seedObjectEndpoint = "https://storage.googleapis.com/storage/v1/"

// seedAnswerMax is the most of a refused read's answer the restore's error quotes.
const seedAnswerMax = 4096

// seedManifest is the part of a schema 1 replay manifest that the seed restore reads.
type seedManifest struct {
	Schema *int `json:"schema"`
	Seed   *struct {
		DumpSHA256 string     `json:"dump_sha256"`
		Parts      []seedPart `json:"parts"`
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

// readSeedManifest reads the replay manifest at path, refusing one that is not schema 1, names no
// seed, a seed with no dump SHA-256 or no part, a part with no plain file name, SHA-256 or size, or
// no end of its replay window. It returns the manifest and the bytes it read.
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

// seedSource is the source the seed restore records: the seed, by its dump's SHA-256 and its
// manifest's name and SHA-256, whose snapshot is the end of the manifest's replay window, and the
// restore's start, which starts the copy's build.
func seedSource(m *seedManifest, raw []byte, name string, start, restored time.Time) copySource {
	sum := sha256.Sum256(raw)
	return copySource{Kind: copySourceSeed, SnapshotTime: m.Window.To.UTC(), BuildStartedAt: start.UTC(), ManifestSHA256: hex.EncodeToString(sum[:]),
		SeedDumpSHA256: m.Seed.DumpSHA256, SeedManifest: name, RestoredAt: &restored}
}

// restoreSeedOptions configures restoreSeed. Manifest is the replay manifest's path, Bucket the
// file store's bucket, Dir where the joined dump is written, and Start the restore's start, which
// starts the copy's build. Endpoint is the JSON API's (seedObjectEndpoint where empty), and Tokens
// the identity its reads carry (none where nil).
type restoreSeedOptions struct {
	Manifest string
	Bucket   string
	Dir      string
	Start    time.Time
	Jobs     int
	Endpoint string
	Tokens   oauth2.TokenSource
}

// restoreSeed reads the manifest's seed (readSeedManifest, fetchSeedDump), refuses a target that
// holds a table in public or whose server does not offer an extension the dump creates, then
// creates the dump's extensions, loads the rest of it and records the seed as the source. Nothing
// loads before every check has passed.
func restoreSeed(ctx context.Context, dsn string, opts restoreSeedOptions, logger *log.Logger) (copySource, error) {
	m, raw, err := readSeedManifest(opts.Manifest)
	if err != nil {
		return copySource{}, err
	}
	dir, err := os.MkdirTemp(opts.Dir, "loadgen-seed-")
	if err != nil {
		return copySource{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	dump := filepath.Join(dir, "seed.dump")
	if err := fetchSeedDump(ctx, opts, m, dump, logger); err != nil {
		return copySource{}, err
	}
	target, err := newRestoreTarget(dsn)
	if err != nil {
		return copySource{}, err
	}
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
	// pg_restore leaves the planner no statistics, and the copy's census and multiply read every
	// table.
	if _, err := conn.Exec(ctx, `analyze`); err != nil {
		return copySource{}, fmt.Errorf("analyze the restored database: %w", err)
	}
	src := seedSource(m, raw, filepath.Base(opts.Manifest), opts.Start, time.Now().UTC())
	if err := writeRestoreSource(ctx, conn, src); err != nil {
		return copySource{}, err
	}
	return src, nil
}

// fetchSeedDump writes the seed's parts, read from the bucket in the manifest's order, joined into
// the file out, refusing, naming it, a part the bucket does not give (the call and its answer) or
// whose size or SHA-256 differs from the manifest's, and then joined parts whose SHA-256 is not the
// seed's dump_sha256.
func fetchSeedDump(ctx context.Context, opts restoreSeedOptions, m *seedManifest, out string, logger *log.Logger) error {
	f, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	endpoint := cmp.Or(opts.Endpoint, seedObjectEndpoint)
	joined := sha256.New()
	for _, p := range m.Seed.Parts {
		call := endpoint + "b/" + url.PathEscape(opts.Bucket) + "/o/" + url.PathEscape("files/sha256/"+p.SHA256) + "?alt=media"
		h := sha256.New()
		n, err := fetchSeedPart(ctx, opts.Tokens, call, io.MultiWriter(f, h, joined))
		if err != nil {
			return fmt.Errorf("part %s: %w", p.File, err)
		}
		if n != p.Bytes {
			return fmt.Errorf("part %s holds %d bytes; the manifest says %d", p.File, n, p.Bytes)
		}
		if sum := hex.EncodeToString(h.Sum(nil)); sum != p.SHA256 {
			return fmt.Errorf("part %s has SHA-256 %s; the manifest says %s", p.File, sum, p.SHA256)
		}
		logger.Printf("part %s: %d bytes, SHA-256 matches", p.File, n)
	}
	if sum := hex.EncodeToString(joined.Sum(nil)); sum != m.Seed.DumpSHA256 {
		return fmt.Errorf("the joined parts' SHA-256 is %s; the manifest's seed.dump_sha256 is %s", sum, m.Seed.DumpSHA256)
	}
	logger.Printf("the seed's dump, its %d parts joined, has the manifest's SHA-256 %s", len(m.Seed.Parts), m.Seed.DumpSHA256)
	return f.Close()
}

// fetchSeedPart GETs call into w with a token of tokens, where given, and answers the bytes
// written. An answer other than 200 is an error that names the call, the status and the answer's
// body.
func fetchSeedPart(ctx context.Context, tokens oauth2.TokenSource, call string, w io.Writer) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, call, nil)
	if err != nil {
		return 0, err
	}
	if tokens != nil {
		tok, err := tokens.Token()
		if err != nil {
			return 0, fmt.Errorf("GET %s: no token of this process's Google identity: %w", call, err)
		}
		tok.SetAuthHeader(req)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("GET %s: %w", call, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, seedAnswerMax))
		// One line, so the few last lines of the restore's log that prepare quotes hold the call and
		// its answer whole: GCS answers an error in indented JSON.
		return 0, fmt.Errorf("GET %s answered %s: %s", call, resp.Status, strings.Join(strings.Fields(string(body)), " "))
	}
	n, err := io.Copy(w, resp.Body)
	if err != nil {
		return n, fmt.Errorf("GET %s: reading its answer: %w", call, err)
	}
	return n, nil
}
