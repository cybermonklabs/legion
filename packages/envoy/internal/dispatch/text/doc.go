// Package text holds the text rules that many packages of the Dispatch server share. It reads
// references in a text (Extract). Its mentions subpackage reads bare and short references
// as mentions (mentions.Mentions). It holds the pattern of a component id (ComponentIDPattern),
// which the name of each architecture note file must match, less its .md and in lower case
// (notes.Parse). It cuts a text to a length and does not break a character (HeadRunes, HeadBytes),
// and it makes the diff of two Markdown texts (UnifiedDiff). EscapeNoticeParties renders queued
// notice parties inert; NoticePartyEscapeOffsets identifies only its generated backslashes for
// bounded author-edit accounting.
//
// It imports no package under internal/dispatch, so every package of the server can import it.
package text
