package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// A window reading is resumable. Each invocation runs the copy with its cache directory; when the
// reading stops below its budget floor (exit 3) or at the invocation's time limit, the invocation
// keeps the cache, with the chain it belongs to, as reading-cache.tar.gz in its report directory
// and publishes no report. A later invocation of the same workflow, profile, copy and window names
// that run, attempt and digest in reading.resume, restores the cache and goes on; a reading that
// completes lists every link of its chain.

// readingOptions are an invocation's reading limits: how long the reading may run before its cache
// is kept, and in record mode the persistent cache directory a recording resumes from.
type readingOptions struct {
	limit    time.Duration
	cacheDir string
}

// readingLink is one earlier invocation of a reading: its run, attempt and the digest and length
// of the cache it kept. A diagnostic's links have run 0 and count their attempts from 1.
type readingLink struct {
	RunID       int64  `json:"run_id"`
	Attempt     int    `json:"attempt"`
	CacheSHA256 string `json:"cache_sha256"`
	CacheBytes  int64  `json:"cache_bytes"`
}

// readingChain is what a kept cache says about the reading it belongs to. Its last link is the
// invocation that kept it, whose digest only the next manifest can name.
type readingChain struct {
	Workflow  string        `json:"workflow"`
	Profile   string        `json:"profile"`
	Copy      string        `json:"copy_sha256"`
	Arguments []string      `json:"arguments"`
	Links     []readingLink `json:"links"`
}

const (
	cacheArchive = "reading-cache.tar.gz"
	chainMember  = "chain.json"
)

// chainWorkflow is the workflow a chain's links must all come from: the main-only proof workflow,
// or diagnose, whose links never mix with a proof's.
func chainWorkflow(mode string) string {
	if mode == "proof" {
		return proofRepository + "/.github/workflows/ci-proof-reader.yaml@refs/heads/main"
	}
	return "diagnose"
}

func (l readingLink) valid(mode string) bool {
	run := l.RunID >= 1
	if mode != "proof" {
		run = l.RunID == 0
	}
	return run && l.Attempt >= 1 && digestPattern.MatchString(l.CacheSHA256) && l.CacheBytes > 0
}

// restoreCache unpacks a kept cache into dir once its digest and length are the ones the manifest
// names, and refuses it unless it is the cache of the same workflow, profile, copy and window and
// its last link is the invocation the manifest names. It returns the chain's links, each with its
// digest.
func restoreCache(archive string, want readingLink, chain readingChain, dir string) ([]readingLink, error) {
	digest, size, err := hashFile(archive)
	if err != nil {
		return nil, err
	}
	if digest != want.CacheSHA256 || size != want.CacheBytes {
		return nil, fmt.Errorf("the kept cache is %s/%d, not the %s/%d the manifest names", digest, size, want.CacheSHA256, want.CacheBytes)
	}
	f, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	var kept *readingChain
	t := tar.NewReader(z)
	for {
		h, err := t.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag != tar.TypeReg || !validMember(h.Name) {
			return nil, fmt.Errorf("the kept cache holds %q, which is no plain file", h.Name)
		}
		if h.Name == chainMember {
			kept = &readingChain{}
			if err := json.NewDecoder(t).Decode(kept); err != nil {
				return nil, fmt.Errorf("the kept cache's chain: %w", err)
			}
			continue
		}
		name := filepath.Join(dir, filepath.FromSlash(h.Name))
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			return nil, err
		}
		out, err := openPrivate(name)
		if err != nil {
			return nil, err
		}
		_, err = io.Copy(out, t)
		if err := errors.Join(err, out.Close()); err != nil {
			return nil, err
		}
	}
	switch {
	case kept == nil:
		return nil, fmt.Errorf("the kept cache holds no chain")
	case kept.Workflow != chain.Workflow:
		return nil, fmt.Errorf("the kept cache is of workflow %s, not %s", kept.Workflow, chain.Workflow)
	case kept.Profile != chain.Profile || kept.Copy != chain.Copy:
		return nil, fmt.Errorf("the kept cache is of %s at %s, not %s at %s", kept.Profile, kept.Copy, chain.Profile, chain.Copy)
	case !slices.Equal(kept.Arguments, chain.Arguments):
		return nil, fmt.Errorf("the kept cache is of the window %v, not %v", kept.Arguments, chain.Arguments)
	case len(kept.Links) == 0 || kept.Links[len(kept.Links)-1].RunID != want.RunID || kept.Links[len(kept.Links)-1].Attempt != want.Attempt:
		return nil, fmt.Errorf("the kept cache was not kept by run %d attempt %d", want.RunID, want.Attempt)
	}
	links := slices.Clone(kept.Links)
	links[len(links)-1] = want
	return links, nil
}

