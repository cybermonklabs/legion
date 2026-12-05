package transform

// advanceState moves the scanner's state past tok, the token the scan has just read: the heads
// and the type tok goes on with or ends, then what tok itself opens, closes or starts.
func (s *tsScanner) advanceState(tok tsToken) {
	prev := s.prev
	prevPrev := s.prevPrev

	if tok.isWord(s.src, "await") && prev.isWord(s.src, "for") {
		s.forAwait = true
	} else if tok.kind != tokLParen {
		s.forAwait = false
	}
	s.continueHeads(tok)
	s.endTypeBefore(tok, prev)

	switch tok.kind {
	case tokLParen:
		s.openParen(tok, prev)
	case tokRParen:
		s.closeParen()
	case tokLBracket:
		s.openBracket(tok)
	case tokRBracket:
		s.closeBracket()
	case tokLBrace:
		s.openBrace(tok, prev, prevPrev)
	case tokRBrace:
		s.closeBrace(tok)
	case tokTemplateHead, tokTemplateMiddle:
		s.openSubstitution()
	case tokTemplateTail, tokNoSubTemplate, tokString, tokNumber, tokRegex:
		s.regexAllowed = false
		s.stmtStart = false
	case tokQuestion:
		s.question(tok, prev)
	case tokColon:
		s.colon(prev)
	case tokArrow:
		s.arrow(prev)
	case tokEq:
		s.equals()
	case tokLT:
		s.lessThan(tok, prev)
	case tokGT:
		s.greaterThan()
	case tokSemi:
		s.semicolon()
	case tokBang:
		// TypeScript reads no non-null "!" after a line break: there it is a prefix one, before
		// an operand. The definite "!" of a declared name (let v!: T) ends the declaration but
		// for its type.
		switch {
		case tok.newLine:
			s.regexAllowed = true
			s.stmtStart = false
		case s.isDeclaredName(prev, prevPrev):
			s.regexAllowed = true
			s.stmtStart = true
		default:
			s.stmtStart = false
		}
	case tokPlusPlus, tokMinusMinus:
		// TypeScript reads no postfix "++" or "--" after a line break: there it is a prefix one,
		// before an operand.
		if tok.newLine {
			s.regexAllowed = true
		}
		s.stmtStart = false
	case tokStar:
		s.star(tok, prev)
	case tokIdent:
		s.word(tok, prev, prevPrev)
	default:
		s.punct(tok, prev)
	}

	// The token that ends an import or export declaration ends the statement.
	if tok.end == s.declEnd {
		s.regexAllowed = true
		s.stmtStart = true
	}

	s.prevPrev = prev
	s.prev = tok
}

// continueHeads ends each head that tok does not go on with, and the run of decorators tok is
// not part of.
func (s *tsScanner) continueHeads(tok tsToken) {
	// A function's head holds a "*", its name and its type parameters before the "(" of its
	// parameters, and only its return type comes between their ")" and its body's "{".
	if s.fnHead && !s.inAnyType() && tok.kind != tokIdent && tok.kind != tokStar && tok.kind != tokLT && tok.kind != tokGT && tok.kind != tokLParen {
		s.fnHead = false
	}
	if s.fnBody && !s.inType && tok.kind != tokColon && tok.kind != tokLBrace {
		s.fnBody = false
	}
	// A namespace's or module's name, dotted or a string, comes before its body's "{".
	if s.nsHead && tok.kind != tokIdent && tok.kind != tokDot && tok.kind != tokString && tok.kind != tokLBrace {
		s.nsHead = false
	}
	// Decorators, each an @ before a name, a member access or a call, come before a class or a
	// member, a generator's * included, at their bracket's depth.
	if s.decorDepth > 0 {
		depth := len(s.stack) + 1
		if depth < s.decorDepth || (depth == s.decorDepth && tok.kind != tokIdent && tok.kind != tokDot && tok.kind != tokLParen && tok.kind != tokStar && !isDecoratorAt(s.src, tok)) {
			s.decorDepth = 0
		}
	}
}

// endHeads ends the head of a class, of a namespace or module, and of an interface or type
// alias, at its body's "{" or at a ";".
func (s *tsScanner) endHeads() {
	s.classHead = false
	s.classExpr = false
	s.nsHead = false
	s.typeHead = false
}

