package panics // want package:`\Q") internal/leaves/panics (declares 2): panics.Error {leaves panic error}}\E$`

// A panic of a value that can hold an error is a site; one of words is none, so the summary leaves
// Words out.

func Error(err error) { panic(err) }

func Words() { panic("words") }
