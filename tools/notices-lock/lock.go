package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
)

// header is the lock's first line: the names of its columns.
const header = "repo\ttag\tcommit\tpath\tsha256\n"

// writer reads the sources of the lock: each tag from the git repository at gitBase+<repo>.git and
// each file from rawBase+<repo>/<commit>/<path> through client. It writes each answer to log.
type writer struct {
	gitBase string
	rawBase string
	client  *http.Client
	log     io.Writer
}

// row is one line of the lock: a request, the commit its tag names, and the SHA-256 of the file's
// bytes at that commit, in hex.
type row struct {
	request
	commit string
	digest string
}

// write reads the source of every request and replaces the lock at path with their rows. Where a
// tag or a file could not be read, it names each one that failed and leaves path as it was.
func (w *writer) write(ctx context.Context, reqs []request, path string) error {
	rows, err := w.rows(ctx, reqs)
	if err != nil {
		return err
	}
	return publish(ctx, path, render(rows))
}

// rows resolves the tag of each request's source, once for each source, and hashes the request's
// file at that commit, one read after another. A failure does not stop the reads of the other
// sources, so one run names every source that failed; a source whose tag failed reads none of its
// files. A cancelled context stops the reads at once.
func (w *writer) rows(ctx context.Context, reqs []request) ([]row, error) {
	commits := map[source]string{}
	unresolved := map[source]bool{}
	var problems []error
	rows := make([]row, 0, len(reqs))
	for _, req := range reqs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if unresolved[req.source] {
			continue
		}
		commit, ok := commits[req.source]
		if !ok {
			var err error
			if commit, err = w.resolve(ctx, req.source); err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				unresolved[req.source] = true
				problems = append(problems, fmt.Errorf("%s %s: %w", req.repo, req.tag, err))
				continue
			}
			commits[req.source] = commit
		}
		digest, err := w.digest(ctx, req, commit)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			problems = append(problems, fmt.Errorf("%s %s %s: %w", req.repo, req.tag, req.path, err))
			continue
		}
		rows = append(rows, row{req, commit, digest})
	}
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	return rows, nil
}

// digest reads the file of req at commit and answers the SHA-256 of the file's bytes, in hex, with
// no change of their line ends or their encoding.
func (w *writer) digest(ctx context.Context, req request, commit string) (string, error) {
	url := w.rawBase + req.repo + "/" + commit + "/" + req.path
	get, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := w.client.Do(get)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s answered %s", url, resp.Status)
	}
	hash := sha256.New()
	n, err := io.Copy(hash, resp.Body)
	if err != nil {
		return "", fmt.Errorf("GET %s: the body broke off after %d bytes: %w", url, n, err)
	}
	sum := hex.EncodeToString(hash.Sum(nil))
	fmt.Fprintf(w.log, "notices-lock: %s: %d bytes, sha256 %s\n", url, n, sum)
	return sum, nil
}

// render writes the lock: the header, then one line of tab-separated columns for each row, each line
// ended by a newline. No column holds a tab or a newline: repositories and tags are made of pin
// parts, commits and digests are hex, and the paths are the stage's own.
func render(rows []row) []byte {
	var b bytes.Buffer
	b.WriteString(header)
	for _, r := range rows {
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%s\n", r.repo, r.tag, r.commit, r.path, r.digest)
	}
	return b.Bytes()
}

// publish replaces the file at path with data whole. It writes a new file beside path and renames it
// over path, so a reader finds the earlier lock or the new one and never a part of either, and a
// failed write removes the new file and leaves the earlier lock as it was.
func publish(ctx context.Context, path string, data []byte) (err error) {
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(file.Name()))
		}
	}()
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Chmod(0o644), file.Sync(), file.Close()); err != nil {
		return fmt.Errorf("write %s: %w", file.Name(), err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
