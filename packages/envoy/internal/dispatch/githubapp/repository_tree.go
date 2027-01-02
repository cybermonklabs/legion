package githubapp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

// Ref resolves branch to its commit SHA under an installation token
// (`GET /repos/{owner}/{repo}/commits/{branch}`). That read resolves any
// commit-ish, so a SHA, `main~1` or `refs/heads/main` resolves too: Ref answers
// a head, and it does not prove that branch names a branch. A source's save
// proves that with Branch. GitHub answers a value that resolves to nothing with
// 422 and a repository it cannot find or the installation cannot see with 404;
// both are ErrNoBranch. An empty repository answers 409 per GitHub's docs,
// which passes through as a read error.
// It asks for the SHA alone (`Accept: application/vnd.github.sha`), so the
// commit's file list, which GitHub's JSON answer carries, never counts
// against responseLimit. An answer that is not one whole commit id (commitid.Valid) is an error,
// never a SHA: a Dir read at it would answer an empty model.
func (c *Client) Ref(ctx context.Context, token, owner, repo, branch string) (string, error) {
	if c == nil {
		return "", ErrNoAppKey
	}
	target := c.base + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) +
		"/commits/" + url.PathEscape(branch)
	body, status, _, err := c.readREST(ctx, http.MethodGet, target, token, restOptions{scope: c.TokenScope(token), accept: mediaTypeSHA})
	if err != nil {
		return "", err
	}
	if status == http.StatusNotFound || status == http.StatusUnprocessableEntity {
		return "", fmt.Errorf("%w: %s on %s/%s", ErrNoBranch, branch, owner, repo)
	}
	if status != http.StatusOK {
		err := fmt.Errorf("GET %s: %w", ShownBody(target), &StatusError{Status: status, Body: string(body)})
		return "", githubreads.OfKind(kindOfStatus(status), err)
	}
	sha := strings.TrimSpace(string(body))
	if !commitid.Valid(sha) {
		return "", fmt.Errorf("commit for %s/%s@%s: GitHub answered no commit SHA (%d bytes)", owner, repo, branch, len(body))
	}
	return sha, nil
}

// Branch proves branch is the name of a branch owner/repo has and answers its head commit SHA,
// with one exact read under an installation token (`GET /repos/{owner}/{repo}/git/ref/heads/{branch}`,
// the name path-escaped so a `/` in it travels as %2F). A source's save checks its branch with
// Branch rather than Ref: Ref's `commits/{ref}` resolves any commit-ish, so a SHA, `main~1`,
// `HEAD` or `refs/heads/main` would pass it and be stored as the branch, while the exact read
// answers 404 for every one of them and for a prefix of a branch's name. 404 (no such branch,
// or a repository GitHub cannot find or the installation cannot see), 409 (an empty repository)
// and 422 are ErrNoBranch. A 200 naming another ref, or carrying no whole commit id, is ErrNoBranch
// too: GitHub's exact read never answers one, but the check does not trust that it cannot.
func (c *Client) Branch(ctx context.Context, token, owner, repo, branch string) (string, error) {
	if c == nil {
		return "", ErrNoAppKey
	}
	target := c.base + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) +
		"/git/ref/heads/" + url.PathEscape(branch)
	body, status, _, err := c.readREST(ctx, http.MethodGet, target, token, restOptions{scope: c.TokenScope(token)})
	if err != nil {
		return "", err
	}
	noBranch := fmt.Errorf("%w: %s on %s/%s", ErrNoBranch, branch, owner, repo)
	switch status {
	case http.StatusOK:
	case http.StatusNotFound:
		return "", fmt.Errorf("%w: %w", noBranch, ErrBranchRefNotFound)
	case http.StatusConflict, http.StatusUnprocessableEntity:
		return "", noBranch
	default:
		err := fmt.Errorf("GET %s: %w", ShownBody(target), &StatusError{Status: status, Body: string(body)})
		return "", githubreads.OfKind(kindOfStatus(status), err)
	}
	var ref struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := json.Unmarshal(body, &ref); err != nil {
		return "", fmt.Errorf("decode branch %s of %s/%s: %w", branch, owner, repo, ShownErr(err))
	}
	if ref.Ref != "refs/heads/"+branch || !commitid.Valid(ref.Object.SHA) {
		return "", noBranch
	}
	return ref.Object.SHA, nil
}

