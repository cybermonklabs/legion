package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
)

// RefFile is one reading of what a link to a file names after `blob/`: Ref, a branch, a tag or a
// commit (its id whole or cut short), and Path, the file's path in the repository.
type RefFile struct {
	Ref, Path string
}

// FileAtRef is the file one candidate of FileAtRefs names: which candidate it is (Candidate, its
// index), the commit the candidate's ref names (40 lower-case hexadecimal digits), and the file's
// text in that commit, as GitHub's answer holds it, so no copy of it is made. Repository is what
// the same answer said of the repository, its numeric id and its visibility.
type FileAtRef struct {
	Candidate  int
	Commit     string
	Content    string
	Repository Repository
}

// Repository is what GitHub answered of a repository beside a read of it: its numeric id
// (GraphQL's databaseId, REST's id) and its visibility as GraphQL spells it (PUBLIC, PRIVATE or
// INTERNAL), empty where the answer named none. An answer with no visibility is no evidence of
// any: it grants nothing. The GraphQL file read and the repository authority reads fill those two
// alone. The REST repository read (Client.Repository) fills every field from its one
// GET /repos/{owner}/{repo} answer: also the default branch, the name GitHub gives the repository
// now, which a rename or a transfer changes and GitHub's redirect from the old name answers, and
// whether it is a fork.
type Repository struct {
	ID            int64
	Visibility    string
	DefaultBranch string
	FullName      string
	Fork          bool
}

// MissingFile is a path a commit holds no file at: none at all, or a directory or a submodule.
// A commit never changes, so it is a fact for good.
type MissingFile struct {
	Commit, Path string
}

// NoFileError is FileAtRefs' answer where some candidate's ref names a commit and no such commit
// holds its candidate's path as a file. Missing names each such commit and path, in candidate
// order. It is ErrRepositoryUnreadable (errors.Is), as every path GitHub cannot read a file at is.
type NoFileError struct {
	Owner, Repo string
	Missing     []MissingFile
}

func (e *NoFileError) Error() string {
	return fmt.Sprintf("%s: no ref read names a commit holding its path as a file in %s/%s (%d read)",
		ErrRepositoryUnreadable, e.Owner, e.Repo, len(e.Missing))
}

// Is makes a NoFileError ErrRepositoryUnreadable.
func (e *NoFileError) Is(target error) bool { return target == ErrRepositoryUnreadable }

// ErrNotText is a file GitHub answers no whole text of: a binary file, one whose text GitHub cut
// short (a blob's isTruncated), or one whose text is not its bytes (a text whose length is not the
// blob's byteSize, as where GitHub replaced bytes that are no UTF-8).
var ErrNotText = errors.New("GitHub answers no whole text of the file: it is binary, cut short or not its bytes")

const (
	// fileAtRefsTextBytes bounds one candidate's text as GitHub's JSON answer spells it: the
	// file's bytes, at most notes.MaxFileSize, each spelled in at most six bytes (a control
	// character as \u0001; a character of two to four bytes escaped as one or two \uXXXX spells at
	// most three bytes for each of its own), and the string's two quotes.
	fileAtRefsTextBytes = 6*notes.MaxFileSize + 2
	// fileAtRefsCandidateBytes bounds the rest of one candidate's answer but its ref and path: its
	// alias, its oid, the field names, byteSize and the two flags, and the NOT_FOUND error entry
	// of a path its commit does not hold, with its path array, locations and type. GitHub's answer
	// for cybermonklabs/legion spent about 300 bytes on them.
	fileAtRefsCandidateBytes = 1 << 10
	// fileAtRefsEnvelopeBytes bounds the answer around its candidates: the data, repository and
	// errors members.
	fileAtRefsEnvelopeBytes = 4 << 10
)

// fileAtRefsResponseLimit is the bound FileAtRefs reads GitHub's answer within: the envelope, and
// for every candidate, since more than one can name a file (a tag `a` whose commit holds `b/c`
// beside a branch `a/b` whose commit holds `c`), its text at its longest (fileAtRefsTextBytes),
// the fields around it, and its ref and path, which an error entry may quote, six bytes for each
// of theirs. So a file within notes.MaxFileSize always fits however its text is escaped, and the
// bound is finite for finite candidates: it grows with their count and their lengths alone, which
// the caller bounds. The answer is read as it arrives, never into a buffer of the bound's size.
func fileAtRefsResponseLimit(candidates []RefFile) int64 {
	limit := int64(fileAtRefsEnvelopeBytes)
	for _, candidate := range candidates {
		limit += fileAtRefsTextBytes + fileAtRefsCandidateBytes + 6*int64(len(candidate.Ref)+len(candidate.Path))
	}
	return limit
}

