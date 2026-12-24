package legionfacts

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"unicode/utf8"
)

func decodeNumbers(stored []byte) (map[string]float64, error) {
	r := numbersReader{in: stored}
	r.space()
	if !r.next('{') {
		return nil, r.refuse("an object")
	}
	values := make(map[string]float64, bytes.Count(stored, []byte{':'}))
	r.space()
	if r.next('}') {
		return values, r.end()
	}
	for {
		key, err := r.key()
		if err != nil {
			return nil, err
		}
		r.space()
		if !r.next(':') {
			return nil, r.refuse("a colon after a key")
		}
		r.space()
		value, err := r.number()
		if err != nil {
			return nil, err
		}
		values[key] = value
		r.space()
		if r.next(',') {
			r.space()
			continue
		}
		if !r.next('}') {
			return nil, r.refuse("a comma or the object's close")
		}
		return values, r.end()
	}
}

type numbersReader struct {
	in []byte
	at int
}

func (r *numbersReader) refuse(want string) error {
	if r.at >= len(r.in) {
		return fmt.Errorf("decode a stored object of numbers: the input ends where it wants %s", want)
	}
	return fmt.Errorf("decode a stored object of numbers: %q at byte %d, where it wants %s", r.in[r.at], r.at, want)
}

func (r *numbersReader) space() {
	for r.at < len(r.in) {
		switch r.in[r.at] {
		case ' ', '\t', '\n', '\r':
			r.at++
		default:
			return
		}
	}
}

func (r *numbersReader) next(c byte) bool {
	if r.at < len(r.in) && r.in[r.at] == c {
		r.at++
		return true
	}
	return false
}

func (r *numbersReader) end() error {
	r.space()
	if r.at != len(r.in) {
		return r.refuse("nothing after the object")
	}
	return nil
}

func (r *numbersReader) key() (string, error) {
	if !r.next('"') {
		return "", r.refuse("a key")
	}
	start, plain := r.at, true
	for r.at < len(r.in) {
		switch c := r.in[r.at]; {
		case c == '"':
			r.at++
			if plain {
				return string(r.in[start : r.at-1]), nil
			}
			var key string
			if err := json.Unmarshal(r.in[start-1:r.at], &key); err != nil {
				return "", fmt.Errorf("decode a stored object of numbers: the key %s: %w", r.in[start-1:r.at], err)
			}
			return key, nil
		case c == '\\':
			plain = false
			r.at += 2
		case c < ' ' || c >= utf8.RuneSelf:
			plain = false
			r.at++
		default:
			r.at++
		}
	}
	r.at = len(r.in)
	return "", r.refuse("a key's close")
}

func (r *numbersReader) number() (float64, error) {
	start := r.at
	r.next('-')
	switch {
	case r.next('0'):
	case r.digits() == 0:
		return 0, r.refuse("a number")
	}
	if r.next('.') && r.digits() == 0 {
		return 0, r.refuse("a digit after a number's point")
	}
	if r.next('e') || r.next('E') {
		if !r.next('+') {
			r.next('-')
		}
		if r.digits() == 0 {
			return 0, r.refuse("a digit of a number's exponent")
		}
	}
	value, err := strconv.ParseFloat(string(r.in[start:r.at]), 64)
	if errors.Is(err, strconv.ErrRange) {
		return 0, fmt.Errorf("decode a stored object of numbers: %s is past a float64", r.in[start:r.at])
	}
	return value, err
}

func (r *numbersReader) digits() int {
	start := r.at
	for r.at < len(r.in) && '0' <= r.in[r.at] && r.in[r.at] <= '9' {
		r.at++
	}
	return r.at - start
}
