package keys

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
)

var (
	includeLine = regexp.MustCompile(`^(?:#|%:|\?\?=)\s*(?:include_next|include|import|embed)\b\s*(.*)`)
	plainName   = regexp.MustCompile(`^(?:"([^"\\]+)"|<([^>\\]+)>)`)
	asmInclude  = regexp.MustCompile(`\.inc(?:bin|lude)\s*\\?"`)
)

func preamble(name string, src []byte) ([]byte, error) {
	f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.ImportsOnly|parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var out []byte
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, s := range g.Specs {
			spec, ok := s.(*ast.ImportSpec)
			if !ok {
				continue
			}
			if path, err := strconv.Unquote(spec.Path.Value); err != nil || path != "C" {
				continue
			}
			doc := spec.Doc
			if doc == nil && len(g.Specs) == 1 {
				doc = g.Doc
			}
			if doc == nil {
				continue
			}
			for _, c := range doc.List {
				text, block := strings.CutPrefix(c.Text, "/*")
				if block {
					text = strings.TrimSuffix(text, "*/")
				} else {
					text = strings.TrimPrefix(text, "//")
				}
				out = append(append(out, text...), '\n')
			}
		}
	}
	return out, nil
}

func code(src []byte) []byte {
	src = bytes.ReplaceAll(bytes.ReplaceAll(src, []byte("\\\r\n"), nil), []byte("\\\n"), nil)
	out := make([]byte, 0, len(src))
	for i := 0; i < len(src); i++ {
		switch c := src[i]; {
		case c == '"' || c == '\'':
			end := i + 1
			for end < len(src) && src[end] != c && src[end] != '\n' {
				if src[end] == '\\' {
					end++
				}
				end++
			}
			end = min(end, len(src)-1)
			out = append(out, src[i:end+1]...)
			i = end
		case bytes.HasPrefix(src[i:], []byte("//")):
			if end := bytes.IndexByte(src[i:], '\n'); end >= 0 {
				i += end - 1
			} else {
				i = len(src)
			}
		case bytes.HasPrefix(src[i:], []byte("/*")):
			if end := bytes.Index(src[i+2:], []byte("*/")); end >= 0 {
				i += end + 3
			} else {
				i = len(src)
			}
			out = append(out, ' ')
		default:
			out = append(out, c)
		}
	}
	return out
}

func includes(pkg *golist.Package, file string, source []byte) (found []string, why string) {
	if asmInclude.Match(source) {
		return nil, "reads a file through .incbin or .include"
	}
	dirs := append([]string{filepath.Dir(file), pkg.Dir}, pkg.IncludeDirs...)
	for _, line := range bytes.Split(source, []byte("\n")) {
		directive := includeLine.FindSubmatch(bytes.TrimSpace(line))
		if directive == nil {
			continue
		}
		m := plainName.FindSubmatch(directive[1])
		if m == nil {
			return nil, "includes " + string(directive[1]) + ", a name that only the preprocessor makes"
		}
		name := string(m[1]) + string(m[2])
		if filepath.IsAbs(name) {
			return nil, "includes " + name + ", an absolute path"
		}
		inModule := false
		for _, dir := range dirs {
			path := filepath.Join(dir, filepath.FromSlash(name))
			if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
				continue
			}
			if !strings.HasPrefix(path, pkg.Root+string(filepath.Separator)) {
				return nil, "includes " + name + ", a file outside its module"
			}
			found, inModule = append(found, path), true
		}
		if !inModule && slices.Contains(strings.Split(name, "/"), "..") {
			return nil, "includes " + name + ", which is not in its module"
		}
	}
	return found, ""
}
