package versions

import "strconv"

// TextBefore is the text of an earlier version of the document that Insert writes a version of.
type TextBefore struct {
	ArtifactID string
	Number     int
	Text       string
}

const comparedAtOnce = 4 << 10

type changedWindow struct {
	at, removed int
	words       string
}

func changedWindowOf(before, after string) changedWindow {
	at, shorter := 0, min(len(before), len(after))
	for at+comparedAtOnce <= shorter && before[at:at+comparedAtOnce] == after[at:at+comparedAtOnce] {
		at += comparedAtOnce
	}
	for at < shorter && before[at] == after[at] {
		at++
	}
	before, after, shorter = before[at:], after[at:], shorter-at
	kept := 0
	for kept+comparedAtOnce <= shorter &&
		before[len(before)-kept-comparedAtOnce:len(before)-kept] == after[len(after)-kept-comparedAtOnce:len(after)-kept] {
		kept += comparedAtOnce
	}
	for kept < shorter && before[len(before)-kept-1] == after[len(after)-kept-1] {
		kept++
	}
	return changedWindow{at: at, removed: len(before) - kept, words: after[:len(after)-kept]}
}

func (p InsertParams) textValue(parameter int) (string, []any) {
	number := func(offset int) string { return "$" + strconv.Itoa(parameter+offset) }
	if p.Before.Number == 0 || p.TextSHA256 == nil {
		return number(0), []any{p.Markdown}
	}
	window := changedWindowOf(p.Before.Text, p.Markdown)
	if len(window.words) > len(p.Markdown)/2 {
		return number(0), []any{p.Markdown}
	}
	return `(select convert_from(spliced.text, 'UTF8')
		from (select overlay(convert_to(` + TextOf("base") + `, 'UTF8') placing ` + number(0) + `::bytea from ` + number(1) + `::int for ` + number(2) + `::int) as text
			from artifact_versions base where base.artifact_id = ` + number(3) + `::uuid and base.number = ` + number(4) + `::int offset 0) spliced
		where sha256(spliced.text) = ` + number(5) + `::bytea)`,
		[]any{[]byte(window.words), window.at + 1, window.removed, p.Before.ArtifactID, p.Before.Number, p.TextSHA256}
}
