package transform

func (s *tsScanner) isTypeAnnotationColon(prev tsToken) bool {
	if len(s.stack) > 0 {
		top := s.stack[len(s.stack)-1]
		// In an object literal, only the ")" of a method's or an arrow's parameters comes before
		// the ":" of a type (its return type); every other ":" is a property's.
		if top.open == '{' && !top.braceBlock && !top.typeBody && !top.braceClassBody {
			return prev.kind == tokRParen
		}
	}
	if prev.isWord(s.src, "default") {
		return false
	}
	// A "!" before ":" is that of a definite assignment (let x!: T).
	if prev.kind == tokRParen || prev.kind == tokQuestion || prev.kind == tokRBracket || prev.kind == tokRBrace || prev.kind == tokBang {
		return true
	}
	if prev.kind == tokIdent {
		if len(s.stack) > 0 {
			top := s.stack[len(s.stack)-1]
			if top.open == '(' || top.typeBody || top.braceClassBody {
				return true
			}
		}
		if s.prevPrev.isWord(s.src, "const") || s.prevPrev.isWord(s.src, "let") || s.prevPrev.isWord(s.src, "var") {
			return true
		}
		// In a block, a name after "," before ":" is a declarator of a declaration list
		// (let a: A, b: B).
		if s.prevPrev.kind == tokComma && (len(s.stack) == 0 || s.stack[len(s.stack)-1].braceBlock) {
			return true
		}
	}
	return false
}

func (s *tsScanner) isInsideTypeContext() bool {
	for i := len(s.stack) - 1; i >= 0; i-- {
		if s.stack[i].typeBody || s.stack[i].inParenOfType {
			return true
		}
	}
	return false
}

// looksLikeGenericCallTypeArgs reports whether the "<" just before afterLT opens the type
// arguments of an expression, as TypeScript 5.9.3 reads them in a TypeScript file
// (parseTypeArgumentsInExpression).
func (s *tsScanner) looksLikeGenericCallTypeArgs(afterLT int) bool {
	if s.js {
		return false
	}
	next, ok := s.skipTypeArguments(afterLT)
	return ok && canFollowTypeArguments(s.src, next)
}

// skipTypeArguments reads a type argument list from afterLT, just past its "<", to the ">" that
// closes it, and returns the token after that ">". ok is false where a token that no type
// argument list holds comes first, where a "?" outside every bracket in the list is neither a
// type's (?, ?T, T?) nor a conditional type's, or a ":" there is no conditional type's
// (a < b ? c : d > e), at which TypeScript's list ends with no ">", and where the ">" starts
// ">=", which TypeScript reads again as an operator.
func (s *tsScanner) skipTypeArguments(afterLT int) (tsToken, bool) {
	tmp := tsScanner{tsState: tsState{pos: afterLT, inType: true, typeAngleDepth: 1}, src: s.src, trialDepth: 1}
	angleDepth := 1
	bracketDepth := 0
	// The conditional types outside every bracket whose extends is read and "?" is not, and
	// whose "?" is read and ":" is not.
	condPending, condOpen := 0, 0
	// Whether a type starts at the next token outside every bracket, and the two tokens read
	// before tok.
	typeStarts := true
	var prev, prevPrev tsToken
	for angleDepth > 0 {
		tok, err := tmp.nextToken()
		if err != nil || tok.kind == tokEOF {
			return tsToken{}, false
		}
		postfix := false
		switch tok.kind {
		case tokLParen, tokLBracket, tokLBrace:
			bracketDepth++
		case tokRParen, tokRBracket, tokRBrace:
			if bracketDepth == 0 {
				return tsToken{}, false
			}
			bracketDepth--
		case tokLT:
			if bracketDepth == 0 {
				angleDepth++
				tmp.typeAngleDepth++
			}
		case tokGT:
			if bracketDepth == 0 {
				angleDepth--
				tmp.typeAngleDepth--
			}
		case tokSemi:
			if bracketDepth == 0 {
				return tsToken{}, false
			}
		case tokIdent:
			if bracketDepth == 0 && tok.isWord(s.src, "extends") {
				condPending++
			}
		case tokQuestion:
			// A "?" where a type starts is a type (? or ?T).
			if bracketDepth == 0 && !typeStarts {
				switch {
				case tmp.isPostfixQuestion(tok):
					postfix = true
				case condPending > 0:
					condPending--
					condOpen++
				default:
					return tsToken{}, false
				}
			}
		case tokColon:
			if bracketDepth == 0 {
				if condOpen == 0 {
					return tsToken{}, false
				}
				condOpen--
			}
		case tokOtherPunct:
			if bracketDepth == 0 {
				raw := string(s.src[tok.start:tok.end])
				if raw != "|" && raw != "&" && raw != "-" {
					return tsToken{}, false
				}
			}
		}
		if bracketDepth == 0 {
			typeStarts = !postfix && s.typeStartsAfter(tok, prev, prevPrev, typeStarts)
		}
		prevPrev, prev = prev, tok
	}
	if tmp.pos < len(s.src) && s.src[tmp.pos] == '=' {
		return tsToken{}, false
	}
	next, err := tmp.nextToken()
	if err != nil {
		return tsToken{}, false
	}
	return next, true
}

