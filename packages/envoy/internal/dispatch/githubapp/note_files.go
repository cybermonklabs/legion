package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

const (
	noteFilesPerQuery      = 100
	noteFilesBytesPerQuery = notes.MaxFileSize
)

// NoteFiles reads the files that DirFiles reads, with the same bounds and errors, by GraphQL
// queries of at most 100 files and notes.MaxFileSize listed bytes each. GraphQL answers text, which
// is not the file's bytes where the file is binary or not UTF-8, so a text counts only if it has
// the file's Git blob id. DirFiles reads each other file. After a query fails, NoteFiles sends no
// other: DirFiles reads what is left, and the failure is logged and is no failure of the read. If
// ctx has ended by then, NoteFiles answers the query's error and reads nothing more.
func (c *Client) NoteFiles(ctx context.Context, token, owner, repo string, listing Dir) (map[string][]byte, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	if err := checkListing(listing); err != nil {
		return nil, err
	}
	files := make(map[string][]byte, len(listing.Files))
	asking, queries := githubreads.Hold(ctx)
	defer queries.Drop()
	for unasked := listing.Files; len(unasked) > 0; {
		batch := unasked[:noteFilesOfOneQuery(unasked)]
		if err := c.queryNoteFiles(asking, token, owner, repo, batch, files); err != nil {
			if ctx.Err() != nil {
				return nil, err
			}
			slog.WarnContext(ctx, "dispatch githubapp: a query for architecture notes failed; the notes that are left are read by REST",
				"repo", owner+"/"+repo, "read", len(files), "left", len(listing.Files)-len(files), "error", err)
			break
		}
		unasked = unasked[len(batch):]
	}
	left := Dir{SHA: listing.SHA}
	for _, file := range listing.Files {
		if _, read := files[file.Name]; !read {
			left.Files = append(left.Files, file)
		}
	}
	read, err := c.DirFiles(ctx, token, owner, repo, left)
	if err != nil {
		return nil, err
	}
	maps.Copy(files, read)
	return files, nil
}

func noteFilesOfOneQuery(files []DirFile) int {
	var size int64
	for index, file := range files {
		size += file.Size
		if index == noteFilesPerQuery || (index > 0 && size > noteFilesBytesPerQuery) {
			return index
		}
	}
	return len(files)
}

func noteFilesQuery(count int) string {
	var query strings.Builder
	query.WriteString("query ArchitectureNotes($owner: String!, $name: String!")
	for index := range count {
		fmt.Fprintf(&query, ", $b%d: GitObjectID!", index)
	}
	query.WriteString(") { repository(owner: $owner, name: $name) {")
	for index := range count {
		fmt.Fprintf(&query, " b%[1]d: object(oid: $b%[1]d) { ... on Blob { isTruncated text } }", index)
	}
	query.WriteString(" } rateLimit { cost } }")
	return query.String()
}

func noteFilesResponseLimit(batch []DirFile) int64 {
	limit := int64(fileAtRefsEnvelopeBytes)
	for _, file := range batch {
		limit += 6*file.Size + 2 + fileAtRefsCandidateBytes
	}
	return limit
}

func (c *Client) queryNoteFiles(ctx context.Context, token, owner, repo string, batch []DirFile, files map[string][]byte) error {
	variables := map[string]any{"owner": owner, "name": repo}
	for index, file := range batch {
		variables["b"+strconv.Itoa(index)] = file.SHA
	}
	body, status, _, _, err := c.graphQLAs(ctx, InstallationCredential(token), noteFilesQuery(len(batch)), variables, noteFilesResponseLimit(batch), GraphQLTargeted)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("POST /graphql for notes of %s/%s: %s", owner, repo, StatusText(status, body))
	}
	var answer struct {
		Data struct {
			Repository map[string]*struct {
				IsTruncated bool    `json:"isTruncated"`
				Text        *string `json:"text"`
			} `json:"repository"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return fmt.Errorf("decode the notes of %s/%s: %w", owner, repo, ShownErr(err))
	}
	if len(answer.Errors) > 0 {
		return fmt.Errorf("POST /graphql for notes of %s/%s: GitHub answered an error: %s", owner, repo, ShownBody(answer.Errors[0].Message))
	}
	for index, file := range batch {
		blob := answer.Data.Repository["b"+strconv.Itoa(index)]
		if blob == nil || blob.IsTruncated || blob.Text == nil || notes.BlobID(*blob.Text) != file.SHA {
			continue
		}
		files[file.Name] = []byte(*blob.Text)
	}
	return nil
}
