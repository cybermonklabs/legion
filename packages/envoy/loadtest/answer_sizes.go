package main

import (
	"compress/gzip"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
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

// routeAnswerSize is a route's median answer in the run's window beside production's over the mix's
// day, each as sent.
type routeAnswerSize struct {
	Method        string `json:"method"`
	Route         string `json:"route"`
	Answers       int64  `json:"answers"`
	NotModified   int64  `json:"not_modified"`
	Refused       int64  `json:"refused"`
	P50           int64  `json:"p50"`
	DecodedP50    int64  `json:"decoded_p50"`
	ProductionP50 int64  `json:"production_p50"`
}

func (r routeAnswerSize) small() bool { return 2*r.P50 < r.ProductionP50 }

func (r routeAnswerSize) String() string {
	return fmt.Sprintf("%s %s %d bytes against %d", r.Method, r.Route, r.P50, r.ProductionP50)
}

// answerSizes compares each route the run got an answer of with the mix's size of the same route. A
// 304 stays out of the run's median, since the replay repeats a person's read with If-None-Match by
// design and a 304 says nothing of the list it stands for.
func (s *mixSetup) answerSizes(recs []reqRec) []routeAnswerSize {
	production := make(map[mountedRoute]int64, len(s.doc.Routes))
	for i := range s.doc.Routes {
		r := &s.doc.Routes[i]
		production[mountedRoute{r.Method, r.Route}] = r.AnswerBytes.P50
	}
	type tally struct {
		size          routeAnswerSize
		sent, decoded []int64
	}
	byRoute := map[mountedRoute]*tally{}
	byEntry := map[string]*tally{}
	for _, e := range s.entries {
		route := mountedRoute{e.Method, e.Route}
		if production[route] == 0 {
			continue
		}
		if byRoute[route] == nil {
			byRoute[route] = &tally{size: routeAnswerSize{Method: e.Method, Route: e.Route, ProductionP50: production[route]}}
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
		t.sent, t.decoded = append(t.sent, r.answerBytes), append(t.decoded, r.decodedBytes)
	}
	sizes := []routeAnswerSize{}
	for _, e := range s.entries {
		route := mountedRoute{e.Method, e.Route}
		t := byRoute[route]
		if t == nil || t.size.Answers == 0 {
			continue
		}
		delete(byRoute, route)
		t.size.P50, t.size.DecodedP50 = quantileInt(t.sent, 0.5), quantileInt(t.decoded, 0.5)
		sizes = append(sizes, t.size)
	}
	return sizes
}

type reportAnswerSizes struct {
	Compared int               `json:"compared"`
	Small    []routeAnswerSize `json:"small"`
}

func reportAnswerSizesOf(sizes []routeAnswerSize) *reportAnswerSizes {
	if sizes == nil {
		return nil
	}
	return &reportAnswerSizes{Compared: len(sizes), Small: smallAnswers(sizes)}
}

func smallAnswers(sizes []routeAnswerSize) []routeAnswerSize {
	small := []routeAnswerSize{}
	for _, r := range sizes {
		if r.small() {
			small = append(small, r)
		}
	}
	return small
}

func withSmallAnswers(measures []measure, sizes []routeAnswerSize) []measure {
	small := smallAnswers(sizes)
	for i := range measures {
		keep := lineSeriesOf(measures[i].ID)
		if keep == nil {
			continue
		}
		var named []string
		for _, r := range small {
			if keep(map[string]string{"method": r.Method, "route": r.Route}) {
				named = append(named, r.String())
			}
		}
		if len(named) > 0 {
			// First, since a line's edges of the window can run to thousands of characters
			measures[i].Reason = joinReasons("the run's median answer is under half of production's: "+strings.Join(named, "; "), measures[i].Reason)
		}
	}
	return measures
}

func logSmallAnswers(logger *log.Logger, sizes []routeAnswerSize) {
	for _, r := range smallAnswers(sizes) {
		logger.Printf("SMALL ANSWERS %s", r)
	}
}

func renderAnswerSizesMarkdown(b *strings.Builder, sizes *reportAnswerSizes) {
	fmt.Fprint(b, "\n## Answer sizes\n\n")
	switch {
	case sizes == nil:
		fmt.Fprint(b, "The run recorded no answer's size, so no limit here is known to be met on answers of production's size.\n")
		return
	case len(sizes.Small) == 0:
		fmt.Fprintf(b, "The median answer of none of the %d routes compared is under half of production's.\n", sizes.Compared)
		return
	}
	fmt.Fprintf(b, "The median answer of %d of the %d routes compared is under half of production's over the mix's day. A limit that such a route meets is not shown to be met on answers of production's size, "+
		"and each line of the route and of its family names it. Sizes are bytes as sent, after gzip, as production's request line counts them; decoded is the run's median before gzip. "+
		"The run's medians leave out its 304 answers, which carry no body.\n\n", len(sizes.Small), sizes.Compared)
	fmt.Fprintln(b, "| route | answers | 304 | refused | run's median | decoded | production's median |")
	fmt.Fprintln(b, "| --- | --- | --- | --- | --- | --- | --- |")
	for _, r := range sizes.Small {
		fmt.Fprintf(b, "| %s %s | %d | %d | %d | %d | %d | %d |\n", r.Method, r.Route, r.Answers, r.NotModified, r.Refused, r.P50, r.DecodedP50, r.ProductionP50)
	}
}
