package text

import "github.com/sjawhar/envoy/internal/dispatchref"

// RuneUnits16 is the number of UTF-16 units r takes (dispatchref.RuneUnits16).
func RuneUnits16(r rune) int { return dispatchref.RuneUnits16(r) }

// Units16 is the length of value in UTF-16 units (dispatchref.Units16).
func Units16(value string) int { return dispatchref.Units16(value) }

// RunesUnits16 is the length of runes in UTF-16 units (dispatchref.RunesUnits16).
func RunesUnits16(runes []rune) int { return dispatchref.RunesUnits16(runes) }

// Encode16 is value in UTF-16 units (dispatchref.Encode16).
func Encode16(value string) []uint16 { return dispatchref.Encode16(value) }

// Decode16 is the string that units spell (dispatchref.Decode16).
func Decode16(units []uint16) string { return dispatchref.Decode16(units) }

// HeadUnits16 is value cut to at most limit UTF-16 units without breaking a character
// (dispatchref.HeadUnits16).
func HeadUnits16(value string, limit int) (string, bool) {
	return dispatchref.HeadUnits16(value, limit)
}

// DisplayByte16 is the byte offset in value of UTF-16 unit at (dispatchref.DisplayByte16).
func DisplayByte16(value string, at int) (offset int, inside bool) {
	return dispatchref.DisplayByte16(value, at)
}

// WriteByte16 is the byte offset in body of UTF-16 unit offset (dispatchref.WriteByte16).
func WriteByte16(body string, offset int) (int, error) {
	return dispatchref.WriteByte16(body, offset)
}

// WriteOffset16 is the UTF-16 unit offset in body of byte offset byteOffset
// (dispatchref.WriteOffset16).
func WriteOffset16(body string, byteOffset int) (int, error) {
	return dispatchref.WriteOffset16(body, byteOffset)
}
