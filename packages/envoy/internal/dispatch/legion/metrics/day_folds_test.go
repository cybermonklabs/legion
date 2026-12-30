package metrics

import (
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
)

const (
	SeriesHours                 = "hours"
	SeriesReviewRounds          = "review_rounds"
	SeriesSentBack              = "sent_back"
	SeriesHoursAfterFirstReview = "hours_after_first_review"
	SeriesFinished              = "finished"
	SeriesRoots                 = "roots"
	SeriesHoursWithChildren     = "hours_with_children"
	SeriesHoursWithoutChildren  = "hours_without_children"
)

type Scope string

const (
	ScopeAll      Scope = "all"
	ScopeRoots    Scope = "roots"
	ScopeChildren Scope = "children"
)

var RootFigures = []string{SeriesRoots, SeriesHoursWithChildren, SeriesHoursWithoutChildren}

const (
	CountIssues   = "issues"
	CountChildren = "children"
)

var Cuts = []Scope{ScopeAll, ScopeRoots, ScopeChildren}

func CutSeries(series string, cut Scope) string {
	if cut == ScopeAll {
		return series
	}
	return series + ":" + string(cut)
}

func SplitCutSeries(name string) (string, Scope) {
	for _, cut := range [...]Scope{ScopeRoots, ScopeChildren} {
		if base, found := strings.CutSuffix(name, ":"+string(cut)); found {
			return base, cut
		}
	}
	return name, ScopeAll
}

const FilingSeriesPrefix = "filed:"

func FilingSeries(class string) string {
	return FilingSeriesPrefix + class
}

func InCut(cut Scope, root bool) bool {
	switch cut {
	case ScopeRoots:
		return root
	case ScopeChildren:
		return !root
	}
	return true
}

func perIssue(day time.Time, series string, finished []IssueFacts, value func(IssueFacts) float64) []measures.DayPart {
	parts := make([]measures.DayPart, 0, len(Cuts))
	for _, cut := range Cuts {
		values := make([]float64, 0, len(finished))
		for _, facts := range finished {
			if InCut(cut, facts.Root) {
				values = append(values, value(facts))
			}
		}
		parts = append(parts, measures.SamplesPart(day, CutSeries(series, cut), values, nil))
	}
	return parts
}

func WorkTimeDay(day time.Time, finished []IssueFacts) []measures.DayPart {
	parts := make([]measures.DayPart, 0, len(Cuts))
	for _, cut := range Cuts {
		hours := make([]float64, 0, len(finished))
		for _, facts := range finished {
			if InCut(cut, facts.Root) && facts.StartedAt != nil {
				hours = append(hours, facts.WorkHours)
			}
		}
		parts = append(parts, measures.SamplesPart(day, CutSeries(SeriesHours, cut), hours, nil))
	}
	return parts
}

func PhaseTimeDay(day time.Time, finished []IssueFacts) []measures.DayPart {
	parts := make([]measures.DayPart, 0, len(Cuts)*len(bars))
	for _, cut := range Cuts {
		var roles []string
		for _, facts := range finished {
			if InCut(cut, facts.Root) {
				roles = stepRolesIn(roles, facts.Bars)
			}
		}
		for _, bar := range barsOf(roles) {
			values := make([]float64, 0, len(finished))
			var segments Segments
			holding := 0
			for _, facts := range finished {
				if !InCut(cut, facts.Root) {
					continue
				}
				part := facts.Bars[bar.Role]
				values = append(values, part.Segments.total())
				if part.HoldsHours {
					segments.addSegments(part.Segments)
					holding++
				}
			}
			parts = append(parts, measures.SamplesPart(day, CutSeries(bar.Role, cut), values, barCounts(segments, holding)))
		}
	}
	return parts
}

func stepRolesIn(roles []string, parts map[string]BarPart) []string {
	for role := range parts {
		if !ownBar(role) && !slices.Contains(roles, role) {
			roles = append(roles, role)
		}
	}
	return roles
}

func barCounts(segments Segments, issues int) map[string]float64 {
	counts := make(map[string]float64, len(segmentsInOrder)+1)
	for segment, hours := range segments.ByName() {
		counts[string(segment)] = hours
	}
	counts[CountIssues] = float64(issues)
	return counts
}

func segmentsOf(counts map[string]float64) Segments {
	var segments Segments
	for _, segment := range segmentsInOrder {
		*segments.hoursOf(segment) = counts[string(segment)]
	}
	return segments
}

func IdleTimeDay(day time.Time, finished []IssueFacts) []measures.DayPart {
	parts := make([]measures.DayPart, 0, len(Cuts)*(len(bars)-1))
	for _, bar := range bars {
		if bar.Role == barNoRole {
			continue
		}
		parts = append(parts, perIssue(day, bar.Role, finished, func(facts IssueFacts) float64 { return facts.IdleByRole[bar.Role] })...)
	}
	return parts
}

func SlotWaitDay(day time.Time, finished []IssueFacts) []measures.DayPart {
	return perIssue(day, SeriesHours, finished, func(facts IssueFacts) float64 { return facts.SlotWaitHours })
}

