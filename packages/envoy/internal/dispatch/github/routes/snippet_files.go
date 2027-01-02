package routes

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var errSnippetUndrawable = errors.New("the path holds no lines to draw at its commit: no file, a file over the read's bound, or no whole UTF-8 text")

type snippetFile struct {
	commit, path string
	content      string
	resolvedAt   time.Time
}

type snippetBranch struct {
	commit, path string
	at           time.Time
}

type snippetFiles struct {
	mu           sync.Mutex
	running      duty.Work
	exit         context.Context
	shuttingDown error
	onContextEnd func(ctx context.Context, callback func()) (stop func())
	files        *bytelru.Cache[string, string]
	undrawable   *bytelru.Cache[string, string]
	branches     map[string]snippetBranch
	reads        singleflight.Group
	generations  map[string]int64
	now          func() time.Time
	hooks        snippetTestHooks
}

func newSnippetFiles(shuttingDown error, onContextEnd func(ctx context.Context, callback func()) (stop func())) *snippetFiles {
	return &snippetFiles{
		exit:         context.Background(),
		shuttingDown: shuttingDown,
		onContextEnd: onContextEnd,
		files:        bytelru.New[string, string](github.SnippetFilesBytes),
		undrawable:   bytelru.New[string, string](github.SnippetUndrawableBytes),
		branches:     map[string]snippetBranch{},
		generations:  map[string]int64{},
		now:          time.Now,
	}
}

func snippetFileKey(owner, name, commit, path string) string {
	return owner + "/" + name + "@" + commit + ":" + path
}

func commitRef(ref string) bool {
	return commitid.Valid(strings.ToLower(ref))
}

func (c *snippetFiles) read(ctx context.Context, app *githubapp.Client, pool *store.Pool, reader github.Reader, as githubapp.Credential, generation int64, owner, name, blob string, segments []string) (snippetFile, error) {
	repository := owner + "/" + name
	var candidates []githubapp.RefFile
	var readKey, branchKey string
	if commitRef(segments[0]) {
		commit, path := strings.ToLower(segments[0]), blob[len(segments[0])+1:]
		candidates = []githubapp.RefFile{{Ref: commit, Path: path}}
		readKey = "file " + snippetFileKey(owner, name, commit, path)
	} else {
		candidates = make([]githubapp.RefFile, 0, len(segments)-1)
		end := 0
		for _, segment := range segments[:len(segments)-1] {
			end += len(segment)
			candidates = append(candidates, githubapp.RefFile{Ref: blob[:end], Path: blob[end+1:]})
			end++
		}
		branchKey = repository + "@" + blob
		readKey = "blob " + branchKey
	}
	kept := func() (snippetFile, bool, error) {
		commit, path := candidates[0].Ref, candidates[0].Path
		if branchKey != "" {
			answer, held := c.branches[branchKey]
			if !held || !c.now().Before(answer.at.Add(github.SnippetBranchFresh)) {
				return snippetFile{}, false, nil
			}
			commit, path = answer.commit, answer.path
		}
		key := snippetFileKey(owner, name, commit, path)
		if _, undrawable := c.undrawable.Get(key); undrawable {
			return snippetFile{}, true, errSnippetUndrawable
		}
		content, held := c.files.Get(key)
		return snippetFile{commit: commit, path: path, content: content}, held, nil
	}
	localKey := readKey + " " + readerReadKey(reader.Key)
	return c.shared(ctx, localKey, kept, func(file snippetFile, err error) {
		if file.commit == "" {
			return
		}
		if _, held := c.generations[repository]; !held && len(c.generations) >= github.SnippetBranchesMax {
			for old := range c.generations {
				c.evictLocked(old)
				break
			}
		}
		key := snippetFileKey(owner, name, file.commit, file.path)
		if err == nil {
			c.files.PutSize(key, file.content, int64(len(file.content)+len(key))+github.SnippetEntryBytes)
		} else if errors.Is(err, errSnippetUndrawable) {
			c.undrawable.PutSize(key, "", int64(len(key))+github.SnippetEntryBytes)
		} else {
			return
		}
		if branchKey != "" {
			c.keepBranch(branchKey, snippetBranch{commit: file.commit, path: file.path, at: file.resolvedAt})
		}
		if kept, held := c.generations[repository]; !held || generation < kept {
			c.generations[repository] = generation
		}
	}, func(ctx context.Context) (snippetFile, error) {
		load := func() (snippetFile, bool, error) {
			var f github.File
			var at time.Time
			var held bool
			var err error
			if branchKey == "" {
				f, held, err = github.FileForNobody(ctx, pool, repository, candidates[0].Ref, candidates[0].Path)
			} else {
				f, at, held, err = github.BranchForNobody(ctx, pool, repository, blob, c.now())
			}
			file := snippetFile{commit: f.Commit, path: f.Path, content: f.Content, resolvedAt: at}
			if held && f.Undrawable {
				return file, true, errSnippetUndrawable
			}
			return file, held, err
		}
		for {
			if f, held, err := load(); held || err != nil {
				return f, err
			}
			a, err := github.Authority(ctx, pool, repository, reader)
			if err != nil {
				return snippetFile{}, err
			}
			if verdict, _ := github.Judge(a.State); verdict == github.Deny {
				return snippetFile{}, githubapp.ErrRepositoryUnreadable
			}
			claim, won, err := github.Claim(ctx, pool, repository, github.CacheKey(readKey))
			if err != nil {
				releaseSnippetClaim(ctx, pool, claim)
				return snippetFile{}, err
			}
			if !won {
				if err := c.waitForClaim(ctx, readKey); err != nil {
					return snippetFile{}, err
				}
				continue
			}
			if f, held, err := load(); held || err != nil {
				releaseSnippetClaim(ctx, pool, claim)
				return f, err
			}
			a, err = github.Authority(ctx, pool, repository, reader)
			if err != nil {
				releaseSnippetClaim(ctx, pool, claim)
				return snippetFile{}, err
			}
			credential := as
			if credential.GitHubUserID() == 0 {
				token, tokenErr := app.RepositoryToken(ctx, owner, name)
				if tokenErr != nil {
					releaseSnippetClaim(ctx, pool, claim)
					return snippetFile{}, tokenErr
				}
				credential = githubapp.InstallationCredential(token)
			}
			found, fetchErr := app.FileAtRefs(ctx, credential, owner, name, candidates)
			var limited *githubapp.RateLimitError
			if credential.GitHubUserID() != 0 && errors.As(fetchErr, &limited) {
				if token, tokenErr := app.RepositoryToken(ctx, owner, name); tokenErr == nil {
					credential = githubapp.InstallationCredential(token)
					found, fetchErr = app.FileAtRefs(ctx, credential, owner, name, candidates)
				}
			}
			publication := snippetPublication(claim, a.Generation, reader, credential, found.Repository, fetchErr)
			file := snippetFile{}
			if found.Commit != "" {
				file = snippetFile{commit: found.Commit, path: candidates[found.Candidate].Path, content: found.Content, resolvedAt: c.now()}
				confirmed := publication.Decision != nil && publication.Decision.Visibility != ""
				if fetchErr == nil || (confirmed && (errors.Is(fetchErr, notes.ErrFileTooLarge) || errors.Is(fetchErr, githubapp.ErrNotText))) {
					publication.Files = []github.File{{Commit: file.commit, Path: file.path, Content: file.content, Undrawable: fetchErr != nil}}
					if branchKey != "" {
						publication.Blob, publication.ResolvedAt = blob, file.resolvedAt
					}
				}
			}
			var missing *githubapp.NoFileError
			if errors.As(fetchErr, &missing) && publication.Decision != nil && publication.Decision.Visibility != "" {
				for _, f := range missing.Missing {
					publication.Files = append(publication.Files, github.File{Commit: f.Commit, Path: f.Path, Undrawable: true})
				}
			}
			published, err := github.Publish(ctx, pool, claim, publication)
			if err != nil {
				releaseSnippetClaim(ctx, pool, claim)
				return snippetFile{}, err
			}
			if !published {
				continue
			}
			if fetchErr != nil {
				if errors.Is(fetchErr, notes.ErrFileTooLarge) || errors.Is(fetchErr, githubapp.ErrNotText) {
					if publication.Decision == nil || publication.Decision.Visibility == "" {
						file = snippetFile{}
					}
					return file, errSnippetUndrawable
				}
				return snippetFile{}, fetchErr
			}
			return file, nil
		}
	})
}

