//go:build engineparity

package pmdoc

import "strings"

// The class fact of the lone-CR line-ending class (compare.ts, LONE_CR_FACT): for a text that
// holds a carriage return no line feed follows, the code ranges and the measure of its LF form,
// the text with each CR LF and lone CR written as a line feed; null for any other text. A fact
// compare.ts finds a class of texts by, never a caller's answer.
func init() {
	lineFeeds := strings.NewReplacer("\r\n", "\n", "\r", "\n")
	parityFacts["lone_cr_lf_form"] = func(markdown string) (any, error) {
		lone := false
		for index := 0; index < len(markdown) && !lone; index++ {
			lone = markdown[index] == '\r' && (index+1 == len(markdown) || markdown[index+1] != '\n')
		}
		if !lone {
			return nil, nil
		}
		form := lineFeeds.Replace(markdown)
		answers := map[string]any{}
		for _, name := range []string{"code_ranges", "measure"} {
			fact, ok := parityFacts[name]
			if !ok {
				continue
			}
			value, err := fact(form)
			if err != nil {
				answers[name] = map[string]string{"refusal": err.Error()}
				continue
			}
			answers[name] = value
		}
		return answers, nil
	}
}
