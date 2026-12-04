package transform

func (s *tsScanner) checkForms(tok tsToken) {
	if tok.kind != tokIdent || tok.propName {
		return
	}
	switch string(s.src[tok.start:tok.end]) {
	case "import":
		s.matchImport(tok)
	case "export":
		s.matchExport(tok)
	case "require":
		s.matchRequire(tok)
	case "new":
		s.matchNewURL(tok)
	case "mock":
		s.matchMockModule(tok)
	}
}

func (s *tsScanner) recordLiteral(lit tsToken, form SpecifierForm) {
	if lit.kind != tokString && lit.kind != tokNoSubTemplate {
		return
	}
	raw := s.src[lit.start:lit.end]
	// A string or no-substitution template token holds both its quotes.
	val := decodeJSStringBody(raw[1:len(raw)-1], lit.kind == tokNoSubTemplate)
	if !isRelativeSpecifier(val) {
		return
	}
	s.specs = append(s.specs, Specifier{
		Start: lit.start,
		End:   lit.end,
		Quote: lit.quote,
		Value: val,
		Text:  string(raw),
		Form:  form,
	})
}

// recordCallArgument records the first argument of a call whose "(" p has read, where it is a
// string or a no-substitution template followed by ")" or ",".
func (s *tsScanner) recordCallArgument(p *tsLookahead, form SpecifierForm) {
	arg, ok := p.next()
	if !ok || (arg.kind != tokString && arg.kind != tokNoSubTemplate) {
		return
	}
	after, ok := p.next()
	if !ok || (after.kind != tokRParen && after.kind != tokComma) {
		return
	}
	s.recordLiteral(arg, form)
}

// recordFromLiteral records the string of `from "s"`, where those are the next two tokens of p.
func (s *tsScanner) recordFromLiteral(p *tsLookahead, form SpecifierForm) {
	from, ok := p.next()
	if !ok || !from.isIdentText(s.src, "from") {
		return
	}
	if lit, ok := p.next(); ok && lit.kind == tokString {
		s.recordModuleSpecifier(lit, form)
	}
}

// recordModuleSpecifier records lit, the module specifier of an import or export declaration,
// and notes where the declaration, so the statement, ends: at lit, or at the "}" that closes the
// "{" of the import attributes, with { … } or assert { … } on lit's line, which TypeScript 5.9.3
// reads as part of the declaration (tryParseImportAttributes).
func (s *tsScanner) recordModuleSpecifier(lit tsToken, form SpecifierForm) {
	s.declEnd = lit.end
	p := tsLookahead{src: s.src, pos: lit.end}
	if kw, ok := p.next(); ok && !kw.newLine && (kw.isIdentText(s.src, "with") || kw.isIdentText(s.src, "assert")) {
		if lb, ok := p.next(); ok && lb.kind == tokLBrace {
			s.declEnd = 0
			s.attrsAt = lb.start + 1
		}
	}
	s.recordLiteral(lit, form)
}

// recordImportEquals records the string of `import n = require("s")`, where p has read the "=",
// and notes where the declaration ends: at that ")", or at the last name of `import n = a.b`.
func (s *tsScanner) recordImportEquals(p *tsLookahead) {
	name, ok := p.next()
	if !ok || name.kind != tokIdent {
		return
	}
	next, ok := p.next()
	if !ok {
		return
	}
	if next.kind == tokLParen && name.isIdentText(s.src, "require") {
		lit, ok := p.next()
		if !ok || (lit.kind != tokString && lit.kind != tokNoSubTemplate) {
			return
		}
		if rp, ok := p.next(); ok && rp.kind == tokRParen {
			s.declEnd = rp.end
			s.recordLiteral(lit, FormImportEquals)
		}
		return
	}
	end := name.end
	for next.kind == tokDot {
		part, ok := p.next()
		if !ok || part.kind != tokIdent {
			return
		}
		end = part.end
		if next, ok = p.next(); !ok {
			break
		}
	}
	s.declEnd = end
}

func (s *tsScanner) matchImport(tok tsToken) {
	p := tsLookahead{src: s.src, pos: tok.end}
	t1, ok := p.next()
	if !ok {
		return
	}
	if t1.kind == tokString {
		s.recordModuleSpecifier(t1, FormImport)
		return
	}
	if t1.kind == tokLParen {
		form := FormImportCall
		if s.inAnyType() {
			form = FormImportType
		}
		s.recordCallArgument(&p, form)
		return
	}
	if t1.kind == tokDot || t1.kind == tokColon || t1.kind == tokSemi || t1.kind == tokEOF {
		return
	}

	cur := t1
	if cur.isIdentText(s.src, "type") || cur.isIdentText(s.src, "defer") {
		pSave := p
		t2, ok := p.next()
		if !ok {
			return
		}
		if (t2.kind == tokIdent || t2.kind == tokStar || t2.kind == tokLBrace) && !t2.isIdentText(s.src, "from") {
			cur = t2
		} else {
			p = pSave
		}
	}

	if cur.kind == tokIdent {
		pSave := p
		if t2, ok := p.next(); ok && t2.kind == tokEq {
			s.recordImportEquals(&p)
			return
		}
		p = pSave
	}

	if cur.kind == tokIdent {
		next, ok := p.next()
		if !ok {
			return
		}
		if next.isIdentText(s.src, "from") {
			lit, ok := p.next()
			if ok && lit.kind == tokString {
				s.recordModuleSpecifier(lit, FormImport)
			}
			return
		}
		if next.kind != tokComma {
			return
		}
		cur, ok = p.next()
		if !ok {
			return
		}
	}

	if cur.kind == tokStar {
		asTok, ok := p.next()
		if !ok || !asTok.isIdentText(s.src, "as") {
			return
		}
		nsTok, ok := p.next()
		if !ok || nsTok.kind != tokIdent {
			return
		}
		s.recordFromLiteral(&p, FormImport)
		return
	}

	if cur.kind == tokLBrace {
		if !skipBalancedBraces(&p) {
			return
		}
		s.recordFromLiteral(&p, FormImport)
	}
}

