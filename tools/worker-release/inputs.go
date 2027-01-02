package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"path"
	"regexp"
	"strings"

	"github.com/moby/patternmatcher"
	"github.com/moby/patternmatcher/ignorefile"
)

const (
	dockerfile     = "packages/daemon/docker/worker.Dockerfile"
	codexTools     = "bazel/tools/tools.MODULE.bazel"
	codexPin       = ".codex-pin"
	codexInstaller = "packages/daemon/docker/install-codex.sh"
)

type inputs struct {
	paths           map[string]bool
	archive         map[string]bool
	globs           []string
	ignore          *patternmatcher.PatternMatcher
	codex           bool
	comparedNotices bool
}

var literal = regexp.MustCompile(`^[\w./*-]+$`)
var stageSource = regexp.MustCompile(`^[\w./@*-]+$`)
var directive = regexp.MustCompile(`(?i)^#\s*(?:syntax|escape)\s*=`)
var stage = regexp.MustCompile(`(?i)^[\w./:@-]+(?:\s+AS\s+([a-z_][\w.-]*))?$`)
var heredoc = regexp.MustCompile(`^(?:cat|python3 -) <<('[A-Za-z_][A-Za-z_0-9]*'|[A-Za-z_][A-Za-z_0-9]*|"\w+")$`)
var ownership = regexp.MustCompile(`^[\w.-]+(?::[\w.-]+)?$`)
var permissions = regexp.MustCompile(`^[0-7]{3,4}$`)

