package replay

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

const (
	answerQuestionsPerRequest = 64
	defaultAnswerRequests     = 4
)

// Answers holds the conflict worker's answers to a Needed file (or one shard of it), grouped by
// base. Commit is the 40-hex cybermonklabs/legion commit of the build whose conflict method gave
// the answers, Method is that method's conflicts.MethodVersion, and Shard is the shard answered
// ("" for all), as Shard.String() prints it.
type Answers struct {
	Repo   string
	Commit string
	Method int
	Shard  string
	Bases  []AnsweredBase
}

// AnsweredBase holds the conflict and forward-merge answers at one base commit.
type AnsweredBase struct {
	Base    string
	Answers []conflicts.Answer
	Pairs   []conflicts.ForwardMergeAnswer
}

// Validate refuses a malformed Answers with a sentence naming the field at fault.
func (a *Answers) Validate() error {
	if a == nil {
		return errors.New("answers is nil")
	}
	if err := conflicts.CheckRepo(a.Repo); err != nil {
		return fmt.Errorf("answers Repo %q: %w", a.Repo, err)
	}
	if !shaPattern.MatchString(a.Commit) {
		return fmt.Errorf("answers Commit %q is not a full commit SHA (40 lowercase hex digits)", a.Commit)
	}
	if a.Method <= 0 {
		return fmt.Errorf("answers Method is %d, must be positive", a.Method)
	}
	if _, err := ParseShard(a.Shard); err != nil {
		return fmt.Errorf("answers Shard %q: %w", a.Shard, err)
	}
	bases := map[string]int{}
	for i, b := range a.Bases {
		field := fmt.Sprintf("Bases[%d]", i)
		if err := sha(field+".Base", b.Base); err != nil {
			return err
		}
		if earlier, seen := bases[b.Base]; seen {
			return fmt.Errorf("answers %s.Base repeats the base of Bases[%d]", field, earlier)
		}
		bases[b.Base] = i
		for k, ans := range b.Answers {
			aField := fmt.Sprintf("%s.Answers[%d]", field, k)
			if ans.Question.Below != "" {
				if err := sha(aField+".Question.Below", ans.Question.Below); err != nil {
					return err
				}
			}
			if err := sha(aField+".Question.Head", ans.Question.Head); err != nil {
				return err
			}
			if err := sha(aField+".Question.Protected", ans.Question.Protected); err != nil {
				return err
			}
			switch ans.Verdict {
			case conflicts.VerdictClean, conflicts.VerdictConflict, conflicts.VerdictChangeConflictsBase, conflicts.VerdictError:
			default:
				return fmt.Errorf("answers %s.Verdict %q is none of clean, conflict, change_conflicts_base and error", aField, ans.Verdict)
			}
		}
		for k, p := range b.Pairs {
			pField := fmt.Sprintf("%s.Pairs[%d]", field, k)
			if err := sha(pField+".Pair.From", p.Pair.From); err != nil {
				return err
			}
			if err := sha(pField+".Pair.To", p.Pair.To); err != nil {
				return err
			}
		}
	}
	return nil
}

// ReadAnswers reads the Answers at path, gunzipping it where the name ends in .gz, and validates it.
func ReadAnswers(path string) (*Answers, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var reader io.Reader = file
	if strings.HasSuffix(path, ".gz") {
		unzipped, err := gzip.NewReader(file)
		if err != nil {
			return nil, fmt.Errorf("read answers %s: %w", path, err)
		}
		defer unzipped.Close()
		reader = unzipped
	}
	a, err := DecodeAnswers(reader)
	if err != nil {
		return nil, fmt.Errorf("read answers %s: %w", path, err)
	}
	return a, nil
}

// DecodeAnswers decodes one Answers from r and validates it.
func DecodeAnswers(r io.Reader) (*Answers, error) {
	a := &Answers{}
	decoder := json.NewDecoder(r)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(a); err != nil {
		return nil, err
	}
	if err := a.Validate(); err != nil {
		return nil, err
	}
	return a, nil
}

// WriteAnswers writes a to path as JSON, gzipped where the name ends in .gz.
func WriteAnswers(path string, a *Answers) (err error) {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if !strings.HasSuffix(path, ".gz") {
		return EncodeAnswers(file, a)
	}
	zipped := gzip.NewWriter(file)
	if err := EncodeAnswers(zipped, a); err != nil {
		return err
	}
	return zipped.Close()
}

// EncodeAnswers encodes a to w as JSON.
func EncodeAnswers(w io.Writer, a *Answers) error {
	return json.NewEncoder(w).Encode(a)
}

// Shard selects a slice of a Needed's bases: the zero Shard (Total == 0, Index == 0) or Total == 1
// takes every base; otherwise it takes the bases whose index modulo Total is Index.
type Shard struct {
	Index int
	Total int
}

