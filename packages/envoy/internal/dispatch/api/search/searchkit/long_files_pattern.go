package searchkit

import (
	"fmt"
	"regexp"
	"strings"
)

const longFilesBetweenWords = `([^[:alnum:]]|<([^<>"']|"[^"]*"|'[^']*')*>|<!--.*-->|<(script|style).*</(script|style)|&#?[[:alnum:]]+;|[[:alpha:]]+://)+`

var longFilesPlainWord = regexp.MustCompile(`^[a-z0-9]+$`)

var longFilesLettersThatLower = strings.NewReplacer("i", "[i\u0130]", "k", "[k\u212a]")

func longFilesWordStart(lexeme string) string {
	if !longFilesPlainWord.MatchString(lexeme) {
		return ""
	}
	if !strings.ContainsAny(lexeme, "0123456789") && strings.ContainsAny(lexeme[len(lexeme)-1:], "eily") {
		lexeme = lexeme[:max(1, len(lexeme)-2)]
	}
	return longFilesLettersThatLower.Replace(lexeme)
}

type longFilesPhrasePattern struct {
	longest string
	current string
	most    int
	words   int
}

func (p *longFilesPhrasePattern) add(distance int, word longFilesCondition) {
	start := word.held.pattern
	switch {
	case start == "" || distance < 0:
		p.current, p.words = "", 0
		return
	case p.words == 0 || distance == 0:
		p.current, p.words = start, 0
	case distance == 1:
		p.current += `[[:alnum:]]*` + longFilesBetweenWords + start
	default:
		p.current += fmt.Sprintf(`[[:alnum:]]*%s([^[:space:]]+%s){0,%d}%s`, longFilesBetweenWords, longFilesBetweenWords, min(distance-1, 255), start)
	}
	if p.words++; p.words > p.most {
		p.longest, p.most = p.current, p.words
	}
}

func longFilesMayHold(text, pattern string) string {
	return `(` + pattern + ` = '' or strpos(` + text + `, ':::') > 0 or ` + text + ` ~* ` + pattern + `)`
}
