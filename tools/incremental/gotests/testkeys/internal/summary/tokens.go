package summary

import (
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/scanner"
	"go/token"
	"hash"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/store"
)

// File is one Go file of a package, parsed with its comments.
type File struct {
	Name string
	Src  []byte
	AST  *ast.File
}

func isLineDirective(text string) bool {
	return strings.HasPrefix(text, "//line ") || strings.HasPrefix(text, "/*line ")
}

func isDirective(text string) bool {
	return strings.HasPrefix(text, "//go:") || isLineDirective(text) ||
		strings.HasPrefix(text, "//export ") || strings.HasPrefix(text, "// +build")
}

// eachToken visits the tokens of a part of a file, its comments among them.
func eachToken(src []byte, visit func(offset int, tok token.Token, lit string)) {
	file := token.NewFileSet().AddFile("", -1, len(src))
	var s scanner.Scanner
	s.Init(file, src, func(token.Position, string) {}, scanner.ScanComments)
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			return
		}
		visit(file.Offset(pos), tok, lit)
	}
}

func writeTokens(h hash.Hash, src []byte, from, to int, name func(offset int) string) {
	pending := ""
	eachToken(src[from:to], func(offset int, tok token.Token, lit string) {
		if tok == token.COMMENT {
			if isDirective(lit) {
				store.WriteParts(h, "directive", lit)
			}
			return
		}
		if pending != "" && tok != token.RPAREN && tok != token.RBRACK && tok != token.RBRACE {
			store.WriteParts(h, pending)
		}
		pending = ""
		switch tok {
		case token.SEMICOLON, token.COMMA:
			pending = tok.String()
		case token.IDENT:
			store.WriteParts(h, "identifier", lit, name(from+offset))
		default:
			store.WriteParts(h, tok.String(), lit)
		}
	})
}

// Shape hashes what a package shows the packages that import it: the source of its files without
// the bodies of their functions. Two versions of a package with one shape give its importers the
// same summaries.
func Shape(fset *token.FileSet, files []File) string {
	h := sha256.New()
	none := func(int) string { return "" }
	for _, f := range files {
		store.WriteParts(h, "file", f.Name)
		tf := fset.File(f.AST.FileStart)
		at := 0
		for _, d := range f.AST.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				writeTokens(h, f.Src, at, tf.Offset(fn.Body.Pos()), none)
				store.WriteParts(h, "body")
				at = tf.Offset(fn.Body.End())
			}
		}
		writeTokens(h, f.Src, at, len(f.Src), none)
	}
	return hex.EncodeToString(h.Sum(nil))
}
