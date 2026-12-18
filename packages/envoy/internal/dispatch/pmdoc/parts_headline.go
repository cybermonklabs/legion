package pmdoc

import "strings"

// PartsHeadline answers headline, which ts_headline cut from split with start and stop around what
// it matched, written as ts_headline would write it for source: split is source with each `.`, `:`
// or `/` between two letters or digits written as a space (searchSentinelLateralSQL in
// internal/dispatch/api/search.go), so the two are the same length, byte for byte, and differ only
// at those bytes, and the parser reads the same tags in both, at the same places. The answer holds
// source's own bytes over the range the headline covers, with each tag as ts_headline writes it,
// one space or nothing, and headline's sentinels where headline holds them. So SearchSnippet sets
// it back into source as it does any headline, by its plain search or by placeTaggedHeadline, and
// a word Postgres's parser kept inside a host, a file path or a URL of source is marked where
// source writes it.
//
// ok is false where split and source differ in length, or the headline stands nowhere in the view
// of split, in which case SearchSnippet is given the first headline and the row reads as it did
// before.
func PartsHeadline(headline, split, source, start, stop string) (string, bool) {
	if len(split) != len(source) || start == "" || stop == "" {
		return "", false
	}
	plain := strings.NewReplacer(start, "", stop, "").Replace(headline)
	if plain == "" {
		return "", false
	}
	// The parser reads one tag of split for each tag of source, over the same bytes: the
	// substitution writes one ASCII byte for one ASCII byte and changes no `<` or `>`. So one set
	// of tags gives both views, and the two views are the same length.
	tags := headlineTags(split)
	from := strings.Index(headlineView(split, tags), plain)
	if from < 0 && len(tags) > 0 {
		// PostgreSQL 18.6 leaves out a tag of headlineTagMaxBytes where 18.7 writes a space
		// (placeTaggedHeadline reads both).
		dropped := viewTags(append([]headlineTag(nil), tags...), headlineTagMaxBytes-1)
		if from = strings.Index(headlineView(split, dropped), plain); from < 0 {
			return "", false
		}
		tags = dropped
	}
	if from < 0 {
		return "", false
	}
	view := headlineView(source, tags)
	if from+len(plain) > len(view) {
		return "", false
	}
	var out strings.Builder
	out.Grow(len(headline))
	at := from
	for index := 0; index < len(headline); {
		switch {
		case strings.HasPrefix(headline[index:], start):
			out.WriteString(start)
			index += len(start)
		case strings.HasPrefix(headline[index:], stop):
			out.WriteString(stop)
			index += len(stop)
		default:
			out.WriteByte(view[at])
			at++
			index++
		}
	}
	return out.String(), true
}