func parseInputs(recipe, exclusions io.Reader) (*inputs, error) {
	patterns, err := ignorefile.ReadAll(exclusions)
	if err != nil {
		return nil, err
	}
	ignore, err := patternmatcher.New(patterns)
	if err != nil {
		return nil, err
	}
	in := &inputs{paths: make(map[string]bool), ignore: ignore}
	stages := map[string]bool{"worker-notice-sources": true}
	// Only resolve instructions the pinned worker uses. In particular, do not
	// silently ignore a new way to read from the repository.
	lines := bufio.NewScanner(recipe)
	var pending, delimiter string
	for lines.Scan() {
		if delimiter != "" {
			if lines.Text() == delimiter {
				delimiter = ""
			}
			continue
		}
		line := strings.TrimSpace(lines.Text())
		if directive.MatchString(line) {
			return nil, fmt.Errorf("unsupported Dockerfile directive %q", line)
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if pending != "" {
			line = pending + strings.TrimRight(lines.Text(), " \t")
		}
		if strings.HasSuffix(line, `\\`) {
			return nil, fmt.Errorf("ambiguous Dockerfile continuation %q", line)
		}
		if strings.HasSuffix(line, `\`) {
			pending = strings.TrimSuffix(line, `\`)
			continue
		}
		pending = ""
		i := strings.IndexAny(line, " \t")
		if i < 1 {
			return nil, fmt.Errorf("incomplete Dockerfile instruction %q", line)
		}
		op, body := strings.ToUpper(line[:i]), strings.TrimSpace(line[i:])
		if strings.Contains(body, "<<") {
			match := heredoc.FindStringSubmatch(body)
			if op != "RUN" || match == nil || strings.Count(body, "<<") != 1 {
				return nil, fmt.Errorf("unsupported heredoc in %s", op)
			}
			delimiter = strings.Trim(match[1], `'"`)
		}
		if err := in.instruction(op, body, stages); err != nil {
			return nil, fmt.Errorf("%s: %w", dockerfile, err)
		}
	}
	if err := lines.Err(); err != nil {
		return nil, err
	}
	if delimiter != "" || pending != "" {
		return nil, fmt.Errorf("unfinished Dockerfile instruction")
	}
	if len(in.paths)+len(in.globs) == 0 {
		return nil, fmt.Errorf("no context sources in %s", dockerfile)
	}
	return in, nil
}

func (in *inputs) instruction(op, body string, stages map[string]bool) error {
	var flags []string
	for strings.HasPrefix(body, "--") {
		i := strings.IndexAny(body, " \t")
		if i < 0 {
			return fmt.Errorf("missing command after %q", body)
		}
		flags = append(flags, body[:i])
		body = strings.TrimSpace(body[i:])
	}
	switch op {
	case "FROM":
		match := stage.FindStringSubmatch(body)
		if match == nil || len(flags) != 0 || stages[strings.ToLower(match[1])] {
			return fmt.Errorf("invalid or duplicate build stage %q", body)
		}
		if match[1] != "" {
			stages[strings.ToLower(match[1])] = true
		}
	case "ADD", "COPY":
		return in.copySources(op, body, flags, stages)
	case "RUN":
		return in.runMounts(flags, stages)
	case "ARG", "CMD", "ENTRYPOINT", "ENV", "EXPOSE", "HEALTHCHECK", "LABEL", "MAINTAINER", "SHELL", "STOPSIGNAL", "USER", "VOLUME", "WORKDIR":
	default:
		return fmt.Errorf("unresolved instruction %q", op)
	}
	return nil
}

func (in *inputs) copySources(op, body string, flags []string, stages map[string]bool) error {
	seen := make(map[string]bool)
	for _, flag := range flags {
		key, value, _ := strings.Cut(flag, "=")
		if seen[key] {
			return fmt.Errorf("duplicate %s flag %q", op, key)
		}
		seen[key] = true
		switch key {
		case "--from":
			if op != "COPY" || !stages[strings.ToLower(value)] {
				return fmt.Errorf("unknown stage %q", value)
			}
		case "--chown":
			if !ownership.MatchString(value) {
				return fmt.Errorf("unresolved copy owner %q", value)
			}
		case "--chmod":
			if !permissions.MatchString(value) {
				return fmt.Errorf("unresolved copy mode %q", value)
			}
		case "--link":
			if value != "" && value != "true" && value != "false" {
				return fmt.Errorf("unsupported copy link option %q", flag)
			}
		default:
			return fmt.Errorf("unresolved copy flag %q", flag)
		}
	}
	var args []string
	if strings.HasPrefix(body, "[") {
		if err := json.Unmarshal([]byte(body), &args); err != nil {
			return err
		}
	} else {
		args = strings.Fields(body)
	}
	if len(args) < 2 {
		return fmt.Errorf("missing copy source or destination")
	}
	if !literal.MatchString(args[len(args)-1]) {
		return fmt.Errorf("unresolved copy destination %q", args[len(args)-1])
	}
	source := literal
	if seen["--from"] {
		// Internal stages also contain scoped npm packages such as @scope/package.
		source = stageSource
	}
	for _, name := range args[:len(args)-1] {
		if !source.MatchString(name) || strings.Contains(name, "**") || strings.Contains("/"+name+"/", "/../") {
			return fmt.Errorf("unresolved copy source %q", name)
		}
		if seen["--from"] {
			continue
		}
		name = path.Clean(strings.TrimLeft(name, "/"))
		if strings.Contains(name, "*") {
			in.globs = append(in.globs, name)
		} else {
			in.paths[name] = true
		}
	}
	return nil
}

func (in *inputs) runMounts(flags []string, stages map[string]bool) error {
	mounted := make(map[string]bool)
	targets := make(map[string]bool)
	for _, flag := range flags {
		if flag == "--network=none" || flag == "--network=default" || flag == "--network=host" {
			continue
		}
		spec, ok := strings.CutPrefix(flag, "--mount=")
		if !ok {
			return fmt.Errorf("unsupported run option %q", flag)
		}
		mount := map[string]string{}
		for item := range strings.SplitSeq(spec, ",") {
			k, v, _ := strings.Cut(item, "=")
			switch k {
			case "src":
				k = "source"
			case "dst", "destination":
				k = "target"
			case "ro", "readonly", "rw", "readwrite":
				k = "access"
			case "type", "from", "source", "target", "size":
			default:
				return fmt.Errorf("unknown mount option %q", item)
			}
			if _, dup := mount[k]; dup {
				return fmt.Errorf("duplicate mount key %q", k)
			}
			if k != "access" && v == "" {
				return fmt.Errorf("empty mount option %q", item)
			}
			mount[k] = v
		}
		if !literal.MatchString(mount["target"]) {
			return fmt.Errorf("missing or unresolved mount target in %q", spec)
		}
		target := path.Clean(mount["target"])
		if targets[target] {
			return fmt.Errorf("duplicate mount target %q", target)
		}
		targets[target] = true
		switch mount["type"] {
		case "tmpfs":
			if mount["source"] != "" || mount["from"] != "" {
				return fmt.Errorf("ambiguous tmpfs source in %q", spec)
			}
			continue
		case "", "bind":
		default:
			return fmt.Errorf("unsupported mount %q", spec)
		}
		src := mount["source"]
		if src != "" && (!literal.MatchString(src) || strings.Contains(src, "*") || strings.Contains("/"+src+"/", "/../")) {
			return fmt.Errorf("unresolved mount source %q", src)
		}
		if from := mount["from"]; from != "" {
			if !stages[strings.ToLower(from)] {
				return fmt.Errorf("unknown mount stage %q", from)
			}
			continue
		}
		mounted[path.Clean(strings.TrimLeft(src, "/"))] = true
	}
	// Only the installer mount projects one integrity. Other consumers still get the full file.
	if mounted[codexTools] && mounted[codexInstaller] && mounted[codexPin] {
		in.codex = true
		delete(mounted, codexTools)
	}
	maps.Copy(in.paths, mounted)
	return nil
}

func (in *inputs) includes(name string) (bool, error) {
	for p := name; ; p = path.Dir(p) {
		if in.paths[p] || in.matchesGlob(p) {
			ignored, err := in.ignore.MatchesOrParentMatches(name)
			return !ignored, err
		}
		if p == "." {
			return false, nil
		}
	}
}

func (in *inputs) matchesGlob(p string) bool {
	for _, glob := range in.globs {
		if match, _ := path.Match(glob, p); match {
			return true
		}
	}
	return false
}
