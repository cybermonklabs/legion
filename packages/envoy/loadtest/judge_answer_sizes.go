package main

import (
	"cmp"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"
)

const (
	answerSizeFactor   = 2
	answerSizeP90      = "p90"
	answerSizeP95      = "p95"
	answerSizeNoReason = "no reason given"
)

const anotherAnswerSize = "the run's answers are not of production's size: "

type answerSizeSource string

const (
	answerSizesOfItems answerSizeSource = "the hour's items file"
	answerSizesOfCalls answerSizeSource = "the load file's calls"
	answerSizesOfDay   answerSizeSource = "the day's sample"
)

type hourAnswers struct {
	File   string             `json:"file"`
	Hour   time.Time          `json:"hour"`
	NoGzip *mixNoGzip         `json:"no_gzip,omitempty"`
	Routes []hourRouteAnswers `json:"routes"`
}

type hourRouteAnswers struct {
	Method string `json:"method"`
	Route  string `json:"route"`
	Lines  int64  `json:"lines"`
	P50    int64  `json:"p50"`
	P90    int64  `json:"p90"`
	P95    int64  `json:"p95"`
}

func readHourAnswers(path string, mix *mixDocument) (*hourAnswers, error) {
	if path == "" {
		return nil, nil
	}
	items, err := readMixItems(path)
	if err != nil {
		return nil, err
	}
	if a := mix.Agents; a != nil && !a.Hour.Equal(items.doc.Hour) {
		return nil, fmt.Errorf("-"+mixItemsFlag+" %s is of the hour from %s, and the load is of the hour from %s", path,
			items.doc.Hour.UTC().Format(time.RFC3339), a.Hour.UTC().Format(time.RFC3339))
	}
	out := &hourAnswers{File: items.name, Hour: items.doc.Hour, NoGzip: items.doc.NoGzip, Routes: []hourRouteAnswers{}}
	for i := range items.doc.Routes {
		r := &items.doc.Routes[i]
		out.Routes = append(out.Routes, hourRouteAnswers{Method: r.Method, Route: r.Route,
			Lines: r.Answers.Lines, P50: r.Answers.P50, P90: r.Answers.P90, P95: r.Answers.P95})
	}
	return out, nil
}

type productionAnswers struct {
	source     answerSizeSource
	p50, upper *int64
	at         string
}

func (in judgeInput) productionAnswersOf(r routeAnswerSize) productionAnswers {
	inMix := cmp.Or(r.MovedFrom, mixEntryName(r.Method, r.Route, ""))
	if h := in.HourAnswers; h != nil {
		i := slices.IndexFunc(h.Routes, func(a hourRouteAnswers) bool { return mixEntryName(a.Method, a.Route, "") == inMix })
		if i >= 0 && h.Routes[i].Lines > 0 {
			return productionAnswers{source: answerSizesOfItems, p50: &h.Routes[i].P50, upper: &h.Routes[i].P90, at: answerSizeP90}
		}
	}
	day := mixBytes{P50: r.ProductionP50}
	if in.planUnread() == "" {
		routes := in.Plan.Doc.Routes
		if i := slices.IndexFunc(routes, func(p mixRoute) bool { return mixEntryName(p.Method, p.Route, "") == inMix }); i >= 0 {
			if c := routes[i].Calls; c != nil && c.AnswerBytes != nil {
				return productionAnswers{source: answerSizesOfCalls, p50: &c.AnswerBytes.P50, upper: c.AnswerBytes.P95, at: answerSizeP95}
			}
			day = routes[i].AnswerBytes
		}
	}
	out := productionAnswers{at: answerSizeP95}
	if day.P50 > 0 {
		out.source, out.p50 = answerSizesOfDay, &day.P50
		if day.P95 > 0 {
			out.upper = &day.P95
		}
	}
	return out
}

type comparedSize struct {
	Run        *int64 `json:"run"`
	Decoded    *int64 `json:"decoded"`
	Production *int64 `json:"production"`
}

func (s comparedSize) outside() bool {
	return s.Run != nil && s.Production != nil && (answerSizeFactor**s.Run < *s.Production || *s.Run > answerSizeFactor**s.Production)
}

