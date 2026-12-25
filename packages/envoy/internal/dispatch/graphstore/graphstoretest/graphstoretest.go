package graphstoretest

import (
	"strings"
	"unicode"
)

func BaseAttributes() []string { return []string{"visibility", "state", "project", "parties"} }

func WriteFunctions() []string {
	return []string{"Write", "WriteState", "WriteArms", "WriteArmsUncaused", "Caused",
		"QueueWrite", "QueueNodes", "QueueCaused",
		"QueueAuthored", "QueueReached", "QueueSessionRecorded",
		"Retarget", "QueueFrameTuple", "WriteRun", "FillScopes", "RewriteCopiedRunFrames"}
}

func NamesAsAWord(text string, names ...string) bool {
	spaced := spacedWords(text)
	for _, name := range names {
		if !strings.Contains(spaced, " "+name+" ") {
			return false
		}
	}
	return true
}

func NamesInOrder(text string, names ...string) bool {
	spaced := spacedWords(text)
	for _, name := range names {
		at := strings.Index(spaced, " "+name+" ")
		if at < 0 {
			return false
		}
		spaced = spaced[at+1+len(name):]
	}
	return true
}

func spacedWords(text string) string {
	var words []string
	for word := range strings.FieldsFuncSeq(text, func(r rune) bool { return unicode.IsSpace(r) || r == ',' }) {
		words = append(words, strings.Trim(word, "\"'`()[]:;."))
	}
	return " " + strings.Join(words, " ") + " "
}
