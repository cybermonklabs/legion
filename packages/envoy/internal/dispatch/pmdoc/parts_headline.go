package pmdoc

import (
	"slices"
	"strings"
)

// PartsHeadline answers headline, which ts_headline cut from split with start and stop around what
// it matched, written as ts_headline would write it for source: split is source with each `.`, `:`
// or `/` between two letters or digits written as a space (searchSentinelLateralSQL in
// internal/dispatch/api/search.go), so the two are the same length, byte for byte, and differ only
// at those bytes. The answer holds source's own bytes over the range the headline covers, with
// each tag as ts_headline writes it, one space or nothing, and headline's sentinels where headline
// holds them. So SearchSnippet sets it back into source as it does any headline, by its plain
// search or by placeTaggedHeadline, and a word Postgres's parser kept inside a host, a file path
// or a URL of source is marked where source writes it.
//
// The substitution can make a tag the source holds no tag at: `<org/repo>` and
// `<www.example.com/path>` are no tag as the source writes them, and are one in the split, where
// the space the substitution wrote starts a tag's attributes. The view of such a split writes one
// space for bytes the source writes in full, so a headline cut there stands for no range of the
// source. ok is therefore false where the parser reads different tags in the two texts, as it is
// where they differ in length and where the headline stands nowhere in the view of split. Then
// SearchSnippet is given the first headline and the row reads as it did before.
func PartsHeadline(headline, split, source, start, stop string) (string, bool) {
	if len(split) != len(source) || start == "" || stop == "" {
		return "", false
	}
	plain := strings.NewReplacer(start, "", stop, "").Replace(headline)
	if plain == "" {
		return "", false
	}
	tags := headlineTags(split)
	if !slices.Equal(tags, headlineTags(source)) {
		return "", false
	}
	from := strings.Index(headlineView(split, tags), plain)
	if from < 0 && len(tags) > 0 {
		// PostgreSQL 18.6 leaves out a tag of headlineTagMaxBytes where 18.7 writes a space
		// (placeTaggedHeadline reads both).
		dropped := viewTags(slices.Clone(tags), headlineTagMaxBytes-1)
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
