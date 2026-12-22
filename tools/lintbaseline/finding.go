package lintbaseline

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type key struct{ path, rule, nativeKey string }
type finding struct {
	key
	line           int
	message, level string
	native         json.RawMessage
	paths          []string // Other modules in a dependency violation.
}

func newFinding(path, rule string, line int, message, level string) finding {
	return finding{key: key{path: path, rule: rule}, line: line, message: message, level: level}
}

func parseReport(tool string, r report) ([]finding, error) {
	if r.invoked && r.exit != 0 && r.exit != 1 && !(tool == "tsc" && r.exit == 2) {
		return nil, fmt.Errorf("%s exited %d", tool, r.exit)
	}
	switch tool {
	case "golangci-lint":
		return golangciParse(r.body, r.module)
	case "tsc":
		return tscParse(r)
	case "shellcheck":
		return shellcheckParse(r)
	case "sqruff":
		return sqruffParse(r)
	case "ryl":
		return rylParse(r)
	case "markdownlint":
		return markdownlintParse(r.body)
	case "knip":
		return knipParse(r)
	case "biome":
		return biomeParse(r)
	case "dependency-cruiser":
		return depcruiseParse(r.body)
	}
	return nil, fmt.Errorf("unknown tool %q", tool)
}

func relativePath(p string) (string, error) {
	if filepath.IsAbs(p) {
		root, err := os.Getwd()
		if err != nil {
			return "", err
		}
		p, err = filepath.Rel(root, p)
		if err != nil {
			return "", err
		}
	}
	p = filepath.Clean(p)
	if p == "." || !filepath.IsLocal(p) || strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("invalid report path %q", p)
	}
	return filepath.ToSlash(p), nil
}

func nongenerated(findings []finding) ([]finding, error) {
	known := make(map[string]bool)
	generated := func(p string) (bool, error) {
		if is, ok := known[p]; ok {
			return is, nil
		}
		is, err := generatedFile(p)
		known[p] = is
		return is, err
	}
	keep := findings[:0]
	for _, f := range findings {
		if f.rule == "" {
			return nil, fmt.Errorf("finding in %q has no rule", f.path)
		}
		p, err := relativePath(f.path)
		if err != nil {
			return nil, err
		}
		f.path = p
		is, err := generated(p)
		if err != nil {
			return nil, err
		}
		for _, name := range f.paths {
			if is {
				break
			}
			p, err := relativePath(name)
			if err != nil {
				return nil, err
			}
			is, err = generated(p)
			if err != nil {
				return nil, err
			}
		}
		if !is {
			keep = append(keep, f)
		}
	}
	slices.SortStableFunc(keep, func(a, b finding) int {
		return cmp.Or(compareKey(a.key, b.key), cmp.Compare(a.line, b.line), cmp.Compare(a.message, b.message))
	})
	return keep, nil
}

var generatedHeader = regexp.MustCompile(`^Code generated .* DO NOT EDIT\.$`)

func generatedFile(p string) (bool, error) {
	f, err := os.Open(p)
	// A report can name a dependency (Knip/package manifest or dependency-cruiser
	// module), or be captured outside its source tree. An absent file has no header.
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	ext := strings.ToLower(filepath.Ext(p))
	if ext == ".go" {
		file, _ := parser.ParseFile(token.NewFileSet(), p, f, parser.PackageClauseOnly|parser.ParseComments)
		return file != nil && ast.IsGenerated(file), nil
	}
	lineComment, open, close := "", "", ""
	switch ext {
	case ".ts", ".tsx", ".js", ".jsx", ".mts", ".cts", ".mjs", ".cjs", ".jsonc", ".c", ".h", ".cc", ".cpp", ".rs":
		lineComment, open, close = "//", "/*", "*/"
	case ".sql":
		lineComment, open, close = "--", "/*", "*/"
	case ".md", ".mdx", ".html":
		open, close = "<!--", "-->"
	case ".css":
		open, close = "/*", "*/"
	case ".yaml", ".yml", ".toml", ".py", ".sh", ".bash", "":
		lineComment = "#"
	default:
		return false, nil
	}
	reader := bufio.NewReader(f)
	inBlock := false
	for {
		line, err := reader.ReadString('\n')
		line = strings.TrimSpace(line)
		for line != "" {
			if inBlock {
				comment, rest, ended := strings.Cut(line, close)
				if generatedHeader.MatchString(strings.TrimSpace(strings.TrimPrefix(comment, "*"))) {
					return true, nil
				}
				inBlock, line = !ended, strings.TrimSpace(rest)
			} else if lineComment != "" && strings.HasPrefix(line, lineComment) {
				if generatedHeader.MatchString(strings.TrimSpace(line[len(lineComment):])) {
					return true, nil
				}
				break
			} else if open != "" && strings.HasPrefix(line, open) {
				inBlock, line = true, line[len(open):]
			} else {
				return false, nil
			}
		}
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
}

func reportJSON(body []byte, into any) error {
	if bytes.Equal(bytes.TrimSpace(body), []byte("null")) {
		return fmt.Errorf("report is null")
	}
	return json.Unmarshal(body, into)
}
