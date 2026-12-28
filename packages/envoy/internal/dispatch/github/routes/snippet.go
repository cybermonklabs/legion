package routes

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/danielgtaylor/huma/v2"

	ops "github.com/sjawhar/envoy/dispatchops/github"
	wire "github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/reponame"
)

const snippetBlobMax = 4096 + 256

func linesAsked(query ops.SnippetQuery) (segments []string, first, last int, err error) {
	invalid := func() error {
		return routing.Errorf(apicode.InvalidQuery, "blob must name a ref and a file of the repository, "+
			"as a link names them after blob/: 2 or more /-separated names, none empty, . or .., within %d bytes, "+
			"with no control character", snippetBlobMax)
	}
	if len(query.Blob) > snippetBlobMax || strings.ContainsFunc(query.Blob, unicode.IsControl) {
		return nil, 0, 0, invalid()
	}
	segments = strings.Split(query.Blob, "/")
	if len(segments) < 2 ||
		slices.ContainsFunc(segments, func(name string) bool { return name == "" || name == "." || name == ".." }) {
		return nil, 0, 0, invalid()
	}
	if query.From < 1 {
		return nil, 0, 0, routing.Errorf(apicode.InvalidQuery, "from must name the first line, counted from 1")
	}
	last = query.From
	if query.To != nil {
		last = *query.To
	}
	if last < query.From {
		return nil, 0, 0, routing.Errorf(apicode.InvalidQuery, "to must be from or a later line")
	}
	return segments, query.From, last, nil
}

// getSnippet sends its Cache-Control on a refusal too, so no cache keeps one past the authority it
// was judged by.
func (h *Handlers) getSnippet(ctx context.Context, in *ops.SnippetInput) (*ops.SnippetOutput, error) {
	output, err := h.snippet(ctx, in)
	if err != nil {
		return nil, huma.ErrorWithHeaders(err, http.Header{"Cache-Control": {ops.SnippetCacheControl}})
	}
	output.CacheControl = ops.SnippetCacheControl
	return output, nil
}

func (h *Handlers) snippet(ctx context.Context, in *ops.SnippetInput) (*ops.SnippetOutput, error) {
	callers := in.Callers()
	admitted, human, err := callers.Admitted()
	if err != nil {
		return nil, err
	}
	caller := admitted.(model.Actor)
	owner, name, err := reponame.Path(in.Path("owner"), in.Path("repo"))
	if err != nil {
		return nil, routing.Errorf(apicode.InvalidRepository, "%v", err)
	}
	query := in.Query()
	segments, first, last, err := linesAsked(query)
	if err != nil {
		return nil, err
	}
	pool, err := h.pool()
	if err != nil {
		return nil, err
	}
	repository := strings.ToLower(owner + "/" + name)
	viewer, err := callers.Viewer(ctx)
	if err != nil {
		return nil, err
	}
	named, err := issues.ProjectsNameRepository(ctx, pool, viewer.(model.Viewer).Sees, repository)
	if err != nil {
		return nil, err
	}
	if !named {
		return &ops.SnippetOutput{}, nil
	}
	owner, name, _ = strings.Cut(repository, "/")
	warn := func(message string, err error) {
		if !unreadable(err) && !accesslog.ClosedByClientIn(ctx, err) {
			slog.Warn(message, "repository", repository, "blob", query.Blob, "error", err)
		}
	}
	reader, as, err := h.snippetReader(ctx, callers, caller, human)
	if err != nil {
		warn("dispatch: the linked reader of a GitHub snippet could not be read, so it reads public source only", err)
		reader, as = github.Reader{}, githubapp.Credential{}
	}
	authority, err := github.Authority(ctx, pool, repository, reader)
	if err != nil {
		return nil, err
	}
	if verdict, _ := github.Judge(authority.State); verdict == github.Deny {
		return &ops.SnippetOutput{}, nil
	}
	file, err := h.snippets.read(ctx, h.deps.App, pool, reader, as, authority.Generation, owner, name, query.Blob, segments)
	if err != nil {
		warn("dispatch: the file of a GitHub snippet could not be read", err)
		return &ops.SnippetOutput{}, nil
	}
	lines, held := linesOf(file.content, first, last)
	if !held {
		return &ops.SnippetOutput{}, nil
	}
	var grant github.Grant
	for checks := 0; ; checks++ {
		reader, err = h.currentSnippetReader(ctx, reader)
		if err != nil {
			warn("dispatch: the linked reader of a GitHub snippet could not be read again before its lines were answered", err)
			return &ops.SnippetOutput{}, nil
		}
		authority, err = github.Authority(ctx, pool, repository, reader)
		if err != nil {
			return nil, err
		}
		verdict, evidence := github.Judge(authority.State)
		if verdict == github.Serve {
			grant = evidence
			break
		}
		if verdict == github.Deny || checks >= 2 {
			return &ops.SnippetOutput{}, nil
		}
		if err := h.recheckSnippetAuthority(ctx, pool, repository, owner, name, reader, as, verdict); err != nil {
			warn("dispatch: the authority of a GitHub snippet's repository could not be checked again", err)
			return &ops.SnippetOutput{}, nil
		}
	}
	return &ops.SnippetOutput{
		RepositoryID: strconv.FormatInt(authority.RepositoryID, 10),
		ValidityMS:   strconv.FormatInt(grant.Validity(authority.Now).Milliseconds(), 10),
		Body:         wire.GitHubSnippetAnswer{Snippet: &wire.GitHubSnippetLines{Commit: file.commit, Path: file.path, Lines: lines}},
	}, nil
}

func linesOf(content string, first, last int) ([]string, bool) {
	if last > len(content) {
		return nil, false
	}
	lines := make([]string, 0, last-first+1)
	rest := content
	for number := 1; number <= last; number++ {
		if rest == "" {
			return nil, false
		}
		line := rest
		if end := strings.IndexByte(rest, '\n'); end >= 0 {
			line, rest = rest[:end], rest[end+1:]
		} else {
			rest = ""
		}
		if number >= first {
			lines = append(lines, strings.TrimSuffix(line, "\r"))
		}
	}
	return lines, true
}