func (s *tsScanner) matchExport(tok tsToken) {
	p := tsLookahead{src: s.src, pos: tok.end}
	cur, ok := p.next()
	if !ok {
		return
	}
	if cur.isIdentText(s.src, "type") {
		cur, ok = p.next()
		if !ok {
			return
		}
	}
	if cur.kind == tokStar {
		next, ok := p.next()
		if !ok {
			return
		}
		if next.isIdentText(s.src, "as") {
			ns, ok := p.next()
			if !ok || (ns.kind != tokIdent && ns.kind != tokString) {
				return
			}
			next, ok = p.next()
			if !ok {
				return
			}
		}
		if !next.isIdentText(s.src, "from") {
			return
		}
		lit, ok := p.next()
		if ok && lit.kind == tokString {
			s.recordModuleSpecifier(lit, FormExport)
		}
		return
	}
	if cur.kind == tokLBrace {
		if !skipBalancedBraces(&p) {
			return
		}
		s.recordFromLiteral(&p, FormExport)
	}
}

func skipBalancedBraces(p *tsLookahead) bool {
	depth := 1
	for depth > 0 {
		t, ok := p.next()
		if !ok || t.kind == tokEOF {
			return false
		}
		switch t.kind {
		case tokLBrace:
			depth++
		case tokRBrace:
			depth--
		}
	}
	return true
}

func (s *tsScanner) matchRequire(tok tsToken) {
	if s.prev.isWord(s.src, "new") || s.prev.isWord(s.src, "function") {
		return
	}
	p := tsLookahead{src: s.src, pos: tok.end}
	if !s.callParen(&p) {
		return
	}
	s.recordCallArgument(&p, FormRequire)
}

func (s *tsScanner) matchNewURL(tok tsToken) {
	p := tsLookahead{src: s.src, pos: tok.end}
	urlTok, ok := p.next()
	if !ok || !urlTok.isIdentText(s.src, "URL") {
		return
	}
	if !s.callParen(&p) {
		return
	}
	arg1, ok := p.next()
	if !ok || (arg1.kind != tokString && arg1.kind != tokNoSubTemplate) {
		return
	}
	comma, ok := p.next()
	if !ok || comma.kind != tokComma {
		return
	}
	tImp, ok := p.next()
	if !ok || !tImp.isIdentText(s.src, "import") {
		return
	}
	tDot1, ok := p.next()
	if !ok || tDot1.kind != tokDot {
		return
	}
	tMeta, ok := p.next()
	if !ok || !tMeta.isIdentText(s.src, "meta") {
		return
	}
	tDot2, ok := p.next()
	if !ok || tDot2.kind != tokDot {
		return
	}
	tURL, ok := p.next()
	if !ok || !tURL.isIdentText(s.src, "url") {
		return
	}
	endTok, ok := p.next()
	if !ok {
		return
	}
	if endTok.kind == tokComma {
		endTok, ok = p.next()
		if !ok {
			return
		}
	}
	if endTok.kind != tokRParen {
		return
	}
	s.recordLiteral(arg1, FormNewURL)
}

func (s *tsScanner) matchMockModule(tok tsToken) {
	if s.prev.isWord(s.src, "new") || s.prev.isWord(s.src, "function") {
		return
	}
	p := tsLookahead{src: s.src, pos: tok.end}
	dot, ok := p.next()
	if !ok || dot.kind != tokDot {
		return
	}
	mod, ok := p.next()
	if !ok || !mod.isIdentText(s.src, "module") {
		return
	}
	if !s.callParen(&p) {
		return
	}
	s.recordCallArgument(&p, FormMockModule)
}

// callParen reads with p the "(" of a call, after the type arguments a TypeScript file may give
// the callee first: require<T>("./a") calls require with "./a".
func (s *tsScanner) callParen(p *tsLookahead) bool {
	t, ok := p.next()
	if ok && t.kind == tokLT && !s.js {
		if t, ok = s.skipTypeArguments(t.end); ok {
			p.pos = t.end
		}
	}
	return ok && t.kind == tokLParen
}