func ReworkDay(day time.Time, finished []IssueFacts) []measures.DayPart {
	parts := perIssue(day, SeriesReviewRounds, finished, func(facts IssueFacts) float64 { return float64(facts.ReviewRounds) })
	parts = append(parts, perIssue(day, SeriesHoursAfterFirstReview, finished, func(facts IssueFacts) float64 {
		return facts.ImplementingHoursAfterFirstReview + facts.TestingHoursAfterFirstReview
	})...)
	for _, cut := range Cuts {
		sentBack, issues := 0, 0
		for _, facts := range finished {
			if !InCut(cut, facts.Root) {
				continue
			}
			issues++
			if facts.SentBack {
				sentBack++
			}
		}
		parts = append(parts, measures.RatioPart(day, CutSeries(SeriesSentBack, cut), sentBack, issues, nil))
	}
	return parts
}

func SplittingDay(day time.Time, finished []IssueFacts, filed []IssueFiling) []measures.DayPart {
	parts := make([]measures.DayPart, 0, len(Cuts)*(len(classes)+1)+3*2)
	for _, cut := range Cuts {
		byClass := make(map[string]int, len(classes))
		for _, filing := range filed {
			if InCut(cut, filing.Root == filing.Key) {
				byClass[filing.Class]++
			}
		}
		for _, class := range classes {
			parts = append(parts, measures.CountPart(day, CutSeries(FilingSeries(class), cut), byClass[class], nil))
		}
		count := 0
		for _, facts := range finished {
			if InCut(cut, facts.Root) {
				count++
			}
		}
		parts = append(parts, measures.CountPart(day, CutSeries(SeriesFinished, cut), count, nil))
	}
	roots, children := 0, 0
	withChildren, withoutChildren := []float64{}, []float64{}
	for _, facts := range finished {
		if !facts.Root {
			continue
		}
		roots++
		children += facts.Children
		if facts.StartedAt == nil {
			continue
		}
		if facts.Children > 0 {
			withChildren = append(withChildren, facts.WorkHours)
		} else {
			withoutChildren = append(withoutChildren, facts.WorkHours)
		}
	}
	for _, cut := range []Scope{ScopeAll, ScopeRoots} {
		parts = append(parts,
			measures.CountPart(day, CutSeries(SeriesRoots, cut), roots, map[string]float64{CountChildren: float64(children)}),
			measures.SamplesPart(day, CutSeries(SeriesHoursWithChildren, cut), withChildren, nil),
			measures.SamplesPart(day, CutSeries(SeriesHoursWithoutChildren, cut), withoutChildren, nil),
		)
	}
	return parts
}

type SampleFold struct {
	N      int
	Sum    float64
	Median *float64
	P90    *float64
}

func foldSamples(parts []measures.DayPart, series string) *SampleFold {
	return sampleFoldOf(parts, series, measures.FoldSeries(parts, series))
}

func sampleFoldOf(parts []measures.DayPart, series string, folded measures.Folded) *SampleFold {
	if folded.Parts == 0 {
		return nil
	}
	merged := measures.MergedSamples(parts, series)
	fold := &SampleFold{N: merged.Len(), Sum: round(folded.Sum)}
	if merged.Len() > 0 {
		fold.Median, fold.P90 = new(quantile(merged, 0.5)), new(quantile(merged, 0.9))
	}
	return fold
}

func FoldWorkTime(parts []measures.DayPart, cut Scope) *SampleFold {
	return foldSamples(parts, CutSeries(SeriesHours, cut))
}

func FoldSlotWait(parts []measures.DayPart, cut Scope) *SampleFold {
	return foldSamples(parts, CutSeries(SeriesHours, cut))
}

func FoldIdleTime(parts []measures.DayPart, cut Scope) map[string]SampleFold {
	var roles map[string]SampleFold
	for _, bar := range bars {
		if bar.Role == barNoRole {
			continue
		}
		fold := foldSamples(parts, CutSeries(bar.Role, cut))
		if fold == nil {
			continue
		}
		if roles == nil {
			roles = map[string]SampleFold{}
		}
		roles[bar.Role] = *fold
	}
	return roles
}

type BarFold struct {
	N              int
	Issues         int
	Hours          float64
	MedianPerIssue *float64
	Segments       Segments
}

type PhaseTimeFold struct {
	Bars      map[string]BarFold
	IdleShare *float64
}

func FoldPhaseTime(parts []measures.DayPart, cut Scope) *PhaseTimeFold {
	roles, finished := stepBarsIn(parts, cut)
	fold := &PhaseTimeFold{Bars: map[string]BarFold{}}
	var whole, idle float64
	for _, bar := range barsOf(roles) {
		series := CutSeries(bar.Role, cut)
		added := measures.FoldSeries(parts, series)
		sampled := parts
		if bar.step {
			sampled = paddedParts(parts, series, finished)
		}
		samples := sampleFoldOf(sampled, series, added)
		if samples == nil {
			continue
		}
		segments := segmentsOf(added.Counts)
		folded := BarFold{
			N: samples.N, Issues: int(added.Counts[CountIssues]), Hours: round(segments.total()),
			MedianPerIssue: samples.Median, Segments: rounded(segments),
		}
		whole += folded.Hours
		idle += folded.Segments.Idle
		fold.Bars[bar.Role] = folded
	}
	if len(fold.Bars) == 0 {
		return nil
	}
	if whole > 0 {
		fold.IdleShare = new(round(idle / whole))
	}
	return fold
}

