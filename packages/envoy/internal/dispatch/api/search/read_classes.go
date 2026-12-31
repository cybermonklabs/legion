package search

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

const asOfSearchAtACut = "At a cut the search reads the text that each item had at the cut: the keyword legs read the keyword table of past text, " +
	"and the document keyword leg reads each document's newest version at the cut. " +
	"A search at a past time finds comments and documents by their words alone. " +
	"Their hits have no own-window meaning score and no block_id. " +
	"A search at a cut of only comments, documents or both takes no meaning slot and makes no embedding call. " +
	"Its keyword answer has no degraded marker, even with no configured embedder. " +
	"Issues, asks and messages still match by words and meaning. " +
	"Their meaning legs use an item's window only when the item did not change after the cut. " +
	"The window must have been embedded by then with the query's model. " +
	"A post deleted after the cut gives no hit and no snippet. " +
	"Its keyword legs match what websearch_to_tsquery matches, so a keyword hit holds each plain word of a query that writes no OR, and its meaning legs hold their hits to none of the query's words; total counts every match, with no cap and no total_capped. " +
	"Until the fill of the keyword table reaches the cut, a search at the cut is 409 " + contracts.DispatchAsOfSearchNotFilled + ". " +
	"Its " + contracts.DispatchAsOfFilledThroughHeader + " header names the time that the fill reached, where the fill reached a time."

// Read, in its own row file: the one field the read-only gate and the as_of gate read (refuseLimitedToken,
