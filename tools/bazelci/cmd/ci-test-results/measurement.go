package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"reflect"
	"slices"
	"strings"

	"github.com/bazelbuild/buildtools/build"
)

type measurementFile struct {
	Path   string `json:"path"`
	Class  string `json:"class"`
	Reason string `json:"reason,omitempty"`
}

func otherPaths(files []measurementFile) []string {
	var paths []string
	for _, f := range files {
		if f.Class == "other" {
			paths = append(paths, f.Path+" ("+f.Reason+")")
		}
	}
	return paths
}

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
	var blobs [][2]string
	for i := 0; i+1 < len(fields); i += 2 {
		meta := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(meta) != 5 {
			return nil, fmt.Errorf("unexpected diff-tree record %q", fields[i])
		}
		f := measurementFile{Path: fields[i+1], Class: "other"}
		if f.Reason = otherReason(meta[0], meta[1], meta[4], f.Path); f.Reason == "" {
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
		f.Class, f.Reason = classifyBuild(f.Path, before, after)
	}
	return files, nil
}

func otherReason(oldMode, newMode, status, p string) string {
	switch name := path.Base(p); {
	case status != "M":
		return "status " + status + ", not a modification"
	case oldMode != newMode:
		return "mode " + oldMode + " becomes " + newMode
	case oldMode != "100644":
		return "mode " + oldMode + ", not a regular file"
	case name != "BUILD.bazel" && name != "BUILD":
		return "not a BUILD file"
	}
	return ""
}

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
	was, is := fileComments(b), fileComments(h)
	var markers []build.Comment
	added := 0
	for i := range h.Stmt {
		gained, keep, reason := takeOutExternal(b.Stmt[i], h.Stmt[i])
		if reason != "" {
			return "other", reason
		}
		if gained {
			added++
			markers = append(markers, keep...)
		}
	}
	if bytes.Equal(build.FormatWithoutRewriting(b), build.FormatWithoutRewriting(h)) {
		if added == 0 {
			return "other", "only the layout changes"
		}
		if !sameComments(was, is, markers) {
			return "other", "its comments are not the base's plus one trailing # keep at most for each added tag"
		}
		return "external-tag", ""
	}
	for i := range h.Stmt {
		if !bytes.Equal(formatStatement(b, b.Stmt[i]), formatStatement(h, h.Stmt[i])) {
			return "other", describeStatement(h.Stmt[i]) + " changes beyond an added external tag"
		}
	}
	return "other", "a comment outside the statements changes"
}

func takeOutExternal(base, head build.Expr) (bool, []build.Comment, string) {
	hc, ok := head.(*build.CallExpr)
	if !ok {
		return false, nil, ""
	}
	hi, ht, hl := tagsList(hc)
	if hl == nil {
		return false, nil, ""
	}
	at := slices.IndexFunc(hl.List, isExternal)
	if at < 0 {
		return false, nil, ""
	}
	bc, _ := base.(*build.CallExpr)
	var bt *build.AssignExpr
	var bl *build.ListExpr
	if bc != nil {
		_, bt, bl = tagsList(bc)
	}
	if bl != nil && slices.ContainsFunc(bl.List, isExternal) {
		return false, nil, ""
	}
	if kind := (&build.Rule{Call: hc}).Kind(); !strings.HasSuffix(kind, "_test") && !strings.Contains(kind, "_test_") {
		return false, nil, describeStatement(head) + " is not a test rule"
	}
	el := hl.List[at].Comment()
	if len(el.Before) != 0 || len(el.After) != 0 || !onlyKeep(el.Suffix) {
		return false, nil, ""
	}
	markers := len(el.Suffix)
	if len(hl.List) == 1 && bt == nil {
		whole := len(ht.Before) + len(ht.After) + len(hl.Before) + len(hl.After) + len(hl.End.Before) + len(hl.End.Suffix) + len(hl.End.After)
		if whole != 0 || !onlyKeep(ht.Suffix) || !onlyKeep(hl.Suffix) || markers+len(ht.Suffix)+len(hl.Suffix) > 1 {
			return false, nil, ""
		}
		hc.List = slices.Delete(hc.List, hi, hi+1)
		if bc != nil {
			hc.ForceCompact, hc.ForceMultiLine = bc.ForceCompact, bc.ForceMultiLine
		}
		return true, slices.Concat(el.Suffix, ht.Suffix, hl.Suffix), ""
	}
	var argWas, listWas []build.Comment
	if bt != nil {
		argWas = bt.Suffix
	}
	if bl != nil {
		listWas = bl.Suffix
	}
	argAdded, listAdded := max(countKeep(ht.Suffix)-countKeep(argWas), 0), max(countKeep(hl.Suffix)-countKeep(listWas), 0)
	if markers+argAdded+listAdded > 1 {
		return false, nil, ""
	}
	hl.List = slices.Delete(hl.List, at, at+1)
	keep := slices.Concat(el.Suffix, dropKeep(&ht.Suffix, argAdded), dropKeep(&hl.Suffix, listAdded))
	if bl != nil {
		hl.ForceMultiLine = bl.ForceMultiLine
	}
	return true, keep, ""
}