// endTypeBefore ends the type read at its own level before tok, where tok cannot go on with it.
func (s *tsScanner) endTypeBefore(tok, prev tsToken) {
	if !s.inType || s.typeAngleDepth != 0 {
		return
	}
	switch tok.kind {
	case tokSemi:
		s.inType = false
	case tokEq:
		if !s.typeHead {
			s.inType = false
		}
	case tokComma:
		// A "," ends a type that started in its bracket, which holds a list of parameters,
		// elements or properties rather than the type.
		if s.atTypeLevel() {
			s.inType = false
		}
	default:
		// An operator after a type, other than | and &, ends the type: the expression goes
		// on with it.
		if s.atTypeLevel() && completesType(s.src, prev) && s.isExpressionOperator(tok) {
			s.inType = false
		}
	}
}

func (s *tsScanner) openParen(tok, prev tsToken) {
	parenHead := s.forAwait ||
		prev.isWord(s.src, "if") ||
		prev.isWord(s.src, "for") ||
		prev.isWord(s.src, "while") ||
		prev.isWord(s.src, "with")
	s.forAwait = false
	fnParams := false
	if !s.inAnyType() {
		fnParams = s.fnHead && s.fnExpr
		s.fnHead = false
	}
	// A "(" in a type, also in a type list, opens a parenthesized or function type.
	s.push(bracketFrame{open: '(', pos: tok.start, parenHead: parenHead, fnParams: fnParams, inParenOfType: s.inAnyType()})
	s.ternaryDepth = 0
	if !s.inAnyType() {
		s.typeAngleDepth = 0
	}
	s.regexAllowed = true
	s.stmtStart = false
}

func (s *tsScanner) closeParen() {
	if len(s.stack) == 0 || s.stack[len(s.stack)-1].open != '(' {
		s.regexAllowed = false
		s.stmtStart = false
		return
	}
	frame := s.pop()
	s.regexAllowed = frame.parenHead
	s.stmtStart = frame.parenHead
	if frame.fnParams {
		s.fnBody = true
	}
}

func (s *tsScanner) openBracket(tok tsToken) {
	s.push(bracketFrame{open: '[', pos: tok.start})
	s.ternaryDepth = 0
	s.regexAllowed = true
	s.stmtStart = false
}

func (s *tsScanner) closeBracket() {
	if len(s.stack) > 0 && s.stack[len(s.stack)-1].open == '[' {
		s.pop()
		s.stmtStart = false
	}
	s.regexAllowed = false
}

func (s *tsScanner) openBrace(tok, prev, prevPrev tsToken) {
	// A "{" in a type list of a class's, an interface's or a type alias's head opens an
	// object type, not the body.
	braceBlock := s.isBraceBlock(prev, prevPrev)
	isClassBody := s.classHead && s.typeAngleDepth == 0
	isTypeBody := !isClassBody && (s.typeHead || s.inAnyType())
	if isClassBody {
		s.inType = false
	}
	// A "{" in a type goes on with it after a token that a type follows, a prefix "!" (!{})
	// among them, whose token before completes no type; elsewhere it ends the type.
	if s.inType && !s.typeHead && s.typeAngleDepth == 0 && prev.kind != tokEq && prev.kind != tokColon &&
		prev.kind != tokOtherPunct && prev.kind != tokArrow && prev.kind != tokComma &&
		prev.kind != tokLParen && prev.kind != tokLBracket && prev.kind != tokLT &&
		(prev.kind != tokBang || completesType(s.src, prevPrev)) &&
		!prev.isWord(s.src, "extends") && !prev.isWord(s.src, "as") && !prev.isWord(s.src, "satisfies") {
		s.inType = false
		isTypeBody = false
		braceBlock = true
	}
	exprBody := (isClassBody && s.classExpr) || (s.fnBody && !isTypeBody)
	if !isTypeBody {
		s.fnBody = false
	}
	if s.typeAngleDepth == 0 {
		s.endHeads()
	}
	s.push(bracketFrame{open: '{', pos: tok.start, braceBlock: braceBlock, exprBody: exprBody, typeBody: isTypeBody, braceClassBody: isClassBody})
	s.ternaryDepth = 0
	s.typeAngleDepth = 0
	s.inType = isTypeBody
	s.regexAllowed = true
	s.stmtStart = braceBlock
}

func (s *tsScanner) closeBrace(tok tsToken) {
	if len(s.stack) == 0 || s.stack[len(s.stack)-1].open != '{' {
		s.regexAllowed = false
		s.stmtStart = false
		return
	}
	// The "}" of a function or class expression ends an expression, after which a "/"
	// divides; that of another block ends a statement.
	frame := s.pop()
	if frame.pos+1 == s.attrsAt {
		s.declEnd = tok.end
		s.attrsAt = 0
	}
	s.regexAllowed = frame.braceBlock && !frame.exprBody
	s.stmtStart = (frame.braceBlock || frame.braceClassBody) && !frame.exprBody
}

