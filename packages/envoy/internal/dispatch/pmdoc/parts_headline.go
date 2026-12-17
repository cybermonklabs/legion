package pmdoc

import "strings"

// PartsHeadline answers headline, which ts_headline cut from split with start and stop around what
// it matched, set onto source: split is source with each `.`, `:` or `/` between two letters or
// digits written as a space (searchSentinelLateralSQL in internal/dispatch/api/search.go), so the
// two are the same length, byte for byte, and differ only at those bytes. The answer is source's
// own bytes over the range the headline covers, with headline's sentinels at the same places, so
// SearchSnippet sets it back into source as it does any headline, and a word Postgres's parser
// kept inside a host, a file path or a URL of source is marked where source writes it. ok is false
// where split and source differ in length, or the headline is found nowhere in split, read as
// ts_headline writes a tag (placeTaggedHeadline).
func PartsHeadline(headline, split, source, start, stop string) (string, bool) {
	if len(split) != len(source) || start == "" || stop == "" {
		return "", false
	}
	plain := strings.NewReplacer(start, "", stop, "").Replace(headline)
	if plain == "" {
		return "", false
	}
	placed, from := headline, strings.Index(split, plain)
	if from < 0 {
		if strings.IndexByte(split, '<') < 0 {
			return "", false
		}
		var ok bool
		if placed, from, _, ok = placeTaggedHeadline(headline, plain, split, headlineTags(split), start, stop); !ok {
			return "", false
		}
	}
	var out strings.Builder
	out.Grow(len(placed))
	at := from
	for index := 0; index < len(placed); {
		switch {
		case strings.HasPrefix(placed[index:], start):
			out.WriteString(start)
			index += len(start)
		case strings.HasPrefix(placed[index:], stop):
			out.WriteString(stop)
			index += len(stop)
		default:
			if at >= len(source) {
				return "", false
			}
			out.WriteByte(source[at])
			at++
			index++
		}
	}
	return out.String(), true
}