// fileAtRefsField is one candidate's part of FileAtRefs' query, under its alias c<i>: the object
// its ref names, as a commit, with the file at its path in that same commit. A ref that names a
// tag resolves to the tag's commit here (GitHub's object(expression:) answered a Commit for an
// annotated tag of cybermonklabs/legion), and a ref that names nothing answers null. A path the
// commit does not hold answers a null file, with a NOT_FOUND entry in the envelope's errors, and a
// path that names a directory a tree, which holds none of the blob's fields.
const fileAtRefsField = `c%[1]d: object(expression: $e%[1]d) { ... on Commit { oid file(path: $p%[1]d) { object { ... on Blob { byteSize isBinary isTruncated text } } } } }`

// fileAtRefsQuery is FileAtRefs' query for count candidates: the repository's numeric id and
// visibility, and each candidate's field (fileAtRefsField), each with its ref and its path as
// variables of its own, so no ref or path is ever written into the query's text. The visibility
// rides in the same request as the file, so a cold read asks GitHub once for both.
func fileAtRefsQuery(count int) string {
	var query strings.Builder
	query.WriteString("query GitHubSnippet($owner: String!, $name: String!")
	for index := range count {
		fmt.Fprintf(&query, ", $e%[1]d: String!, $p%[1]d: String!", index)
	}
	query.WriteString(") { repository(owner: $owner, name: $name) { databaseId visibility")
	for index := range count {
		query.WriteString(" ")
		fmt.Fprintf(&query, fileAtRefsField, index)
	}
	query.WriteString(" } }")
	return query.String()
}

// fileAtRefsCandidate is one candidate's answer: null where its ref names no commit.
type fileAtRefsCandidate struct {
	OID  string `json:"oid"`
	File *struct {
		Object *struct {
			ByteSize    *int64  `json:"byteSize"`
			IsBinary    bool    `json:"isBinary"`
			IsTruncated bool    `json:"isTruncated"`
			Text        *string `json:"text"`
		} `json:"object"`
	} `json:"file"`
}