// Validate checks that s is either the zero Shard or satisfies 0 <= Index < Total.
func (s Shard) Validate() error {
	if s.Total == 0 && s.Index == 0 {
		return nil
	}
	if s.Total <= 0 || s.Index < 0 || s.Index >= s.Total {
		return fmt.Errorf("invalid shard %d/%d: want 0 <= index < total with total > 0", s.Index, s.Total)
	}
	return nil
}

// Includes is whether base index i belongs to shard s.
func (s Shard) Includes(i int) bool {
	if s.Total <= 1 {
		return true
	}
	return i%s.Total == s.Index
}

// String formats s as "i/n" (or "" for the zero Shard).
func (s Shard) String() string {
	if s.Total == 0 && s.Index == 0 {
		return ""
	}
	return fmt.Sprintf("%d/%d", s.Index, s.Total)
}

// ParseShard parses "i/n" (or "" for the zero Shard).
func ParseShard(raw string) (Shard, error) {
	if raw == "" {
		return Shard{}, nil
	}
	left, right, ok := strings.Cut(raw, "/")
	if !ok {
		return Shard{}, fmt.Errorf("invalid shard %q: want i/n", raw)
	}
	index, err := strconv.Atoi(left)
	if err != nil {
		return Shard{}, fmt.Errorf("invalid shard %q: %w", raw, err)
	}
	total, err := strconv.Atoi(right)
	if err != nil {
		return Shard{}, fmt.Errorf("invalid shard %q: %w", raw, err)
	}
	s := Shard{Index: index, Total: total}
	if err := s.Validate(); err != nil {
		return Shard{}, err
	}
	return s, nil
}

// AnswerOptions configures AnswerNeeded. Commit and exactly one of GitDir or Origin must be set.
type AnswerOptions struct {
	// Commit is the 40-hex cybermonklabs/legion commit of the build whose conflict method gives
	// the answers (required).
	Commit string
	// GitDir is a local git clone (bare, regular clone, or linked worktree) holding the commits.
	// AnswerNeeded serves it through a private bare repository in a temporary directory whose
	// objects/info/alternates points at GitDir's objects, with uploadpack.allowFilter and
	// uploadpack.allowAnySHA1InWant set only on that temporary repository's config. GitDir and
	// its config are never modified.
	GitDir string
	// Origin is a plain origin server URL (for example "https://github.com" for a public
	// repository, with no token, or a "file://..." origin root) passed directly to
	// conflicts.NewHandler.
	Origin string
	// Parallel is the maximum number of simultaneous git comparisons in the worker
	// (conflicts.NewHandler's parallel; <= 0 uses runtime.GOMAXPROCS(0)).
	Parallel int
	// Requests is the maximum number of concurrent 64-question /v1/conflicts requests at once
	// (<= 0 defaults to 4).
	Requests int
	// Shard selects which bases of needed to answer (the zero Shard answers all bases).
	Shard Shard
	// Log receives count- and timing-only progress logs; nil discards them.
	Log *slog.Logger
}

