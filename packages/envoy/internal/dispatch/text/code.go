package text

import "slices"

// CodeRange is one code context of a body, the half-open byte range [Start, End) the parser reads
// as code (ReadSyntax). Block is true for a fenced or an indented code block, which runs over whole
// lines, from the start of its first line, containers' markers included, to past its last line's
// line ending, and false for a code span, which runs from its opening backticks through its closing
// ones. Opener is where a code span's opening run of backticks ends, as the parser recorded it
// (mdengine.CodeSpanFacts), and Start for a block.
type CodeRange struct {
	Start  int
	End    int
	Block  bool
	Opener int
}

// CodeRanges is every code context of body, in order and never overlapping, each telling a block
// from a span, as the editor's parser reads body (ReadSyntax): what a reader outside this package
// needs to cut a body without cutting into its code, and the code a reference written in body is
// in (Located.InCode). It answers the engine's error where the engine reads no syntax tree.
func CodeRanges(body string) ([]CodeRange, error) {
	syntax, err := ReadSyntax(body)
	if err != nil {
		return nil, err
	}
	return syntax.Code, nil
}

// InCode reports whether the byte at offset is inside one of ranges, which ReadSyntax wrote in
// order: the reference whose first character it is was written in a code context.
func InCode(ranges []CodeRange, offset int) bool {
	_, found := slices.BinarySearchFunc(ranges, offset, func(candidate CodeRange, offset int) int {
		switch {
		case candidate.End <= offset:
			return -1
		case candidate.Start > offset:
			return 1
		}
		return 0
	})
	return found
}