// typeStartsAfter reports whether a type starts after tok, read outside every bracket of a type
// argument list after prev and prevPrev, where starts says whether one started at tok: as
// TypeScript 5.9.3's type parser reads them, one starts after the list's "<", a ",", "|", "&" or
// "-", a "=>", "=" or "...", a conditional type's extends, "?" or ":", a prefix "!" or "?", a type
// operator where a type starts (keyof, readonly, unique; after a "." each is a name), a type
// predicate's is (this is T, asserts x is T, => x is T), and in a template literal type's
// substitution. A "?" where a type starts is a type of its own (parseNonArrayType), not the
// postfix one of the type before it (parsePostfixTypeOrHigher).
func (s *tsScanner) typeStartsAfter(tok, prev, prevPrev tsToken, starts bool) bool {
	switch tok.kind {
	case tokLT, tokComma, tokColon, tokQuestion, tokArrow, tokEq, tokSpread, tokTemplateHead, tokTemplateMiddle:
		return true
	case tokBang:
		return starts
	case tokOtherPunct:
		raw := string(s.src[tok.start:tok.end])
		return raw == "|" || raw == "&" || raw == "-"
	case tokIdent:
		if prev.kind == tokDot || prev.kind == tokQuestionDot {
			return false
		}
		switch string(s.src[tok.start:tok.end]) {
		case "extends":
			return true
		case "keyof", "readonly", "unique":
			return starts
		case "is":
			// asserts takes its name on its line, and is after it on any; this is and x is,
			// where a function type's return type starts, take is on the name's line.
			if prevPrev.isIdentText(s.src, "asserts") && prev.kind == tokIdent && !prev.newLine {
				return true
			}
			return !tok.newLine && (prev.isIdentText(s.src, "this") || (prevPrev.kind == tokArrow && prev.kind == tokIdent))
		}
	}
	return false
}

// isPostfixQuestion reports whether q, a "?" just read after a type outside every bracket of a
// type argument list, is that type's postfix one (T?), with which TypeScript 5.9.3's list goes on
// (parsePostfixTypeOrHigher): on the type's line, before a ">" or "," of the list, a conditional
// type's ":" or extends, or the end of a template literal type's substitution, at none of which a
// type starts. Before a token at which a type starts, the "?" is a conditional type's or ends the
// list; before any other token, the list ends at that token.
func (s *tsScanner) isPostfixQuestion(q tsToken) bool {
	if q.newLine {
		return false
	}
	st := s.save()
	next, err := s.nextToken()
	s.restore(st)
	if err != nil {
		return false
	}
	switch next.kind {
	case tokGT, tokComma, tokColon, tokTemplateMiddle, tokTemplateTail:
		return true
	}
	return next.isWord(s.src, "extends")
}

// canFollowTypeArguments reports whether next, the token after a type argument list, keeps the
// list one, as TypeScript 5.9.3 decides (canFollowTypeArgumentsInExpression):
// a call's "(" or template does, as does a line break, a binary operator or a token that starts
// no expression; "<", ">", "+" and "-" do not.
func canFollowTypeArguments(src []byte, next tsToken) bool {
	switch next.kind {
	case tokLParen, tokNoSubTemplate, tokTemplateHead:
		return true
	case tokLT, tokGT:
		return false
	}
	raw := string(src[next.start:next.end])
	if raw == "+" || raw == "-" {
		return false
	}
	if next.newLine {
		return true
	}
	switch next.kind {
	case tokIdent:
		return next.isWord(src, "in") || next.isWord(src, "instanceof") || next.isWord(src, "as") || next.isWord(src, "satisfies")
	case tokString, tokNumber, tokLBrace, tokLBracket, tokBang, tokPlusPlus, tokMinusMinus:
		return false
	case tokOtherPunct:
		return raw != "~" && raw != "@"
	}
	return true
}

