package pmdoc

import (
	"cmp"
	"crypto/sha256"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/util"
)

// inlineWithEscapes writes one textblock's inline nodes. Delimiters in text the escape rules leave
// alone can still pair into a mark the text never had, or break one it has: GFM reads a single
// tilde as a strikethrough delimiter and refuses a run of three, and asterisks and underscores pair
// across a hard break, around a reference or inside a link label. A bare URL's text can read back
// as another URL, or run on into the text written right after it, which the browser editor's
// engine continues a URL it reads in decoded text into up to whitespace; plain text can read back
// as an address. A mark's delimiter run beside punctuation inside it and a letter outside it opens
// or closes nothing (`**Which here?**Careful.`). A run whose text holds any of these (runNeeds) is
// read back after it is written, and when it does not come back as written it is written again in
// each spelling runSpellings lists, keeping the first that reads back, so a run that fails for
// another reason keeps the bytes it had.
//
// And the marks are written in one order, so a mark the next text still carries is closed and
// opened again inside that text's other marks wherever the order puts it after them: bold inside
// italic comes out as `*`, `**` and `*` side by side, one run of four asterisks. The parser splits
// such a fused run as written where its flanking allows, so a fused first writing that reads back
// is kept, as the writer before sjawhar/legion#2360 keeps it, and one that does not is written
// again in the plain respellings, as that writer writes it again. Only where none of those reads
// back is it written with open marks kept open (keepingOpen), each such spelling kept only where
// it reads back with no delimiter run fused.
// Then come those spellings again with the letter beside each such delimiter run written as a
// character reference, which is punctuation to the flanking rules, as the browser editor writes it
// (flanking).
//
// An email link is written explicit, and a run holding one is read back too: the text before it and
// the text after it, which the engine searches for an address each as a text of its own, can read
// back linked where the run's markdown read them once with the address. `a\_b@c.dd\.@y.zz` reads
// as the address `a_b@c.dd` and the text `.@y.zz`, but the engine links `.@y.zz` after
// `[a_b@c.dd](mailto:a_b@c.dd)`, and `x /www.` before an explicit link reads as a www URL. Last,
// where the run holds an email link, come all these spellings again with each email link written
// as its address (isBareEmailLink), its `@` escaped where the ats spellings escape them, so the
// address and the text beside it are one text again.
//
// It reads a run back under three readers: inlineMarkdown, which reads as every document is
// read now (editorRules), and the two readers Dispatch read stored markdown under before,
// storedMarkdown (storedRules: a `*` or `_` run may open or close beside a `*` or `_` but not a
// `~`, a `~` run is read by goldmark's strikethrough, which pairs runs of either length and
// refuses one after any `~`, and every run is paired in goldmark's one loop over them in order)
// and flankingMarkdown (flankingRules: those, with a `*` or `_` run judged by CommonMark's
// flanking rules alone). A writing's depth is how many of those readers, from inlineMarkdown, it
// reads back under (readsBackUnder), and the writer keeps the earliest writing of the greatest
// depth, the first writing counting first. Each depth asks more than the writer before the tilde
// pairing (sjawhar/legion#2360) asked at that step, so wherever its choice reads back under
// inlineMarkdown this writer makes it too. Stored markdown keeps its bytes wherever they read back
// as the browser editor reads them.
//
// Only where no writing so far reads back under inlineMarkdown is a run written again in each of
// lastResorts' spellings, so that none changes the bytes of a run another writing stores. A run
// none of the cases above reads back, but whose free asterisk run stands beside a bold or italic
// code span (delimitersInText's lastHeld), is read back as well, and written again only there.
// Only where none of those reads back either is it written in finalResorts' spellings, which
// write a letter beside a delimiter run as a reference wherever the flanking rules ask for
// punctuation there, keep a run that closes one mark and opens another, and size each code span
// to its own text; a run whose first writing fused a delimiter run, wrote one that cannot open or
// close where it must, or sized a code span otherwise is read back for them.
//
// What a writing reads back as is decided by its bytes alone, and many spellings write the same
// bytes: a flag the run gives nothing to change. So each spelling is written once and only bytes
// no writing before it wrote are read back, each under the readers in order until one refuses it,
// which is how many from the first it reads back under (readsBackUnder); the writing kept is then
// written again.
//
// A read that is provably the same parse as one already made is not made again (readsBackUnder):
// storedMarkdown reads markdown holding no `~` as inlineMarkdown does, since the rules differ only
// beside a `~`, and flankingMarkdown reads markdown as storedMarkdown does where no `*` or `_` run
// could open or close otherwise under flankingRules (flankingDivergenceKey). And a run whose first
// writing reads back under no reader, and that holds a space it can be cut at (runSegments),
// reads each later writing back a group of its segments at a time first: a writing one of whose
// groups does not read back under a reader does not read back under it whole either, so the run
// is read whole only where every group reads back under inlineMarkdown, and a group whose bytes an
// earlier writing wrote is not read again.
//
// Last, where no writing reads back under inlineMarkdown, the run is written in a spelling for each
// of its segments, each chosen as the search would choose it for that segment alone
// (spellBySegment), and kept where that reads back under inlineMarkdown. Where that fails too in a
// document holding a formula, and preferring Goldmark's closure to micromark's changes the run's
// references (mathAttentionFlanks), the search runs again with that preference: the first
// spelling, then those of runSpellings, lastResorts and finalResorts that open marks as written,
// the only ones that write those references, each list ranked as above and every writing read
// whole. The search reports an own-reader success, or restores its first writing provisionally;
// inlineWithEscapes decides the complete textblock before it is kept.
//
// A document holding a formula first plans its attention boundaries with the alternate markers
// (mathMarkers), which a component whose closure by both readers' letters fails tries before any
// reader's own closure. Where the plan writes a span with `_`, the run is searched with that plan
// first, with each writing read back whole, always, under inlineMarkdown and the browser's
// attention classes (readsBackWithAttention), and a writing that does not order its marks as
// written spells them with `*`. Where no writing of that search reads back, the markers and their
// references are taken back together and the run is searched again with the plan without them.
// Where the run holds strong or emphasis, each search with the plan tries each spelling that
// escapes a tilde first with it written `\~`, as the browser editor writes it, then as its
// reference (backslashTildesFirst). The writer keeps the reference elsewhere because stored
// documents hold it (textEscape), and none of them holds the math grammar.
//
// The complete writing is also read back under the browser's attention classes. Otherwise the
// unplanned base writing is searched and preferred where both readers hold it. Last, empty links
// surround each strong and emphasis delimiter outside link labels, separating it from adjacent
// syntax and from whitespace inside its span. Only a whole read under both readers keeps this
// spelling. A rejected separator restores an earlier supported writing, or the base where neither
// was supported; a failed partial reference repair is never the default restoration.
func (r *renderer) inlineWithEscapes(nodes []*Node, prefix string, context inlineContext) {
	if !r.holdsFormula {
		r.spellRun(nodes, prefix, context, false, nil)
		return
	}
	from := r.b.Len()
	context.leadingMathText = from == 0 && prefix == "" && !context.boundaries.cell
	plan := mathAttentionFlanks(nodes, context.boundaries.cell, mathMicromarkLetter, mathRetryMarkers|mathRetryOther)
	var readbacks *inlineReadbacks
	if plan.attention {
		readbacks = &inlineReadbacks{
			labels: referencedLabels(nodes), signature: inlineSignature(nodes), math: r.math,
			results: make(map[inlineReadKey]inlineReadResult),
		}
		context.backslashTildes = true
	}
	if plan.markers != nil {
		context.mathFlanks, context.mathMarkers = plan.references, plan.markers
		if r.spellRun(nodes, prefix, context, false, readbacks) || r.err != nil {
			return
		}
		r.b.Truncate(from)
		plan = mathAttentionFlanks(nodes, context.boundaries.cell, mathMicromarkLetter, mathRetryOther)
	}
	context.mathFlanks, context.mathMarkers = plan.references, nil
	preferredReads := r.spellRun(nodes, prefix, context, plan.fallback, readbacks)
	if r.err != nil || !plan.attention {
		return
	}
	preferredSource := inlineReadbackSource(r.b.Bytes()[from:], prefix)
	preferredBrowser, _ := readbacks.read(preferredSource, browserAttentionMarkdown)
	if preferredReads && preferredBrowser {
		return
	}
	// Compare whole writings, not independently settled reference components:
	// delimiter pairing can cross the two ends of a longer text.
	preferred := preferredSource
	if prefix != "" {
		preferred = string(r.b.Bytes()[from:])
	}
	r.b.Truncate(from)
	context.mathFlanks, context.mathMarkers, context.backslashTildes = nil, nil, false
	r.holdsFormula = false
	baseReads := r.spellRun(nodes, prefix, context, false, readbacks)
	r.holdsFormula = true
	if r.err != nil {
		return
	}
	baseSource := inlineReadbackSource(r.b.Bytes()[from:], prefix)
	baseBrowser, _ := readbacks.read(baseSource, browserAttentionMarkdown)
	if baseReads && baseBrowser {
		return
	}
	base := baseSource
	if prefix != "" {
		base = string(r.b.Bytes()[from:])
	}
	r.b.Truncate(from)
	r.writeInlineRun(nodes, prefix, context, runSpelling{
		escapes: delimitersAll, angleURLs: true, tildeBackslash: true, codeAlone: true,
		separateAttention: true,
	})
	if readbacks.depth(inlineReadbackSource(r.b.Bytes()[from:], prefix), true) > 0 {
		return
	}
	// A rejected separator, including one suppressed inside a link label, never
	// replaces an earlier supported writing. With neither supported, keep base.
	r.b.Truncate(from)
	if !baseReads && (preferredReads || preferredBrowser && !baseBrowser) {
		r.b.WriteString(preferred)
	} else {
		r.b.WriteString(base)
	}
}

