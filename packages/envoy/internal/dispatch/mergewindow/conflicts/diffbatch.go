package conflicts

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
)

type gitBatch struct {
	input  *os.File
	output *io.PipeReader
	reader *bufio.Reader
	cancel context.CancelFunc
	done   chan struct{}
}

func (g *gitRunner) startBatch(ctx context.Context, args ...string) (*gitBatch, error) {
	stdin, input, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	output, stdout := io.Pipe()
	ctx, cancel := context.WithCancel(ctx)
	b := &gitBatch{input: input, output: output, reader: bufio.NewReader(output), cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(b.done)
		err := g.executeIO(ctx, stdin, stdout, true, args...)
		_ = stdin.Close()
		_ = stdout.CloseWithError(err)
	}()
	return b, nil
}

func (b *gitBatch) end() {
	if b == nil {
		return
	}
	_ = b.input.Close()
	_, _ = io.Copy(io.Discard, b.reader)
	b.stop()
}

func (b *gitBatch) stop() {
	if b == nil {
		return
	}
	b.cancel()
	_ = b.input.Close()
	_ = b.output.Close()
	<-b.done
}

type exactDiffBatch struct {
	g       *gitRunner
	ctx     context.Context
	objects *gitBatch
	diffs   *gitBatch
	trees   map[string]string
	failed  bool
}

func (b *exactDiffBatch) close() {
	if b.failed || b.ctx.Err() != nil {
		b.diffs.stop()
		b.objects.stop()
		return
	}
	b.diffs.end()
	b.objects.end()
}

func (b *exactDiffBatch) diff(parent, tree string) ([]diffTreeEntry, error) {
	if b.failed {
		return b.g.diffTreeRaw(b.ctx, parent, tree)
	}
	if parent == tree {
		return nil, nil
	}
	entries, err := b.read(parent, tree)
	if err != nil {
		b.failed = true
		b.close()
		if ctxErr := b.ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("git diff-tree --stdin %s %s: %w", parent, tree, err)
	}
	return entries, nil
}

func (b *exactDiffBatch) read(parent, tree string) ([]diffTreeEntry, error) {
	older, err := b.tree(parent)
	if err != nil {
		return nil, err
	}
	if b.diffs == nil {
		if b.diffs, err = b.g.startBatch(b.ctx, "diff-tree", "-r", "--no-renames", "--raw", "--no-abbrev", "-z", "--stdin"); err != nil {
			return nil, err
		}
	}
	pair := older + " " + tree + "\n"
	if _, err := io.WriteString(b.diffs.input, pair+"\n"); err != nil {
		return nil, err
	}
	return readDiffTreeFrame(b.diffs.reader, pair)
}

func (b *exactDiffBatch) tree(treeish string) (string, error) {
	if tree, ok := b.trees[treeish]; ok {
		return tree, nil
	}
	if b.objects == nil {
		var err error
		if b.objects, err = b.g.startBatch(b.ctx, "cat-file", "--batch-check=%(objectname) %(objecttype)"); err != nil {
			return "", err
		}
	}
	if _, err := io.WriteString(b.objects.input, treeish+"^{tree}\n"); err != nil {
		return "", err
	}
	line, err := b.objects.reader.ReadString('\n')
	if err != nil {
		return "", err
	}
	tree, kind, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
	if !ok || kind != "tree" || !shaRule.MatchString(tree) {
		return "", fmt.Errorf("git cat-file could not resolve tree %s", treeish)
	}
	b.trees[treeish] = tree
	return tree, nil
}

func readDiffTreeFrame(r *bufio.Reader, pair string) ([]diffTreeEntry, error) {
	header, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	if header != pair {
		return nil, fmt.Errorf("git diff-tree returned an unexpected tree pair %q", header)
	}
	var entries []diffTreeEntry
	for {
		first, err := r.ReadByte()
		if err != nil {
			return nil, err
		}
		if first == '\n' {
			return entries, nil
		}
		if first != ':' {
			return nil, fmt.Errorf("git diff-tree returned an unread header")
		}
		meta, err := r.ReadBytes(0)
		if err != nil {
			return nil, err
		}
		name, err := r.ReadBytes(0)
		if err != nil {
			return nil, err
		}
		entry, err := parseDiffTreeEntry(meta[:len(meta)-1], name[:len(name)-1])
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
}