// inAnyType reports whether the scanner reads a type: at a type's own level or in a type list,
// type arguments or parameters, or an assertion's type, whose "(", "{" and template
// substitutions open types too.
func (s *tsScanner) inAnyType() bool {
	return s.inType || s.typeAngleDepth > 0
}

// atTypeLevel reports whether the scanner reads a type at that type's own level: the type of an
// annotation, a type alias, an implements clause, or an as or satisfies expression, which
// started in the innermost open bracket or outside every bracket, so the declaration or the
// expression goes on after it. Type arguments, and a bracket that a type opened (a tuple, an
// object type, a parenthesized or function type), are not that level.
func (s *tsScanner) atTypeLevel() bool {
	if !s.inType || s.typeAngleDepth > 0 {
		return false
	}
	if len(s.stack) == 0 {
		return true
	}
	top := s.stack[len(s.stack)-1]
	return !top.prevInType && !top.typeBody
}

// enterType starts a type at the current level: expr says whether it is the type of an as or
// satisfies expression, which goes on with an operator after the type, rather than that of a
// declaration, after which a line break can end the statement.
func (s *tsScanner) enterType(expr bool) {
	s.inType = true
	s.typeExpr = expr
	s.condPending = 0
	s.condOpen = 0
}

// completesType reports whether a type can end at tok: a name, other than a word that takes a
// type after it, a literal, a closing bracket, or the ">" of type arguments. asserts is a name
// here: TypeScript reads `asserts x` only where x is on asserts's line. So are as and satisfies
// after a line break, where TypeScript reads neither as an operator.
func completesType(src []byte, tok tsToken) bool {
	switch tok.kind {
	case tokIdent:
		if tok.propName {
			return true
		}
		switch string(src[tok.start:tok.end]) {
		case "as", "satisfies":
			return tok.newLine
		case "keyof", "typeof", "readonly", "infer", "unique", "is", "extends", "new",
			"abstract", "implements":
			return false
		}
		return true
	case tokString, tokNumber, tokNoSubTemplate, tokTemplateTail, tokRParen, tokRBracket, tokRBrace, tokGT:
		return true
	}
	return false
}

// isExpressionOperator reports whether tok is a binary operator that no type holds: every one but
// | and &, with in and instanceof.
func (s *tsScanner) isExpressionOperator(tok tsToken) bool {
	switch tok.kind {
	case tokSlash, tokStar, tokGT:
		return true
	case tokOtherPunct:
		raw := string(s.src[tok.start:tok.end])
		return raw != "|" && raw != "&"
	case tokIdent:
		return tok.isWord(s.src, "in") || tok.isWord(s.src, "instanceof")
	}
	return false
}

// endTypeAtLineBreak ends, before the token after a line break is read, the type read at its own
// level where the type can end at the token before the line break and the token after it does
// not go on with the type: TypeScript reads no type arguments, array type, extends clause or type
// predicate across a line break. After the type of a declaration that token starts a statement;
// after the type of an as or satisfies expression, a name, a literal, an opening bracket or a "!",
// which is a prefix one there, starts one, and an operator goes on with the expression, a "<" too.
func (s *tsScanner) endTypeAtLineBreak() {
	if !s.atTypeLevel() || !completesType(s.src, s.prev) {
		return
	}
	c := s.src[s.pos]
	if s.typeExpr {
		switch c {
		case '<':
			s.inType = false
			return
		case '!':
			if s.pos+1 < len(s.src) && s.src[s.pos+1] == '=' {
				return
			}
		case '(', '[', '{', '"', '\'', '`', '@', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		default:
			if !isIdentStart(s.src, s.pos) {
				return
			}
		}
		s.inType = false
		s.stmtStart = true
		return
	}
	switch c {
	case '|', '&', '.', '?', ':', '=', ',', ';', ')', ']', '}', '>':
		return
	}
	s.inType = false
	s.regexAllowed = true
	s.stmtStart = true
}
