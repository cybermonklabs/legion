package main

import (
	"context"
	"errors"
	"fmt"
	"path"
	"reflect"
	"slices"
	"strings"

	"github.com/bazelbuild/buildtools/build"
	"gopkg.in/yaml.v3"
)

// uploadAction is the composite action the authorized measurement overlay adds to a job.
const uploadAction = "./.github/actions/go-test-events-upload"

// measurementFile is one file a measurement commit changes against its base, with the class the
// provider gives it: external-tag, upload-overlay or other, and why a file is other.
type measurementFile struct {
	Path   string `json:"path"`
	Class  string `json:"class"`
	Reason string `json:"reason,omitempty"`
}

// otherPaths names, in diff order, the files classified other, each with its reason.
func otherPaths(files []measurementFile) []string {
	var paths []string
	for _, f := range files {
		if f.Class == "other" {
			paths = append(paths, f.Path+" ("+f.Reason+")")
		}
	}
	return paths
}

// measurementFiles reads every file the measurement commit changes against base, with no rename
// or copy detection, and classifies each from its parsed contents at both commits. Only a
// modification of a regular, non-executable file keeps its kind; any other status, type or mode
// change is other.
func (r *sourceRepo) measurementFiles(ctx context.Context, base, commit string) ([]measurementFile, error) {
	for _, sha := range []string{base, commit} {
		if err := r.have(ctx, sha); err != nil {
			return nil, err
		}
	}
	out, err := r.git(ctx, "--git-dir="+r.dir, "diff-tree", "-r", "-z", "--raw", "--no-renames", "--no-abbrev", base, commit)
	if err != nil {
		return nil, err
	}
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(fields)%2 != 0 {
		return nil, errors.New("unexpected diff-tree output")
	}
	var files []measurementFile
	var blobs [][2]string // each file's base and measured blob, where its kind is read
	for i := 0; i+1 < len(fields); i += 2 {
		// ":<old mode> <new mode> <old blob> <new blob> <status>", then the path.
		meta := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(meta) != 5 {
			return nil, fmt.Errorf("unexpected diff-tree record %q", fields[i])
		}
		f := measurementFile{Path: fields[i+1], Class: "other"}
		switch oldMode, newMode, status := meta[0], meta[1], meta[4]; {
		case status != "M":
			f.Reason = "status " + status + ", not a modification"
		case oldMode != newMode:
			f.Reason = "mode " + oldMode + " becomes " + newMode
		case oldMode != "100644":
			f.Reason = "mode " + oldMode + ", not a regular file"
		case measuredKind(f.Path) == "":
			f.Reason = "neither a BUILD file nor a workflow"
		default:
			f.Class = ""
		}
		files = append(files, f)
		blobs = append(blobs, [2]string{meta[2], meta[3]})
	}
	var oids []string
	for i, f := range files {
		if f.Class == "" {
			oids = append(oids, blobs[i][0], blobs[i][1])
		}
	}
	if err := r.prefetch(ctx, oids); err != nil {
		return nil, err
	}
	var uploads []any
	for i := range files {
		f := &files[i]
		if f.Class != "" {
			continue
		}
		before, err := r.blob(ctx, blobs[i][0])
		if err != nil {
			return nil, err
		}
		after, err := r.blob(ctx, blobs[i][1])
		if err != nil {
			return nil, err
		}
		if measuredKind(f.Path) == "build" {
			f.Class, f.Reason = classifyBuild(f.Path, before, after)
			continue
		}
		if uploads == nil {
			if uploads, err = r.uploadSteps(ctx, base); err != nil {
				return nil, err
			}
		}
		f.Class, f.Reason = classifyWorkflow(before, after, uploads)
	}
	return files, nil
}

