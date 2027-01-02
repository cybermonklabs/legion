package main

import (
	"cmp"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	slowReaderBytes = 1_000_000
	slowReaderChunk = 32 << 10
)

type wholeRead struct {
	count int64
	wrong string
}

func (f *encodedForm) readWhole(resp *http.Response) (*wholeRead, int64, error) {
	wire := &countedReader{r: resp.Body}
	if f.perSecond > 0 {
		wire.r = &pacedReader{r: resp.Body, perSecond: f.perSecond, from: time.Now()}
	}
	body, err := decodedBody(resp, wire)
	if err != nil {
		return nil, wire.n, err
	}
	read := &wholeRead{}
	if read.count, err = decodeWhole(body, resp.Request.URL.Query()); err != nil {
		read.wrong = err.Error()
	}
	if _, err := io.Copy(io.Discard, body); err != nil {
		return nil, wire.n, err
	}
	return read, wire.n, nil
}

type pacedReader struct {
	r         io.Reader
	perSecond int64
	from      time.Time
	n         int64
}

func (p *pacedReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b[:min(len(b), slowReaderChunk)])
	p.n += int64(n)
	time.Sleep(time.Until(p.from.Add(time.Duration(float64(p.n) / float64(p.perSecond) * float64(time.Second)))))
	return n, err
}

func decodeWhole(body io.Reader, asked url.Values) (int64, error) {
	dec := jsontext.NewDecoder(body, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	var count int64
	var err error
	if asked.Has("limit") {
		count, err = decodePage(dec, asked)
	} else {
		count, err = countIssues(dec)
	}
	if err != nil {
		return count, err
	}
	switch _, err := dec.ReadToken(); {
	case errors.Is(err, io.EOF):
		return count, nil
	case err != nil:
		return count, err
	}
	return count, errors.New("the body goes on after its end")
}

func decodePage(dec *jsontext.Decoder, asked url.Values) (total int64, err error) {
	if open, err := dec.ReadToken(); err != nil {
		return 0, err
	} else if open.Kind() != '{' {
		return 0, fmt.Errorf("the page opens with %s", open.Kind())
	}
	issues, limit, offset := int64(-1), int64(-1), int64(-1)
	total = -1
	numbers := map[string]*int64{"total": &total, "limit": &limit, "offset": &offset}
	for dec.PeekKind() != '}' {
		name, err := dec.ReadToken()
		if err != nil {
			return total, err
		}
		member := name.String()
		number := numbers[member]
		switch {
		case member == "issues":
			issues, err = countIssues(dec)
		case number != nil:
			var value jsontext.Value
			if value, err = dec.ReadValue(); err == nil {
				*number, err = strconv.ParseInt(string(value), 10, 64)
			}
		default:
			err = dec.SkipValue()
		}
		if err != nil {
			return total, err
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return total, err
	}
	if issues < 0 || total < 0 || limit < 0 || offset < 0 {
		return total, errors.New("the page lacks its issues, total, limit or offset")
	}
	if got := strconv.FormatInt(limit, 10); got != asked.Get("limit") {
		return total, fmt.Errorf("the page states limit %s where the request asks for %s", got, asked.Get("limit"))
	}
	if got, want := strconv.FormatInt(offset, 10), cmp.Or(asked.Get("offset"), "0"); got != want {
		return total, fmt.Errorf("the page states offset %s where the request asks for %s", got, want)
	}
	if want := min(limit, max(0, total-offset)); issues != want {
		return total, fmt.Errorf("the page holds %d issues, and its total, limit and offset leave it %d", issues, want)
	}
	return total, nil
}

func countIssues(dec *jsontext.Decoder) (int64, error) {
	switch open, err := dec.ReadToken(); {
	case err != nil:
		return 0, err
	case open.Kind() != '[':
		return 0, fmt.Errorf("the issues open with %v", open.Kind())
	}
	seen := map[string]struct{}{}
	for dec.PeekKind() != ']' {
		key, err := issueKey(dec)
		if err != nil {
			return int64(len(seen)), err
		}
		if _, twice := seen[key]; twice {
			return int64(len(seen)), fmt.Errorf("it holds %s twice", key)
		}
		seen[key] = struct{}{}
	}
	_, err := dec.ReadToken()
	return int64(len(seen)), err
}

func issueKey(dec *jsontext.Decoder) (string, error) {
	switch open, err := dec.ReadToken(); {
	case err != nil:
		return "", err
	case open.Kind() != '{':
		return "", fmt.Errorf("an issue opens with %v", open.Kind())
	}
	key := ""
	for dec.PeekKind() != '}' {
		name, err := dec.ReadValue()
		if err != nil {
			return "", err
		}
		if string(name) != `"key"` {
			if err := dec.SkipValue(); err != nil {
				return "", err
			}
			continue
		}
		value, err := dec.ReadToken()
		if err != nil {
			return "", err
		}
		key = value.String()
	}
	if _, err := dec.ReadToken(); err != nil {
		return "", err
	}
	if key == "" {
		return "", errors.New("an issue has no key")
	}
	return key, nil
}

type wholeSummary struct {
	Counts map[int64]int  `json:"counts,omitempty"`
	Wrong  map[string]int `json:"wrong,omitempty"`
}

func (s *wholeSummary) add(read wholeRead) {
	if read.wrong != "" {
		if s.Wrong == nil {
			s.Wrong = map[string]int{}
		}
		s.Wrong[read.wrong]++
		return
	}
	if s.Counts == nil {
		s.Counts = map[int64]int{}
	}
	s.Counts[read.count]++
}
