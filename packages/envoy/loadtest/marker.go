package main

import (
	"fmt"
	"math/rand/v2"
	"regexp"
	"strconv"
	"strings"
)

const markerNonceDigits = 9

var markerPattern = regexp.MustCompile(`lgm[0-9]+x`)

func newMarkerNonce() int64 { return rand.Int64N(1_000_000_000) }

func formatNonce(nonce int64) string { return fmt.Sprintf("%0*d", markerNonceDigits, nonce) }

func markerTag(nonce, counter int64) string {
	return "lgm" + formatNonce(nonce) + strconv.FormatInt(counter, 10) + "x"
}

func parseMarker(s string, nonce int64) (int64, bool) {
	digits, ok := strings.CutPrefix(s, "lgm")
	if !ok {
		return 0, false
	}
	digits, ok = strings.CutSuffix(digits, "x")
	if !ok || len(digits) <= markerNonceDigits {
		return 0, false
	}
	if digits[:markerNonceDigits] != formatNonce(nonce) {
		return 0, false
	}
	counter := digits[markerNonceDigits:]
	if counter[0] < '1' || counter[0] > '9' {
		return 0, false
	}
	n, err := strconv.ParseInt(counter, 10, 64)
	return n, err == nil
}

func findMarker(b []byte, nonce int64) (int64, bool) {
	for _, m := range markerPattern.FindAll(b, -1) {
		if n, ok := parseMarker(string(m), nonce); ok {
			return n, true
		}
	}
	return 0, false
}
