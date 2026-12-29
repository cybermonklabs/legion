package pmdoc

func streamedUnitOffsets(haystack, needle []uint16) []int {
	if len(needle) == 0 {
		return nil
	}
	stream := &exactStream{needle: needle, borders: kmpBorders(needle), ring: make([]int32, len(needle))}
	var matches []int
	stream.collect(func(match quoteMatch) { matches = append(matches, match.textFrom) })
	for index, unit := range haystack {
		stream.unit(unit, index)
	}
	return matches
}

func streamedRuneOffsets(haystack, needle []rune) []int {
	if len(needle) == 0 {
		return nil
	}
	stream := newNormalizedStreamOf(needle, nil, false)
	var matches []int
	stream.collect(func(match quoteMatch) { matches = append(matches, match.offset) })
	for index, char := range haystack {
		stream.emit(char, normalizedRecord{unitFrom: int32(index), unitTo: int32(index + 1)})
	}
	return matches
}

func streamedMarkedMatches(flat flattenedText, quote *flattenedText) []quoteMatch {
	stream := markdownStreamOf(quote, false)
	if stream == nil {
		return nil
	}
	var matches []quoteMatch
	stream.collect(func(match quoteMatch) { matches = append(matches, match) })
	unit := 0
	for _, char := range flat.value {
		width := 1
		if char > 0xFFFF {
			width = 2
		}
		stream.take(char, flat.positions[unit], width, unit, markupInRange(flat.marks, range16{from: unit, to: unit + width}))
		unit += width
	}
	return matches
}
