package routes

import (
	"context"
	"errors"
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
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/reponame"
)

const (
	snippetBlobMax          = 4096 + 256
	snippetReadBound        = github.SnippetReadTimeout + httpanswer.OwnBoundMargin
	snippetRefreshReadBound = githuboauth.Timeout + httpanswer.OwnBoundMargin
)

type snippetLink struct {
	blob string
	from int
	to   *int
}

func (link snippetLink) lines() (segments []string, first, last int, err error) {
	invalid := func() error {
		return apicode.Refuse(apicode.InvalidQuery, "blob must name a ref and a file of the repository, "+
			"as a link names them after blob/: 2 or more /-separated names, none empty, . or .., within %d bytes, "+
			"with no control character", snippetBlobMax)
	}
	if len(link.blob) > snippetBlobMax || strings.ContainsFunc(link.blob, unicode.IsControl) {
		return nil, 0, 0, invalid()
	}
	segments = strings.Split(link.blob, "/")
	if len(segments) < 2 ||
		slices.ContainsFunc(segments, func(name string) bool { return name == "" || name == "." || name == ".." }) {
		return nil, 0, 0, invalid()
	}
	if link.from < 1 {
		return nil, 0, 0, apicode.Refuse(apicode.InvalidQuery, "from must name the first line, counted from 1")
	}
	last = link.from
	if link.to != nil {
		last = *link.to
	}
	if last < link.from {
		return nil, 0, 0, apicode.Refuse(apicode.InvalidQuery, "to must be from or a later line")
	}
	return segments, link.from, last, nil
}

func (h *Handlers) getRepositorySnippet(ctx context.Context, in *ops.RepositorySnippetInput) (*ops.SnippetOutput, error) {
	query := in.Query()
	return h.uncachedSnippet(ctx, in.Callers(), snippetLink{blob: query.Blob, from: query.From, to: query.To}, func() (owner, name string, err error) {
		owner, name, err = reponame.Path(in.Path("owner"), in.Path("repo"))
		if err != nil {
			return "", "", apicode.Refuse(apicode.InvalidRepository, "%v", err)
		}
		return owner, name, nil
	})
}

func (h *Handlers) getSnippets(ctx context.Context, in *ops.SnippetsInput) (*ops.SnippetOutput, error) {
	query := in.Query()
	return h.uncachedSnippet(ctx, in.Callers(), snippetLink{blob: query.Blob, from: query.From, to: query.To}, func() (owner, name string, err error) {
		owner, name, err = reponame.ParseGitHubRepo(strings.TrimSpace(query.Repo))
		if err != nil {
			return "", "", apicode.Refuse(apicode.InvalidRepository, `repo must name a repository "owner/name" (got %q)`, query.Repo)
		}
		return owner, name, nil
	})
}

func (h *Handlers) uncachedSnippet(ctx context.Context, callers routing.Callers, link snippetLink, repositoryOf func() (owner, name string, err error)) (*ops.SnippetOutput, error) {
	output, err := h.snippet(ctx, callers, link, repositoryOf)
	if err != nil {
		return nil, huma.ErrorWithHeaders(err, http.Header{"Cache-Control": {ops.SnippetCacheControl}})
	}
	output.CacheControl = ops.SnippetCacheControl
	return output, nil
}

func (h *Handlers) snippet(ctx context.Context, callers routing.Callers, link snippetLink, repositoryOf func() (owner, name string, err error)) (*ops.SnippetOutput, error) {
	admitted, human, err := callers.Admitted()
	if err != nil {
		return nil, err
	}
	caller := admitted.(model.Actor)
	owner, name, err := repositoryOf()
	if err != nil {
		return nil, err
	}
	segments, first, last, err := link.lines()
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
	stop := h.deps.AuthSpan(ctx)
	named, err := h.deps.NamesRepository(ctx, pool, viewer.(model.Viewer).Sees, repository)
	stop()
	if err != nil {
		return nil, err
	}
	if !named {
		return &ops.SnippetOutput{}, nil
	}
	owner, name, _ = strings.Cut(repository, "/")
	request, _ := routing.RequestOf(ctx)
	w := request.Writer()
	warn := func(message string, err error) {
		if !snippetUnreadable(err) && !accesslog.ClosedByClient(w, err) {
			slog.Warn(message, append([]any{"repository", repository, "blob", link.blob}, apirefusal.LogFields(err)...)...)
		}
	}
	reader, as, err := h.snippetReader(ctx, w, callers, caller, human)
	if err != nil {
		warn("dispatch: the linked reader of a GitHub snippet could not be read, so it reads public source only", err)
		reader, as = github.Reader{}, githubapp.Credential{}
	}
	authority, err := h.snippetAuthority(ctx, pool, repository, reader)
	if err != nil {
		return nil, err
	}
	if verdict, _ := github.Judge(authority.State); verdict == github.Deny {
		return &ops.SnippetOutput{}, nil
	}
	httpanswer.DeclareReadBound(w, snippetReadBound)
	file, err := h.snippets.read(ctx, h.deps.App, pool, reader, as, authority.Generation, owner, name, link.blob, segments)
	if err != nil {
		warn("dispatch: the file of a GitHub snippet could not be read", err)
		return &ops.SnippetOutput{}, nil
	}
	lines, held := snippetLinesOf(file.content, first, last)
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
		authority, err = h.snippetAuthority(ctx, pool, repository, reader)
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
		httpanswer.DeclareReadBound(w, snippetReadBound)
		endWait := h.timeSnippetWait(snippetWaitRecheck)
		err = h.recheckSnippetAuthority(ctx, pool, repository, owner, name, reader, as, verdict)
		endWait()
		if err != nil {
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

func snippetLinesOf(content string, first, last int) ([]string, bool) {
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

func snippetUnreadable(err error) bool {
	return errors.Is(err, githubapp.ErrNoAppKey) || errors.Is(err, githubapp.ErrNoInstallation) ||
		errors.Is(err, githubapp.ErrNoBranch) || errors.Is(err, githubapp.ErrRepositoryUnreadable) ||
		errors.Is(err, errSnippetUndrawable)
}