type comparedAnswers struct {
	Route       string           `json:"route"`
	MovedFrom   string           `json:"moved_from,omitempty"`
	Share       float64          `json:"share_of_requests"`
	Answers     int64            `json:"answers"`
	NotModified int64            `json:"not_modified"`
	Refused     int64            `json:"refused"`
	Source      answerSizeSource `json:"source,omitempty"`
	Median      comparedSize     `json:"median"`
	UpperAt     string           `json:"upper_at"`
	Upper       comparedSize     `json:"upper"`
	Explained   string           `json:"explained,omitempty"`
}

func (r comparedAnswers) compared() bool { return r.Median.Production != nil }

func (r comparedAnswers) outside() bool {
	return r.compared() && (r.Median.Run == nil || r.Median.outside() || r.Upper.outside())
}

func (r comparedAnswers) large() bool { return r.Share > comparedRouteShare }

func (r comparedAnswers) sizes() string {
	if r.Median.Run == nil {
		return fmt.Sprintf("no answer with success against a median of %d bytes", *r.Median.Production)
	}
	text := fmt.Sprintf("median %d bytes against %d", *r.Median.Run, *r.Median.Production)
	if r.Upper.Run != nil && r.Upper.Production != nil {
		text += fmt.Sprintf(", %s %d against %d", r.UpperAt, *r.Upper.Run, *r.Upper.Production)
	}
	return text
}

func (r comparedAnswers) name() string {
	if r.MovedFrom == "" {
		return r.Route
	}
	return r.Route + " (the mix's " + r.MovedFrom + ")"
}

func (r comparedAnswers) String() string {
	return fmt.Sprintf("%s, %.1f%% of the requests: %s; %s", r.name(), 100*r.Share, r.sizes(), cmp.Or(r.Explained, answerSizeNoReason))
}

func (r *comparedAnswers) setRun(size routeAnswerSize) {
	s := size.Succeeded
	switch {
	case s.Answers > 0:
		r.Median.Run, r.Median.Decoded = &s.P50, &s.DecodedP50
		r.Upper.Run, r.Upper.Decoded = &s.P90, &s.DecodedP90
		if r.UpperAt == answerSizeP95 {
			r.Upper.Run, r.Upper.Decoded = &s.P95, &s.DecodedP95
		}
	case size.Answers > size.NotModified+size.Refused:
		r.Median.Run, r.Median.Decoded = &size.P50, &size.DecodedP50
	}
}

func (in judgeInput) comparedAnswers() []comparedAnswers {
	var total int64
	for _, size := range in.AnswerSizes {
		total += size.Answers
	}
	out := make([]comparedAnswers, 0, len(in.AnswerSizes))
	for _, size := range in.AnswerSizes {
		production, name := in.productionAnswersOf(size), mixEntryName(size.Method, size.Route, "")
		r := comparedAnswers{Route: name, MovedFrom: size.MovedFrom, Share: float64(size.Answers) / float64(total), Answers: size.Answers, NotModified: size.NotModified, Refused: size.Refused,
			Source: production.source, UpperAt: production.at, Explained: in.Explained[name]}
		r.Median.Production, r.Upper.Production = production.p50, production.upper
		r.setRun(size)
		out = append(out, r)
	}
	slices.SortStableFunc(out, func(a, b comparedAnswers) int {
		return cmp.Or(cmp.Compare(b.Answers, a.Answers), cmp.Compare(a.Route, b.Route))
	})
	return out
}

func (in judgeInput) checkExplained(explained explainedRoutes) error {
	others := maps.Clone(explained)
	for _, r := range in.comparedAnswers() {
		if r.compared() {
			delete(others, r.Route)
		}
	}
	return in.comparedRoutes().checkExplained(others)
}

func (r comparedAnswers) keptBy(keep func(map[string]string) bool) bool {
	method, route, _ := strings.Cut(r.Route, " ")
	return keep(map[string]string{"method": method, "route": route})
}

func withAnswerSizes(measures []measure, sizes []comparedAnswers) []measure {
	for i := range measures {
		keep := lineSeriesOf(measures[i].ID)
		if keep == nil {
			continue
		}
		var named []string
		for _, r := range sizes {
			if r.outside() && r.keptBy(keep) && (r.large() || r.Route == routeOfLine(measures[i].ID)) {
				named = append(named, r.String())
			}
		}
		if len(named) > 0 {
			// First, since a line's edges of the window can run to thousands of characters
			measures[i].Reason = joinReasons(anotherAnswerSize+strings.Join(named, "; "), measures[i].Reason)
		}
	}
	return measures
}

