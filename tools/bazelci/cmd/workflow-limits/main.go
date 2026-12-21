// Command workflow-limits refuses each workflow file of a directory that GitHub could refuse.
//
//	workflow-limits <directory>
//
// GitHub starts no run for a workflow file above 500,000 bytes or one that calls more than 50
// unique reusable workflows, and shows no job and no error for it; it refuses as well a file that
// is not one valid YAML document, writes a mapping key as an alias, or holds two keys of a mapping
// equal when upper-cased. This check refuses each of those, and holds the size to 64,000 bytes and
// the calls to 45 workflows, so that no one edit crosses GitHub's limits unseen. A refusal past
// one of GitHub's own limits names that limit too.
//
// The workflow files are the directory's .yaml and .yml files. A file's calls are its jobs' uses:
// and, nested, those of each local workflow they call; a value written as an alias (*name) is read
// as the value it names, as GitHub reads it. A local call (./.github/workflows/x.yaml) names its
// file from the repository root, two directories above the directory; another repository's
// workflow counts as one call.
//
// Exit codes: 0 no refusal, 1 a refusal, 2 a usage error or a write to standard output or standard
// error that fails. Each refusal is a line of standard output that names its file.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	byteLimit       = 64_000
	githubByteLimit = 500_000
	callLimit       = 45
	githubCallLimit = 50
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

type printer struct {
	w   io.Writer
	err error
}

func (p *printer) printf(format string, args ...any) {
	if p.err != nil {
		return
	}
	_, p.err = fmt.Fprintf(p.w, format, args...)
}

func run(args []string, stdout, stderr io.Writer) int {
	out, errs := &printer{w: stdout}, &printer{w: stderr}
	status := limits(args, out, errs)
	if out.err != nil {
		errs.printf("workflow-limits: %v\n", out.err)
		return 2
	}
	if errs.err != nil {
		return 2
	}
	return status
}

func limits(args []string, stdout, stderr *printer) int {
	if len(args) != 1 {
		stderr.printf("usage: workflow-limits <directory>\n")
		return 2
	}
	dir := args[0]
	entries, err := os.ReadDir(dir)
	if err != nil {
		stderr.printf("workflow-limits: %v\n", err)
		return 2
	}
	var paths []string
	for _, entry := range entries {
		if ext := filepath.Ext(entry.Name()); !entry.IsDir() && (ext == ".yaml" || ext == ".yml") {
			paths = append(paths, filepath.Join(dir, entry.Name()))
		}
	}
	if len(paths) == 0 {
		stderr.printf("workflow-limits: %s holds no .yaml or .yml file\n", dir)
		return 2
	}
	c := checker{root: filepath.Join(dir, "..", ".."), files: map[string]*file{}}
	refused := false
	for _, path := range paths {
		for _, refusal := range c.check(path) {
			stdout.printf("%s: %s\n", path, refusal)
			refused = true
		}
	}
	if refused {
		return 1
	}
	stdout.printf("%d workflow files under %s are within %d bytes, one valid YAML document each with no mapping key written as an alias and no two keys of a mapping equal when upper-cased, and call at most %d unique reusable workflows\n", len(paths), dir, byteLimit, callLimit)
	return 0
}

type file struct {
	size int
	doc  *yaml.Node
	err  error
}

type checker struct {
	root  string
	files map[string]*file
}

func (c *checker) load(path string) *file {
	if f, ok := c.files[path]; ok {
		return f
	}
	f := &file{}
	data, err := os.ReadFile(path)
	if err == nil {
		f.doc, err = document(data)
	}
	f.size, f.err = len(data), err
	c.files[path] = f
	return f
}

// document is the one YAML document of data; an empty file is one empty document.
func document(data []byte) (*yaml.Node, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	doc := &yaml.Node{}
	if err := decoder.Decode(doc); errors.Is(err, io.EOF) {
		return doc, nil
	} else if err != nil {
		return nil, fmt.Errorf("not valid YAML: %w", err)
	}
	switch err := decoder.Decode(&yaml.Node{}); {
	case errors.Is(err, io.EOF):
		return doc, nil
	case err != nil:
		return nil, fmt.Errorf("not valid YAML: %w", err)
	default:
		return nil, errors.New("holds a second YAML document, and GitHub reads a workflow file as one document")
	}
}