func (s *tsScanner) openSubstitution() {
	// The substitution of a template literal type holds a type; that of a template, an
	// expression.
	if !s.inAnyType() {
		s.inType = false
		s.typeAngleDepth = 0
	}
	s.ternaryDepth = 0
	s.regexAllowed = true
	s.stmtStart = false
}

func (s *tsScanner) question(tok, prev tsToken) {
	switch {
	case s.atTypeLevel() && s.condPending > 0:
		// The ? of a conditional type.
		s.condPending--
		s.condOpen++
	case prev.end == s.memberWord:
		// The ? after a member's name marks the member optional; a line break after it ends
		// the member.
		s.memberWord = tok.end
	case s.inType && !s.atTypeLevel(), s.isOptionalMarker(tok.end):
	default:
		// A ternary's ?, which ends a type before it.
		s.inType = false
		s.ternaryDepth++
	}
	s.regexAllowed = true
	s.stmtStart = false
}

func (s *tsScanner) colon(prev tsToken) {
	stmtStart := false
	switch {
	case s.atTypeLevel() && s.condOpen > 0:
		// The : of a conditional type.
		s.condOpen--
	case s.atTypeLevel() && s.ternaryDepth > 0:
		// A ternary's :, which ends the type before it.
		s.inType = false
		s.ternaryDepth--
	case s.inType && !s.atTypeLevel():
	case s.ternaryDepth > 0:
		s.ternaryDepth--
	case !s.inType && s.isTypeAnnotationColon(prev):
		s.enterType(false)
	default:
		// The : of a case, a label or a property, which ends a type before it; in a block a
		// statement follows it.
		s.inType = false
		stmtStart = len(s.stack) == 0 || s.stack[len(s.stack)-1].braceBlock
	}
	s.regexAllowed = true
	s.stmtStart = stmtStart
}

func (s *tsScanner) arrow(prev tsToken) {
	if s.inType && prev.kind != tokRParen && !s.isInsideTypeContext() {
		s.inType = false
	}
	s.regexAllowed = true
	s.stmtStart = false
}

func (s *tsScanner) equals() {
	// The "=" of a type alias, not that of a default in its type parameters.
	if s.typeHead && s.typeAngleDepth == 0 {
		s.typeHead = false
		s.enterType(false)
	}
	s.regexAllowed = true
	s.stmtStart = false
}

func (s *tsScanner) lessThan(tok, prev tsToken) {
	// Where an operand goes, a "<" opens a type assertion's type or a generic arrow's type
	// parameters: always in a TypeScript file, and where TypeScript's TSX lookahead says so
	// in a JSX-capable one (a "<" that opens JSX is read before this).
	operand := s.regexAllowed && !s.inAnyType() && (!s.jsx || s.isTSXGenericArrow(tok.end))
	// TypeScript reads type parameters in every dialect: after a function's or a method's
	// name, and after the async of an arrow that its TSX lookahead takes in a JSX-capable
	// file. It reads type arguments in an expression only in a TypeScript file.
	params := s.fnHead || s.isMemberName(prev) ||
		(s.jsx && prev.isWord(s.src, "async") && !tok.newLine && s.isTSXGenericArrow(tok.end))
	if s.inAnyType() || s.typeHead || s.classHead || operand || params ||
		(!s.regexAllowed && s.looksLikeGenericCallTypeArgs(tok.end)) {
		if operand {
			s.operandAngle = len(s.stack) + 1
		}
		s.typeAngleDepth++
	}
	s.regexAllowed = true
	s.stmtStart = false
}

func (s *tsScanner) greaterThan() {
	// A ">" that closes type arguments ends a type or a callee, after which a "/" divides;
	// one that closes a type assertion's type comes before its operand.
	closes := s.typeAngleDepth > 0
	operand := false
	if closes {
		s.typeAngleDepth--
		if s.typeAngleDepth == 0 && s.operandAngle == len(s.stack)+1 {
			operand = true
			s.operandAngle = 0
		}
	}
	s.regexAllowed = !closes || operand
	s.stmtStart = false
}

func (s *tsScanner) semicolon() {
	s.endHeads()
	s.inType = false
	s.typeAngleDepth = 0
	s.operandAngle = 0
	s.ternaryDepth = 0
	s.regexAllowed = true
	s.stmtStart = true
}