// AnswerNeeded runs the production conflict worker (conflicts.NewHandler) against either a
// private file:// origin built from opt.GitDir (without modifying opt.GitDir or copying its
// object store) or directly against opt.Origin, and answers every question and forward-merge pair
// of needed's selected shard.
//
// It refuses an empty or malformed opt.Commit before doing any work and records opt.Commit and
// opt.Shard in the returned Answers. It asks 64 questions per /v1/conflicts request with up to
// opt.Requests requests in flight at once, and asks forward-merge pairs through
// Client.ForwardMerges. Error answers returned by the worker (including for commits the clone
// lacks) are kept as given. Logs record counts and elapsed times only, never a commit, path or
// question.
func AnswerNeeded(ctx context.Context, needed *Needed, opt AnswerOptions) (*Answers, error) {
	if err := needed.Validate(); err != nil {
		return nil, err
	}
	if !shaPattern.MatchString(opt.Commit) {
		return nil, fmt.Errorf("answer options Commit %q is not a full commit SHA (40 lowercase hex digits)", opt.Commit)
	}
	if err := opt.Shard.Validate(); err != nil {
		return nil, err
	}
	if (opt.GitDir == "") == (opt.Origin == "") {
		return nil, errors.New("answer options must set exactly one of GitDir or Origin")
	}
	var objectsDir, originURL string
	var err error
	if opt.GitDir != "" {
		objectsDir, err = resolveGitObjectsDir(ctx, opt.GitDir)
		if err != nil {
			return nil, err
		}
	} else {
		originURL, err = validateOriginURL(opt.Origin)
		if err != nil {
			return nil, err
		}
	}
	log := opt.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	type indexedBase struct {
		index int
		base  NeededBase
	}
	var selected []indexedBase
	totalQuestions, totalPairs := 0, 0
	for i, b := range needed.Bases {
		if !opt.Shard.Includes(i) {
			continue
		}
		selected = append(selected, indexedBase{index: i, base: b})
		totalQuestions += len(b.Questions)
		totalPairs += len(b.Pairs)
	}

	start := time.Now()
	log.Info("replay: answer started",
		"bases", len(selected),
		"questions", totalQuestions,
		"pairs", totalPairs,
		"shard_index", opt.Shard.Index,
		"shard_total", opt.Shard.Total,
	)

	out := &Answers{
		Repo:   needed.Repo,
		Commit: opt.Commit,
		Method: conflicts.MethodVersion,
		Shard:  opt.Shard.String(),
		Bases:  make([]AnsweredBase, 0, len(selected)),
	}
	if len(selected) == 0 {
		log.Info("replay: answer finished",
			"bases", 0,
			"questions", 0,
			"pairs", 0,
			"errors", 0,
			"elapsed", time.Since(start),
		)
		return out, nil
	}

	tmpDir, err := os.MkdirTemp("", "merge-window-replay-answer-*")
	if err != nil {
		return nil, fmt.Errorf("make temporary directory for answer worker: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	if objectsDir != "" {
		originRoot, err := preparePrivateOrigin(ctx, tmpDir, needed.Repo, objectsDir)
		if err != nil {
			return nil, err
		}
		originURL = "file://" + originRoot
	}
	workerDir := filepath.Join(tmpDir, "worker")
	if err := os.MkdirAll(workerDir, 0o700); err != nil {
		return nil, fmt.Errorf("make worker directory: %w", err)
	}

	server := httptest.NewServer(conflicts.NewHandler(workerDir, originURL, opt.Parallel))
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())

	requests := opt.Requests
	if requests <= 0 {
		requests = defaultAnswerRequests
	}

	totalErrors := 0
	for _, item := range selected {
		baseStart := time.Now()
		answered, err := answerBase(ctx, client, needed.Repo, item.base, requests)
		if err != nil {
			return nil, err
		}
		baseErrors := 0
		for _, a := range answered.Answers {
			if a.Verdict == conflicts.VerdictError {
				baseErrors++
			}
		}
		for _, p := range answered.Pairs {
			if p.Error != "" {
				baseErrors++
			}
		}
		totalErrors += baseErrors
		out.Bases = append(out.Bases, answered)
		log.Info("replay: base answered",
			"base_index", item.index,
			"questions", len(answered.Answers),
			"pairs", len(answered.Pairs),
			"errors", baseErrors,
			"elapsed", time.Since(baseStart),
		)
	}

	log.Info("replay: answer finished",
		"bases", len(out.Bases),
		"questions", totalQuestions,
		"pairs", totalPairs,
		"errors", totalErrors,
		"elapsed", time.Since(start),
	)
	return out, nil
}

// answerBase asks client every conflict question of b in 64-question batches (up to requests at
// once) and every forward-merge pair through ForwardMerges, keeping error answers as given.
func answerBase(ctx context.Context, client *conflicts.Client, repo string, b NeededBase, requests int) (AnsweredBase, error) {
	out := AnsweredBase{Base: b.Base}
	if len(b.Questions) > 0 {
		answers := make([]conflicts.Answer, len(b.Questions))
		batchCtx, cancel := context.WithCancel(ctx)
		defer cancel()

		slots := make(chan struct{}, requests)
		var (
			wg       sync.WaitGroup
			errOnce  sync.Once
			firstErr error
		)
		offset := 0
		for batch := range slices.Chunk(b.Questions, answerQuestionsPerRequest) {
			start := offset
			offset += len(batch)
			select {
			case slots <- struct{}{}:
			case <-batchCtx.Done():
			}
			if batchCtx.Err() != nil {
				break
			}
			questions := batch
			wg.Go(func() {
				defer func() { <-slots }()
				res, err := client.Conflicts(batchCtx, conflicts.Request{
					Repo:      repo,
					Base:      b.Base,
					Questions: questions,
				})
				if err != nil {
					errOnce.Do(func() {
						firstErr = err
						cancel()
					})
					return
				}
				copy(answers[start:start+len(questions)], res.Answers)
			})
		}
		wg.Wait()
		if firstErr != nil {
			return AnsweredBase{}, firstErr
		}
		if err := ctx.Err(); err != nil {
			return AnsweredBase{}, err
		}
		out.Answers = answers
	}
	if len(b.Pairs) > 0 {
		res, err := client.ForwardMerges(ctx, conflicts.ForwardMergeRequest{
			Repo:  repo,
			Base:  b.Base,
			Pairs: b.Pairs,
		})
		if err != nil {
			return AnsweredBase{}, err
		}
		out.Pairs = res.Answers
	}
	return out, nil
}

