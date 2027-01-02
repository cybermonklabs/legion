package store

import "fmt"

const filePieceSegmentFiles = 1000

// FilePieceVectorSQL is the tsvector of the text of a piece of a file, as SQL. The words of a piece are
// its lexemes, and a phrase is looked for in it.
func FilePieceVectorSQL(text string) string {
	return `to_tsvector('english', search_document_text(` + text + `))`
}

// FilePieceWordSQL is the number that file_text_pieces keeps for a lexeme, as SQL. Every release that
// reads the stored rows needs the same number.
func FilePieceWordSQL(lexeme string) string {
	return `hashtextextended(` + lexeme + `, 0)`
}

// FilePieceWordsSQL is what file_text_pieces keeps of the text of a piece, as SQL: the number of each of its
// words once.
func FilePieceWordsSQL(text string) string {
	return `array(select distinct ` + FilePieceWordSQL("w.lexeme") + ` from unnest(` + FilePieceVectorSQL(text) + `) w)`
}

// FilePartWordSQL is the key of the index of file_text_pieces for a word, which is FilePieceWordSQL's number, in a file of
// segment, as SQL. The segment stands in front, so the files of one segment share a range of the index.
func FilePartWordSQL(segment, word string) string {
	return `((` + segment + `::bigint << 48) | (` + word + ` & 281474976710655))`
}

// FilePieceSegmentsSQL is a query of the number of each segment that a file can be in. A release that puts more files in
// a segment would leave out the last segments written before it.
var FilePieceSegmentsSQL = fmt.Sprintf(`select generate_series(0, last_value / %d) as segment from file_text_pieces_files`, filePieceSegmentFiles)