func (s *tsScanner) star(tok, prev tsToken) {
	// The * of a generator member, whose name may come before type parameters.
	if s.startsMember(prev, tok) {
		s.memberWord = tok.end
	}
	s.regexAllowed = true
	s.stmtStart = false
}

// word moves the state past a name: a name or a modifier that starts a member is recorded, and a
// keyword starts a head or a type, or decides what may follow it.
func (s *tsScanner) word(tok, prev, prevPrev tsToken) {
	if tok.propName {
		s.regexAllowed = false
		s.stmtStart = false
		return
	}
	member := s.startsMember(prev, tok)
	if member {
		s.memberWord = tok.end
	}
	if s.isDeclaredName(tok, prev) {
		// A declared name is a name, also where its text is a keyword's (let of, let as): no
		// operator goes on with it, the declaration ends after it but for its definite "!", its
		// type, its initializer or the next name, and what a line break puts after it starts a
		// statement.
		s.regexAllowed = true
		s.stmtStart = true
		return
	}
	word := string(s.src[tok.start:tok.end])
	regexAllowed := isExpressionKeyword(word)
	stmtStart := word == "else" || word == "do" || word == "try" || word == "finally" || word == "export"
	switch word {
	case "async":
		// The modifier of a function on its line: the function is read where async is.
		if s.isAsyncFunction(tok.end) {
			regexAllowed, stmtStart = s.regexAllowed, s.stmtStart
		}
	case "function", "class":
		// As a member's name ({ class: a < b }, { async function() {} }) the word starts no head.
		if !member {
			s.startFunctionOrClass(word, tok, prev, prevPrev)
		}
	case "namespace", "module":
		// A declaration, where a name or a string follows on its line.
		s.nsHead = s.isModuleName(tok.end)
	case "implements":
		if s.classHead {
			s.enterType(false)
		}
	case "interface":
		// A declaration starts a statement, also on a line after one with no ";".
		if (s.stmtStart || tok.newLine || prev.isWord(s.src, "export") || prev.isWord(s.src, "declare") || prev.isWord(s.src, "default")) && s.nextIsName(tok.end) {
			s.typeHead = true
		}
	case "type":
		if (s.stmtStart || tok.newLine || prev.isWord(s.src, "export") || prev.isWord(s.src, "declare")) && s.looksLikeTypeAlias(tok.end) {
			s.typeHead = true
		}
	case "as", "satisfies":
		// It starts a type, also after the type of an as or satisfies before it, and in the
		// braces of an import or export, whose "}" ends that type. After a line break it is a
		// name: TypeScript reads no as or satisfies there as an operator.
		if !tok.newLine && (!s.inType || (s.atTypeLevel() && completesType(s.src, prev))) && prev.kind != tokStar {
			s.enterType(true)
		}
	case "extends":
		// A class's extends takes an expression, which a regular expression can start. At a
		// type's level it starts a conditional type. In a conditional type's extends clause,
		// that of an infer is the infer's constraint (infer U extends B); elsewhere TypeScript
		// reads it as a conditional type's.
		if s.classHead && s.typeAngleDepth == 0 {
			regexAllowed = true
		}
		if s.atTypeLevel() && (s.condPending == 0 || !prevPrev.isWord(s.src, "infer")) {
			s.condPending++
		}
	case "default":
		// After export, an expression follows, but for the declarations above; in a switch,
		// a ":".
		if prev.isWord(s.src, "export") {
			regexAllowed = true
		} else {
			stmtStart = true
		}
	case "of":
		// The of of a for head, after its binding, goes before an expression.
		regexAllowed = s.isForOf(prev)
	}
	s.regexAllowed = regexAllowed
	s.stmtStart = stmtStart
}

// startFunctionOrClass starts the head of the function or class that word, at tok, begins. Read
// where an operand goes, it is an expression, whose "}" ends an expression; after export default
// it is a declaration. A decorated class is read where its first decorator is. In a type, and
// before a token no head begins with, the word is a name.
func (s *tsScanner) startFunctionOrClass(word string, tok, prev, prevPrev tsToken) {
	if s.inAnyType() || !s.beginsHead(word, tok.end) {
		return
	}
	exportDefault := prev.isWord(s.src, "default") || (prev.isWord(s.src, "async") && prevPrev.isWord(s.src, "default"))
	expr := s.regexAllowed && !s.stmtStart && !exportDefault
	if word == "class" {
		if s.decorDepth == len(s.stack)+1 {
			expr = s.decorExpr
			s.decorDepth = 0
		}
		s.classHead = true
		s.classExpr = expr
	} else {
		s.fnHead = true
		s.fnExpr = expr
	}
}

