package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// floorTag is the oldest release either two-build test can run as the earlier side
// (packages/envoy/scripts/build-dispatch-build.sh's header says why).
const floorTag = "legion-envoy-v30.11.0"

// githubArchiveURL is where GitHub serves the archive of a commit, the one the repository rule
// dispatch_release_source downloads (bazel/dispatch/repositories.bzl).
func githubArchiveURL(commit string) string {
	return "https://github.com/cybermonklabs/legion/archive/" + commit + ".tar.gz"
}

var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// gitOutput runs git in root and returns its standard output, trimmed.
func gitOutput(root string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

// resolveCommit is the commit a name (a commit, a short one, a tag, a ref) gives in the checkout,
// or false where it gives none.
func resolveCommit(root, name string) (string, bool) {
	if strings.HasPrefix(name, "-") {
		return "", false
	}
	commit, err := gitOutput(root, "rev-parse", "--verify", "--quiet", name+"^{commit}")
	return commit, err == nil && commit != ""
}

// isAncestor says whether a is in the history of b (a commit is in its own).
func isAncestor(root, a, b string) (bool, error) {
	cmd := exec.Command("git", "-C", root, "merge-base", "--is-ancestor", a, b)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return false, nil
	}
	return false, fmt.Errorf("git merge-base --is-ancestor %s %s: %v: %s", a, b, err, strings.TrimSpace(stderr.String()))
}

// firstParent is the first parent of a commit, read from its commit object: a checkout of depth 1
// holds the object, and its parent lines, though not the parent.
func firstParent(root, commit string) (string, error) {
	object, err := gitOutput(root, "cat-file", "commit", commit)
	if err != nil {
		return "", err
	}
	scanner := bufio.NewScanner(strings.NewReader(object))
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			break // the end of the headers
		}
		if parent, ok := strings.CutPrefix(line, "parent "); ok {
			return parent, nil
		}
	}
	return "", fmt.Errorf("the commit %s has no parent, so it has no base", commit)
}

// baseCommit is the base of a base-reading check: the commit a dispatch's migration-base names,
// or the first parent of the checked-out commit. A full commit is taken as it is, since the checks
// fetch their base; another name must resolve in the checkout.
func baseCommit(root, head, migrationBase string) (string, error) {
	switch {
	case migrationBase == "":
		return firstParent(root, head)
	case fullCommit.MatchString(migrationBase):
		return migrationBase, nil
	}
	commit, ok := resolveCommit(root, migrationBase)
	if !ok {
		return "", fmt.Errorf("migration-base names %s, which is no commit of this checkout: name the whole commit, or fetch it first", migrationBase)
	}
	return commit, nil
}

// previousBuildOf checks the commit a dispatch names as the previous build of the two-build tests
// as the release workflow checks the one it pins, and downloads GitHub's archive of it once for
// its SHA-256: the pin file's two lines.
func previousBuildOf(root, head, named string, d deps, log io.Writer) (*previousBuild, error) {
	commit, ok := resolveCommit(root, named)
	if !ok {
		return nil, fmt.Errorf("two-builds-previous names %s, which is no commit of this repository's main history or release tags", named)
	}
	inHistory, err := isAncestor(root, commit, head)
	if err != nil {
		return nil, err
	}
	if !inHistory {
		return nil, fmt.Errorf("two-builds-previous names %s (%s), which is not in the history of %s. Give a commit in the history of the dispatched ref", named, commit, head)
	}
	floor, ok := resolveCommit(root, "refs/tags/"+floorTag)
	if !ok {
		return nil, fmt.Errorf("the checkout holds no %s, the oldest release a previous build may be: fetch main's history and the release tags", floorTag)
	}
	newEnough, err := isAncestor(root, floor, commit)
	if err != nil {
		return nil, err
	}
	if !newEnough {
		return nil, fmt.Errorf("two-builds-previous names %s (%s), which is older than %s, the oldest release either two-build test can run as the earlier side", named, commit, floorTag)
	}
	urlOf := d.archiveURL
	if urlOf == nil {
		urlOf = githubArchiveURL
	}
	wait := d.retryWait
	if wait == 0 {
		wait = time.Second
	}
	url := urlOf(commit)
	digest, size, err := archiveDigest(url, wait, log)
	if err != nil {
		return nil, err
	}
	releases, err := gitOutput(root, "tag", "--list", "legion-envoy-v*", "--points-at", commit)
	if err != nil {
		return nil, err
	}
	if releases == "" {
		releases = "none"
	}
	fmt.Fprintf(log, "bazel-shards: the previous build is %s, commit %s, which the dispatch named; its archive (%s, %d bytes) has the sha256 %s; release tags at it: %s\n",
		named, commit, url, size, digest, strings.Join(strings.Fields(releases), " "))
	return &previousBuild{Named: named, Commit: commit, SHA256: digest}, nil
}

// archiveDigest downloads url once and returns the SHA-256 of its body and its size. A network
// error or an answer of 408, 429 or 5xx is retried three times, as curl --retry 3 retries, the
// waits doubling; any other answer but 200 fails at once.
func archiveDigest(url string, wait time.Duration, log io.Writer) (string, int64, error) {
	const attempts = 4
	client := &http.Client{Timeout: 10 * time.Minute}
	for attempt := 1; ; attempt++ {
		digest, size, transient, err := fetchDigest(client, url)
		if err == nil {
			return digest, size, nil
		}
		if !transient || attempt == attempts {
			return "", 0, err
		}
		fmt.Fprintf(log, "bazel-shards: %v; retrying in %s\n", err, wait)
		time.Sleep(wait)
		wait *= 2
	}
}

func fetchDigest(client *http.Client, url string) (digest string, size int64, transient bool, err error) {
	response, err := client.Get(url)
	if err != nil {
		return "", 0, true, fmt.Errorf("GET %s: %v", url, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		code := response.StatusCode
		return "", 0, code == http.StatusRequestTimeout || code == http.StatusTooManyRequests || code >= 500,
			fmt.Errorf("GET %s: %s", url, response.Status)
	}
	hash := sha256.New()
	size, err = io.Copy(hash, response.Body)
	if err != nil {
		return "", 0, true, fmt.Errorf("GET %s: reading the body: %v", url, err)
	}
	return hex.EncodeToString(hash.Sum(nil)), size, false, nil
}