// spellRun writes nodes in their first spelling and searches the others as inlineWithEscapes
// says, and reports whether the writing it keeps reads back under inlineMarkdown, or needs no
// read. fallback is whether context's references hold a component's closure by the reader the
// plan did not prefer (mathAttentionPlan.fallback), so the first writing is read back even where
// its text calls for no read. A run written with the alternate markers (context.mathMarkers) is
// always read back, whole, and under the browser's attention classes as well
// (readsBackWithAttention), and tries no Goldmark-preferred vector: inlineWithEscapes searches it
// again without them instead.
func (r *renderer) spellRun(nodes []*Node, prefix string, context inlineContext, fallback bool, readbacks *inlineReadbacks) bool {
	markers := context.mathMarkers != nil
	from := r.b.Len()
	fused := r.writeInlineRun(nodes, prefix, context, runSpelling{})
	needs := runNeedsOf(nodes, context, fused, r.misflanked(from))
	if r.err != nil || needs == (runNeeds{}) && !markers && !fallback {
		return true
	}
	var local inlineReadbacks
	if readbacks == nil {
		local = inlineReadbacks{labels: referencedLabels(nodes), signature: inlineSignature(nodes), math: r.math}
		readbacks = &local
	}
	labels, signature := readbacks.labels, readbacks.signature
	readsBack := func(written []byte) int {
		return readbacks.depth(inlineReadbackSource(written, prefix), markers)
	}
	// firstReads is how many of the readBackReaderCount readers, from the first, the first writing
	// reads back under.
	firstReads := readsBack(r.b.Bytes()[from:])
	if firstReads == readBackReaderCount {
		return true
	}
	written := string(r.b.Bytes()[from:])
	// segments is the run's segments, nil where it holds no cut or its first writing reads back
	// under a reader: only a run no writing reads back under inlineMarkdown is spelled by segment
	// (spellBySegment), and only its search reads groups of segments. A run written with the
	// alternate markers is read whole.
	var segments *runSegments
	if firstReads == 0 && !markers {
		segments = newRunSegments(nodes, prefix, r.math)
	}
	// readsByBytes is how many of those readers, from the first, each writing read back so far
	// reads back under, by the digest of its bytes.
	readsByBytes := map[[sha256.Size]byte]int{sha256.Sum256(r.b.Bytes()[from:]): firstReads}
	// A run whose text holds no tilde (delimitersInText) writes the same bytes either way.
	backslashTildes := context.backslashTildes && needs.held == delimitersTildes
	// keepsDeeper writes each of spellings once and reports whether one of them reads back deeper
	// than the first writing, leaving the earliest writing of the greatest depth written.
	keepsDeeper := func(spellings []runSpelling) bool {
		if backslashTildes {
			spellings = backslashTildesFirst(spellings)
		}
		// reads is each spelling's depth, or -1 for one that orders marks otherwise and still
		// fuses a delimiter run, which is never kept (runSpelling.discardsFused).
		reads := make([]int, len(spellings))
		for index, spelling := range spellings {
			r.b.Truncate(from)
			r.segments = segments
			discarded := r.writeInlineRun(nodes, prefix, context, spelling) && spelling.discardsFused()
			r.segments = nil
			if r.err != nil {
				return false
			}
			// bound is how many readers, from the first, every group of the run's segments reads
			// back under, which the whole reads back under no more of.
			bound := readBackReaderCount
			if segments != nil {
				bound = segments.read(r.b.Bytes()[from:], spelling, readsByBytes)
			}
			if discarded {
				reads[index] = -1
				continue
			}
			digest := sha256.Sum256(r.b.Bytes()[from:])
			count, read := readsByBytes[digest]
			if !read {
				count = bound
				if bound > 0 && !segments.readWhole() {
					count = readsBack(r.b.Bytes()[from:])
				}
				if count == readBackReaderCount {
					return true
				}
				readsByBytes[digest] = count
			}
			reads[index] = count
		}
		for under := readBackReaderCount - 1; under > firstReads; under-- {
			for index, spelling := range spellings {
				if reads[index] >= under {
					r.b.Truncate(from)
					r.writeInlineRun(nodes, prefix, context, spelling)
					return true
				}
			}
		}
		return false
	}
	spellings := runSpellings(needs)
	if keepsDeeper(spellings) {
		return true
	}
	if firstReads == 0 {
		last := lastResorts(needs, spellings)
		if keepsDeeper(last) {
			return true
		}
		final := finalResorts(needs, nestsMarks(nodes))
		if keepsDeeper(final) || segments != nil && r.spellBySegment(segments, from, context, labels, signature, readsByBytes) {
			return true
		}
		if r.holdsFormula && r.err == nil && !markers {
			if flanks := mathAttentionFlanks(nodes, context.boundaries.cell, mathGoldmarkLetter, mathRetryOther).references; !slices.Equal(flanks, context.mathFlanks) {
				// A spelling that orders marks otherwise writes no mathFlanks reference
				// (writeInlineNodes), so it would write bytes the search above read already. The
				// lists are read no more after this, so they are filtered in place.
				reordered := func(spelling runSpelling) bool { return spelling.order != marksAsWritten }
				context.mathFlanks, segments = flanks, nil
				first := slices.Insert(slices.DeleteFunc(spellings, reordered), 0, runSpelling{})
				if keepsDeeper(first) || keepsDeeper(slices.DeleteFunc(last, reordered)) || keepsDeeper(slices.DeleteFunc(final, reordered)) {
					return true
				}
			}
		}
	}
	r.b.Truncate(from)
	r.b.WriteString(written)
	return firstReads > 0
}

