package native

// SessionReadPageSize is the length of the answer to requestID that holds p.
func SessionReadPageSize(requestID string, p SessionReadPageResult) (int, error) {
	raw, err := EncodeSessionReadPageAnswer(SessionCallAnswer[SessionReadPageResult]{RequestID: requestID, Result: &p})
	return len(raw), err
}

// StoredSize is what c adds to a page of stored messages, with its comma.
func (c SessionMailCopy) StoredSize() int {
	return withComma(c.stored())
}
