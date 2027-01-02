package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"
)

const (
	sealedKeyBytes      = 32
	sealedManifestLimit = 16 << 20
	sealedCheckAhead    = 8
	sealedLoadAhead     = 2
	sealedSplitSessions = 6
	sealedSplitPiece    = 1 << 20
)

var sealedKeySecretPattern = regexp.MustCompile(`^projects/[a-z0-9][-a-z0-9.:]*/secrets/[A-Za-z0-9_-]{1,255}/versions/[1-9][0-9]*$`)

type sealedOptions struct {
	Bucket, KeySecret, KeyFile, ManifestSHA256 string

	services sealedServices
}

func sealedFlags(flags *flag.FlagSet) *sealedOptions {
	o := &sealedOptions{services: sealedGoogle}
	flags.StringVar(&o.Bucket, "dump-bucket", "", "the bucket of a sealed dump, whose objects under -dump-prefix are encrypted with a customer-supplied key")
	flags.StringVar(&o.KeySecret, "dump-key-secret", "", "the secret version that holds the sealed dump's key, projects/<project>/secrets/<name>/versions/<number> (this or -dump-key-file is required with -dump-bucket)")
	flags.StringVar(&o.KeyFile, "dump-key-file", "", "a file that holds the sealed dump's key, 32 raw bytes, and that only its owner may use")
	flags.StringVar(&o.ManifestSHA256, "dump-manifest-sha256", "", "the SHA-256 of the sealed dump's manifest.json, 64 lower-case hex digits (required with -dump-bucket)")
	return o
}

func (o *sealedOptions) check(prefix string) error {
	switch {
	case o.Bucket == "" && o.KeySecret+o.KeyFile+o.ManifestSHA256 != "":
		return errors.New("-dump-key-secret, -dump-key-file and -dump-manifest-sha256 go with -dump-bucket")
	case o.Bucket == "":
		return nil
	case strings.Trim(prefix, "/") == "":
		return errors.New("-dump-prefix is required: the sealed dump's prefix in -dump-bucket")
	case (o.KeySecret == "") == (o.KeyFile == ""):
		return errors.New("-dump-key-secret or -dump-key-file is required with -dump-bucket, never both")
	case o.KeySecret != "" && !sealedKeySecretPattern.MatchString(o.KeySecret):
		return errors.New("-dump-key-secret is not projects/<project>/secrets/<name>/versions/<number>, whose number is never latest (value not printed)")
	case !restoreSHA256Pattern.MatchString(o.ManifestSHA256):
		return errors.New("-dump-manifest-sha256 is required with -dump-bucket: 64 lower-case hex digits, the SHA-256 of the dump's manifest.json")
	}
	return nil
}

