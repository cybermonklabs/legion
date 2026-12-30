package main

import (
	"go/scanner"
	"go/token"
	"slices"
	"strconv"
	"strings"
)

// scan gives the tokens of Go source with each string in one form, and with no comment, no trailing
// comma and no line end that means nothing.
func scan(text string) []string {
	fset := token.NewFileSet()
	src := []byte(text)
	var s scanner.Scanner
	s.Init(fset.AddFile("", fset.Base(), len(src)), src, nil, 0)
	var out []string
	for {
		_, tok, lit := s.Scan()
		switch {
		case tok == token.EOF:
			for len(out) > 0 && (out[len(out)-1] == ";" || out[len(out)-1] == ",") {
				out = out[:len(out)-1]
			}
			return out
		case tok == token.STRING:
			value, _ := strconv.Unquote(lit)
			out = append(out, strconv.Quote(value))
		case tok == token.SEMICOLON:
			if len(out) > 0 && out[len(out)-1] != "{" && out[len(out)-1] != ";" {
				out = append(out, ";")
			}
		case tok.IsLiteral():
			out = append(out, lit)
		default:
			if tok == token.RPAREN || tok == token.RBRACE || tok == token.RBRACK {
				for len(out) > 0 && (out[len(out)-1] == "," || out[len(out)-1] == ";") {
					out = out[:len(out)-1]
				}
			}
			out = append(out, tok.String())
		}
	}
}

func isString(tok string) bool { return strings.HasPrefix(tok, `"`) }

// put writes each name of env as its text. A name after a dot is a member, and one before a colon a
// field.
func put(toks []string, env map[string]string) []string {
	var out []string
	for i := 0; i < len(toks); i++ {
		if i > 0 && toks[i-1] == "." {
			out = append(out, toks[i])
			continue
		}
		if i+2 < len(toks) && toks[i+1] == "." {
			if text, ok := env[toks[i]+"."+toks[i+2]]; ok {
				out = append(out, scan(text)...)
				i += 2
				continue
			}
		}
		field := i+1 < len(toks) && toks[i+1] == ":" && i > 0 && (toks[i-1] == "{" || toks[i-1] == ",")
		if text, ok := env[toks[i]]; ok && !field {
			out = append(out, scan(text)...)
			continue
		}
		out = append(out, toks[i])
	}
	return out
}

// rename writes each sequence of tokens as another one.
func rename(toks []string, names []renamed) []string {
	var out []string
next:
	for i := 0; i < len(toks); {
		if i == 0 || toks[i-1] != "." {
			for _, n := range names {
				if i+len(n.after) <= len(toks) && slices.Equal(toks[i:i+len(n.after)], n.after) {
					out = append(out, n.before...)
					i += len(n.after)
					continue next
				}
			}
		}
		out = append(out, toks[i])
		i++
	}
	return out
}

type renamed struct{ after, before []string }

// fold joins the strings that a plus joins, and writes a string that Sprintf formats with %s into
// its format.
func fold(toks []string) []string {
	for changed := true; changed; {
		changed = false
		for i := 0; i+2 < len(toks); i++ {
			if isString(toks[i]) && toks[i+1] == "+" && isString(toks[i+2]) {
				left, _ := strconv.Unquote(toks[i])
				right, _ := strconv.Unquote(toks[i+2])
				toks = slices.Concat(toks[:i], []string{strconv.Quote(left + right)}, toks[i+3:])
				changed = true
				break
			}
		}
		for i := 0; !changed && i+4 < len(toks); i++ {
			if toks[i] != "fmt" || toks[i+2] != "Sprintf" || !isString(toks[i+4]) {
				continue
			}
			args, end := split(toks, i+3)
			format, _ := strconv.Unquote(toks[i+4])
			parts := strings.Split(format, "%s")
			if len(parts) != len(args) || strings.Count(format, "%") != len(parts)-1 {
				continue
			}
			text, left := parts[0], []string{}
			for n, arg := range args[1:] {
				if len(arg) == 1 && isString(arg[0]) {
					value, _ := strconv.Unquote(arg[0])
					text, changed = text+value, true
				} else {
					text += "%s"
					left = append(append(left, ","), arg...)
				}
				text += parts[n+1]
			}
			if changed {
				with := slices.Concat([]string{"fmt", ".", "Sprintf", "(", strconv.Quote(text)}, left, []string{")"})
				if len(left) == 0 {
					with = []string{strconv.Quote(text)}
				}
				toks = slices.Concat(toks[:i], with, toks[end:])
			}
		}
	}
	return toks
}

// split gives the arguments of the call whose left parenthesis is at open, and the index after it.
func split(toks []string, open int) ([][]string, int) {
	var args [][]string
	depth, from := 0, open+1
	for i := open; i < len(toks); i++ {
		switch toks[i] {
		case "(", "{", "[":
			depth++
		case ")", "}", "]":
			depth--
			if depth == 0 {
				if i > from {
					args = append(args, toks[from:i])
				}
				return args, i + 1
			}
		case ",":
			if depth == 1 {
				args = append(args, toks[from:i])
				from = i + 1
			}
		}
	}
	return args, len(toks)
}