// Dir is one directory listing at a commit: the directory's own tree object
// id (identical files give an identical SHA, whatever else the commit
// changed) and the files its keep rule accepts.
type Dir struct {
	SHA   string
	Files []DirFile
}

// DirFile is one file directly inside the directory that the listing's keep
// rule accepts. Type and Mode are the entry's, as GitHub's tree answered them,
// so a caller that keeps a listing can apply another keep rule to it later
// (notes.GitKind reads the entry's kind from them).
type DirFile struct {
	Name string
	Path string
	SHA  string
	Size int64
	Type string `json:",omitempty"`
	Mode string `json:",omitempty"`
}

type gitTreeResponse struct {
	SHA  string `json:"sha"`
	Tree []struct {
		Path string `json:"path"`
		Mode string `json:"mode"`
		Type string `json:"type"`
		SHA  string `json:"sha"`
		Size int64  `json:"size"`
	} `json:"tree"`
}

// Dir lists the files directly inside dir at commit sha that keep accepts with
// one subtree read (`GET /repos/{owner}/{repo}/git/trees/{sha}:{dir}`): only
// the directory's own entries come back, so a large repository elsewhere
// cannot push the response past the read cap. GitHub's 404 for a commit
// without dir is an empty Dir (a valid, empty model). An entry counts when
// keep accepts its name and its kind, read with notes.GitKind from its type
// and mode, the rule notes.ReadSet takes for a directory on disk: notes.IsNote
// for the notes of .dispatch/architecture, which keeps the regular blobs (mode
// 100644 / 100755) named *.md, and specgraph.IsFile for the spec files of
// .dispatch/spec, which keeps those named *.yaml; each skips symlinks
// (120000), submodules, and nested directories. A listing GitHub answers
// truncated is ErrTreeTruncated — it cannot be trusted, so the sync fails
// whole. dir is a plain repo-relative path, no leading slash.
func (c *Client) Dir(ctx context.Context, token, owner, repo, sha, dir string, keep func(name string, kind notes.Kind) bool) (Dir, error) {
	if c == nil {
		return Dir{}, ErrNoAppKey
	}
	dir = strings.Trim(dir, "/")
	target := c.base + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) +
		"/git/trees/" + url.PathEscape(sha+":"+dir)
	body, status, _, err := c.readREST(ctx, http.MethodGet, target, token, restOptions{scope: c.TokenScope(token)})
	if err != nil {
		return Dir{}, err
	}
	if status == http.StatusNotFound {
		return Dir{}, nil
	}
	if status != http.StatusOK {
		err := fmt.Errorf("GET %s: %w", ShownBody(target), &StatusError{Status: status, Body: string(body)})
		return Dir{}, githubreads.OfKind(kindOfStatus(status), err)
	}
	var tree struct {
		gitTreeResponse
		Truncated bool `json:"truncated"`
	}
	if err := json.Unmarshal(body, &tree); err != nil {
		return Dir{}, fmt.Errorf("decode tree %s:%s: %w", sha, dir, ShownErr(err))
	}
	if tree.Truncated {
		return Dir{}, fmt.Errorf("%w: %s/%s@%s:%s", ErrTreeTruncated, owner, repo, sha, dir)
	}
	if tree.SHA == "" {
		return Dir{}, fmt.Errorf("tree %s:%s carries no sha", sha, dir)
	}
	listing := Dir{SHA: tree.SHA}
	for _, entry := range tree.Tree {
		if !keep(entry.Path, notes.GitKind(entry.Type, entry.Mode)) {
			continue
		}
		listing.Files = append(listing.Files, DirFile{
			Name: entry.Path, Path: dir + "/" + entry.Path, SHA: entry.SHA, Size: entry.Size, Type: entry.Type, Mode: entry.Mode,
		})
	}
	return listing, nil
}

type gitTreeObject struct {
	sha  string
	mode string
}

func (entry gitTreeObject) subtree() string {
	if entry.mode == "040000" {
		return entry.sha
	}
	return ""
}

func (entry gitTreeObject) leaf() gitTreeObject {
	if entry.subtree() != "" {
		return gitTreeObject{}
	}
	return entry
}

