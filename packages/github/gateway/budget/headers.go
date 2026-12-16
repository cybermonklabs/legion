package budget

import (
	"net/http"
	"strconv"
)

// ReceiptOf reads GitHub's X-RateLimit-* headers of an answer; ok is false unless all five are there
// and the four numbers parse.
func ReceiptOf(h http.Header) (resource string, reset int64, used, remaining, limit int, ok bool) {
	resource = h.Get("X-RateLimit-Resource")
	reset, resetErr := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64)
	used, usedErr := strconv.Atoi(h.Get("X-RateLimit-Used"))
	remaining, remainingErr := strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	limit, limitErr := strconv.Atoi(h.Get("X-RateLimit-Limit"))
	if resource == "" || resetErr != nil || usedErr != nil || remainingErr != nil || limitErr != nil {
		return "", 0, 0, 0, 0, false
	}
	return resource, reset, used, remaining, limit, true
}
