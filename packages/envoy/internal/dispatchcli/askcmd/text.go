package askcmd

import (
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/dispatchwire/asks"
)

const headLength = 120

func textHead(text string) string {
	return textHeadAt(text, headLength)
}

func textHeadAt(text string, length int) string {
	flat := strings.TrimSpace(strings.Join(strings.Fields(text), " "))
	if utf8.RuneCountInString(flat) <= length {
		return flat
	}
	runes := []rune(flat)
	return string(runes[:length]) + "…"
}

func actorActText(person string, act *asks.Act) string {
	if act == nil {
		return person
	}
	if act.Agent == commandBarAgent {
		if act.TokenName != "" {
			return person + ", through the command bar with token " + act.TokenName
		}
		return person + ", through the command bar"
	}
	if act.Session != "" {
		return person + ", acting through session " + act.Session
	}
	if act.TokenName != "" {
		return person + ", acting through token " + act.TokenName
	}
	return person
}

const commandBarAgent = "command-bar"