func stepBarsIn(parts []measures.DayPart, cut Scope) ([]string, int) {
	var roles []string
	finished := 0
	noRole := CutSeries(barNoRole, cut)
	for _, part := range parts {
		if part.Series == noRole {
			finished += len(part.Samples)
			continue
		}
		role, of := SplitCutSeries(part.Series)
		if of == cut && !ownBar(role) && !slices.Contains(roles, role) {
			roles = append(roles, role)
		}
	}
	return roles, finished
}

func paddedParts(parts []measures.DayPart, series string, finished int) []measures.DayPart {
	var own []measures.DayPart
	held := 0
	for _, part := range parts {
		if part.Series == series {
			own = append(own, part)
			held += len(part.Samples)
		}
	}
	if missing := finished - held; missing > 0 {
		own = append(own, measures.SamplesPart(time.Time{}, series, make([]float64, missing), nil))
	}
	return own
}

type ShareFold struct {
	Num   int
	Den   int
	Share *float64
}

type ReworkFold struct {
	ReviewRounds          *SampleFold
	SentBack              *ShareFold
	HoursAfterFirstReview *SampleFold
}

func FoldRework(parts []measures.DayPart, cut Scope) *ReworkFold {
	fold := ReworkFold{
		ReviewRounds:          foldSamples(parts, CutSeries(SeriesReviewRounds, cut)),
		HoursAfterFirstReview: foldSamples(parts, CutSeries(SeriesHoursAfterFirstReview, cut)),
	}
	if sent := measures.FoldSeries(parts, CutSeries(SeriesSentBack, cut)); sent.Parts > 0 {
		fold.SentBack = &ShareFold{Num: int(sent.Num), Den: int(sent.Den)}
		if sent.Den > 0 {
			fold.SentBack.Share = new(round(sent.Num / sent.Den))
		}
	}
	if fold.ReviewRounds == nil && fold.SentBack == nil && fold.HoursAfterFirstReview == nil {
		return nil
	}
	return &fold
}

type RootsFold struct {
	FinishedRoots        int
	Children             int
	ChildrenPerRoot      *float64
	HoursWithChildren    *SampleFold
	HoursWithoutChildren *SampleFold
}

type SplittingFold struct {
	Filed    map[string]int
	Finished int
	Roots    *RootsFold
}

func FoldSplitting(parts []measures.DayPart, cut Scope) *SplittingFold {
	fold := &SplittingFold{Filed: make(map[string]int, len(classes))}
	held := false
	for _, class := range classes {
		fold.Filed[class] = 0
		series := CutSeries(FilingSeries(class), cut)
		for _, part := range parts {
			if part.Series != series {
				continue
			}
			held = true
			if count := int(measures.ValueOrZero(part.Sum)); count > 0 {
				fold.Filed[class] += count
			}
		}
	}
	finished := CutSeries(SeriesFinished, cut)
	for _, part := range parts {
		if part.Series != finished {
			continue
		}
		held = true
		if count := int(measures.ValueOrZero(part.Sum)); count > 0 {
			fold.Finished += count
		}
	}
	if roots := measures.FoldSeries(parts, CutSeries(SeriesRoots, cut)); roots.Parts > 0 {
		held = true
		fold.Roots = &RootsFold{
			FinishedRoots:        int(roots.Sum),
			Children:             int(roots.Counts[CountChildren]),
			HoursWithChildren:    foldSamples(parts, CutSeries(SeriesHoursWithChildren, cut)),
			HoursWithoutChildren: foldSamples(parts, CutSeries(SeriesHoursWithoutChildren, cut)),
		}
		if roots.Sum > 0 {
			fold.Roots.ChildrenPerRoot = new(round(roots.Counts[CountChildren] / roots.Sum))
		}
	}
	if !held {
		return nil
	}
	return fold
}

var classes = []string{ClassInTreeAtDesign, ClassInTreeLater, ClassOutOfTree, ClassByTheController}

func ownBar(role string) bool {
	return slices.ContainsFunc(bars, func(own bar) bool { return own.Role == role })
}

func quantile(sorted measures.SortedSamples, q float64) float64 {
	if sorted.Len() == 0 {
		return 0
	}
	return round(sorted.Quantile(q))
}

func rounded(segments Segments) Segments {
	return Segments{
		WaitingOnPerson:   round(segments.WaitingOnPerson),
		InATurn:           round(segments.InATurn),
		CIWait:            round(segments.CIWait),
		WaitingOnChildren: round(segments.WaitingOnChildren),
		Idle:              round(segments.Idle),
	}
}

func (s *Segments) addSegments(other Segments) {
	s.WaitingOnPerson += other.WaitingOnPerson
	s.InATurn += other.InATurn
	s.CIWait += other.CIWait
	s.WaitingOnChildren += other.WaitingOnChildren
	s.Idle += other.Idle
}
