package text

import "strings"

func HeadRunes(value string, limit int) string {
	count := 0
	for index := range value {
		if count == limit {
			return string([]rune(value[:index]))
		}
		count++
	}
	return value
}

func HeadWords(value string, limit int) (string, bool) {
	runes := []rune(value)
	if len(runes) <= limit {
		return value, false
	}
	head := string(runes[:limit])
	if space := strings.LastIndexAny(head, " \t\n"); space > 0 {
		head = head[:space]
	}
	return strings.TrimRight(head, " \t\n"), true
}
