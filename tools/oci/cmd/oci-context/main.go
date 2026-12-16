// Command oci-context writes the files an oci_archive builds from (bazel/oci/defs.bzl):
//
// tar --out <tar> [--dockerignore <file>] [--strip-prefix <dir>] -- (<path> <file>)...
//
//	The main build context as one tar, oci_context's action (mnemonic OciContext). Each <path> is
//	the source's path from its repository's root, and <file> where the action reads it. With
//	--strip-prefix, each path loses that directory, and a source outside it is refused. With
//	--dockerignore, each path its patterns exclude is left out, with github.com/moby/patternmatcher,
//	the matcher buildx applies. A .dockerignore at the root is never written, so buildx applies none
//	to the unpacked tar. The tar is deterministic: PAX format, entries sorted by path, each parent
//	directory an entry of mode 0755, each file of mode 0755 when its source is executable (os.Stat
//	follows the execroot's link to the source) and 0644 otherwise, uid and gid 0, no user or group
//	name, mtime 0. Two sources of one path and a path that is not clean and inside the context are
//	refused.
//
// tree --out <dir> --label <label> -- (<path> <file>)...
//
//	One named context assembled into a directory, oci_archive's action (mnemonic OciNamedContext).
//	Each <path> is the file's path from its repository's root. A label of one file puts it at its
//	base name; a label of more puts each file at its path under context/, and refuses, naming the
//	label, a file outside it.
//
// The arguments after the subcommand may be one @<file>, which holds them one a line, as Bazel's
// multiline parameter file does. Exit codes: 0 written, 1 refused or failed, 2 a usage error.
package main

import (
	"archive/tar"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/moby/patternmatcher"
	"github.com/moby/patternmatcher/ignorefile"
)

const usage = `usage: oci-context tar --out <tar> [--dockerignore <file>] [--strip-prefix <dir>] -- (<path> <file>)...
       oci-context tree --out <dir> --label <label> -- (<path> <file>)...
The arguments after the subcommand may be one @<file> holding them one a line.`

func main() {
	os.Exit(execute(os.Args[1:], os.Stderr))
}

func execute(args []string, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(stderr, "oci-context: no subcommand\n%s\n", usage)
		return 2
	}
	command, rest := args[0], args[1:]
	rest, err := expandParams(rest)
	if err != nil {
		fmt.Fprintf(stderr, "oci-context: %v\n", err)
		return 1
	}
	var run func([]string) error
	switch command {
	case "tar":
		run = runTar
	case "tree":
		run = runTree
	default:
		fmt.Fprintf(stderr, "oci-context: unknown subcommand %q\n%s\n", command, usage)
		return 2
	}
	if err := run(rest); err != nil {
		var usageErr usageError
		if errors.As(err, &usageErr) {
			fmt.Fprintf(stderr, "oci-context: %v\n%s\n", err, usage)
			return 2
		}
		fmt.Fprintf(stderr, "oci-context %s: %v\n", command, err)
		return 1
	}
	return 0
}

type usageError struct{ error }

// expandParams is args, or the lines of the file args names as its one @<file>.
func expandParams(args []string) ([]string, error) {
	if len(args) != 1 || !strings.HasPrefix(args[0], "@") {
		return args, nil
	}
	data, err := os.ReadFile(args[0][1:])
	if err != nil {
		return nil, fmt.Errorf("read the parameter file: %w", err)
	}
	text := strings.TrimSuffix(string(data), "\n")
	if text == "" {
		return nil, nil
	}
	return strings.Split(text, "\n"), nil
}

// source is one file of the action: its path in what is written, and where it is read.
type source struct {
	path, file string
}