// runNeeds is what a run's first writing and its text call for beyond the escape rules, each a
// reason to read the run back and a family of spellings to write it again in (runSpellings): the
// first delimiter escape its text could need (delimitersInText), the first it could need with a
// free asterisk run beside a bold or italic code span counted as one beside bold or italic text
// (lastHeld, which only lastResorts writes), whether it writes a bare URL (writesBareURL), whether
// its text outside a link holds a URL scheme's colon, a dot after `www`
// or an `@` (writesAddressSyntax), whether the first writing fused two delimiter runs where a text
// is under more than one mark, which keepingOpen can then order otherwise (nestsMarks), whether a
// delimiter run has punctuation just inside it (delimiterBesidePunctuation) and a letter just
// outside it the flanking spellings can write as a reference (letterBesideDelimiter), whether
// it holds an email link it can write as its address (writesBareEmail), and, each read back only
// for finalResorts: whether the first writing fused two delimiter runs at all (fusedRun), whether
// it wrote a delimiter run beside a text that cannot open or close where it must (misflanked), and
// whether a code span's fence or padding, sized as the writer sizes it, is not what the span's own
// text needs (splitCode). A run that needs none of these is not read back.
type runNeeds struct {
	held, lastHeld                                      delimiterEscapes
	bareURL, colons, dots, ats, fused, flanking, emails bool
	fusedRun, misflanked, splitCode                     bool
}