type reportAnswerSizes struct {
	Compared         int               `json:"compared"`
	Inside           int               `json:"inside"`
	InsideShare      float64           `json:"inside_share_of_requests"`
	Large            int               `json:"over_one_percent"`
	LargeInside      int               `json:"over_one_percent_inside"`
	NotCompared      int               `json:"not_compared"`
	NotComparedShare float64           `json:"not_compared_share_of_requests"`
	HourFile         string            `json:"hour_file,omitempty"`
	Hour             *time.Time        `json:"hour,omitempty"`
	NoGzip           *mixNoGzip        `json:"no_gzip,omitempty"`
	MetLimits        []string          `json:"met_limits"`
	Routes           []comparedAnswers `json:"routes"`
}

func (in judgeInput) answerSizesReport(measures []measure) *reportAnswerSizes {
	if in.AnswerSizes == nil {
		return nil
	}
	out := &reportAnswerSizes{MetLimits: []string{}, Routes: in.comparedAnswers()}
	if h := in.HourAnswers; h != nil {
		out.HourFile, out.Hour, out.NoGzip = h.File, &h.Hour, h.NoGzip
	}
	for _, r := range out.Routes {
		if !r.compared() {
			out.NotCompared++
			out.NotComparedShare += r.Share
			continue
		}
		out.Compared++
		if r.large() {
			out.Large++
		}
		if r.outside() {
			continue
		}
		out.Inside++
		out.InsideShare += r.Share
		if r.large() {
			out.LargeInside++
		}
	}
	outside := out.largeOutside()
	for _, m := range measures {
		keep := lineSeriesOf(m.ID)
		if m.Gated && m.State == measurePass && keep != nil && slices.ContainsFunc(outside, func(r comparedAnswers) bool { return r.keptBy(keep) }) {
			out.MetLimits = append(out.MetLimits, m.ID)
		}
	}
	return out
}

func (s *reportAnswerSizes) largeOutside() []comparedAnswers {
	var out []comparedAnswers
	for _, r := range s.Routes {
		if r.large() && r.outside() {
			out = append(out, r)
		}
	}
	return out
}

func (s *reportAnswerSizes) sum() string {
	text := fmt.Sprintf("%d of the %d routes compared, with %.1f%% of the run's requests, answer with between half and twice production's size in %s; of the %d of them with more than %g%% of the requests each, %d do",
		s.Inside, s.Compared, 100*s.InsideShare, s.numbers(), s.Large, 100*comparedRouteShare, s.LargeInside)
	if s.NotCompared > 0 {
		text += fmt.Sprintf("; no file gives production's size for %s, with %.1f%% of the requests", plural(s.NotCompared, "route"), 100*s.NotComparedShare)
	}
	return text
}

func (s *reportAnswerSizes) numbers() string {
	var p90, p95 bool
	for _, r := range s.Routes {
		if r.compared() && r.Upper.Production != nil {
			p90, p95 = p90 || r.UpperAt == answerSizeP90, p95 || r.UpperAt == answerSizeP95
		}
	}
	switch {
	case p90 && p95:
		return "the median and the p90 (the p95, where production gives no p90)"
	case p90:
		return "the median and the p90"
	case p95:
		return "the median and the p95 (production gives no p90)"
	}
	return "the median (production gives no p90)"
}

func renderAnswerSizesFirst(b *strings.Builder, s *reportAnswerSizes) {
	if s == nil {
		return
	}
	if outside := s.largeOutside(); len(outside) > 0 {
		fmt.Fprintf(b, "**The run does not answer %s with production's size**, each with more than %g%% of its requests (bytes as sent, the run's against production's):\n\n", plural(len(outside), "route"), 100*comparedRouteShare)
		for _, r := range outside {
			fmt.Fprintf(b, "- %s\n", mdEscape(r.String()))
		}
		fmt.Fprintln(b)
		if len(s.MetLimits) > 0 {
			fmt.Fprintf(b, "These met limits rest on answers of another size: %s.\n\n", strings.Join(s.MetLimits, ", "))
		}
	}
	fmt.Fprintf(b, "Answer sizes: %s.\n\n", s.sum())
}

