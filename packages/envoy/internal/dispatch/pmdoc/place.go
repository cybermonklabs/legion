package pmdoc

import "errors"

// QuotePlace describes the blocks and surrounding text that locate a quote.
// For each endpoint, set its block ID or its whole block text, not both.
// If both fields for an endpoint are empty, that endpoint can be in any block.
type QuotePlace struct {
	// FirstBlockID is the ID of the top-level block containing the quote's first character.
	FirstBlockID string
	// LastBlockID is the ID of the top-level block containing the quote's last character.
	LastBlockID string
	// FirstBlockText is the whole text of the first block when no ID survives from the version.
	FirstBlockText string
	// LastBlockText is the whole text of the last block when no ID survives from the version.
	LastBlockText string
	// Prefix matches the end of the first block's text before the quote.
	Prefix string
	// Suffix matches the start of the last block's text after the quote.
	Suffix string
	// WholeBlockContext requires Prefix and Suffix to equal all the text on their sides of the quote in those blocks.
	WholeBlockContext bool
}

// ErrPlaceNotFound means the quote does not stand at the given place.
var ErrPlaceNotFound = errors.New("quote place not found")

// ErrPlaceAmbiguous means more than one block holds an endpoint's whole text or more than one quote matches the place.
var ErrPlaceAmbiguous = errors.New("quote place is ambiguous")

// FindPlace returns the range of the only quote that matches place.
func FindPlace(doc *Node, quote string, place QuotePlace) (Range, error) {
	return Range{}, ErrPlaceNotFound
}

// WholeBlockPlace describes a range in a stored version by all the text around it in its endpoint blocks.
func WholeBlockPlace(doc *Node, r Range) QuotePlace {
	return QuotePlace{}
}