// punct moves the state past any other punctuator: an @ may start a run of decorators.
func (s *tsScanner) punct(tok, prev tsToken) {
	if s.decorDepth == 0 && isDecoratorAt(s.src, tok) {
		// The first of a run of decorators: the class after them is read where it is.
		s.decorDepth = len(s.stack) + 1
		s.decorExpr = s.regexAllowed && !s.stmtStart && !prev.isWord(s.src, "default")
	}
	s.regexAllowed = tok.kind != tokDot && tok.kind != tokQuestionDot
	s.stmtStart = false
}

func (s *tsScanner) isBraceBlock(prev, prevPrev tsToken) bool {
	// A "{" in a type list opens an object type.
	if s.typeAngleDepth > 0 {
		return false
	}
	if s.classHead || s.typeHead || s.nsHead || s.stmtStart {
		return true
	}
	switch prev.kind {
	case tokEOF, tokSemi, tokRParen, tokArrow, tokRBrace:
		return true
	case tokLBrace, tokColon:
		return len(s.stack) == 0 || s.stack[len(s.stack)-1].braceBlock
	case tokIdent:
		if prev.propName {
			return false
		}
		switch string(s.src[prev.start:prev.end]) {
		case "else", "try", "finally", "catch", "do", "static", "get", "set":
			return true
		case "in", "instanceof":
			// An operator's operand, also after a name that a declaration's keyword can be
			// (declare in {}).
			return false
		}
		return prevPrev.isWord(s.src, "class") || prevPrev.isWord(s.src, "extends") ||
			prevPrev.isWord(s.src, "implements") || prevPrev.isWord(s.src, "enum") ||
			prevPrev.isWord(s.src, "interface") || prevPrev.isWord(s.src, "declare")
	default:
		return false
	}
}

func (s *tsScanner) isOptionalMarker(afterQ int) bool {
	p := tsLookahead{src: s.src, pos: afterQ}
	next, ok := p.next()
	if !ok {
		return false
	}
	return next.kind == tokColon || next.kind == tokComma || next.kind == tokRParen || next.kind == tokEq || next.kind == tokSemi
}

// beginsHead reports whether the token after the class or function that ends at pos can begin
// its head: a name, "<", or a class's "{" or a function's "*" or "(". A ":", ",", "}", "?" or
// "=" after it makes the word a property's name.
func (s *tsScanner) beginsHead(word string, pos int) bool {
	p := tsLookahead{src: s.src, pos: pos}
	next, ok := p.next()
	if !ok {
		return false
	}
	switch next.kind {
	case tokIdent, tokLT:
		return true
	case tokLBrace:
		return word == "class"
	case tokStar, tokLParen:
		return word == "function"
	}
	return false
}

// isModuleName reports whether a name or a string follows the namespace or module that ends at
// pos on its line, so it declares one (TypeScript 5.9.3's
// nextTokenIsIdentifierOrStringLiteralOnSameLine).
func (s *tsScanner) isModuleName(pos int) bool {
	p := tsLookahead{src: s.src, pos: pos}
	name, ok := p.next()
	return ok && !name.newLine && (name.kind == tokIdent || name.kind == tokString)
}

// isDecoratorAt reports whether tok is the @ of a decorator.
func isDecoratorAt(src []byte, tok tsToken) bool {
	return tok.kind == tokOtherPunct && tok.end-tok.start == 1 && src[tok.start] == '@'
}

// nextIsName reports whether a name follows pos, as that of an interface declaration does.
func (s *tsScanner) nextIsName(pos int) bool {
	p := tsLookahead{src: s.src, pos: pos}
	name, ok := p.next()
	return ok && name.kind == tokIdent
}

func (s *tsScanner) looksLikeTypeAlias(afterType int) bool {
	p := tsLookahead{src: s.src, pos: afterType}
	name, ok := p.next()
	if !ok || name.kind != tokIdent {
		return false
	}
	next, ok := p.next()
	if !ok {
		return false
	}
	return next.kind == tokEq || next.kind == tokLT
}

// isMemberName reports whether prev, the token before a "<", is the name of a class member or
// an object literal's method, whose "<" opens type parameters.
func (s *tsScanner) isMemberName(prev tsToken) bool {
	return prev.kind == tokIdent && prev.end == s.memberWord
}

