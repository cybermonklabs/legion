package text

// IsDigitByte reports whether c is an ASCII decimal digit, 0 to 9.
func IsDigitByte(c byte) bool {
	return c >= '0' && c <= '9'
}
