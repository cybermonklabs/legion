package pmdoc

// WholeRenderCount is told of each whole render of a document one call makes, as that render
// starts and before it reads the tree, so a render that then fails is told too. A caller hands it
// to the calls that may render the whole document more than once, or not at all, to keep its own
// count of what they rendered. nil tells no one.
type WholeRenderCount func()

func (count WholeRenderCount) started() {
	if count != nil {
		count()
	}
}
