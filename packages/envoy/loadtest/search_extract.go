package main

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const (
	searchExtractForm       = "request/2"
	searchExtractFormerForm = "request/1"
	searchExtractField      = "extract"
	searchExtractUnlisted   = "unlisted"
	searchExtractUnmarked   = "unmarked"
)

var serverLogRunForm = regexp.MustCompile(`^i[0-9]{4,5}-[0-9]{1,6}$`)

var searchExtractValues = map[string][]string{
	searchDegradedField:       {"embedder_unavailable", "meaning_timeout", "indexes_building", searchDegradedMeaningPartial},
	searchMeaningPartialField: {"graph_missing", "graph_cold", "reach_failed", "graph_held", "filter_budget"},
	searchShapeField: {"none", "issue-key", "keyword", "keyword-degraded", "keyword-busy",
		"meaning-every", "meaning-scoped", "meaning-joined", "meaning-as-of", "meaning-as-of-scoped",
		"meaning-every" + searchVectorsMark, "meaning-scoped" + searchVectorsMark, "meaning-joined" + searchVectorsMark,
		"meaning-as-of" + searchVectorsMark, "meaning-as-of-scoped" + searchVectorsMark},
	searchFallbackField: {"keyword", "keyword-cancelled"},
}

type searchExtracts struct {
	run   string
	start int64
	seq   int64
}

func (x *searchExtracts) next(line requestLine) (text string, unlisted []string) {
	mounts := familyMounts(familySearch)
	at := slices.Index(mounts, mountedRoute{Method: line.Method, Pattern: line.Route})
	if at < 0 {
		return "", nil
	}
	x.seq++
	fields := []lineField{
		{"time", line.At.UTC().Format(time.RFC3339Nano)}, {"level", "INFO"}, {"msg", accesslog.Message},
		{searchExtractField, searchExtractForm}, {"run", x.run},
		{"start", strconv.FormatInt(x.start, 10)}, {"seq", strconv.FormatInt(x.seq, 10)},
		{"method", mounts[at].Method}, {"route", mounts[at].Pattern},
		{"status", strconv.Itoa(line.Status)}, {"elapsed_ms", strconv.FormatInt(line.ElapsedMS, 10)},
	}
	switch {
	case line.SearchDegraded != "":
	case !line.SearchDegradedMarked && line.degradedClass() != "":
		fields = append(fields, lineField{searchDegradedField, searchExtractUnmarked})
	default:
		fields = append(fields, lineField{searchDegradedField, ""})
	}
	for _, mark := range []lineField{
		{searchDegradedField, line.SearchDegraded}, {searchMeaningPartialField, line.SearchMeaningPartial},
		{searchShapeField, line.SearchShape}, {searchFallbackField, line.SearchFallback},
	} {
		if mark.Value == "" {
			continue
		}
		word := searchExtractUnlisted
		if listed := slices.Index(searchExtractValues[mark.Key], mark.Value); listed >= 0 {
			word = searchExtractValues[mark.Key][listed]
		} else {
			unlisted = append(unlisted, mark.Key)
		}
		fields = append(fields, lineField{mark.Key, word})
	}
	return renderLineFields(fields), unlisted
}

type searchExtractNumber struct {
	run        string
	start, seq int64
}

func searchExtractNumberOf(text string) (number searchExtractNumber, extract bool, err error) {
	fields, err := parseLineFields(text)
	if err != nil {
		return number, false, err
	}
	values := map[string]string{}
	for _, field := range fields {
		values[field.Key] = field.Value
	}
	form, extract := values[searchExtractField]
	if !extract {
		return number, false, nil
	}
	if form != searchExtractForm && form != searchExtractFormerForm {
		return number, true, fmt.Errorf("its form is neither %s nor %s", searchExtractForm, searchExtractFormerForm)
	}
	number.run = values["run"]
	var startErr, seqErr error
	number.start, startErr = strconv.ParseInt(values["start"], 10, 64)
	number.seq, seqErr = strconv.ParseInt(values["seq"], 10, 64)
	if startErr != nil || seqErr != nil || number.start < 1 || number.seq < 1 {
		return number, true, errors.New("it has no whole start and seq above 0")
	}
	return number, true, nil
}

type searchExtractSpan struct {
	first, last, read int64
}

type searchExtractSpans map[string]*searchExtractSpan

func (s searchExtractSpans) add(pod string, n searchExtractNumber) {
	key := strings.Join([]string{pod, n.run, strconv.FormatInt(n.start, 10)}, " ")
	span := s[key]
	if span == nil {
		span = &searchExtractSpan{first: n.seq, last: n.seq}
		s[key] = span
	}
	span.first, span.last = min(span.first, n.seq), max(span.last, n.seq)
	span.read++
}

func (s searchExtractSpans) totals() (counted, read int64) {
	for _, span := range s {
		counted += span.last - span.first + 1
		read += span.read
	}
	return counted, read
}
