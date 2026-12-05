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
// ">=", which TypeScript reads again as an operator. ok is false as well where the list holds a
// token that TypeScript 5.9.3's type grammar never holds where it stands (typeList.isForeign),
// at which TypeScript's list ends: the "<" compares (a < g<T>(x) > e), and a "?" before such a
// token is a ternary's (a < keyof ? c(d) > e) or one in an expression's type (a < b as C? > e).
func (s *tsScanner) skipTypeArguments(afterLT int) (tsToken, bool) {
	tmp := tsScanner{tsState: tsState{pos: afterLT, inType: true, typeAngleDepth: 1}, src: s.src, trialDepth: 1}
	l := typeList{s: s, tmp: &tmp, typeStarts: true}
	angleDepth := 1
	// The conditional types outside every bracket whose extends is read and "?" is not, and
	// whose "?" is read and ":" is not.
	condPending, condOpen := 0, 0
	for angleDepth > 0 {
		tok, err := tmp.nextToken()
		if err != nil || tok.kind == tokEOF {
			return tsToken{}, false
		}
		outside := len(l.brackets) == 0
		switch tok.kind {
		case tokRParen, tokRBracket, tokRBrace:
			if outside {
				return tsToken{}, false
			}
		case tokLT:
			if outside {
				angleDepth++
				tmp.typeAngleDepth++
			}
		case tokGT:
			if outside {
				angleDepth--
				tmp.typeAngleDepth--
			}
		case tokSemi:
			if outside {
				return tsToken{}, false
			}
		case tokIdent:
			// After a "." or "?." extends is a member's name (A.extends, A?.extends), as
			// typeStartsAfter reads it. Where typeList.isForeign runs, the list has ended at a
			// "?." already; it does not run after a "{" in a template literal type's substitution
			// (typeList.misread).
			if outside && tok.isWord(s.src, "extends") && l.prev.kind != tokDot && l.prev.kind != tokQuestionDot {
				condPending++
			}
		case tokQuestion:
			// A "?" where a type starts is a type (? or ?T), and one before a token at which none
			// starts is the postfix one of the type before it (T?).
			if outside && !l.typeStarts && !tmp.isPostfixQuestion() {
				if condPending == 0 {
					return tsToken{}, false
				}
				condPending--
				condOpen++
			}
		case tokColon:
			if outside {
				if condOpen == 0 {
					return tsToken{}, false
				}
				condOpen--
			}
		case tokOtherPunct:
			if outside {
				raw := string(s.src[tok.start:tok.end])
				if raw != "|" && raw != "&" && raw != "-" {
					return tsToken{}, false
				}
			}
		}
		l.read(tok)
		if l.foreign {
			return tsToken{}, false
		}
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

// typeStartsAfter reports whether a type starts after tok, read where a type stands in a type
// argument list (typeList.inType) after prev and prevPrev, where starts says whether one started
// at tok: as TypeScript 5.9.3's type parser reads them, one starts after the list's "<", a ",",
// "|" or "&", a "=>", "=" or "...", a conditional type's extends, "?" or ":", a prefix "!", "?" or
// "??" (two "?"), a type operator where a type starts (keyof, readonly, unique; after a "." each
// is a name, and so after a prefix "!", which takes no type operator: parseNonArrayType), a type
// predicate's is (this is T, asserts x is T, => x is T), and in a template literal type's
// substitution. After a "-" only a number starts (-1), no type. A "?" where a type starts is a
// type of its own (parseNonArrayType), not the postfix one of the type before it
// (parsePostfixTypeOrHigher).
func (s *tsScanner) typeStartsAfter(tok, prev, prevPrev tsToken, starts bool) bool {
	switch tok.kind {
	case tokLT, tokComma, tokColon, tokQuestion, tokArrow, tokEq, tokSpread, tokTemplateHead, tokTemplateMiddle:
		return true
	case tokBang:
		return starts
	case tokOtherPunct:
		// "??" where a type starts is two "?" types (parseNonArrayType reads it again as "?").
		raw := string(s.src[tok.start:tok.end])
		return raw == "|" || raw == "&" || raw == "??"
	case tokIdent:
		if prev.kind == tokDot || prev.kind == tokQuestionDot {
			return false
		}
		switch string(s.src[tok.start:tok.end]) {
		case "extends":
			return true
		case "keyof", "readonly", "unique":
			return starts && prev.kind != tokBang
		case "is":
			// asserts takes its name on its line, and is after it on any; this is and x is,
			// where a function type's return type starts, take is on the name's line.
			return (prevPrev.isIdentText(s.src, "asserts") && prev.kind == tokIdent && !prev.newLine) ||
				(!tok.newLine && (prev.isIdentText(s.src, "this") || (prevPrev.kind == tokArrow && prev.kind == tokIdent)))
		}
	}
	return false
}

// isPostfixQuestion reports whether the "?" just read after a type in a type argument list is that
// type's postfix one (T?), with which TypeScript 5.9.3's list goes on (parsePostfixTypeOrHigher):
// before a ">" or "," of the list, a conditional type's ":" or extends, the end of a template
// literal type's substitution, or a ")" or "]", at none of which a type starts. Before a token at
// which a type starts, the "?" is a conditional type's or ends the list; before any other token,
// the list ends at that token.
func (s *tsScanner) isPostfixQuestion() bool {
	st := s.save()
	next, err := s.nextToken()
	s.restore(st)
	if err != nil {
		return false
	}
	switch next.kind {
	case tokGT, tokComma, tokColon, tokTemplateMiddle, tokTemplateTail, tokRParen, tokRBracket:
		return true
	}
	return next.isWord(s.src, "extends")
}

// typeList follows, for skipTypeArguments, where each token of a type argument list stands, and
// records whether a token stands where a type stands (outside every bracket, or in a bracket that
// holds a type at its level) that TypeScript 5.9.3's type grammar never holds there (isForeign).
type typeList struct {
	s   *tsScanner
	tmp *tsScanner // the scanner that reads the list, for a lookahead
	// The brackets open in the list, innermost last, and the "<"s open where a type stands.
	brackets []typeBracket
	angles   []typeAngle
	// Whether a type starts at the next token where a type stands, and the two tokens read last.
	typeStarts     bool
	prev, prevPrev tsToken
	// What the bracket that the last ")", "]" or "}" closed held, and whether the last ">" closed
	// a function type's type parameters.
	closed       typeBracketKind
	paramsClosed bool
	// Whether the list holds a token that TypeScript's type grammar never holds where it stands.
	foreign bool
	// Whether a "{" was read in a template literal type's substitution: the list's scanner reads
	// its "}" as the substitution's end, so the tokens after it are not TypeScript's, and no
	// token after it is foreign.
	misread bool
}

// typeBracketKind is what a bracket opened in a type argument list holds, as TypeScript 5.9.3
// reads it.
type typeBracketKind uint8

const (
	// An object type, a function type's parameters, or a bracket where no type stands.
	otherBracket     typeBracketKind = iota
	parenTypeBracket                 // a parenthesized type: (T)
	squareBracket                    // a tuple, indexed access or array type: [T], T[K], T[]
	importBracket                    // an import type's argument: import("m")
)

// typeBracket is a bracket open in a type argument list: what it holds, and how many conditional
// types in it, outside every bracket in it, have their extends read and not their "?".
type typeBracket struct {
	kind        typeBracketKind
	condPending int
}

// typeAngle is a "<" open where a type stands in a type argument list: its bracket depth, and
// whether it opens a function type's type parameters (<T>() => T, new <T>() => T) rather than a
// type's type arguments (Map<K, V>).
type typeAngle struct {
	depth  int
	params bool
}

// inType reports whether a type stands at the next token's level: outside every bracket, or in
// a parenthesized type, a tuple, or an indexed access or array type.
func (l *typeList) inType() bool {
	if len(l.brackets) == 0 {
		return true
	}
	switch l.brackets[len(l.brackets)-1].kind {
	case parenTypeBracket, squareBracket:
		return true
	}
	return false
}

// read moves the list past tok.
func (l *typeList) read(tok tsToken) {
	depth := len(l.brackets)
	inType := l.inType()
	if inType && !l.misread {
		if l.isForeign(tok) {
			l.foreign = true
		}
		if depth > 0 {
			l.readInBracket(tok)
		}
	}
	if tok.kind == tokLBrace && len(l.tmp.stack) > 0 {
		l.misread = true
	}
	switch tok.kind {
	case tokLParen, tokLBracket, tokLBrace:
		kind := otherBracket
		if inType {
			kind = l.opens(tok)
		}
		l.brackets = append(l.brackets, typeBracket{kind: kind})
	case tokRParen, tokRBracket, tokRBrace:
		if depth > 0 {
			l.closed = l.brackets[depth-1].kind
			l.brackets = l.brackets[:depth-1]
		}
	case tokLT:
		if inType {
			l.angles = append(l.angles, typeAngle{depth: depth, params: l.typeStarts || l.prev.isIdentText(l.s.src, "new")})
		}
	case tokGT:
		if n := len(l.angles); inType && n > 0 {
			l.paramsClosed = l.angles[n-1].params
			l.angles = l.angles[:n-1]
		}
	}
	switch {
	case len(l.brackets) > depth:
		l.typeStarts = true
	case l.inType():
		l.typeStarts = l.s.typeStartsAfter(tok, l.prev, l.prevPrev, l.typeStarts)
	}
	l.prevPrev, l.prev = l.prev, tok
}

// readInBracket reads tok in a bracket that holds a type: an extends there opens a conditional
// type, and a "?" there is a type (? or ?T), the postfix one of the type before it (T?), or a
// conditional type's. TypeScript's list ends at any other "?" there (a < keyof ? c[d ? e : f] > g).
func (l *typeList) readInBracket(tok tsToken) {
	b := &l.brackets[len(l.brackets)-1]
	switch tok.kind {
	case tokIdent:
		if tok.isWord(l.s.src, "extends") && l.prev.kind != tokDot {
			b.condPending++
		}
	case tokQuestion:
		switch {
		case l.typeStarts:
		case l.tmp.isPostfixQuestion():
		case b.condPending > 0:
			b.condPending--
		default:
			l.foreign = true
		}
	}
}

// opens reports what the bracket that tok opens where a type stands holds: after import, an
// import type's argument; a "[", a tuple, an indexed access or an array type; after function, but
// a member's name after a "." (b.function), a JSDoc function type's parameters, as TypeScript
// 5.9.3 reads function( where a type stands (parseNonArrayType's FunctionKeyword case:
// parseJSDocFunctionType, whose parameters parseParameters reads); any other "(", a parenthesized
// type, or parameters where isFunctionTypeParen tells so (of a function type or a constructor
// type). Parameters hold no type at their level, and neither does a "{", an object type.
func (l *typeList) opens(tok tsToken) typeBracketKind {
	switch tok.kind {
	case tokLBracket:
		return squareBracket
	case tokLParen:
		switch {
		case l.prev.isIdentText(l.s.src, "import"):
			return importBracket
		case (l.prev.isIdentText(l.s.src, "function") && l.prevPrev.kind != tokDot) || l.isFunctionTypeParen():
			return otherBracket
		}
		return parenTypeBracket
	}
	return otherBracket
}

// isFunctionTypeParen reports whether the "(" just read opens parameters, as TypeScript 5.9.3
// decides for a function type (isUnambiguouslyStartOfFunctionType): a "..." comes after it, or a
// parameter's start (a name, after any modifiers, or a binding pattern in brackets) before a
// ":", ",", "?" or "=", or before a ")" that a "=>" follows. The empty parameters of () => T hold
// nothing that a parenthesized type does not, so they read as one.
func (l *typeList) isFunctionTypeParen() bool {
	tmp := l.tmp
	src := l.s.src
	st := tmp.save()
	defer tmp.restore(st)
	tok, err := tmp.nextToken()
	if err != nil {
		return false
	}
	if tok.kind == tokSpread {
		return true
	}
	for tok.kind == tokIdent && isModifierWord(src, tok) {
		mark := tmp.save()
		next, err := tmp.nextToken()
		if err != nil || (next.kind != tokIdent && next.kind != tokLBracket && next.kind != tokLBrace) {
			tmp.restore(mark)
			break
		}
		tok = next
	}
	switch tok.kind {
	case tokIdent:
	case tokLBracket, tokLBrace:
		for depth := 1; depth > 0; {
			t, err := tmp.nextToken()
			if err != nil || t.kind == tokEOF {
				return false
			}
			switch t.kind {
			case tokLParen, tokLBracket, tokLBrace:
				depth++
			case tokRParen, tokRBracket, tokRBrace:
				depth--
			}
		}
	default:
		return false
	}
	tok, err = tmp.nextToken()
	if err != nil {
		return false
	}
	switch tok.kind {
	case tokColon, tokComma, tokQuestion, tokEq:
		return true
	case tokRParen:
		tok, err = tmp.nextToken()
		return err == nil && tok.kind == tokArrow
	}
	return false
}

// isForeign reports whether tok, read where a type stands, is a token that TypeScript 5.9.3's
// type grammar never holds there, so that its list ends at it:
//   - a "/", "++", "--" or "?."; in a bracket, an operator other than "|", "&", "-" and "??";
//   - a "-", "??" or "*" but where a type starts, and a token other than a number after a "-";
//   - a "..." outside every bracket, a "=" but before a type
//     parameter's default, a "=>" but after a ")", and in a bracket a ">" that no "<" in it
//     opened;
//   - after a type (completesType): as or satisfies, but as a name after asserts or a type
//     parameter's const, in or out; a "(", but in import(…) and function(…) and after a function
//     type's type parameters; a literal; a "[" on a new line, which TypeScript reads as no
//     indexed access (parsePostfixTypeOrHigher); and a "<" on a new line, which it reads as no
//     type arguments (parseTypeArgumentsOfTypeReference and parseTypeQuery read them only where
//     !scanner.hasPrecedingLineBreak());
//   - after a type that ends with a bracket, a literal or a ">": a name other than extends, and a
//     ".", but after import(…).
func (l *typeList) isForeign(tok tsToken) bool {
	src := l.s.src
	prev := l.prev
	if prev.kind == tokOtherPunct && src[prev.start] == '-' && tok.kind != tokNumber {
		return true
	}
	afterType := completesType(src, prev)
	afterBracket := afterType && prev.kind != tokIdent
	switch tok.kind {
	case tokSlash, tokPlusPlus, tokMinusMinus, tokQuestionDot:
		return true
	case tokOtherPunct:
		switch string(src[tok.start:tok.end]) {
		case "|", "&":
			return false
		case "-", "??":
			return !l.typeStarts
		}
		return true
	case tokStar:
		return !l.typeStarts
	case tokSpread:
		return len(l.brackets) == 0
	case tokEq:
		n := len(l.angles)
		return n == 0 || !l.angles[n-1].params
	case tokArrow:
		return prev.kind != tokRParen
	case tokGT:
		n := len(l.angles)
		return len(l.brackets) > 0 && (n == 0 || l.angles[n-1].depth != len(l.brackets))
	case tokIdent:
		if afterBracket {
			return !tok.isWord(src, "extends")
		}
		return afterType && (tok.isWord(src, "as") || tok.isWord(src, "satisfies")) &&
			!prev.isIdentText(src, "asserts") && !prev.isIdentText(src, "const") &&
			!prev.isIdentText(src, "in") && !prev.isIdentText(src, "out")
	case tokLParen:
		return afterType && !prev.isIdentText(src, "import") && !prev.isIdentText(src, "function") &&
			(prev.kind != tokGT || !l.paramsClosed)
	case tokString, tokNumber, tokNoSubTemplate, tokTemplateHead:
		return afterType
	case tokDot:
		return afterBracket && (prev.kind != tokRParen || l.closed != importBracket)
	case tokLBracket, tokLT:
		return afterType && tok.newLine
	}
	return false
}

// isModifierWord reports whether tok is a modifier TypeScript 5.9.3 reads before a parameter's
// name (isModifierKind).
func isModifierWord(src []byte, tok tsToken) bool {
	switch string(src[tok.start:tok.end]) {
	case "abstract", "accessor", "async", "const", "declare", "default", "export", "in", "out",
		"override", "private", "protected", "public", "readonly", "static":
		return true
	}
	return false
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