func tagsList(c *build.CallExpr) (int, *build.AssignExpr, *build.ListExpr) {
	for i, a := range c.List {
		if x, ok := a.(*build.AssignExpr); ok {
			if id, ok := x.LHS.(*build.Ident); ok && id.Name == "tags" {
				l, _ := x.RHS.(*build.ListExpr)
				return i, x, l
			}
		}
	}
	return -1, nil, nil
}

func isExternal(e build.Expr) bool {
	s, ok := e.(*build.StringExpr)
	return ok && s.Value == "external"
}

func isKeep(c build.Comment) bool {
	return strings.TrimSpace(c.Token) == "# keep"
}

func onlyKeep(group []build.Comment) bool {
	return !slices.ContainsFunc(group, func(c build.Comment) bool { return !isKeep(c) })
}

func dropKeep(group *[]build.Comment, n int) []build.Comment {
	var dropped []build.Comment
	for j := len(*group) - 1; j >= 0 && n > 0; j-- {
		if isKeep((*group)[j]) {
			dropped = append(dropped, (*group)[j])
			*group = slices.Delete(*group, j, j+1)
			n--
		}
	}
	return dropped
}

var commentsType = reflect.TypeOf(build.Comments{})

func fileComments(f *build.File) []build.Comment {
	var all []build.Comment
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		switch v.Kind() {
		case reflect.Pointer, reflect.Interface:
			if !v.IsNil() {
				walk(v.Elem())
			}
		case reflect.Slice, reflect.Array:
			for i := range v.Len() {
				walk(v.Index(i))
			}
		case reflect.Struct:
			if v.Type() != commentsType {
				for i := range v.NumField() {
					walk(v.Field(i))
				}
				return
			}
			for _, name := range []string{"Before", "Suffix", "After"} {
				group := v.FieldByName(name)
				for i := range group.Len() {
					c := group.Index(i)
					all = append(all, build.Comment{Start: build.Position{Byte: int(c.FieldByName("Start").FieldByName("Byte").Int())}, Token: c.FieldByName("Token").String()})
				}
			}
		}
	}
	walk(reflect.ValueOf(f))
	slices.SortStableFunc(all, func(a, b build.Comment) int { return a.Start.Byte - b.Start.Byte })
	return all
}

func sameComments(was, is, markers []build.Comment) bool {
	var base, rest []string
	for _, c := range was {
		base = append(base, strings.TrimSpace(c.Token))
	}
	for _, c := range is {
		if !slices.ContainsFunc(markers, func(m build.Comment) bool { return m.Start.Byte == c.Start.Byte }) {
			rest = append(rest, strings.TrimSpace(c.Token))
		}
	}
	return slices.Equal(base, rest)
}

func countKeep(group []build.Comment) int {
	n := 0
	for _, c := range group {
		if isKeep(c) {
			n++
		}
	}
	return n
}

func formatStatement(f *build.File, stmt build.Expr) []byte {
	return build.FormatWithoutRewriting(&build.File{Type: f.Type, Stmt: []build.Expr{stmt}})
}

func describeStatement(stmt build.Expr) string {
	start, _ := stmt.Span()
	if c, ok := stmt.(*build.CallExpr); ok {
		r := &build.Rule{Call: c}
		return fmt.Sprintf("rule %s %q at line %d", r.Kind(), r.Name(), start.Line)
	}
	return fmt.Sprintf("the statement at line %d", start.Line)
}
