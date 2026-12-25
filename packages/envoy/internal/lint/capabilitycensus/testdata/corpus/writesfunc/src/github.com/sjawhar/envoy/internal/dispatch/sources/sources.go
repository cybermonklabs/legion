package sources

// Source hands each of its items to use.
type Source func(use func(int))

// Memory is the source of the items held in memory. The literal it returns calls the func Count
// passes it: the walk reaches the literal Total passes Read when it reads Total, before any call
// of it, and only the later call from the literal Read passes Each hands that literal a source,
// so the walk follows what Count calls through that later call alone.
// corpus: writes/admitted-later-call-hands-a-reached-literal-a-func-value
func Memory(items []int) Source {
	return func(use func(int)) {
		for _, item := range items {
			use(item)
		}
	}
}

// Each hands use the source of items in memory.
// corpus+: writes/admitted-later-call-hands-a-reached-literal-a-func-value
func Each(items []int, use func(Source)) {
	use(Memory(items))
}

// Read hands use each source Each hands the literal it passes Each.
// corpus+: writes/admitted-later-call-hands-a-reached-literal-a-func-value
func Read(items []int, use func(Source)) {
	Each(items, func(source Source) { use(source) })
}

// Count counts the items of source.
// corpus+: writes/admitted-later-call-hands-a-reached-literal-a-func-value
func Count(source Source) int {
	n := 0
	source(func(int) { n++ })
	return n
}

// Total counts the items of each source Read hands it.
// corpus+: writes/admitted-later-call-hands-a-reached-literal-a-func-value
func Total(items []int) int {
	total := 0
	Read(items, func(source Source) { total += Count(source) })
	return total
}
