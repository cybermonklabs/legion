package native

import "encoding/json"

// CheckJSONText refuses invalid UTF-8 and escaped lone surrogates before JSON decoding.
func CheckJSONText(raw []byte) error {
	return checkJSONText(raw)
}

// WholeNumber reads an unsigned JSON integer no greater than max, refusing null.
func WholeNumber(raw json.RawMessage, max uint64) (uint64, bool) {
	return wholeNumber(raw, max)
}
