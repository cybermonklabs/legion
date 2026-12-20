package textversions

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// entries is what the version an event starts counts against batchEntries, as batchEntries
// states. An issue's spec counts from the entries the batch read beside its bytes
// (readSpecVersions, readIssueRows), since its markdown stays in the database until the insert
// reads it; a lexeme of the key or the title that the spec holds too counts twice, where the
// issue's vector holds it once.
func (d *decider) entries(v version, starts bool) int64 {
	switch {
	case !starts:
		return 0
	case v.Kind != kindIssue:
		return keywordEntries(d.tokens, v.Body)
	}
	entries := keywordEntries(d.tokens, v.ID, v.Body)
	if key, ok := v.spec(); ok {
		entries += d.specs[key].entries
	}
	return entries
}

// keywordEntries counts the entries a row of the keyword table whose vector is made of texts
// writes into the table's GIN index (search_text_versions_search), one for each distinct lexeme:
// the count batchEntries bounds, made in Go before the insert, since the work of the insert grows
// with it and not with the bytes. It counts at least the lexemes Postgres's english parser gives,
// once each, so a batch it bounds does no more index work than the bound states; a word the
// english stemmer merges with another only counts more, which closes a batch sooner.
//
// It counts each distinct run of letters and digits, its ASCII letters lowercased (addRun,
// foldHash), each distinct joined run (addJoinedRun), and, in a text that holds a rune above ASCII
// that is no letter or digit, each run that rune is part of (addSymbolRuns). seen holds the hashes
// counted: keywordEntries clears it first, so a caller keeps one and the count allocates nothing
// once the set has grown.
func keywordEntries(seen map[uint64]struct{}, texts ...string) int64 {
	clear(seen)
	for _, text := range texts {
		symbols := false
		for i := 0; i < len(text); {
			if r, size := utf8.DecodeRuneInString(text[i:]); !isWordRune(r) {
				symbols = symbols || r >= utf8.RuneSelf
				i += size
				continue
			}
			// A joined run starts at its first word rune and ends after its last, so the
			// joiners at its two ends, a sentence's full stop among them, are left out.
			start, end, runs := i, i, 0
		joined:
			for i < len(text) {
				r, size := utf8.DecodeRuneInString(text[i:])
				switch {
				case isWordRune(r):
					run := i
					for i += size; i < len(text); i += size {
						if r, size = utf8.DecodeRuneInString(text[i:]); !isWordRune(r) {
							break
						}
					}
					addRun(seen, text, run, i)
					end, runs = i, runs+1
				case isKeywordJoiner(r):
					i += size
				default:
					break joined
				}
			}
			if runs > 1 {
				addJoinedRun(seen, text[start:end])
			}
		}
		if symbols {
			addSymbolRuns(seen, text)
		}
	}
	return int64(len(seen))
}

// addRun adds to seen the run of letters and digits text[start:end], which the parser reads as
// one word, a number or a part of a hyphenated word, but a stop word (englishStopWords), which it
// drops. Two shapes of number add more. A run of digits right after a '-' or a '+' adds the
// number with its sign too, the integer the parser reads there, as of -12 in ACME-12 or in a
// diff's "@@ -12,7 +12,8 @@", which is a lexeme apart from 12. A run that opens with a number in
// exponent form followed by a letter (exponentEnd) adds that number and the rest too: the parser
// reads such a run as those two where it starts a token, as it reads the hex SHA 2e7cbcf4, and
// whole where it is a later part of a hyphenated word.
func addRun(seen map[uint64]struct{}, text string, start, end int) {
	run := text[start:end]
	if start > 0 && (text[start-1] == '-' || text[start-1] == '+') && digitsEnd(run, 0) == len(run) {
		seen[foldHash(text[start-1:end])] = struct{}{}
	}
	if split := exponentEnd(run); split > 0 {
		seen[foldHash(run[:split])] = struct{}{}
		seen[foldHash(run[split:])] = struct{}{}
	}
	if hash := foldHash(run); !englishStopWords[hash] {
		seen[hash] = struct{}{}
	}
}

// exponentEnd is where the number a run of letters and digits opens with ends, where that is a
// number in exponent form, digits, an e and digits, and a letter follows it: the parser reads it
// as a number of its own (its sfloat), and the rest as another word. It is 0 for any other run.
func exponentEnd(run string) int {
	e := digitsEnd(run, 0)
	if e == 0 || e == len(run) || run[e] != 'e' && run[e] != 'E' {
		return 0
	}
	end := digitsEnd(run, e+1)
	if end == e+1 || end == len(run) {
		return 0
	}
	return end
}

// digitsEnd is the end of the ASCII digits of s from byte from on.
func digitsEnd(s string, from int) int {
	for from < len(s) && '0' <= s[from] && s[from] <= '9' {
		from++
	}
	return from
}

