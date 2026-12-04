package reason

import "strings"

func Reason(err error) string { return err.Error() } // want Reason:"returns error text"

func Cut(s string) string { // want Cut:"returns error text"
	_, value, _ := strings.Cut(s, "=")
	return value
}
