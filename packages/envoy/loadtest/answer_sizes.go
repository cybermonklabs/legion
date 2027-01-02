package main

import (
	"compress/gzip"
	"io"
	"net/http"
)

// readAnswer reads an answer to its end, and counts its bytes as its server sent them, before any
// gunzip: production's request line counts an answer the same way.
func readAnswer(resp *http.Response) (body []byte, sent int64, err error) {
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

// routeAnswerSize is a route's answers in the run's window beside production's median over the mix's
// day, 0 where the mix gives none, each as sent. MovedFrom is the mix's route where the server answers it
// at another address.
type routeAnswerSize struct {
	Method        string         `json:"method"`
	Route         string         `json:"route"`
	MovedFrom     string         `json:"moved_from,omitempty"`
	Answers       int64          `json:"answers"`
	NotModified   int64          `json:"not_modified"`
	Refused       int64          `json:"refused"`
	P50           int64          `json:"p50"`
	DecodedP50    int64          `json:"decoded_p50"`
	ProductionP50 int64          `json:"production_p50"`
	Succeeded     succeededSizes `json:"succeeded"`
}

// succeededSizes is of the answers with a 2xx status alone, as the hour's sizes of production are.
type succeededSizes struct {
	Answers    int64 `json:"answers"`
	P50        int64 `json:"p50"`
	P90        int64 `json:"p90"`
	P95        int64 `json:"p95"`
	DecodedP50 int64 `json:"decoded_p50"`
	DecodedP90 int64 `json:"decoded_p90"`
	DecodedP95 int64 `json:"decoded_p95"`
}

func succeededSizesOf(sent, decoded []int64) succeededSizes {
	return succeededSizes{Answers: int64(len(sent)), P50: quantileInt(sent, 0.5), P90: quantileInt(sent, 0.9), P95: quantileInt(sent, 0.95),
		DecodedP50: quantileInt(decoded, 0.5), DecodedP90: quantileInt(decoded, 0.9), DecodedP95: quantileInt(decoded, 0.95)}
}

// answerSizes gives the sizes of each route that the run got an answer of. A 304 stays out of them,
// since the replay repeats a person's read with If-None-Match by design and a 304 says nothing of the
// list it stands for.
func (s *mixSetup) answerSizes(recs []reqRec) []routeAnswerSize {
	production := make(map[mountedRoute]int64, len(s.doc.Routes))
	for i := range s.doc.Routes {
		r := &s.doc.Routes[i]
		production[mountedRoute{r.Method, r.Route}] = r.AnswerBytes.P50
	}
	type tally struct {
		size                routeAnswerSize
		sent, decoded       []int64
		others, othersPlain []int64
	}
	byRoute := map[mountedRoute]*tally{}
	byEntry := map[string]*tally{}
	for _, e := range s.entries {
		route := mountedRoute{e.Method, e.Route}
		if byRoute[route] == nil {
			to := e.address()
			byRoute[route] = &tally{size: routeAnswerSize{Method: to.Method, Route: to.Pattern, ProductionP50: production[route]}}
			if to != route {
				byRoute[route].size.MovedFrom = mountPattern(route)
			}
		}
		byEntry[e.Name] = byRoute[route]
	}
	for _, r := range recs {
		t := byEntry[r.route]
		if t == nil || r.transport {
			continue
		}
		t.size.Answers++
		if r.status == http.StatusNotModified {
			t.size.NotModified++
			continue
		}
		if !mixSuccess(r.status) {
			t.size.Refused++
		}
		if r.status >= http.StatusOK && r.status < http.StatusMultipleChoices {
			t.sent, t.decoded = append(t.sent, r.answerBytes), append(t.decoded, r.decodedBytes)
		} else {
			t.others, t.othersPlain = append(t.others, r.answerBytes), append(t.othersPlain, r.decodedBytes)
		}
	}
	sizes := []routeAnswerSize{}
	for _, e := range s.entries {
		route := mountedRoute{e.Method, e.Route}
		t := byRoute[route]
		if t == nil || t.size.Answers == 0 {
			continue
		}
		delete(byRoute, route)
		t.size.Succeeded = succeededSizesOf(t.sent, t.decoded)
		t.size.P50, t.size.DecodedP50 = quantileInt(append(t.sent, t.others...), 0.5), quantileInt(append(t.decoded, t.othersPlain...), 0.5)
		sizes = append(sizes, t.size)
	}
	return sizes
}