// runNeedsOf is the runNeeds of nodes, written in context, whose first writing fused two delimiter
// runs where fused and wrote a run that cannot open or close where misflanked.
func runNeedsOf(nodes []*Node, context inlineContext, fused, misflanked bool) runNeeds {
	colons, dots, ats := writesAddressSyntax(nodes)
	held, lastHeld := delimitersInText(nodes)
	return runNeeds{
		held:       held,
		lastHeld:   lastHeld,
		bareURL:    writesBareURL(nodes, context.boundaries.cell),
		colons:     colons,
		dots:       dots,
		ats:        ats,
		fused:      fused && nestsMarks(nodes),
		flanking:   delimiterBesidePunctuation(nodes, context.boundaries.cell) && letterBesideDelimiter(nodes),
		emails:     writesBareEmail(nodes),
		fusedRun:   fused,
		misflanked: misflanked,
		splitCode:  splitsCodeFence(nodes),
	}
}

// splitsCodeFence reports whether a code node among nodes has a code node after it, whose text
// inlineCodeFence sizes its fence and padding over with its own, where the two are not what its
// own text alone needs: a span of spaces padded for the backtick the next span starts with reads
// back as those spaces and two more.
func splitsCodeFence(nodes []*Node) bool {
	for index := range len(nodes) - 1 {
		if nodes[index].Type != "text" || nodes[index+1].Type != "text" || !HasMark(nodes[index], "inlineCode") || !HasMark(nodes[index+1], "inlineCode") {
			continue
		}
		fence, padded := inlineCodeFence(nodes, index)
		ownFence, ownPadded := inlineCodeFence(nodes[index:index+1], 0)
		if fence != ownFence || padded != ownPadded {
			return true
		}
	}
	return false
}

// readBackReaderCount is how many readers inlineWithEscapes reads a run back under, in the order
// it drops them from the last: inlineMarkdown, storedMarkdown and flankingMarkdown
// (readsBackUnder).
const readBackReaderCount = 3

// runSpelling is how writeInlineRun writes a run beyond the escape rules: the delimiters in its
// text it escapes, whether it writes each bare URL (isBareURLLink) as an autolink (`<href>`, whose
// text both readers read as written and whose `>` ends it), whether it escapes the colons of URL
// schemes, the dots after `www` and the `@`s in text outside a link (escapeContext.schemeColons,
// wwwDots, ats), whether it writes each bare URL as text with that colon escaped as well
// (bareURLColons), the order it opens each text's marks in (markOrder), whether a letter beside a
// delimiter run that punctuation stands inside is a character reference (flanking), whether it
// writes each email link as its address (isBareEmailLink), text outside a link to the escapes,
// whether a literal backslash right before such a reference is written `\\` (pairBackslash),
// whether an escaped tilde is written `\~` (tildeBackslash) rather than as its reference, whether
// a letter beside a fused delimiter run with punctuation or whitespace on its other side is a
// character reference, the writing kept though it fuses (flankingFused), whether every letter or
// digit beside a delimiter run a mark writes is one (flankingAll), and whether each code span's
// fence and padding are sized to its own text (codeAlone, openInlineMark); finalResorts sets the
// last three.
type runSpelling struct {
	escapes                               delimiterEscapes
	angleURLs, schemeColons, wwwDots, ats bool
	bareURLColons                         bool
	order                                 markOrder
	flanking                              bool
	bareEmails                            bool
	pairBackslash, tildeBackslash         bool
	flankingFused, flankingAll, codeAlone bool
	separateAttention                     bool
}

// discardsFused reports whether a writing in s that fused a delimiter run is thrown away: a
// spelling that orders marks otherwise than as written is kept only where it fuses none, except a
// spelling of finalResorts (flankingFused), which is kept fused where it reads back.
func (s runSpelling) discardsFused() bool {
	return s.order != marksAsWritten && !s.flankingFused
}

// markOrder is the order writeInlineNodes opens a text's marks in, after those written open before
// it that the text shares from the outermost.
type markOrder int

const (
	marksAsWritten markOrder = iota
	// marksKeptOpen: keepingOpen.
	marksKeptOpen
	// marksByReach: byReach.
	marksByReach
	// marksReopened: reopening.
	marksReopened
)

