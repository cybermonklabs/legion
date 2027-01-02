package main

import (
	"slices"
	"strings"
)

var oddWords = []string{
	"#", "-", ">", "1.", "+", "=", "--", "==", "|", "$5", "a|b", "x:", ":name", "::", ":::note", "www.example.com", "https://example.com/a_b",
	"someone@example.com", "snake_case", "2*3", "a*b*c", "_lead", "[box]", "(round)", "3)", "&amp;", "&copy", "R&D", "#tag", "~", "~~", "!", "!x", "\\", "<", "<b>", "</b>", "a<b", "`", "``", "\"quoted\"", "'single'", "…", "é", "日本",
}

func (w *writer) richParagraph(footnote bool) string {
	var out []string
	for range 15 + w.random.IntN(60) {
		switch w.random.IntN(30) {
		case 0:
			out = append(out, "`"+w.word()+"`")
		case 1:
			out = append(out, "**"+w.words(1+w.random.IntN(4))+"**")
		case 2:
			out = append(out, "*"+w.words(1+w.random.IntN(3))+"*")
		case 3:
			out = append(out, "~~"+w.words(2)+"~~")
		case 4:
			out = append(out, "["+w.words(1+w.random.IntN(3))+"](https://example.com/"+w.word()+")")
		case 5:
			out = append(out, "["+w.word()+"](https://example.com/"+w.word()+" \"a title\")")
		case 6:
			out = append(out, "https://example.com/"+w.word()+".")
		case 7:
			out = append(out, "("+w.word()+"`"+w.word()+"`, "+w.word()+"**"+w.word()+"**)")
		case 8:
			if footnote {
				out = append(out, w.word()+"[^note]")
			}
		case 9, 10:
			out = append(out, "\\"+string("*_`[]<~#"[w.random.IntN(8)])+w.word())
		case 11:
			out = append(out, oddWords[w.random.IntN(28)])
		case 12:
			out = append(out, w.word()+",", w.word()+"\n"+w.word())
		case 13:
			if w.random.IntN(4) == 0 {
				out = append(out, w.word()+"\\\n"+w.word())
			}
		case 26:
			mark := []string{"**", "*", "~~", "_"}[w.random.IntN(4)]
			out = append(out, mark+w.words(1+w.random.IntN(3))+" <br> "+w.words(1+w.random.IntN(3))+mark)
		case 27:
			mark := []string{"**", "*", "~~"}[w.random.IntN(3)]
			out = append(out, mark+w.word()+"&#x20;"+mark+" "+w.word(), mark+"&#x20;"+w.word()+mark)
		case 28:
			mark := []string{"**", "*", "~~", "_", "__"}[w.random.IntN(5)]
			out = append(out, mark+w.underscored()+" "+w.underscored()+mark, w.underscored())
		case 29:
			out = append(out, "["+w.underscored()+"](https://example.com/"+w.underscored()+")", "_"+w.underscored(), w.underscored()+"_")
		case 14, 15:
			out = append(out, w.phrase())
		default:
			out = append(out, w.word())
		}
	}
	out = slices.Insert(out, w.random.IntN(len(out)+1), w.phrase())
	return strings.Join(out, " ")
}

func (w *writer) underscored() string {
	return w.word() + []string{"_", "__", "\\_", "_\\_", "_1_"}[w.random.IntN(5)] + w.word()
}