// startsMember reports whether tok, a name or a "*" read after before, starts a class member or
// an object literal's member, as TypeScript 5.9.3 reads one: after the bracket or the member
// before it, after a modifier or a generator's * that starts the member, after a class member's
// decorators, and in a class body on a line after a member the line break ends. Elsewhere, as
// after an async that is an operand ({ run: async function () {} }), tok is an expression's.
func (s *tsScanner) startsMember(before, tok tsToken) bool {
	if len(s.stack) == 0 {
		return false
	}
	top := s.stack[len(s.stack)-1]
	classBody := top.braceClassBody
	if !classBody && (top.open != '{' || top.braceBlock || top.typeBody || top.isJSXExpr) {
		return false
	}
	switch before.kind {
	case tokLBrace:
		return true
	case tokComma:
		return !classBody
	case tokSemi, tokRBrace:
		return classBody
	case tokStar:
		if before.end == s.memberWord {
			return true
		}
	case tokIdent:
		if before.end == s.memberWord && isModifier(string(s.src[before.start:before.end])) {
			return true
		}
	}
	if classBody && s.decorDepth == len(s.stack)+1 && !s.decorExpr && !isDecoratorAt(s.src, before) {
		// After the decorators of a member, a name starts the member; the name after an @ is the
		// decorator's own.
		return true
	}
	return classBody && tok.newLine && s.lineBreakEndsMember(before, tok)
}

// isModifier reports whether word, before a class member's or an object literal member's name,
// can be its modifier or the get or set of an accessor.
func isModifier(word string) bool {
	switch word {
	case "static", "async", "public", "private", "protected", "readonly", "override", "abstract", "declare", "accessor", "get", "set":
		return true
	}
	return false
}

// lineBreakEndsMember reports whether the line break before tok ends the class member that
// before is part of, where TypeScript inserts a semicolon: after the member's name, its modifier
// or the ? that marks it optional, with no type or initializer after it, after a type, which the
// line break ends, and after an operand that tok cannot go on with, as a name cannot and a "*"
// can. A type the line break does not end, as after as, satisfies or keyof, goes on on the next
// line, which starts no member; so does the operand after "=", a ternary's "?", ":", "=>", an
// operator or a keyword that takes an operand.
func (s *tsScanner) lineBreakEndsMember(before, tok tsToken) bool {
	switch {
	case s.inAnyType():
		return false
	case before.end == s.memberWord, s.stmtStart:
		return true
	case s.regexAllowed:
		return false
	}
	return tok.kind != tokStar
}

// isAsyncFunction reports whether the async that ends at afterAsync is the modifier of a function,
// which follows it on its line.
func (s *tsScanner) isAsyncFunction(afterAsync int) bool {
	p := tsLookahead{src: s.src, pos: afterAsync}
	next, ok := p.next()
	return ok && !next.newLine && next.isIdentText(s.src, "function")
}

// isForOf reports whether an of after prev is the of of a for head: the innermost bracket is the
// head's "(", and prev ends the binding before it.
func (s *tsScanner) isForOf(prev tsToken) bool {
	if len(s.stack) == 0 {
		return false
	}
	top := s.stack[len(s.stack)-1]
	if top.open != '(' || !top.parenHead {
		return false
	}
	switch prev.kind {
	case tokRBracket, tokRBrace:
		return true
	case tokIdent:
		return !prev.isWord(s.src, "const") && !prev.isWord(s.src, "let") && !prev.isWord(s.src, "var") && !prev.isWord(s.src, "using")
	}
	return false
}

// isDeclaredName reports whether name, read after before, is the first name a let, const or var
// declaration declares, on the keyword's line. in and instanceof are operators, never a name:
// after the const of as const, whose type ends at them (x as const in o), and after a let that is
// a variable's name (let in o). Every other word after as const, and the name after the const of
// a type parameter, is read in a type, so declares none.
func (s *tsScanner) isDeclaredName(name, before tsToken) bool {
	return name.kind == tokIdent && !name.newLine && !s.inAnyType() && !s.isExpressionOperator(name) &&
		(before.isWord(s.src, "let") || before.isWord(s.src, "const") || before.isWord(s.src, "var"))
}

func isExpressionKeyword(word string) bool {
	switch word {
	case "return", "throw", "typeof", "void", "yield", "await", "delete",
		"in", "instanceof", "new", "do", "else", "case", "break", "continue", "debugger":
		return true
	}
	return false
}