// FileAtRefs reads every candidate at once, in one GraphQL query made with as, an installation
// token or a person's user access token, which GitHub budgets under that user's scopes alone
// (Credential): each candidate's ref resolved to its commit, and the file at its path in that
// commit (fileAtRefsField), so a file's bytes and the commit they are named at come from one
// snapshot of a branch, whatever the branch does meanwhile. It answers the first candidate, in
// the order given, whose ref names a commit that holds its path as a file:
//
//   - its text, or notes.ErrFileTooLarge where GitHub names it larger than notes.MaxFileSize, or
//     ErrNotText where GitHub answers no whole text of it, each with Candidate and Commit set;
//   - ErrNoBranch, where no candidate's ref names a commit;
//   - a *NoFileError, where a candidate's ref names a commit and none holds its path as a file,
//     naming each commit and path, which a caller may keep, since a commit never changes;
//   - ErrRepositoryUnreadable, where GitHub answers no repository with no error entry but its
//     NOT_FOUND of the repository itself, or a status of 401, 403 or 404: one it cannot find, and
//     one as cannot see, which GitHub answers alike, and which may change.
//
// Each of the first three answers that GitHub was asked for sets Repository, what GitHub answered
// of the repository, even where it holds no file to read. It reads GitHub's answer within
// fileAtRefsResponseLimit, which every candidate's file within notes.MaxFileSize fits however its
// text is escaped; an answer past it is a *ResponseTooLargeError. A NOT_FOUND entry in the
// envelope's errors for a candidate's file is the answer for a path its commit does not hold; any
// other entry, with a repository or without one, and any other status but 200, is an error
// naming GitHub's answer.
func (c *Client) FileAtRefs(ctx context.Context, as Credential, owner, repo string, candidates []RefFile) (FileAtRef, error) {
	if c == nil {
		return FileAtRef{}, ErrNoAppKey
	}
	if len(candidates) == 0 {
		return FileAtRef{}, fmt.Errorf("%w: no ref and path to read in %s/%s", ErrNoBranch, owner, repo)
	}
	variables := map[string]any{"owner": owner, "name": repo}
	for index, candidate := range candidates {
		variables["e"+strconv.Itoa(index)] = candidate.Ref
		variables["p"+strconv.Itoa(index)] = candidate.Path
	}
	body, status, _, err := c.graphQLAs(ctx, as, fileAtRefsQuery(len(candidates)), variables, fileAtRefsResponseLimit(candidates))
	if err != nil {
		return FileAtRef{}, err
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusNotFound {
		return FileAtRef{}, ErrRepositoryUnreadable
	}
	if status != http.StatusOK {
		return FileAtRef{}, fmt.Errorf("POST /graphql for files of %s/%s: %s", owner, repo, StatusText(status, body))
	}
	// One decode: a null repository, or none, leaves Repository nil.
	var answer struct {
		Data struct {
			Repository map[string]json.RawMessage `json:"repository"`
		} `json:"data"`
		Errors []struct {
			Type    string `json:"type"`
			Path    []any  `json:"path"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return FileAtRef{}, fmt.Errorf("decode the files of %s/%s: %w", owner, repo, ShownErr(err))
	}
	// With no repository, only GitHub's NOT_FOUND of the repository itself says it is absent; with
	// one, only a NOT_FOUND of a candidate's file says that path is absent at its commit. Any other
	// entry (a GraphQL failure that left the repository null among them) is no fact of either.
	absent := answer.Data.Repository == nil
	for _, entry := range answer.Errors {
		if entry.Type == "NOT_FOUND" && len(entry.Path) > 0 && entry.Path[0] == "repository" &&
			((absent && len(entry.Path) == 1) || (!absent && len(entry.Path) == 3 && entry.Path[2] == "file")) {
			continue
		}
		return FileAtRef{}, fmt.Errorf("POST /graphql for files of %s/%s: GitHub answered an error: %s", owner, repo, ShownBody(entry.Message))
	}
	if absent {
		return FileAtRef{}, fmt.Errorf("%w: %s/%s", ErrRepositoryUnreadable, owner, repo)
	}
	found := answer.Data.Repository
	var repository struct {
		ID         int64  `json:"databaseId"`
		Visibility string `json:"visibility"`
	}
	if raw := found["databaseId"]; raw != nil {
		if err := json.Unmarshal(raw, &repository.ID); err != nil {
			return FileAtRef{}, fmt.Errorf("decode repository id: %w", ShownErr(err))
		}
	}
	if raw := found["visibility"]; raw != nil {
		if err := json.Unmarshal(raw, &repository.Visibility); err != nil {
			return FileAtRef{}, fmt.Errorf("decode repository visibility: %w", ShownErr(err))
		}
	}
	repoAnswer := Repository{ID: repository.ID, Visibility: repository.Visibility}
	var missing []MissingFile
	for index, candidate := range candidates {
		var named *fileAtRefsCandidate
		if raw := found["c"+strconv.Itoa(index)]; raw != nil {
			if err := json.Unmarshal(raw, &named); err != nil {
				return FileAtRef{}, fmt.Errorf("decode file candidate: %w", ShownErr(err))
			}
		}
		if named == nil || !commitSHA.MatchString(named.OID) {
			continue
		}
		if named.File == nil || named.File.Object == nil || named.File.Object.ByteSize == nil {
			missing = append(missing, MissingFile{Commit: named.OID, Path: candidate.Path})
			continue
		}
		blob := named.File.Object
		at := FileAtRef{Candidate: index, Commit: named.OID, Repository: repoAnswer}
		if err := notes.CheckSize(ShownBody(candidate.Path), *blob.ByteSize); err != nil {
			return at, err
		}
		if blob.IsBinary || blob.IsTruncated || blob.Text == nil || int64(len(*blob.Text)) != *blob.ByteSize {
			return at, fmt.Errorf("%w: %s of %s/%s at %s", ErrNotText, ShownBody(candidate.Path), owner, repo, named.OID)
		}
		at.Content = *blob.Text
		return at, nil
	}
	if missing == nil {
		return FileAtRef{Repository: repoAnswer}, fmt.Errorf("%w: no ref of %d read names a commit of %s/%s", ErrNoBranch, len(candidates), owner, repo)
	}
	return FileAtRef{Repository: repoAnswer}, &NoFileError{Owner: owner, Repo: repo, Missing: missing}
}
