package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture/notes"
)

const mediaTypeObject = "application/vnd.github.object+json"

func (c *Client) File(ctx context.Context, token, owner, repo, sha, path string) ([]byte, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	parts := strings.Split(path, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	repoFull := owner + "/" + repo
	target := c.base + RepoPath(owner, repo) + "/contents/" + strings.Join(parts, "/") + "?ref=" + url.QueryEscape(sha)
	body, status, _, err := c.readREST(ctx, http.MethodGet, target, token, restOptions{scope: c.TokenScope(token), accept: mediaTypeObject, limit: blobResponseLimit})
	if err != nil {
		return nil, err
	}
	if err := checkRepositoryStatus(status, body, repoFull, target); err != nil {
		return nil, err
	}
	var answer struct {
		Type     string `json:"type"`
		Size     int64  `json:"size"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, fmt.Errorf("decode %s of %s at %s: %w", ShownBody(path), repoFull, sha, ShownErr(err))
	}
	if answer.Type != "file" {
		return nil, fmt.Errorf("%s of %s at %s is a %s, not a file", ShownBody(path), repoFull, sha, ShownBody(answer.Type))
	}
	if err := notes.CheckSize(ShownBody(path), answer.Size); err != nil {
		return nil, err
	}
	return decodeContent(fmt.Sprintf("%s of %s at %s", ShownBody(path), repoFull, sha), path, answer.Encoding, answer.Content)
}