// resolveGitObjectsDir resolves gitDir (a bare clone, a regular clone, or a linked worktree) to
// its absolute objects directory without modifying gitDir.
func resolveGitObjectsDir(ctx context.Context, gitDir string) (string, error) {
	if gitDir == "" {
		return "", errors.New("gitDir is empty")
	}
	absDir, err := filepath.Abs(gitDir)
	if err != nil {
		return "", fmt.Errorf("resolve gitDir: %w", err)
	}
	info, err := os.Stat(absDir)
	if err != nil {
		return "", fmt.Errorf("stat gitDir: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("gitDir is not a directory")
	}
	out, err := runCleanGit(ctx, absDir, "", "rev-parse", "--git-common-dir")
	if err != nil {
		return "", fmt.Errorf("read git common dir: %w", err)
	}
	common := strings.TrimSpace(string(out))
	if !filepath.IsAbs(common) {
		common = filepath.Join(absDir, common)
	}
	common = filepath.Clean(common)
	objectsDir := filepath.Join(common, "objects")
	objInfo, err := os.Stat(objectsDir)
	if err != nil || !objInfo.IsDir() {
		return "", fmt.Errorf("git repository lacks an objects directory")
	}
	if strings.ContainsAny(objectsDir, "\r\n") {
		return "", fmt.Errorf("git objects path contains a newline")
	}
	return objectsDir, nil
}

// preparePrivateOrigin creates a private bare repository at <tmpDir>/origin/<owner>/<name>.git
// whose objects/info/alternates points to objectsDir and whose own config sets
// uploadpack.allowFilter and uploadpack.allowAnySHA1InWant, leaving gitDir untouched.
func preparePrivateOrigin(ctx context.Context, tmpDir, repo, objectsDir string) (string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return "", fmt.Errorf("invalid repo %q", repo)
	}
	homeDir := filepath.Join(tmpDir, "home")
	originRoot := filepath.Join(tmpDir, "origin")
	originRepo := filepath.Join(originRoot, owner, name+".git")
	for _, dir := range []string{homeDir, filepath.Dir(originRepo)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", fmt.Errorf("prepare private origin directories: %w", err)
		}
	}
	if _, err := runCleanGit(ctx, filepath.Dir(originRepo), homeDir, "init", "-q", "--bare", originRepo); err != nil {
		return "", fmt.Errorf("init private origin: %w", err)
	}
	if _, err := runCleanGit(ctx, originRepo, homeDir, "config", "uploadpack.allowFilter", "true"); err != nil {
		return "", fmt.Errorf("configure private origin uploadpack.allowFilter: %w", err)
	}
	if _, err := runCleanGit(ctx, originRepo, homeDir, "config", "uploadpack.allowAnySHA1InWant", "true"); err != nil {
		return "", fmt.Errorf("configure private origin uploadpack.allowAnySHA1InWant: %w", err)
	}
	alternates := filepath.Join(originRepo, "objects", "info", "alternates")
	if err := os.MkdirAll(filepath.Dir(alternates), 0o700); err != nil {
		return "", fmt.Errorf("prepare private origin alternates dir: %w", err)
	}
	line := objectsDir
	if strings.HasPrefix(line, "\"") || strings.HasPrefix(line, "#") || strings.ContainsAny(line, "\"\\") {
		line = strconv.Quote(line)
	}
	if err := os.WriteFile(alternates, []byte(line+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("write private origin alternates: %w", err)
	}
	return originRoot, nil
}

// runCleanGit runs git in dir with no system or global configuration. As the conflict worker's own
// git does (conflicts' gitRunner.execute), it gives git no variable of this process: exec finds
// git on this process's PATH, and git finds its own helpers through its exec path.
func runCleanGit(ctx context.Context, dir, home string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	env := []string{
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ATTR_NOSYSTEM=1",
		"LC_ALL=C",
	}
	if home != "" {
		env = append(env, "HOME="+home, "XDG_CONFIG_HOME="+home)
	}
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return stdout.Bytes(), fmt.Errorf("git %s: %w: %s", args[0], err, msg)
		}
		return stdout.Bytes(), fmt.Errorf("git %s: %w", args[0], err)
	}
	return stdout.Bytes(), nil
}

// validateOriginURL validates an explicit Origin URL (https:// or file://) for conflicts.NewHandler
// and trims any trailing slash so origin + "/" + repo + ".git" is well-formed.
func validateOriginURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid Origin URL: %w", err)
	}
	switch u.Scheme {
	case "https":
		if u.Host == "" {
			return "", fmt.Errorf("Origin URL %q has no host", raw)
		}
	case "file":
		if u.Path == "" {
			return "", fmt.Errorf("Origin URL %q has no path", raw)
		}
	default:
		return "", fmt.Errorf("Origin URL %q must use https:// or file://", raw)
	}
	return strings.TrimRight(raw, "/"), nil
}
