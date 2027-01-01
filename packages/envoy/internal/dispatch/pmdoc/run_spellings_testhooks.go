//go:build testhooks

package pmdoc

var readBackObserver func(markdown string, reader inlineReader)

func beforeInlineReadBack(markdown string, reader inlineReader) {
	if readBackObserver != nil {
		readBackObserver(markdown, reader)
	}
}