func logAnswerSizes(logger *log.Logger, s *reportAnswerSizes) {
	if s == nil {
		return
	}
	for _, r := range s.largeOutside() {
		logger.Printf("ANSWERS OF ANOTHER SIZE %s", r)
	}
	logger.Printf("answer sizes: %s", s.sum())
}

func (s *reportAnswerSizes) sources() []string {
	routes := map[answerSizeSource]int{}
	for _, r := range s.Routes {
		if r.compared() {
			routes[r.Source]++
		}
	}
	var notes []string
	if n := routes[answerSizesOfItems]; n > 0 {
		note := fmt.Sprintf("%s: %s (%s), the answers with success of the hour from %s.", answerSizesOfItems, plural(n, "route"), s.HourFile, s.Hour.UTC().Format(time.RFC3339))
		if g := s.NoGzip; g != nil && g.AsSent {
			note += " Each answer is counted as it was sent, and the run reads each item without gzip for the share of its requests that the file gives, or for its route's where the file gives the item none."
		} else if g != nil {
			note += fmt.Sprintf(" %s take no gzip, so each of their answers is counted at its size / %g, which is an estimate.", strings.Join(g.Products, ", "), g.Ratio)
		} else {
			note += " The file does not say how it counts the answers to clients that take no gzip, such as curl."
		}
		notes = append(notes, note)
	}
	if n := routes[answerSizesOfCalls]; n > 0 {
		notes = append(notes, fmt.Sprintf("%s: %s, the answers with success of the replayed hour. They hold the answers to curl and to Python-urllib too, which take no gzip, "+
			"so production's number is higher than the size that the replay's client would get. It gives a p95 and no p90.", answerSizesOfCalls, plural(n, "route")))
	}
	if n := routes[answerSizesOfDay]; n > 0 {
		notes = append(notes, fmt.Sprintf("%s: %s, since no file gives the hour's sizes of it. They are not of the replayed hour, so a difference can be the hour's and not the run's.", answerSizesOfDay, plural(n, "route")))
	}
	return notes
}

func renderAnswerSizesMarkdown(b *strings.Builder, s *reportAnswerSizes) {
	fmt.Fprint(b, "\n## Answer sizes\n\n")
	if s == nil {
		fmt.Fprint(b, "The run recorded no answer's size, so no limit here is known to be met on answers of production's size.\n")
		return
	}
	fmt.Fprintf(b, "%s.\n\n", s.sum())
	fmt.Fprint(b, "Sizes are bytes as sent, after gzip, as the server's request line counts them; decoded is the run's number before gzip. The replay takes gzip, but for the reads that the hour's items file counts without it. "+
		"The run's numbers are of its answers with a 2xx status. A route outside the bounds does not fail the run, but a limit that it meets is not shown to be met on answers of production's size, and each line of the route and of its family names it. "+
		"`loadgen judge -explained` gives a route its reason.\n\nProduction's numbers come from:\n\n")
	for _, note := range s.sources() {
		fmt.Fprintf(b, "- %s\n", note)
	}
	var rows []comparedAnswers
	for _, r := range s.Routes {
		if r.large() || r.outside() {
			rows = append(rows, r)
		}
	}
	if len(rows) == 0 {
		return
	}
	fmt.Fprintf(b, "\nThe table holds each route with more than %g%% of the requests and each route outside the bounds.\n\n", 100*comparedRouteShare)
	fmt.Fprint(b, "| route | share of the requests | answers | 304 | refused | median: run / decoded / production | upper: run / decoded / production | production's from | inside | reason |\n"+
		"| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, r := range rows {
		inside, reason := "yes", r.Explained
		switch {
		case !r.compared():
			inside = "not compared"
		case r.outside():
			inside, reason = "**no**", cmp.Or(reason, answerSizeNoReason)
		}
		fmt.Fprintf(b, "| %s | %.1f%% | %d | %d | %d | %s | %s %s | %s | %s | %s |\n", mdCell(r.name()), 100*r.Share, r.Answers, r.NotModified, r.Refused,
			r.Median, r.UpperAt, r.Upper, cmp.Or(string(r.Source), "—"), inside, mdEscape(reason))
	}
}

func (s comparedSize) String() string {
	cell := func(n *int64) string {
		if n == nil {
			return "—"
		}
		return fmt.Sprint(*n)
	}
	return cell(s.Run) + " / " + cell(s.Decoded) + " / " + cell(s.Production)
}