func (c *Client) gitTree(ctx context.Context, token, owner, repo, sha string) (map[string]gitTreeObject, error) {
	repoFull := owner + "/" + repo
	body, _, err := c.readRepositoryJSON(ctx, token, RepoPath(owner, repo)+"/git/trees/"+url.PathEscape(sha), repoFull)
	if err != nil {
		return nil, err
	}
	var tree struct {
		gitTreeResponse
		Truncated *bool `json:"truncated"`
	}
	if err := json.Unmarshal(body, &tree); err != nil {
		return nil, fmt.Errorf("decode tree %s@%s: %w", repoFull, sha, ShownErr(err))
	}
	if tree.Truncated != nil && *tree.Truncated {
		return nil, fmt.Errorf("%w: %s@%s", ErrTreeTruncated, repoFull, sha)
	}
	if tree.SHA != sha || tree.Truncated == nil || tree.Tree == nil {
		return nil, fmt.Errorf("GitHub did not return the complete tree %s@%s", repoFull, sha)
	}
	entries := make(map[string]gitTreeObject, len(tree.Tree))
	for _, entry := range tree.Tree {
		var kind string
		switch entry.Mode {
		case "040000":
			kind = "tree"
		case "100644", "100755", "120000":
			kind = "blob"
		case "160000":
			kind = "commit"
		}
		if kind == "" || entry.Type != kind || !commitid.Valid(entry.SHA) || commitid.Zero(entry.SHA) ||
			entry.Path == "" || entry.Path == "." || entry.Path == ".." || strings.ContainsAny(entry.Path, "/\x00") {
			return nil, fmt.Errorf("tree %s@%s has an invalid entry at %q", repoFull, sha, entry.Path)
		}
		if _, exists := entries[entry.Path]; exists {
			return nil, fmt.Errorf("tree %s@%s has duplicate entries at %q", repoFull, sha, entry.Path)
		}
		entries[entry.Path] = gitTreeObject{sha: entry.SHA, mode: entry.Mode}
	}
	return entries, nil
}

// CommitTree reads the root tree of a commit.
func (c *Client) CommitTree(ctx context.Context, token, owner, repo, sha string) (string, error) {
	commit, err := c.GitCommit(ctx, token, owner, repo, sha)
	return commit.Tree, err
}

// GitCommit is a commit's root tree, its parents, its committer date and its message, as GitHub's
// git data names them; CommittedAt is zero where GitHub answered no date, or one that is no RFC 3339
// time.
type GitCommit struct {
	Tree        string
	Parents     []string
	CommittedAt time.Time
	Message     string
}

