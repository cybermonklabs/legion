package pmdoc

import "github.com/sjawhar/envoy/internal/dispatch/excerpt"

func SearchSnippet(headline, source, start, stop string, mode DisplayMode) SearchCut {
	return excerpt.SearchSnippet(headline, source, start, stop, func(markdown string) displayPlaces {
		return readDisplayPlaces(markdown, mode, start, stop)
	})
}
