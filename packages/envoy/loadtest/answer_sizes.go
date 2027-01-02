package main

import (
	"compress/gzip"
	"io"
	"net/http"
)

// readSentAnswer reads an answer to its end, and counts its bytes as its server sent them, before any
// gunzip: production's request line counts an answer the same way.
func readSentAnswer(resp *http.Response) (body []byte, sent int64, err error) {
	text, wire, err := answerText(resp)
	if err != nil {
		return nil, wire.n, err
	}
	body, err = io.ReadAll(text)
	return body, wire.n, err
}

func countAnswer(resp *http.Response) (decoded, sent int64, err error) {
	text, wire, err := answerText(resp)
	if err != nil {
		return 0, wire.n, err
	}
	decoded, err = io.Copy(io.Discard, text)
	return decoded, wire.n, err
}

func answerText(resp *http.Response) (text io.Reader, wire *countedReader, err error) {
	wire = &countedReader{r: resp.Body}
	if resp.ContentLength == 0 || resp.Header.Get("Content-Encoding") != encodingGzip {
		return wire, wire, nil
	}
	text, err = gzip.NewReader(wire)
	return text, wire, err
}

const answerSizeFactor = 2

type comparedSize struct{ Run, Production int64 }

func (s comparedSize) outside() bool {
	return answerSizeFactor*s.Run < s.Production || s.Run > answerSizeFactor*s.Production
}
