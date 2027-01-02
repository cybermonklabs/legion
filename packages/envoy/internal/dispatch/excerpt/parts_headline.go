package excerpt

import (
	"slices"
	"strings"
)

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