// addSymbolRuns adds to seen each run of letters, digits and runes above ASCII that holds a rune
// above ASCII that is no letter or digit, such as "what…" or "x—y": the word a server whose
// database's LC_CTYPE is C reads there, which takes every rune above ASCII for a letter
// (wparser_def.c). A server of another locale, en_US.utf8 among them, reads such a rune as a
// break, as the runs of letters and digits do, so there these runs only add to the count.
func addSymbolRuns(seen map[uint64]struct{}, text string) {
	for i := 0; i < len(text); {
		start, symbol := i, false
		for i < len(text) {
			r, size := utf8.DecodeRuneInString(text[i:])
			if r < utf8.RuneSelf && !isWordRune(r) {
				break
			}
			symbol = symbol || !isWordRune(r)
			i += size
		}
		if symbol {
			seen[foldHash(text[start:i])] = struct{}{}
		}
		if i == start {
			i++
		}
	}
}

// englishStopWords is the hash (foldHash) of each word of englishStopList. The english
// configuration reads each word of letters, and each letter part of a hyphenated word, through
// the english_stem dictionary, which drops a word of its stop list before it stems, so no vector
// holds one and keywordEntries counts none. Counted, they were a fifth of the count of the
// comments of production's text (the sample batchEntries names): the bound on entries would
// have stood that much above the index work it bounds.
var englishStopWords = func() map[uint64]bool {
	words := strings.Fields(englishStopList)
	hashes := make(map[uint64]bool, len(words))
	for _, word := range words {
		hashes[foldHash(word)] = true
	}
	return hashes
}()

// englishStopList is the stop list of Postgres's english_stem dictionary, its
// share/tsearch_data/english.stop, as PostgreSQL 18 ships it (Snowball's English list).
// TestEveryStopWordTheEntryCountLeavesOutGivesNoLexeme holds each word to the server's english
// configuration: a word the server indexes would be counted below its lexemes.
const englishStopList = `i me my myself we our ours ourselves you your yours yourself yourselves he him his himself
she her hers herself it its itself they them their theirs themselves what which who whom this that
these those am is are was were be been being have has had having do does did doing a an the and
but if or because as until while of at by for with about against between into through during
before after above below to from up down in out on off over under again further then once here
there when where why how all any both each few more most other some such no nor not only own
same so than too very s t can will just don should now`

// addJoinedRun adds to seen a joined run, two runs of letters and digits or more joined by
// keyword joiners (isKeywordJoiner), which the parser reads whole as one lexeme: a hyphenated
// word, a UUID, a host, an e-mail address, a version, a number with a point, a path or a URL. A
// URL gives the parser three: the URL after its protocol, which counts in place of the run, and
// its host and its path, the part before its first '/' and the rest from that '/', which count
// besides where a protocol came before it or the part before the '/' holds a '.', as a host does.
func addJoinedRun(seen map[uint64]struct{}, joined string) {
	protocol := false
	if at := strings.Index(joined, "://"); at >= 0 {
		if rest := strings.TrimLeftFunc(joined[at+len("://"):], isKeywordJoiner); rest != "" {
			joined, protocol = rest, true
		}
	}
	seen[foldHash(joined)] = struct{}{}
	if slash := strings.IndexByte(joined, '/'); slash > 0 && (protocol || strings.IndexByte(joined[:slash], '.') >= 0) {
		seen[foldHash(joined[:slash])] = struct{}{}
		seen[foldHash(joined[slash:])] = struct{}{}
	}
}

// isWordRune is whether r is a letter or a digit, of which the parser makes its words.
func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// isKeywordJoiner is whether r can join two runs of letters and digits into one lexeme of the
// parser's: the hyphen of a hyphenated word or a UUID, the points of a host, a version or a
// number, the '@' of an e-mail address, and the characters of a path or a URL.
func isKeywordJoiner(r rune) bool {
	switch r {
	case '-', '.', '/', '@', '_', ':', '~', '%', '+', '?', '=', '&', '#':
		return true
	}
	return false
}

// foldHash is the 64-bit FNV-1a hash of the runes of s, each ASCII letter lowercased, so two
// spellings of a word that differ only in the case of ASCII letters count once. The parser
// lowercases a lexeme's letters above ASCII too where its database's LC_CTYPE is en_US.utf8, but
// not where it is C, so two spellings that differ in the case of such a letter count twice: at
// least the lexemes of either.
func foldHash(s string) uint64 {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	h := uint64(offset64)
	for _, r := range s {
		if 'A' <= r && r <= 'Z' {
			r += 'a' - 'A'
		}
		h = (h ^ uint64(r)) * prime64
	}
	return h
}