// scrubCache removes each cache file a stopped reading left half written, so a resumed reading
// reads it again instead of failing on it.
func scrubCache(dir string) error {
	return filepath.WalkDir(dir, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		content, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		whole := true
		switch {
		case strings.HasSuffix(name, ".json"):
			whole = json.Valid(content)
		case strings.HasSuffix(name, ".gz"):
			z, err := gzip.NewReader(bytes.NewReader(content))
			if whole = err == nil; whole {
				_, err = io.Copy(io.Discard, z)
				whole = err == nil
			}
		}
		if whole {
			return nil
		}
		return os.Remove(name)
	})
}

// packCache keeps a stopped reading's cache with its chain as one archive and returns its digest
// and length.
func packCache(dir, archive string, chain readingChain) (string, int64, error) {
	if err := scrubCache(dir); err != nil {
		return "", 0, err
	}
	f, err := openPrivate(archive)
	if err != nil {
		return "", 0, err
	}
	z := gzip.NewWriter(f)
	t := tar.NewWriter(z)
	add := func(name string, content []byte) error {
		if err := t.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := t.Write(content)
		return err
	}
	head, err := json.Marshal(chain)
	if err == nil {
		err = add(chainMember, head)
	}
	if err == nil {
		err = filepath.WalkDir(dir, func(name string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(dir, name)
			if err != nil {
				return err
			}
			content, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			return add(filepath.ToSlash(rel), content)
		})
	}
	if err := errors.Join(err, t.Close(), z.Close(), f.Close()); err != nil {
		return "", 0, err
	}
	return hashFile(archive)
}

// downloadCache fetches, in proof, the cache an earlier invocation kept: the run must be a
// dispatch of this workflow on main, and the cache is the archive member of that attempt's report
// artifact.
func downloadCache(ctx context.Context, env []string, link readingLink, scratch string) (string, error) {
	gh := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "gh", args...)
		cmd.Env = env
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("gh %s: %w", strings.Join(args, " "), err)
		}
		return out, nil
	}
	raw, err := gh("api", fmt.Sprintf("repos/%s/actions/runs/%d", proofRepository, link.RunID))
	if err != nil {
		return "", err
	}
	var run struct {
		Path       string `json:"path"`
		Event      string `json:"event"`
		HeadBranch string `json:"head_branch"`
	}
	if err := json.Unmarshal(raw, &run); err != nil {
		return "", err
	}
	if run.Path != ".github/workflows/ci-proof-reader.yaml" || run.Event != "workflow_dispatch" || run.HeadBranch != "main" {
		return "", fmt.Errorf("run %d is not a dispatch of the proof workflow on main", link.RunID)
	}
	name := fmt.Sprintf("proof-reader-%d-%d", link.RunID, link.Attempt)
	raw, err = gh("api", "--paginate", fmt.Sprintf("repos/%s/actions/runs/%d/artifacts?per_page=100", proofRepository, link.RunID), "--jq", fmt.Sprintf(`.artifacts[] | select(.name == %q) | .id`, name))
	if err != nil {
		return "", err
	}
	ids := strings.Fields(string(raw))
	if len(ids) != 1 {
		return "", fmt.Errorf("run %d holds %d artifacts named %s", link.RunID, len(ids), name)
	}
	zipped, err := gh("api", fmt.Sprintf("repos/%s/actions/artifacts/%s/zip", proofRepository, ids[0]))
	if err != nil {
		return "", err
	}
	archive, err := zip.NewReader(bytes.NewReader(zipped), int64(len(zipped)))
	if err != nil {
		return "", err
	}
	in, err := archive.Open(cacheArchive)
	if err != nil {
		return "", fmt.Errorf("artifact %s: %w", name, err)
	}
	defer in.Close()
	local := filepath.Join(scratch, "resumed-"+cacheArchive)
	out, err := openPrivate(local)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(out, io.LimitReader(in, link.CacheBytes+1))
	return local, errors.Join(err, out.Close())
}

// coreFloor is the budget floor of a proof reading: a third of the job token's hourly core limit,
// read from rate_limit at the start, stays with the rest of CI.
func coreFloor(ctx context.Context, env []string) (int, error) {
	cmd := exec.CommandContext(ctx, "gh", "api", "rate_limit", "--jq", ".resources.core.limit")
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return 0, fmt.Errorf("gh api rate_limit: %w", err)
	}
	var limit int
	if _, err := fmt.Sscan(string(out), &limit); err != nil || limit < 1 {
		return 0, fmt.Errorf("the job token's core limit is %q", strings.TrimSpace(string(out)))
	}
	return (limit + 2) / 3, nil
}

// sessionClock is the frozen clock of a recorded session, its first line.
func sessionClock(name string) (string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	var c sessionCall
	if err := json.NewDecoder(f).Decode(&c); err != nil || c.Tool != "clock" || !readingTime.MatchString(c.Now) {
		return "", fmt.Errorf("session %s does not begin with its frozen clock", name)
	}
	return c.Now, nil
}