// GitCommit reads the root tree, the parents, the committer date and the message of a commit (`GET /repos/{owner}/{repo}/git/commits/{sha}`).
// GitHub's answer holds the message twice, once in its signed text, so the read takes an answer within PollResponseLimit.
func (c *Client) GitCommit(ctx context.Context, token, owner, repo, sha string) (GitCommit, error) {
	if c == nil {
		return GitCommit{}, ErrNoAppKey
	}
	path := RepoPath(owner, repo) + "/git/commits/" + url.PathEscape(sha)
	body, status, header, err := c.ReadWithin(ctx, token, path, PollResponseLimit)
	if err != nil {
		return GitCommit{}, err
	}
	if err := checkRepositoryResponseAt(status, header, body, owner+"/"+repo, c.base+path, c.limitNow()); err != nil {
		return GitCommit{}, err
	}
	var commit struct {
		SHA  string `json:"sha"`
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
		Committer struct {
			Date string `json:"date"`
		} `json:"committer"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &commit); err != nil {
		return GitCommit{}, fmt.Errorf("decode commit tree: %w", err)
	}
	if commit.SHA != sha || !commitid.Valid(commit.Tree.SHA) {
		return GitCommit{}, fmt.Errorf("commit %s: GitHub answered another commit or no whole root tree", sha)
	}
	committed, _ := time.Parse(time.RFC3339, commit.Committer.Date)
	answer := GitCommit{Tree: commit.Tree.SHA, Parents: make([]string, len(commit.Parents)), CommittedAt: committed.UTC(), Message: commit.Message}
	for i, p := range commit.Parents {
		if !commitid.Valid(p.SHA) {
			return GitCommit{}, fmt.Errorf("commit %s: GitHub answered a parent that is no whole commit", sha)
		}
		answer.Parents[i] = p.SHA
	}
	return answer, nil
}

// DirFiles reads every file of a Dir listing (one blob read each, base64),
// keyed by file name. The bounds are the notes package's: a listing over
// notes.MaxFiles files or notes.MaxSetSize bytes in sum is
// notes.ErrSetTooLarge (notes.CheckSet), and a file whose listed size exceeds
// notes.MaxFileSize is notes.ErrFileTooLarge (notes.CheckSize), each before
// any blob is fetched, and so is a decoded blob over MaxFileSize; a blob that
// vanished between the listing and the read fails the whole set. A path is
// GitHub's text (Dir), so the errors of notes.CheckSet and notes.CheckSize
// name it as ShownBody shows it.
func (c *Client) DirFiles(ctx context.Context, token, owner, repo string, listing Dir) (map[string][]byte, error) {
	return c.DirFilesFrom(ctx, token, owner, repo, listing, nil)
}

// DirFilesFrom is DirFiles that takes the content of each file whose blob SHA known holds from
// known instead of asking GitHub, and adds each blob it reads to a non-nil known as it reads it: a
// blob never changes, so a caller whose read failed part way keeps the blobs it got for the next
// read.
func (c *Client) DirFilesFrom(ctx context.Context, token, owner, repo string, listing Dir, known map[string][]byte) (map[string][]byte, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	var listed int64
	for _, file := range listing.Files {
		listed += file.Size
	}
	if len(listing.Files) > 0 {
		if err := notes.CheckSet(ShownBody(path.Dir(listing.Files[0].Path)), len(listing.Files), listed); err != nil {
			return nil, err
		}
	}
	for _, file := range listing.Files {
		if err := notes.CheckSize(ShownBody(file.Path), file.Size); err != nil {
			return nil, err
		}
	}
	repoBase := c.base + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
	files := make(map[string][]byte, len(listing.Files))
	for _, file := range listing.Files {
		content, held := known[file.SHA]
		if !held {
			var err error
			if content, err = c.blob(ctx, token, repoBase, file.Path, file.SHA); err != nil {
				return nil, &FileError{path: file.Path, err: err}
			}
			if known != nil {
				known[file.SHA] = content
			}
		}
		files[file.Name] = content
	}
	return files, nil
}

// FileError is why DirFiles could not read one file. Its text can name the file.
type FileError struct {
	path string
	err  error
}

func (e *FileError) Error() string { return e.err.Error() }

func (e *FileError) Unwrap() error { return e.err }

// Unnamed is e with a text that does not name its file, for a line of the log. The refusal of a file
// past the size limit still names it, so a caller logs that one by its class.
func (e *FileError) Unnamed() error { return &unnamedFileError{e} }

type unnamedFileError struct{ *FileError }

func (e *unnamedFileError) Error() string {
	return strings.ReplaceAll(e.err.Error(), inBrackets(e.path), "")
}

func inBrackets(path string) string { return " (" + ShownBody(path) + ")" }

func (c *Client) blob(ctx context.Context, token, repoBase, path, sha string) ([]byte, error) {
	target := repoBase + "/git/blobs/" + url.PathEscape(sha)
	body, status, _, err := c.readREST(ctx, http.MethodGet, target, token, restOptions{scope: c.TokenScope(token), limit: blobResponseLimit})
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		err := fmt.Errorf("GET %s%s: %w", ShownBody(target), inBrackets(path), &StatusError{Status: status, Body: string(body)})
		return nil, githubreads.OfKind(kindOfStatus(status), err)
	}
	var payload struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decode blob %s%s: %w", ShownBody(sha), inBrackets(path), ShownErr(err))
	}
	return decodeContent("blob "+ShownBody(sha)+inBrackets(path), path, payload.Encoding, payload.Content)
}

func decodeContent(what, path, encoding, content string) ([]byte, error) {
	if encoding != "base64" {
		return nil, fmt.Errorf("%s has encoding %q, want base64", what, ShownBody(encoding))
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(content, "\n", ""))
	if err != nil {
		return nil, fmt.Errorf("decode the content of %s: %w", what, err)
	}
	if err := notes.CheckSize(ShownBody(path), int64(len(decoded))); err != nil {
		return nil, err
	}
	return decoded, nil
}