func measuredKind(p string) string {
	switch name := path.Base(p); {
	case name == "BUILD.bazel" || name == "BUILD":
		return "build"
	case path.Dir(p) == ".github/workflows" && (strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml")):
		return "workflow"
	}
	return ""
}

// classifyBuild compares a BUILD file's statements at both commits. It is external-tag only when
// exactly one statement differs, that statement is one test rule, and the rule's only difference
// is the string "external" added to its tags, as a new element of its tags list or as a new tags
// attribute, optionally with Gazelle's `# keep` comment on it.
func classifyBuild(name string, before, after []byte) (class, reason string) {
	b, err := build.ParseBuild(name, before)
	if err != nil {
		return "other", "the base file does not parse: " + err.Error()
	}
	h, err := build.ParseBuild(name, after)
	if err != nil {
		return "other", "the measured file does not parse: " + err.Error()
	}
	if len(b.Stmt) != len(h.Stmt) {
		return "other", "a statement is added or removed"
	}
	changed := -1
	for i := range b.Stmt {
		if build.FormatString(b.Stmt[i]) != build.FormatString(h.Stmt[i]) {
			if changed >= 0 {
				return "other", "more than one statement changes"
			}
			changed = i
		}
	}
	if changed < 0 {
		return "other", "only the layout changes"
	}
	bc, ok := b.Stmt[changed].(*build.CallExpr)
	hc, ok2 := h.Stmt[changed].(*build.CallExpr)
	if !ok || !ok2 {
		return "other", "a statement that is not a rule changes"
	}
	kind := (&build.Rule{Call: hc}).Kind()
	if !strings.HasSuffix(kind, "_test") && !strings.Contains(kind, "_test_") {
		return "other", "rule " + kind + " is not a test rule"
	}
	if build.FormatString(bc.X) != build.FormatString(hc.X) || !slices.Equal(comments(false, &bc.Comments, &bc.End.Comments), comments(false, &hc.Comments, &hc.End.Comments)) {
		return "other", "the rule's kind or its own comments change"
	}
	bt, bargs := splitTags(bc.List)
	ht, hargs := splitTags(hc.List)
	if len(bargs) != len(hargs) {
		return "other", "an argument other than tags is added or removed"
	}
	for i := range bargs {
		if build.FormatString(bargs[i]) != build.FormatString(hargs[i]) {
			return "other", "an argument other than tags changes"
		}
	}
	if ht == nil {
		return "other", "the rule has no tags"
	}
	hl, ok := ht.RHS.(*build.ListExpr)
	if !ok {
		return "other", "tags is not a list"
	}
	added := -1
	for i, e := range hl.List {
		if s, ok := e.(*build.StringExpr); ok && s.Value == "external" {
			if added >= 0 {
				return "other", "tags holds external twice"
			}
			added = i
		}
	}
	if added < 0 {
		return "other", "tags does not gain external"
	}
	var base []build.Expr
	var baseNotes []*build.Comments
	if bt != nil {
		bl, ok := bt.RHS.(*build.ListExpr)
		if !ok {
			return "other", "the base tags is not a list"
		}
		base, baseNotes = bl.List, []*build.Comments{&bt.Comments, &bl.Comments, &bl.End.Comments}
	}
	// The comments of tags as a whole: where the parser attaches a line's comment depends on the
	// layout of the list, which the tag change may rewrite.
	headNotes := []*build.Comments{&ht.Comments, &hl.Comments, &hl.End.Comments, hl.List[added].Comment()}
	was, is := comments(true, baseNotes...), comments(true, headNotes...)
	if !slices.Equal(was, is) || len(comments(false, baseNotes...))-len(was) > len(comments(false, headNotes...))-len(is) {
		return "other", "a comment on tags changes, beyond Gazelle's # keep"
	}
	rest := slices.Delete(slices.Clone(hl.List), added, added+1)
	if len(base) != len(rest) {
		return "other", "tags changes beyond external"
	}
	for i := range base {
		if build.FormatString(base[i]) != build.FormatString(rest[i]) {
			return "other", "tags changes beyond external"
		}
	}
	return "external-tag", ""
}

// splitTags returns a call's tags attribute and its other arguments, in order.
func splitTags(args []build.Expr) (*build.AssignExpr, []build.Expr) {
	var tags *build.AssignExpr
	var rest []build.Expr
	for _, a := range args {
		if x, ok := a.(*build.AssignExpr); ok {
			if id, ok := x.LHS.(*build.Ident); ok && id.Name == "tags" && tags == nil {
				tags = x
				continue
			}
		}
		rest = append(rest, a)
	}
	return tags, rest
}

// comments lists the comment texts of nodes, in order, leaving out Gazelle's `# keep` where
// dropKeep is true.
func comments(dropKeep bool, nodes ...*build.Comments) []string {
	var out []string
	for _, c := range nodes {
		for _, group := range [][]build.Comment{c.Before, c.Suffix, c.After} {
			for _, comment := range group {
				if dropKeep && strings.TrimSpace(comment.Token) == "# keep" {
					continue
				}
				out = append(out, strings.TrimSpace(comment.Token))
			}
		}
	}
	return out
}

// classifyWorkflow compares a workflow's parsed YAML at both commits. It is upload-overlay only
// when one job's step list gains exactly one step, that step is a go-test-events-upload step as a
// workflow at the base declares one, and every other key and step is identical. Comments and
// layout are not keys.
func classifyWorkflow(before, after []byte, uploads []any) (class, reason string) {
	var b, h map[string]any
	if err := yaml.Unmarshal(before, &b); err != nil {
		return "other", "the base workflow does not parse: " + err.Error()
	}
	if err := yaml.Unmarshal(after, &h); err != nil {
		return "other", "the measured workflow does not parse: " + err.Error()
	}
	bj, ok := b["jobs"].(map[string]any)
	hj, ok2 := h["jobs"].(map[string]any)
	if !ok || !ok2 || !reflect.DeepEqual(without(b, "jobs"), without(h, "jobs")) || len(bj) != len(hj) {
		return "other", "a key outside one job's steps changes"
	}
	changed := ""
	for name, job := range bj {
		if !reflect.DeepEqual(job, hj[name]) {
			if changed != "" {
				return "other", "more than one job changes"
			}
			changed = name
		}
	}
	if changed == "" {
		return "other", "only comments or layout change"
	}
	bjob, ok := bj[changed].(map[string]any)
	hjob, ok2 := hj[changed].(map[string]any)
	if !ok || !ok2 || !reflect.DeepEqual(without(bjob, "steps"), without(hjob, "steps")) {
		return "other", "job " + changed + " changes outside its steps"
	}
	bs, ok := bjob["steps"].([]any)
	hs, ok2 := hjob["steps"].([]any)
	if !ok || !ok2 || len(hs) != len(bs)+1 {
		return "other", "job " + changed + " does not gain exactly one step"
	}
	for i := range hs {
		if reflect.DeepEqual(bs, slices.Delete(slices.Clone(hs), i, i+1)) {
			if !slices.ContainsFunc(uploads, func(u any) bool { return reflect.DeepEqual(u, hs[i]) }) {
				return "other", "job " + changed + " gains a step that is no go-test-events-upload step a base workflow declares"
			}
			return "upload-overlay", ""
		}
	}
	return "other", "job " + changed + " changes a step it had"
}

func without(m map[string]any, key string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if k != key {
			out[k] = v
		}
	}
	return out
}

// uploadSteps reads every go-test-events-upload step the workflows at the commit declare.
func (r *sourceRepo) uploadSteps(ctx context.Context, sha string) ([]any, error) {
	entries, err := r.entries(ctx, sha, ".github/workflows")
	if err != nil {
		return nil, err
	}
	entries = slices.DeleteFunc(entries, func(e treeEntry) bool { return e.Type != "blob" || measuredKind(e.Path) != "workflow" })
	var oids []string
	for _, e := range entries {
		oids = append(oids, e.OID)
	}
	if err := r.prefetch(ctx, oids); err != nil {
		return nil, err
	}
	var uploads []any
	for _, e := range entries {
		content, err := r.blob(ctx, e.OID)
		if err != nil {
			return nil, err
		}
		var w struct {
			Jobs map[string]struct {
				Steps []any `yaml:"steps"`
			} `yaml:"jobs"`
		}
		// A workflow that does not parse declares no step a measurement may copy.
		if yaml.Unmarshal(content, &w) != nil {
			continue
		}
		for _, job := range w.Jobs {
			for _, step := range job.Steps {
				if s, ok := step.(map[string]any); ok && s["uses"] == uploadAction {
					uploads = append(uploads, step)
				}
			}
		}
	}
	return uploads, nil
}