func (o *sealedOptions) restore(ctx context.Context, dsn string, opts restoreOptions, logger *log.Logger) (copySource, error) {
	if o.Bucket == "" {
		return restoreDump(ctx, dsn, opts, logger)
	}
	dir, err := os.MkdirTemp("", "loadgen-restore-sealed-")
	if err != nil {
		return copySource{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if opts.Sealed, err = openSealedDump(ctx, o, opts.DumpPrefix, dir); err != nil {
		return copySource{}, err
	}
	opts.Dir = dir
	return restoreDump(ctx, dsn, opts, logger)
}

type sealedKey struct {
	base64, sha256 string
}

func (k sealedKey) header() http.Header {
	header := http.Header{}
	header.Set("X-Goog-Encryption-Algorithm", "AES256")
	header.Set("X-Goog-Encryption-Key", k.base64)
	header.Set("X-Goog-Encryption-Key-Sha256", k.sha256)
	return header
}

func (o *sealedOptions) readKey(ctx context.Context, client *sealedClient) (sealedKey, error) {
	var raw []byte
	var err error
	if o.KeyFile != "" {
		raw, err = readSealedKeyFile(o.KeyFile)
	} else {
		raw, err = client.secret(ctx, o.KeySecret)
	}
	if err != nil {
		return sealedKey{}, err
	}
	if len(raw) != sealedKeyBytes {
		return sealedKey{}, fmt.Errorf("the sealed dump's key is not %d bytes long", sealedKeyBytes)
	}
	sum := sha256.Sum256(raw)
	return sealedKey{base64: base64.StdEncoding.EncodeToString(raw), sha256: base64.StdEncoding.EncodeToString(sum[:])}, nil
}

func readSealedKeyFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("-dump-key-file: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("-dump-key-file: %w", err)
	}
	if mode := info.Mode().Perm(); mode&0o077 != 0 {
		return nil, fmt.Errorf("-dump-key-file %s has the mode %o, so others than its owner may use it; give it 600", path, mode)
	}
	raw, err := io.ReadAll(io.LimitReader(f, sealedKeyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("-dump-key-file: %w", err)
	}
	return raw, nil
}

type sealedDump struct {
	bucket   *sealedBucket
	dir      string
	objects  map[string]sealedObject
	archives map[string]archiveIndex
}

func openSealedDump(ctx context.Context, o *sealedOptions, prefix, dir string) (*sealedDump, error) {
	client := newSealedClient(o.services)
	key, err := o.readKey(ctx, client)
	if err != nil {
		return nil, err
	}
	prefix = strings.TrimSuffix(prefix, "/") + "/"
	listed, err := client.list(ctx, o.Bucket, prefix)
	if err != nil {
		return nil, err
	}
	d := &sealedDump{bucket: &sealedBucket{client: client, name: o.Bucket, key: key}, dir: dir, objects: map[string]sealedObject{}, archives: map[string]archiveIndex{}}
	for _, object := range listed {
		d.objects[strings.TrimPrefix(object.name, prefix)] = object
	}
	object, held := d.objects[restoreManifestFile]
	if !held {
		return nil, fmt.Errorf("gs://%s/%s holds no %s: the writer writes it last, so this is an unfinished dump", o.Bucket, prefix, restoreManifestFile)
	}
	if object.size > sealedManifestLimit {
		return nil, fmt.Errorf("gs://%s/%s holds %d bytes, more than a dump's manifest", o.Bucket, object.name, object.size)
	}
	body := d.bucket.open(ctx, object, 0, object.size, sealedLoadAhead)
	defer func() { _ = body.Close() }()
	raw, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	if sum := sha256Hex(raw); sum != o.ManifestSHA256 {
		return nil, fmt.Errorf("gs://%s/%s has SHA-256 %s; -dump-manifest-sha256 says %s, so another dump stands there", o.Bucket, object.name, sum, o.ManifestSHA256)
	}
	return d, os.WriteFile(filepath.Join(dir, restoreManifestFile), raw, 0o600)
}

func (d *sealedDump) verify(ctx context.Context, m *dumpManifest, logger *log.Logger) error {
	started := time.Now()
	for _, name := range sortedKeys(d.objects) {
		if name != restoreManifestFile && !m.parts[name] {
			return fmt.Errorf("the dump's prefix holds %q, which the manifest does not list", name)
		}
	}
	for _, p := range m.Parts {
		object, held := d.objects[p.Name]
		if !held {
			return fmt.Errorf("part %s: the dump's prefix holds no such object", p.Name)
		}
		if object.size != *p.Bytes {
			return fmt.Errorf("part %s holds %d bytes; the manifest says %d", p.Name, object.size, *p.Bytes)
		}
	}
	var total int64
	for _, p := range m.Parts {
		archive := slices.ContainsFunc(m.Load, func(s dumpLoadStep) bool { return s.Part == p.Name && s.Section != "" })
		if err := d.verifyPart(ctx, p, archive); err != nil {
			return fmt.Errorf("part %s: %w", p.Name, err)
		}
		total += *p.Bytes
	}
	logger.Printf("checked the sealed dump's %d parts, %d bytes, in %s", len(m.Parts), total, time.Since(started).Round(time.Millisecond))
	return nil
}

func (d *sealedDump) verifyPart(ctx context.Context, p dumpPart, archive bool) error {
	object := d.objects[p.Name]
	body := d.bucket.open(ctx, object, 0, object.size, sealedCheckAhead)
	defer func() { _ = body.Close() }()
	sum := sha256.New()
	in := io.TeeReader(body, sum)
	var index archiveIndex
	var err error
	if archive {
		index, err = readArchive(in)
	} else {
		_, err = io.Copy(io.Discard, in)
	}
	if err != nil {
		return body.cause(err)
	}
	if got := fmt.Sprintf("%x", sum.Sum(nil)); got != p.SHA256 {
		return fmt.Errorf("its SHA-256 is %s; the manifest says %s", got, p.SHA256)
	}
	if !archive {
		return nil
	}
	d.archives[p.Name] = index
	head := d.headFile(p.Name)
	if err := os.MkdirAll(filepath.Dir(head), 0o700); err != nil {
		return err
	}
	return os.WriteFile(head, index.head, 0o600)
}

func (d *sealedDump) headFile(part string) string {
	return filepath.Join(d.dir, filepath.FromSlash(part))
}

func (d *sealedDump) load(ctx context.Context, conn *pgx.Conn, target restoreTarget, logger *log.Logger, step dumpLoadStep, list string, jobs int) error {
	if step.Section == "data" {
		return d.loadRows(ctx, conn, target, logger, step.Part, list, jobs)
	}
	if step.Section != "" {
		return target.restoreSection(ctx, logger, step.Section, list, jobs, d.headFile(step.Part))
	}
	object := d.objects[step.Part]
	body := d.bucket.open(ctx, object, 0, object.size, sealedLoadAhead)
	defer func() { _ = body.Close() }()
	if strings.HasSuffix(step.Part, ".sql") {
		target.stdin = body
		return body.cause(target.runScript(ctx, logger, "-"))
	}
	return body.cause(copyRowsInto(ctx, conn, body, step))
}

func (d *sealedDump) loadRows(ctx context.Context, conn *pgx.Conn, target restoreTarget, logger *log.Logger, part, list string, jobs int) error {
	index := d.archives[part]
	blocks := slices.SortedFunc(slices.Values(index.blocks), func(a, b archiveBlock) int {
		return cmp.Compare(b.end-b.start, a.end-a.start)
	})
	lists, rest, err := splitRestoreList(list, blocks)
	if err != nil {
		return err
	}
	large := len(largeBlocks(blocks, jobs)) // the blocks stand by their size
	loads, running := errgroup.WithContext(ctx)
	loads.SetLimit(jobs)
	for i, block := range blocks {
		loads.Go(func() error {
			body := d.bucket.open(running, d.objects[part], block.start, block.end, sealedLoadAhead)
			defer func() { _ = body.Close() }()
			from := target
			from.stdin = io.MultiReader(bytes.NewReader(index.head), body)
			var err error
			if i < large {
				err = from.restoreSplit(running, conn.Config(), logger, block.name, lists[i])
			} else {
				err = from.restoreSection(running, logger, "data", lists[i], 1)
			}
			if err = body.cause(err); err != nil {
				return fmt.Errorf("%s: %w", block.name, err)
			}
			return nil
		})
	}
	if err := loads.Wait(); err != nil {
		return err
	}
	return target.restoreSection(ctx, logger, "data", rest, jobs, d.headFile(part))
}

// largeBlocks gives the tables that hold more than one job's share of the bytes: over one session each of them would
// load on after all the others have ended.
func largeBlocks(blocks []archiveBlock, jobs int) []archiveBlock {
	var all int64
	for _, block := range blocks {
		all += block.end - block.start
	}
	var large []archiveBlock
	for _, block := range blocks {
		if (block.end-block.start)*int64(jobs) > all {
			large = append(large, block)
		}
	}
	return large
}

// restoreRows loads the rows of an archive in a file, its large tables beside the others.
func (t restoreTarget) restoreRows(ctx context.Context, database *pgx.ConnConfig, logger *log.Logger, list string, jobs int, archive string) error {
	blocks, err := readArchivePlaces(archive)
	if err != nil {
		return err
	}
	large := largeBlocks(blocks, jobs)
	lists, rest, err := splitRestoreList(list, large)
	if err != nil {
		return err
	}
	loads, running := errgroup.WithContext(ctx)
	for i, block := range large {
		loads.Go(func() error {
			if err := t.restoreSplit(running, database, logger, block.name, lists[i], archive); err != nil {
				return fmt.Errorf("%s: %w", block.name, err)
			}
			return nil
		})
	}
	loads.Go(func() error {
		return t.restoreSection(running, logger, "data", rest, jobs-len(large), archive)
	})
	return loads.Wait()
}

// restoreSplit loads one table's rows over several sessions, since a server compresses long values in the one process
// of the session that brings them. pg_restore writes the rows as text here, in which each line is one row.
func (t restoreTarget) restoreSplit(ctx context.Context, database *pgx.ConnConfig, logger *log.Logger, table, list string, archive ...string) error {
	started := time.Now()
	text, script := io.Pipe()
	t.stdout = script
	loads, running := errgroup.WithContext(ctx)
	loads.Go(func() error {
		err := t.run(running, logger, "pg_restore", append([]string{"--section=data", "--use-list=" + list, "--no-owner", "--no-privileges", "--exit-on-error", "--file=-"}, archive...)...)
		_ = script.CloseWithError(err)
		return err
	})
	loads.Go(func() error {
		defer func() { _ = text.Close() }()
		rows, err := copySplit(running, database, text)
		if err == nil {
			logger.Printf("%s: %d rows over %d sessions in %s", table, rows, sealedSplitSessions, time.Since(started).Round(time.Millisecond))
		}
		return err
	})
	return loads.Wait()
}

func copySplit(ctx context.Context, database *pgx.ConnConfig, text io.Reader) (int64, error) {
	rows := &splitRows{in: bufio.NewReaderSize(text, sealedSplitPiece)}
	var settings, statement string
	for statement == "" {
		line, err := rows.in.ReadString('\n')
		switch {
		case err != nil:
			return 0, fmt.Errorf("pg_restore's text ends before its rows: %w", err)
		case strings.HasPrefix(line, "COPY "):
			statement = line
		case !strings.HasPrefix(line, `\`): // such a line is a command to psql
			settings += line
		}
	}
	sessions := make([]*pgx.Conn, sealedSplitSessions)
	for i := range sessions {
		conn, err := pgx.ConnectConfig(ctx, database.Copy())
		if err != nil {
			return 0, fmt.Errorf("connect to the target: %w", err)
		}
		defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
		if err := conn.PgConn().Exec(ctx, settings).Close(); err != nil {
			return 0, fmt.Errorf("give a session pg_restore's settings: %w", err)
		}
		sessions[i] = conn
	}
	var taken atomic.Int64
	loads, running := errgroup.WithContext(ctx)
	for _, conn := range sessions {
		loads.Go(func() error {
			copied, err := conn.PgConn().CopyFrom(running, &splitReader{rows: rows}, statement)
			if err != nil {
				return withoutRowText(err)
			}
			taken.Add(copied.RowsAffected())
			return nil
		})
	}
	err := loads.Wait()
	// A session whose connection is lost can leave its reading behind, so the lock is taken here too.
	rows.mu.Lock()
	defer rows.mu.Unlock()
	switch {
	case rows.broken != nil:
		return 0, rows.broken
	case err != nil:
		return 0, err
	case taken.Load() != rows.given:
		return 0, fmt.Errorf("pg_restore gave %d rows, and the target took %d", rows.given, taken.Load())
	}
	return rows.given, nil
}

type splitRows struct {
	mu     sync.Mutex
	in     *bufio.Reader
	given  int64
	ended  bool
	broken error
}

// next appends whole rows to piece. Its io.EOF lets a session commit, so that comes only once pg_restore has ended
// without an error.
func (r *splitRows) next(piece []byte) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for !r.ended && r.broken == nil && len(piece) < sealedSplitPiece {
		line, err := r.in.ReadBytes('\n')
		switch {
		case err != nil:
			r.broken = fmt.Errorf("pg_restore's text ends within its rows: %w", err)
		case string(line) == "\\.\n":
			_, r.broken = io.Copy(io.Discard, r.in)
			r.ended = true
		default:
			piece = append(piece, line...)
			r.given++
		}
	}
	switch {
	case r.broken != nil:
		return nil, r.broken
	case len(piece) == 0:
		return nil, io.EOF
	}
	return piece, nil
}

type splitReader struct {
	rows        *splitRows
	piece, left []byte
}

func (s *splitReader) Read(p []byte) (int, error) {
	if len(s.left) == 0 {
		piece, err := s.rows.next(s.piece[:0])
		if err != nil {
			return 0, err
		}
		s.piece, s.left = piece, piece
	}
	n := copy(p, s.left)
	s.left = s.left[n:]
	return n, nil
}

func splitRestoreList(list string, blocks []archiveBlock) (lists []string, rest string, err error) {
	raw, err := os.ReadFile(list)
	if err != nil {
		return nil, "", err
	}
	lines := map[string]string{}
	for line := range strings.Lines(string(raw)) {
		if id, _, ok := strings.Cut(line, ";"); ok && id != "" {
			lines[id] = line
		}
	}
	for _, block := range blocks {
		id := strconv.Itoa(block.id)
		line, listed := lines[id]
		if !listed {
			return nil, "", fmt.Errorf("pg_restore --list names no entry %s, which is %s", id, block.name)
		}
		delete(lines, id)
		one := list + "-" + id
		if err := os.WriteFile(one, []byte(line), 0o600); err != nil {
			return nil, "", err
		}
		lists = append(lists, one)
	}
	var others strings.Builder
	for line := range strings.Lines(string(raw)) {
		if id, _, _ := strings.Cut(line, ";"); lines[id] != "" {
			others.WriteString(line)
		}
	}
	rest = list + "-rest"
	return lists, rest, os.WriteFile(rest, []byte(others.String()), 0o600)
}