// runSpellings is every spelling inlineWithEscapes writes a run in after its first writing, in the
// order it tries them. First the respellings, email links explicit: the delimiter escapes from the
// fewest, then each with every bare URL written as an autolink where the run writes one (bareURL),
// the colons of URL schemes escaped, or the `@`s, where its text holds them (colons, ats), then
// each with two of these and last with all three, so a bare URL before plain text opening with an
// address only the tokenizer reads (`http://localhost`) is written explicit with that colon
// escaped. Where its text holds a `www.` (dots), all of these come again with the dot after each
// `www` escaped as well, after every spelling that leaves it alone. Where the first writing fused
// two delimiter runs, all the respellings come again with open marks kept open; then, where a
// delimiter run has punctuation inside it (flanking), the run with its letters beside one written
// as references, and each spelling before it so. Last, where the run holds an email link (emails),
// the run with each written as its address, then all of these spellings again with them so, whose
// `@` is text the ats spellings escape.
func runSpellings(needs runNeeds) []runSpelling {
	escapes := escapesFrom(needs.held)
	var spellings []runSpelling
	for _, bareEmails := range []bool{false, true} {
		if bareEmails && !needs.emails {
			break
		}
		ats := needs.ats || bareEmails
		lead := runSpelling{bareEmails: bareEmails}
		if bareEmails {
			spellings = append(spellings, lead)
		}
		respelled := len(spellings)
		for _, order := range []markOrder{marksAsWritten, marksKeptOpen} {
			if order != marksAsWritten && !needs.fused {
				break
			}
			for _, dotted := range []bool{false, true} {
				if dotted && !needs.dots {
					break
				}
				for _, url := range []runSpelling{{}, {angleURLs: true}, {schemeColons: true}, {ats: true},
					{schemeColons: true, ats: true}, {angleURLs: true, schemeColons: true}, {angleURLs: true, ats: true},
					{angleURLs: true, schemeColons: true, ats: true}} {
					if url.angleURLs && !needs.bareURL || url.schemeColons && !needs.colons || url.ats && !ats {
						continue
					}
					url.wwwDots, url.order, url.bareEmails = dotted, order, bareEmails
					for _, delimiters := range escapes {
						spelling := url
						spelling.escapes = delimiters
						if spelling != lead {
							spellings = append(spellings, spelling)
						}
					}
				}
			}
		}
		if needs.flanking {
			flanked := len(spellings)
			spellings = append(spellings, runSpelling{flanking: true, bareEmails: bareEmails})
			for index := respelled; index < flanked; index++ {
				spelling := spellings[index]
				spelling.flanking = true
				spellings = append(spellings, spelling)
			}
		}
	}
	return spellings
}

func escapesFrom(held delimiterEscapes) []delimiterEscapes {
	escapes := []delimiterEscapes{delimitersAsRuled}
	if held != delimitersAsRuled {
		for next := held; next <= delimitersAll; next++ {
			escapes = append(escapes, next)
		}
	}
	return escapes
}

// backslashTildesFirst is spellings with each spelling that escapes tildes and writes them as
// references (textEscape) preceded by the same spelling writing them `\~`, as the browser editor
// writes an escaped tilde. The search ranks both as it ranks every writing (keepsDeeper), so the
// `\~` writing is kept wherever it reads back under as many readers as the reference's, and the
// reference's wherever that reads back under more: a `~` run right after `\~` is text by
// goldmark's rules (storedMarkdown) and may open or close by the browser editor's.
func backslashTildesFirst(spellings []runSpelling) []runSpelling {
	tried := make([]runSpelling, 0, 2*len(spellings))
	for _, spelling := range spellings {
		if spelling.escapes >= delimitersTildes && !spelling.tildeBackslash {
			backslashed := spelling
			backslashed.tildeBackslash = true
			tried = append(tried, backslashed)
		}
		tried = append(tried, spelling)
	}
	return tried
}

// lastResorts is every spelling inlineWithEscapes writes a run in only where no writing before
// reads back under inlineMarkdown, so that no run another writing stores changes its bytes, in
// the order it tries them: the flanking spellings of spellings, the list runSpellings gave, again
// with a literal backslash right before a character reference written `\\`, where it would
// otherwise escape the reference's `&`; the delimiter escapes runSpellings did not try, with an
// asterisk run beside a bold or italic code span counted as one beside a bold or italic text
// (delimitersInText's lastHeld for its held); then the escapes from the fewest with each escaped
// tilde written `\~`, which the browser editor reads as a tilde beside which a `*` run may open or
// close, where its reference ends in `;`; then with the marks ordered by reach (byReach); then
// reopened (reopening); last, where the run writes a bare URL (bareURL), the escapes from the
// fewest with each bare URL written as text whose scheme colon is escaped (bareURLColons).
func lastResorts(needs runNeeds, spellings []runSpelling) []runSpelling {
	escapes := escapesFrom(needs.lastHeld)
	var resorts []runSpelling
	for _, spelling := range spellings {
		if spelling.flanking {
			spelling.pairBackslash = true
			resorts = append(resorts, spelling)
		}
	}
	if needs.held == delimitersAsRuled && needs.lastHeld != delimitersAsRuled {
		for _, delimiters := range escapes[1:] {
			resorts = append(resorts, runSpelling{escapes: delimiters})
		}
	}
	for _, delimiters := range escapes {
		if delimiters >= delimitersTildes {
			resorts = append(resorts, runSpelling{escapes: delimiters, tildeBackslash: true})
		}
	}
	for _, order := range []markOrder{marksByReach, marksReopened} {
		for _, delimiters := range escapes {
			resorts = append(resorts, runSpelling{escapes: delimiters, order: order})
		}
	}
	if needs.bareURL {
		for _, delimiters := range escapes {
			resorts = append(resorts, runSpelling{escapes: delimiters, bareURLColons: true})
		}
	}
	return resorts
}

