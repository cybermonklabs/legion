package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/report"
	"github.com/cybermonklabs/legion/tools/models/internal/selection"
	"github.com/cybermonklabs/legion/tools/models/internal/verdict"
)

// NeedsRunNumber reports whether the selected run checks any generated families.
func NeedsRunNumber(models []selection.Model, depth string) bool {
	return slices.ContainsFunc(models, func(m selection.Model) bool {
		return m.RunsFamilies(depth)
	})
}

func ParseRunNumber(explicit bool, value string) (uint64, error) {
	if !explicit {
		value = os.Getenv("GITHUB_RUN_NUMBER")
		if value == "" {
			return 0, &selection.Error{Message: "run: deep input families need --run-number or GITHUB_RUN_NUMBER"}
		}
	}
	n, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0, &selection.Error{Message: "run: expected a nonnegative integer for --run-number or GITHUB_RUN_NUMBER"}
	}
	return n, nil
}

func (s *session) families(ctx context.Context, m selection.Model, q *search) error {
	if err := interruptErr(ctx); err != nil {
		return err
	}
	if !m.RunsFamilies(s.options.Depth) {
		return nil
	}
	if q == nil {
		var err error
		q, err = s.newSearch(ctx, m.Model, "exhaustive", manifest.Search{})
		if err != nil {
			return err
		}
	}
	var holds []manifest.Property
	for _, p := range m.Properties {
		if selection.FamilyHold(p) {
			holds = append(holds, p)
		}
	}
	for _, in := range m.Inputs {
		if err := interruptErr(ctx); err != nil {
			return err
		}
		if in.Family != "" {
			row, err := q.family(ctx, in, holds)
			if err != nil {
				return err
			}
			if err := interruptErr(ctx); err != nil {
				return err
			}
			s.record(row)
		}
	}
	return nil
}

func (q *search) family(ctx context.Context, in manifest.Input, holds []manifest.Property) (row report.Row, err error) {
	shard := int(q.options.RunNumber % uint64(in.Shards))
	shardText := strconv.Itoa(shard)
	path := filepath.Clean(strings.Replace(in.Path, manifest.ShardToken, shardText, 1))
	module := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	row = report.Row{Model: q.model.ID, Stage: q.stage, Family: in.Family, Shard: shard, Shards: in.Shards, Backend: q.backend,
		Bounds: q.limits + " timeout=" + in.Timeout + " main=" + path + " module=" + module}
	if detail := limitDetail(ctx, ""); detail != "" {
		row.Verdict = noResult(detail)
		return row, nil
	}
	if q.unavailable() {
		row.Verdict = familyJavaRequired()
		return row, nil
	}
	var generate checker.Output
	start := time.Now()
	ctx, meter := metered(ctx)
	defer func() {
		row.Elapsed = checker.Elapsed(generate, checker.Output{Elapsed: row.Elapsed})
		q.time(q.model.ID, fmt.Sprintf("exhaustive family %s shard %d/%d", in.Family, shard, in.Shards), row.Bounds, row.Elapsed, meter.usage(since(start)))
	}()
	fail := func(err error) (report.Row, error) {
		row.Verdict = noResult(limitDetail(ctx, manifest.OneLine(err.Error())))
		return row, nil
	}
	paths := []string{path}
	args := slices.Clone(in.Generate)
	repoProgram := len(args) != 0 && !manifest.GeneratorIsTool(q.Root, args[0])
	for i := range args {
		if i != 0 {
			args[i] = strings.ReplaceAll(args[i], manifest.ShardToken, shardText)
		}
		// The generator's literal file arguments can live outside the model directory.
		if (i != 0 || repoProgram) && manifest.RelativePath(args[i]) && manifest.RegularFile(filepath.Join(q.Root, args[i])) {
			paths = append(paths, args[i])
		}
	}
	tree, err := q.tree(ctx, q.model, treeOptions{extra: paths})
	if err != nil {
		if interrupted := interruptErr(ctx); interrupted != nil {
			return row, interrupted
		}
		return fail(err)
	}
	defer q.removeTree(tree)
	root, err := os.OpenRoot(tree)
	if err != nil {
		return fail(err)
	}
	defer root.Close()
	limit, _ := time.ParseDuration(in.Timeout) // The manifest validates the duration.
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	defer func() {
		if detail := limitDetail(ctx, ""); detail != "" {
			row.Verdict = noResult(detail)
		} else if ctx.Err() == context.DeadlineExceeded {
			row.Verdict = noResult("family timed out after " + in.Timeout)
		}
	}()
	if len(args) != 0 {
		// A generator must create this shard, even if the copy contains a committed one.
		if info, err := root.Lstat(path); err == nil && !info.IsDir() {
			if err := root.Remove(path); err != nil {
				return fail(err)
			}
		}
		if repoProgram {
			args[0] = filepath.Join(tree, args[0])
		}
		generate = q.session.capture(ctx, checker.Command{Args: args, Dir: tree, Env: q.env, Timeout: limit})
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		if generate.Incomplete() || generate.Code != 0 {
			row.Verdict = verdict.Unavailable(generate, fmt.Sprintf("generator failed (exit %d)", generate.Code))
			return row, nil
		}
	}
	info, err := root.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return fail(fmt.Errorf("missing shard file: %s", path))
	}
	main := filepath.Join(tree, path)
	if err := manifest.CheckShardModule(main, module, holds); err != nil {
		return fail(err)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	c := check{flags: groupedFlags([]string{"--invariants"}, holds), tlc: holdCheck(holds)}
	// A shard's own module is the main module of its one run, which transpiles the shard alone.
	out, _ := q.capture(ctx, tree, main, module, c, in.Timeout, limit)
	row.Verdict, row.Elapsed = verdict.FamilyHolds(out, holds), out.Elapsed
	return row, nil
}

func familyJavaRequired() verdict.Verdict {
	return verdict.Verdict{Status: verdict.NotRun, Detail: "families run with MODELS_JAVA=1 in " + selection.FamilyCIRoute}
}
