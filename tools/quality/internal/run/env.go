package run

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
)

// DefaultDeadline is the time one tool may take on one side, unless Env.Deadlines names the tool.
const DefaultDeadline = 6 * time.Minute

// GolangciDeadline is the time golangci-lint may take on one side. The base side runs first on a
// CI runner: it builds golangci-lint, and analyses every package the change's packages import
// while golangci-lint's own cache is still empty, which on a change to Envoy's larger packages
// takes longer than DefaultDeadline: 7m01s at most over three CI runs of a change to six packages
// of packages/envoy/internal/dispatch, times 1.15, rounded up to the minute.
const GolangciDeadline = 9 * time.Minute

// DefaultCache is the directory the report installs its tools into: QUALITY_CACHE, else
// $RUNNER_TEMP/quality-cache on a GitHub runner, else legion-quality in the user's cache
// directory ($XDG_CACHE_HOME, else $HOME/.cache). It is "" when none of them is set.
func DefaultCache() string {
	if dir := os.Getenv("QUALITY_CACHE"); dir != "" {
		return dir
	}
	if dir := os.Getenv("RUNNER_TEMP"); dir != "" {
		return filepath.Join(dir, "quality-cache")
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "legion-quality")
}

// NewEnv is the Env of one report over the commits base and head of repo. BaseRoot is "": the
// caller sets it once it has made the base worktree, and HeadRoot is repo until the caller sets
// the head's own tree. ConfigSource copies each base configuration file under temp, and the head
// commit's copy where the base holds none; Classes reads each side's classes from that side's
// commit (git check-attr --source), each path once, so the checked-out tree decides nothing.
// The report's ctx bounds later Git reads by Classes and ConfigSource as well as revision lookup,
// until Narrow gives those reads a narrower context.
func NewEnv(ctx context.Context, repo, base, head, temp, cache string) (Env, error) {
	return newEnv(ctx, repo, base, head, temp, cache, census.ClassifyAt)
}

// classifier is census.ClassifyAt's shape: each path's class at the tree-ish source of repo.
type classifier func(ctx context.Context, repo, source string, paths []string) (map[string]string, error)

func newEnv(ctx context.Context, repo, base, head, temp, cache string, classify classifier) (Env, error) {
	if temp == "" {
		return Env{}, errors.New("no temporary directory")
	}
	if cache == "" {
		return Env{}, errors.New("no cache directory: set QUALITY_CACHE")
	}
	var err error
	for _, dir := range []*string{&repo, &temp, &cache} {
		if *dir, err = filepath.Abs(*dir); err != nil {
			return Env{}, err
		}
	}
	baseSHA, err := gitx.Commit(ctx, repo, base)
	if err != nil {
		return Env{}, err
	}
	headSHA, err := gitx.Commit(ctx, repo, head)
	if err != nil {
		return Env{}, err
	}
	reads := &readContext{ctx: ctx}
	classes := &classMemo{
		ctx:      reads,
		repo:     repo,
		sources:  map[string]string{"base": baseSHA, "head": headSHA},
		classify: classify,
		known:    map[string]map[string]string{"base": {}, "head": {}},
	}
	configs := &configStore{ctx: reads, repo: repo, base: baseSHA, head: headSHA, dir: filepath.Join(temp, "config"), read: map[string]configAnswer{}}
	return Env{
		Repo: repo, HeadRoot: repo,
		Base: baseSHA, Head: headSHA,
		Temp: temp, Cache: cache,
		Classes:      classes.classes,
		ConfigSource: configs.source,
		Narrow:       reads.narrow,
		Deadline:     DefaultDeadline,
		Deadlines:    map[string]time.Duration{census.Golangci: GolangciDeadline},
	}, nil
}

// readContext is the context Classes' and ConfigSource's Git reads take: the report's, until Narrow
// gives them a narrower one. Each read takes it as it starts, so once the narrower context has
// ended no read starts, with no window in which a read still takes the report's context.
type readContext struct {
	mu  sync.Mutex
	ctx context.Context
}

func (r *readContext) get() context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ctx
}

func (r *readContext) narrow(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ctx = ctx
}

// classMemo answers each side's classes from one git check-attr per batch of paths it has not
// seen, and keeps every answer. Env.Classes takes no context, so each batch takes the read context.
type classMemo struct {
	ctx      *readContext
	repo     string
	sources  map[string]string
	classify classifier

	mu    sync.Mutex
	known map[string]map[string]string
}

func (m *classMemo) classes(side string, paths []string) (map[string]string, error) {
	source, ok := m.sources[side]
	if !ok {
		return nil, fmt.Errorf("no side %q: the sides are base and head", side)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	known := m.known[side]
	var missing []string
	asked := make(map[string]bool)
	for _, p := range paths {
		if _, ok := known[p]; !ok && !asked[p] {
			asked[p] = true
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		got, err := m.classify(m.ctx.get(), m.repo, source, missing)
		if err != nil {
			return nil, err
		}
		for p, class := range got {
			known[p] = class
		}
	}
	out := make(map[string]string, len(paths))
	for _, p := range paths {
		out[p] = known[p]
	}
	return out, nil
}

// configStore copies each configuration file from the base commit into dir/base once, and the
// head commit's copy into dir/head where the base holds none.
type configStore struct {
	ctx                   *readContext
	repo, base, head, dir string

	mu   sync.Mutex
	read map[string]configAnswer
}

type configAnswer struct {
	path     string
	headCopy bool
	err      error
}

func (s *configStore) source(name string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.read[name]
	if !ok {
		a = s.copy(name)
		s.read[name] = a
	}
	return a.path, a.headCopy, a.err
}

func (s *configStore) copy(name string) configAnswer {
	local := filepath.FromSlash(name)
	if !filepath.IsLocal(local) {
		return configAnswer{err: fmt.Errorf("the configuration file %q is not a path inside the repository", name)}
	}
	for _, side := range []struct {
		name, rev string
	}{{"base", s.base}, {"head", s.head}} {
		blobs, err := gitx.Blobs(s.ctx.get(), s.repo, side.rev, []string{name})
		if err != nil {
			return configAnswer{err: err}
		}
		content, ok := blobs[name]
		if !ok {
			continue
		}
		p := filepath.Join(s.dir, side.name, local)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return configAnswer{err: err}
		}
		if err := os.WriteFile(p, content, 0o644); err != nil {
			return configAnswer{err: err}
		}
		return configAnswer{path: p, headCopy: side.name == "head"}
	}
	return configAnswer{err: fmt.Errorf("the configuration file %s is in neither the base nor the head", name)}
}