// finalResorts runs only after no earlier spelling reads back.
// References supply punctuation beside fused delimiter runs; alternative mark
// orders may be kept fused, and each code span can size its own fence and padding.
func finalResorts(needs runNeeds, nested bool) []runSpelling {
	var resorts []runSpelling
	add := func(spelling runSpelling) {
		spelling.codeAlone = needs.splitCode
		resorts = append(resorts, spelling)
	}
	escapes := escapesFrom(needs.lastHeld)
	if needs.splitCode {
		for _, delimiters := range escapes {
			add(runSpelling{escapes: delimiters})
		}
	}
	if !needs.fusedRun && !needs.flanking && !needs.misflanked {
		return resorts
	}
	orders := []markOrder{marksAsWritten}
	if nested {
		orders = append(orders, marksKeptOpen, marksByReach, marksReopened)
	}
	if needs.fusedRun {
		flanking := []bool{false}
		if needs.flanking {
			flanking = append(flanking, true)
		}
		for _, order := range orders {
			for _, delimiters := range escapes {
				for _, flanked := range flanking {
					add(runSpelling{escapes: delimiters, order: order, flanking: flanked, flankingFused: true})
				}
			}
		}
	}
	for _, order := range orders {
		for _, delimiters := range escapes {
			add(runSpelling{escapes: delimiters, order: order, flankingFused: true, flankingAll: true})
		}
	}
	return resorts
}

// orderMarks orders next, the marks the text nodes[index] is written under, and returns it with
// following, the marks of the text after it (empty after the last), ordered as spelling.order
// orders a run's marks (markOrder). marksAsWritten leaves both in their written order.
// marksKeptOpen keeps the marks written open before a text open around it, then opens the marks
// the next text still carries (keepingOpen). marksByReach also keeps them open, then opens
// outermost the mark the texts after it carry furthest (byReach). marksReopened closes the marks a
// text shares with the one before and opens them again inside its new ones (reopening). following
// is ordered with next as the marks written open before it, so next is ordered first, and each
// order moves a code span's mark innermost itself (codeInnermost), since the ordering after it
// reads its result that way.
func (r *renderer) orderMarks(active, next []Mark, nodes []*Node, index int, escapePipes, wwwBare bool, spelling runSpelling) ([]Mark, []Mark) {
	var following []Mark
	if index+1 < len(nodes) {
		following = r.spelledMarks(nodes[index+1], escapePipes, wwwBare, spelling)
	}
	switch spelling.order {
	case marksKeptOpen:
		next = keepingOpen(active, next, following)
		if index+1 < len(nodes) {
			var after []Mark
			if index+2 < len(nodes) {
				after = r.spelledMarks(nodes[index+2], escapePipes, wwwBare, spelling)
			}
			following = keepingOpen(next, following, after)
		}
	case marksByReach:
		next = r.byReach(active, next, nodes, index, escapePipes, wwwBare, spelling)
		if index+1 < len(nodes) {
			following = r.byReach(next, following, nodes, index+1, escapePipes, wwwBare, spelling)
		}
	case marksReopened:
		next = reopening(active, next)
		following = reopening(next, following)
	}
	return next, following
}

// keepingOpen orders marks, the marks a text is written under, so that no mark it or the text
// after it still carries is closed and opened again between them: the longest run of active, the
// marks written open before it, from the outermost, whose every mark it carries comes first, as
// active holds them; then its other marks that following, the next text's marks, carries; then
// the rest, each group in its written order, opened inside the one before; and a code span's
// mark, whose span holds no syntax, innermost (codeInnermost).
func keepingOpen(active, marks, following []Mark) []Mark {
	kept := sharedOpenMarks(active, marks)
	ordered := append(make([]Mark, 0, len(marks)), active[:kept]...)
	for _, carried := range []bool{true, false} {
		for _, mark := range marks {
			if !containsSameMark(active[:kept], mark) && containsSameMark(following, mark) == carried {
				ordered = append(ordered, mark)
			}
		}
	}
	return codeInnermost(ordered)
}

func sharedOpenMarks(active, marks []Mark) int {
	kept := 0
	for kept < len(active) && containsSameMark(marks, active[kept]) {
		kept++
	}
	return kept
}

// byReach orders marks, the marks nodes[index] is written under in spelling, so that a mark the
// texts after it carry further is opened outside one they carry less far, and is not closed and
// opened again where the nearer one ends (`***a**b*`, never `***a****b*`): the longest run of
// active, the marks written open before it, from the outermost, whose every mark it carries comes
// first, as active holds them; then its other marks, the one carried over the most texts in a row
// outermost, ties in their written order; and a code span's mark innermost (codeInnermost).
func (r *renderer) byReach(active, marks []Mark, nodes []*Node, index int, escapePipes, wwwBare bool, spelling runSpelling) []Mark {
	kept := sharedOpenMarks(active, marks)
	ordered := append(make([]Mark, 0, len(marks)), active[:kept]...)
	type reach struct {
		mark  Mark
		texts int
	}
	rest := make([]reach, 0, len(marks))
	for _, mark := range marks {
		if !containsSameMark(active[:kept], mark) {
			rest = append(rest, reach{mark: mark, texts: 1})
		}
	}
	for texts, reaching := 1, len(rest); reaching > 0 && index+texts < len(nodes); texts++ {
		later := r.spelledMarks(nodes[index+texts], escapePipes, wwwBare, spelling)
		reaching = 0
		for at := range rest {
			if rest[at].texts == texts && containsSameMark(later, rest[at].mark) {
				rest[at].texts++
				reaching++
			}
		}
	}
	slices.SortStableFunc(rest, func(a, b reach) int { return cmp.Compare(b.texts, a.texts) })
	for _, carried := range rest {
		ordered = append(ordered, carried.mark)
	}
	return codeInnermost(ordered)
}

