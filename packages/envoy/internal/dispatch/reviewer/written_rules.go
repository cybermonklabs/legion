package reviewer

// WrittenReaderWords renders the reader_words rules for a writer, without a model call.
func WrittenReaderWords(reader string, words []string) (string, error) {
	return render("written-reader-words", struct {
		Reader string
		Words  []string
	}{reader, words})
}

// WrittenAskParts renders ask_parts through the same template Rewrite already uses.
func WrittenAskParts() (string, error) {
	return render("written-ask-parts", nil)
}