// parseCommon reads the flags into values and returns the <path> <file> pairs after "--".
func parseCommon(name string, args []string, values map[string]*string, required ...string) ([]source, error) {
	flags := flag.NewFlagSet("oci-context "+name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	for flagName, value := range values {
		flags.StringVar(value, flagName, "", "")
	}
	if err := flags.Parse(args); err != nil {
		return nil, usageError{err}
	}
	for _, flagName := range required {
		if *values[flagName] == "" {
			return nil, usageError{fmt.Errorf("--%s is missing or empty", flagName)}
		}
	}
	rest := flags.Args()
	if len(args) < len(rest)+1 || args[len(args)-len(rest)-1] != "--" {
		return nil, usageError{errors.New(`the sources follow a "--"`)}
	}
	if len(rest)%2 != 0 {
		return nil, usageError{errors.New("the sources are pairs of <path> <file>, and one is missing its file")}
	}
	sources := make([]source, 0, len(rest)/2)
	for i := 0; i < len(rest); i += 2 {
		sources = append(sources, source{path: rest[i], file: rest[i+1]})
	}
	return sources, nil
}

// cleanPath refuses a path that is empty, absolute, unclean or reaches outside with "..".
func cleanPath(p string) error {
	if p == "" || !filepath.IsLocal(p) || path.Clean(p) != p || strings.ContainsAny(p, "\\\x00") {
		return fmt.Errorf("%q is no clean relative path", p)
	}
	return nil
}

// entry is one member of the context tar.
type entry struct {
	name string
	file string // "" for a directory
	mode int64
	size int64
}

func runTar(args []string) error {
	var out, dockerignore, stripPrefix string
	sources, err := parseCommon("tar", args, map[string]*string{
		"out": &out, "dockerignore": &dockerignore, "strip-prefix": &stripPrefix,
	}, "out")
	if err != nil {
		return err
	}
	stripPrefix = strings.Trim(stripPrefix, "/")
	if stripPrefix != "" {
		if err := cleanPath(stripPrefix); err != nil {
			return fmt.Errorf("--strip-prefix %w", err)
		}
	}
	var matcher *patternmatcher.PatternMatcher
	if dockerignore != "" {
		if matcher, err = readDockerignore(dockerignore); err != nil {
			return err
		}
	}
	entries := map[string]entry{}
	for _, s := range sources {
		if err := cleanPath(s.path); err != nil {
			return fmt.Errorf("the source %s: %w", s.file, err)
		}
		name := s.path
		if stripPrefix != "" {
			rest, ok := strings.CutPrefix(name, stripPrefix+"/")
			if !ok {
				return fmt.Errorf("the source %s lies outside the strip_prefix %s", s.path, stripPrefix)
			}
			name = rest
		}
		if existing, ok := entries[name]; ok {
			return fmt.Errorf("two sources have the path %s in the context: %s and %s", name, existing.file, s.file)
		}
		info, err := os.Stat(s.file)
		if err != nil {
			return fmt.Errorf("the source %s: %w", s.path, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("the source %s is no regular file", s.path)
		}
		mode := int64(0o644)
		if info.Mode().Perm()&0o111 != 0 {
			mode = 0o755
		}
		entries[name] = entry{name: name, file: s.file, mode: mode, size: info.Size()}
	}
	var kept []entry
	dirs := map[string]bool{}
	for _, e := range entries {
		// buildx applies the context's root .dockerignore; this action has applied its own.
		if e.name == ".dockerignore" {
			continue
		}
		if matcher != nil {
			excluded, err := matcher.MatchesOrParentMatches(e.name)
			if err != nil {
				return fmt.Errorf("match %s against %s: %w", e.name, dockerignore, err)
			}
			if excluded {
				continue
			}
		}
		kept = append(kept, e)
		for dir := path.Dir(e.name); dir != "."; dir = path.Dir(dir) {
			dirs[dir] = true
		}
	}
	for dir := range dirs {
		if _, ok := entries[dir]; ok {
			return fmt.Errorf("%s is a source and the directory of another source", dir)
		}
		kept = append(kept, entry{name: dir, mode: 0o755})
	}
	slices.SortFunc(kept, func(a, b entry) int { return strings.Compare(a.name, b.name) })
	return writeTar(out, kept)
}

func readDockerignore(file string) (*patternmatcher.PatternMatcher, error) {
	reader, err := os.Open(file)
	if err != nil {
		return nil, fmt.Errorf("the dockerignore: %w", err)
	}
	defer reader.Close()
	patterns, err := ignorefile.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("the dockerignore %s: %w", file, err)
	}
	matcher, err := patternmatcher.New(patterns)
	if err != nil {
		return nil, fmt.Errorf("the dockerignore %s: %w", file, err)
	}
	return matcher, nil
}

func writeTar(out string, entries []entry) (err error) {
	file, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	writer := tar.NewWriter(file)
	for _, e := range entries {
		header := &tar.Header{
			Name:    e.name,
			Mode:    e.mode,
			ModTime: time.Unix(0, 0),
			Format:  tar.FormatPAX,
		}
		if e.file == "" {
			header.Typeflag = tar.TypeDir
			header.Name += "/"
		} else {
			header.Typeflag = tar.TypeReg
			header.Size = e.size
		}
		if err := writer.WriteHeader(header); err != nil {
			return fmt.Errorf("write the header of %s: %w", e.name, err)
		}
		if e.file == "" {
			continue
		}
		if err := copyInto(writer, e); err != nil {
			return err
		}
	}
	return writer.Close()
}

// copyInto writes the bytes of e's file into the tar, which must be the size its header gave.
func copyInto(writer io.Writer, e entry) error {
	source, err := os.Open(e.file)
	if err != nil {
		return err
	}
	defer source.Close()
	written, err := io.Copy(writer, source)
	if err != nil {
		return fmt.Errorf("write %s: %w", e.name, err)
	}
	if written != e.size {
		return fmt.Errorf("the source %s changed size while it was read", e.name)
	}
	return nil
}

func runTree(args []string) error {
	var out, label string
	sources, err := parseCommon("tree", args, map[string]*string{"out": &out, "label": &label}, "out", "label")
	if err != nil {
		return err
	}
	if len(sources) == 0 {
		return fmt.Errorf("the label %s gives no file", label)
	}
	placed := map[string]string{}
	for _, s := range sources {
		if err := cleanPath(s.path); err != nil {
			return fmt.Errorf("the label %s gives %s: %w", label, s.file, err)
		}
		dest := path.Base(s.path)
		if len(sources) > 1 {
			rest, ok := strings.CutPrefix(s.path, "context/")
			if !ok {
				return fmt.Errorf("the label %s gives %s, which lies outside its repository's context/: a named context is one file, or files under context/", label, s.path)
			}
			dest = rest
		}
		if other, ok := placed[dest]; ok {
			return fmt.Errorf("the label %s gives %s and %s, both at %s", label, other, s.path, dest)
		}
		placed[dest] = s.path
		if err := copyFile(s.file, filepath.Join(out, filepath.FromSlash(dest))); err != nil {
			return fmt.Errorf("the label %s: %w", label, err)
		}
	}
	return nil
}

func copyFile(from, to string) (err error) {
	source, err := os.Open(from)
	if err != nil {
		return err
	}
	defer source.Close()
	if info, err := source.Stat(); err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("%s is no regular file", from)
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	target, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fs.FileMode(0o644))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, target.Close()) }()
	_, err = io.Copy(target, source)
	return err
}