func (c *checker) check(path string) []string {
	f := c.load(path)
	var refusals []string
	if f.size > githubByteLimit {
		refusals = append(refusals, fmt.Sprintf("%d bytes, above GitHub's limit of %d bytes, past which GitHub starts no run, and above this check's limit of %d bytes", f.size, githubByteLimit, byteLimit))
	} else if f.size > byteLimit {
		refusals = append(refusals, fmt.Sprintf("%d bytes, above this check's limit of %d bytes", f.size, byteLimit))
	}
	if f.err != nil {
		return append(refusals, f.err.Error())
	}
	refusals = append(refusals, badKeys(f.doc)...)
	if called := c.callees(path); len(called) > githubCallLimit {
		refusals = append(refusals, fmt.Sprintf("calls %d unique reusable workflows, above GitHub's limit of %d, past which GitHub starts no run, and above this check's limit of %d: %s", len(called), githubCallLimit, callLimit, strings.Join(called, ", ")))
	} else if len(called) > callLimit {
		refusals = append(refusals, fmt.Sprintf("calls %d unique reusable workflows, above this check's limit of %d: %s", len(called), callLimit, strings.Join(called, ", ")))
	}
	return refusals
}

// badKeys names each mapping key written as an alias, which GitHub's parser cannot read, and each
// key equal, when upper-cased, to an earlier key of its mapping: GitHub reads a mapping's keys
// without regard to case and refuses the file.
func badKeys(node *yaml.Node) []string {
	var found []string
	if node.Kind == yaml.MappingNode {
		first := map[string]*yaml.Node{}
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			if key.Kind == yaml.AliasNode {
				found = append(found, fmt.Sprintf("line %d: the key *%s is an alias, and GitHub cannot read a mapping key written as an alias", key.Line, key.Value))
			}
			if key.Kind != yaml.ScalarNode {
				continue
			}
			upper := strings.ToUpper(key.Value)
			if earlier, ok := first[upper]; ok {
				found = append(found, fmt.Sprintf("line %d: the key %q is the key %q of line %d when upper-cased, and GitHub refuses a mapping with two such keys", key.Line, key.Value, earlier.Value, earlier.Line))
			} else {
				first[upper] = key
			}
		}
	}
	for _, child := range node.Content {
		found = append(found, badKeys(child)...)
	}
	return found
}

// callees returns each reusable workflow that the file at start reaches, once however many jobs
// call it and however deep the calls that reach it, as GitHub counts them.
func (c *checker) callees(start string) []string {
	called := map[string]bool{}
	queue := []string{start}
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		for _, uses := range jobCalls(c.load(next).doc) {
			name, local := strings.CutPrefix(uses, "./")
			path := filepath.Join(c.root, name)
			if called[uses] || (local && path == start) {
				continue
			}
			called[uses] = true
			if local {
				queue = append(queue, path)
			}
		}
	}
	names := make([]string, 0, len(called))
	for uses := range called {
		names = append(names, uses)
	}
	slices.Sort(names)
	return names
}

// jobCalls returns the uses: of each job of a workflow, the reusable workflows it calls; a step's
// uses: names an action, which GitHub does not count.
func jobCalls(doc *yaml.Node) []string {
	jobs := value(doc, "jobs")
	if jobs == nil || jobs.Kind != yaml.MappingNode {
		return nil
	}
	var calls []string
	for i := 1; i < len(jobs.Content); i += 2 {
		if uses := value(jobs.Content[i], "uses"); uses != nil && uses.Kind == yaml.ScalarNode && strings.TrimSpace(uses.Value) != "" {
			calls = append(calls, strings.TrimSpace(uses.Value))
		}
	}
	return calls
}

// value is the value of key in the mapping node, each written as an alias read as the node it
// names. The parser gives an anchor to no alias, so one step reaches that node, and a lookup
// reads no deeper than the key it asks for, so an anchor whose value holds its own alias ends.
func value(node *yaml.Node, key string) *yaml.Node {
	if node != nil && node.Kind == yaml.DocumentNode && len(node.Content) == 1 {
		node = node.Content[0]
	}
	node = unalias(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return unalias(node.Content[i+1])
		}
	}
	return nil
}

func unalias(node *yaml.Node) *yaml.Node {
	if node != nil && node.Kind == yaml.AliasNode {
		return node.Alias
	}
	return node
}