const snippetReleaseBound = 2 * time.Second

func releaseSnippetClaim(ctx context.Context, pool *store.Pool, claim github.ReadClaim) {
	releasing, cancel := context.WithTimeout(context.WithoutCancel(ctx), snippetReleaseBound)
	defer cancel()
	_ = github.Release(releasing, pool, claim)
}

func (c *snippetFiles) keepBranch(key string, answer snippetBranch) {
	if _, held := c.branches[key]; !held && len(c.branches) >= github.SnippetBranchesMax {
		for kept, old := range c.branches {
			if answer.at.Sub(old.at) >= github.SnippetBranchFresh {
				delete(c.branches, kept)
			}
		}
		for kept := range c.branches {
			if len(c.branches) < github.SnippetBranchesMax {
				break
			}
			delete(c.branches, kept)
		}
	}
	c.branches[key] = answer
}

func (c *snippetFiles) shared(
	ctx context.Context,
	key string,
	kept func() (snippetFile, bool, error),
	keep func(snippetFile, error),
	fetch func(context.Context) (snippetFile, error),
) (snippetFile, error) {
	look := func() (snippetFile, bool, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		return kept()
	}
	if file, held, err := look(); held {
		return file, err
	}
	if err := ctx.Err(); err != nil {
		return snippetFile{}, err
	}
	read := c.reads.DoChan(key, func() (any, error) {
		if file, held, err := look(); held {
			return file, err
		}
		if !c.running.Begin(1) {
			return snippetFile{}, c.shuttingDown
		}
		defer c.running.Done()
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), github.SnippetReadTimeout)
		defer cancel()
		stopAtExit := c.onContextEnd(c.exit, cancel)
		defer stopAtExit()
		var file snippetFile
		err := c.exit.Err()
		if err == nil {
			file, err = fetch(readCtx)
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		keep(file, err)
		return file, err
	})
	select {
	case <-ctx.Done():
		return snippetFile{}, ctx.Err()
	case answer := <-read:
		return answer.Val.(snippetFile), answer.Err
	}
}