// reopening orders marks, the marks a text is written under, so that none of active, the marks
// written open before it, stays open around a mark the text opens: the marks active does not hold
// come first, then those it holds, each group in its written order, and a code span's mark
// innermost (codeInnermost). A mark both texts carry is then closed and opened again inside the
// new ones (`*a*~~*b*~~`), so that its delimiter run stands beside the new one's rather than a
// letter.
func reopening(active, marks []Mark) []Mark {
	ordered := make([]Mark, 0, len(marks))
	for _, held := range []bool{false, true} {
		for _, mark := range marks {
			if containsSameMark(active, mark) == held {
				ordered = append(ordered, mark)
			}
		}
	}
	return codeInnermost(ordered)
}

// codeInnermost is marks with a code span's mark, if any, moved innermost: a code span holds no
// syntax, so a mark opened inside it would be written as its text.
func codeInnermost(marks []Mark) []Mark {
	for index, mark := range marks {
		if mark.Type == "inlineCode" && index < len(marks)-1 {
			return append(append(marks[:index:index], marks[index+1:]...), mark)
		}
	}
	return marks
}

// nestsMarks reports whether a text among nodes is under more than one mark. keepingOpen orders
// each text's marks, so where every text has one at most, a spelling that keeps marks open writes
// what the same spelling without it does.
func nestsMarks(nodes []*Node) bool {
	for _, node := range nodes {
		if node.Type != "text" {
			continue
		}
		rendered := 0
		for _, mark := range node.Marks {
			if renderedMarkTypes[mark.Type] {
				rendered++
			}
		}
		if rendered > 1 {
			return true
		}
	}
	return false
}

// writesBareURL reports whether nodes write a link as its bare URL (isBareURLLink, isBareWWWLink),
// which the readers read again from the text alone.
func writesBareURL(nodes []*Node, escapePipes bool) bool {
	for _, node := range nodes {
		if node.Type != "text" {
			continue
		}
		if marks := visibleMarks(node.Marks); isBareURLLink(node, marks, escapePipes) || isBareWWWLink(node, marks, escapePipes) {
			return true
		}
	}
	return false
}

func writesBareEmail(nodes []*Node) bool {
	for _, node := range nodes {
		if node.Type == "text" && isBareEmailLink(node, node.Marks) {
			return true
		}
	}
	return false
}

// spelledMarks is the marks node is written under in spelling (writtenMarks): a www link is
// written bare only where wwwBare holds and the run writes no explicit link for it (explicitWWW),
// and an email link the spelling writes as its address (bareEmails) is under no link.
func (r *renderer) spelledMarks(node *Node, escapePipes, wwwBare bool, spelling runSpelling) []Mark {
	marks := writtenMarks(node, escapePipes, wwwBare && !r.explicitWWW[node])
	if spelling.bareEmails && isBareEmailLink(node, marks) {
		marks = withoutMark(marks, "link")
	}
	return marks
}

// writesAddressSyntax reports whether text outside a link or code among nodes holds a URL scheme's
// colon (urlSchemeColon), a dot after `www` (wwwDot) and an `@`, where the readers may read an
// address from plain text.
func writesAddressSyntax(nodes []*Node) (colons, dots, ats bool) {
	for _, node := range nodes {
		if node.Type != "text" || HasMark(node, "inlineCode") || HasMark(node, "link") {
			continue
		}
		for offset := range len(node.Text) {
			colons = colons || node.Text[offset] == ':' && urlSchemeColon(node.Text, offset)
			dots = dots || node.Text[offset] == '.' && wwwDot(node.Text, offset)
			ats = ats || node.Text[offset] == '@'
			if colons && dots && ats {
				return colons, dots, ats
			}
		}
	}
	return colons, dots, ats
}

// Cache reader results, not aggregate depths: marker and base searches use different policies.
type inlineReadbacks struct {
	labels, signature []string
	math              bool
	results           map[inlineReadKey]inlineReadResult
}

type inlineReadKey struct {
	source string
	reader inlineReader
}

type inlineReadResult struct {
	matches, diverged bool
}

func (b *inlineReadbacks) read(source string, reader inlineReader) (bool, bool) {
	key := inlineReadKey{source: source, reader: reader}
	if result, ok := b.results[key]; ok {
		return result.matches, result.diverged
	}
	if readBackObserver != nil {
		readBackObserver(source, reader)
	}
	parsed, diverged, err := parseInlineWithDefinitions(source, b.labels, reader, b.math)
	result := inlineReadResult{
		matches: err == nil && slices.Equal(inlineSignature(parsed), b.signature), diverged: diverged,
	}
	if b.results != nil {
		b.results[key] = result
	}
	return result.matches, result.diverged
}

