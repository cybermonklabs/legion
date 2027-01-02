package text

import "strings"

func CodeSpans(text string) [][2]int {
	var spans [][2]int
	for index := 0; index < len(text); {
		if text[index] != '`' || EscapedByBackslashes(text, index) {
			index++
			continue
		}
		runEnd := index
		for runEnd < len(text) && text[runEnd] == '`' {
			runEnd++
		}
		fence := text[index:runEnd]
		closer := IndexFrom(text, fence, runEnd)
		for closer >= 0 && closer+len(fence) < len(text) && text[closer+len(fence)] == '`' {
			past := closer
			for past < len(text) && text[past] == '`' {
				past++
			}
			closer = IndexFrom(text, fence, past)
		}
		if closer < 0 {
			index = runEnd
			continue
		}
		spans = append(spans, [2]int{index, closer + len(fence)})
		index = closer + len(fence)
	}
	return spans
}

func WithoutBacktickEscapes(text string) string {
	if !strings.Contains(text, "\\`") {
		return text
	}
	var unescaped strings.Builder
	unescaped.Grow(len(text))
	for index := range len(text) {
		if text[index] == '\\' && index+1 < len(text) && text[index+1] == '`' && EscapedByBackslashes(text, index+1) {
			continue
		}
		unescaped.WriteByte(text[index])
	}
	return unescaped.String()
}

func EscapedByBackslashes[T string | []byte](value T, index int) bool {
	run := 0
	for run < index && value[index-1-run] == '\\' {
		run++
	}
	return run%2 == 1
}

func IndexFrom(text, needle string, from int) int {
	if from >= len(text) {
		return -1
	}
	at := strings.Index(text[from:], needle)
	if at < 0 {
		return -1
	}
	return from + at
}
