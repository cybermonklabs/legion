// Package dispatchref is the grammar of one Dispatch reference, which the Dispatch server and the
// dispatch command read alike: a `dispatch://` address (ParseAddress), a page of the dashboard at
// one of a Dispatch's origins (ParsePage), the keys, slugs, versions and ids they hold, and the
// bounds the reference index keys (InBound). The server's text reader (internal/dispatch/text)
// reads each reference span of a text through LocateSpan, and the dispatch command reads the
// reference it is given through the same rules (internal/dispatchcli/docref).
//
// The package also counts text in UTF-16 units, the length a web page gives a string, and cuts a
// text to a count of them (Units16, HeadUnits16).
//
// It is held to the tables that @legion/contracts generates for every reader of references,
// internal/dispatch/text/testdata/dispatch-href-references.json,
// dispatch-text-references.json and dispatch-block-id-encodings.json, and to the dashboard's
// pages file, internal/dispatch/text/dashboard-pages.json. It imports no package under
// internal/dispatch and embeds no file, so the dispatch command links it without the server.
package dispatchref