// readsBackUnder is how many of the three readers, from the first, written, inline markdown a run
// or a segment of one wrote (runSegments), reads back under as the nodes whose footnote labels are
// labels and whose inlineSignature is signature, read in the grammar the render wrote it in (math,
// renderer.math): its own lines, with the prefix its later lines are written behind taken off,
// read after a definition for each label, since a reference reads as one only then. It stops at the
// first reader the markdown does not read back under, and makes no read that is the same parse as
// one it made: storedMarkdown reads a source holding no `~` as inlineMarkdown does, since
// editorRules and storedRules differ only beside a `~` (a `*` or `_` run's widening by one,
// tildeParser, tildeDelimiters, and the `~` runs' own group in delimiterList), so that parse's
// nodes, error and divergence are inlineMarkdown's; and flankingMarkdown reads a source as
// storedMarkdown does unless the stored parse reported a `*` or `_` run that could open or close
// otherwise under flankingRules (parseInlineWithDefinitions). A label's `~` is the source's own:
// the run writes every label it refers to as `[^label]`, and escapeFootnoteLabel escapes no `~`.
func readsBackUnder(written []byte, prefix string, labels, signature []string, math bool) int {
	return readsBackWithAttention(written, prefix, labels, signature, math, false)
}

// readsBackWithAttention is readsBackUnder with an extra read under browserAttentionMarkdown
// when both is set, right after inlineMarkdown. Alternate markers and empty-link separators
// must read back under both character classifications: the three readers judge `*` and `_`
// runs by Goldmark's, while browserAttentionMarkdown uses micromark's.
func readsBackWithAttention(written []byte, prefix string, labels, signature []string, math, both bool) int {
	readbacks := inlineReadbacks{labels: labels, signature: signature, math: math}
	return readbacks.depth(inlineReadbackSource(written, prefix), both)
}

func (b *inlineReadbacks) depth(source string, both bool) int {
	reads, diverged := b.read(source, inlineMarkdown)
	if !reads {
		return 0
	}
	if both {
		if browser, _ := b.read(source, browserAttentionMarkdown); !browser {
			return 0
		}
	}
	if strings.Contains(source, "~") {
		if reads, diverged = b.read(source, storedMarkdown); !reads {
			return 1
		}
	}
	if diverged {
		if reads, _ = b.read(source, flankingMarkdown); !reads {
			return 2
		}
	}
	return readBackReaderCount
}

// inlineReadbackSource removes only the textblock's continuation prefixes.
func inlineReadbackSource(written []byte, prefix string) string {
	if prefix == "" {
		return string(written)
	}
	var lines strings.Builder
	lines.Grow(len(written))
	for start := 0; start < len(written); {
		stop, next := blockLine(written, start, prefix)
		lines.Write(written[start:stop])
		start = next
	}
	return lines.String()
}

var readBackObserver func(markdown string, reader inlineReader)

// delimiterBesidePunctuation reports whether nodes write a delimiter run (a strong, emphasis or
// strikethrough mark's) with punctuation or whitespace just inside it and text just outside it,
// where the flanking rules can keep the run from opening or closing.
func delimiterBesidePunctuation(nodes []*Node, escapePipes bool) bool {
	for index, node := range nodes {
		if node.Type != "text" || !hasDelimiterMark(writtenMarks(node, escapePipes, true)) {
			continue
		}
		if index > 0 && nodes[index-1].Type == "text" && flankingNeutral(firstRune(node.Text)) ||
			index+1 < len(nodes) && nodes[index+1].Type == "text" && flankingNeutral(lastRune(node.Text)) {
			return true
		}
	}
	return false
}

// letterBesideDelimiter reports whether a flanking spelling can write a character of nodes as a
// reference (writeInlineNodes' flankFirst and flankLast): a text's first character, not
// flankingNeutral, after a text under a delimiter mark that carries every delimiter and code mark
// it does, so that the marks it closes there are the text's alone; or its last such character
// before a text so, which opens a delimiter run before whitespace, punctuation, a link or code.
// Where there is none, each flanking spelling writes the run as the spelling without flanking does.
func letterBesideDelimiter(nodes []*Node) bool {
	for index, node := range nodes {
		if node.Type != "text" {
			continue
		}
		if index > 0 && closesOrOpensDelimiterBeside(nodes[index-1], node) && !flankingNeutral(firstRune(node.Text)) {
			return true
		}
		if index+1 < len(nodes) && closesOrOpensDelimiterBeside(nodes[index+1], node) && !flankingNeutral(lastRune(node.Text)) &&
			(flankingNeutral(firstRune(nodes[index+1].Text)) || HasMark(nodes[index+1], "link") || HasMark(nodes[index+1], "inlineCode")) {
			return true
		}
	}
	return false
}

// closesOrOpensDelimiterBeside reports whether beside, the text before or after text, is under a
// delimiter mark and under every delimiter and code mark text is: where the writer closes or opens
// only marks text does not carry between them, one of them a delimiter run.
func closesOrOpensDelimiterBeside(beside, text *Node) bool {
	if beside.Type != "text" || !hasDelimiterMark(beside.Marks) {
		return false
	}
	for _, mark := range text.Marks {
		if (markDelimiter(mark) != 0 || mark.Type == "inlineCode") && !containsSameMark(beside.Marks, mark) {
			return false
		}
	}
	return true
}

func hasDelimiterMark(marks []Mark) bool {
	for _, mark := range marks {
		if markDelimiter(mark) != 0 {
			return true
		}
	}
	return false
}

// flankingNeutral reports whether char is whitespace or punctuation to the flanking rules, as the
// parser classifies it: a delimiter run beside it inside needs another such character outside.
func flankingNeutral(char rune) bool {
	return util.IsPunctRune(char) || util.IsSpaceRune(char)
}

func firstRune(text string) rune {
	char, _ := utf8.DecodeRuneInString(text)
	return char
}

func lastRune(text string) rune {
	char, _ := utf8.DecodeLastRuneInString(text)
	return char
}
