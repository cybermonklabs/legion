package text

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	monthWords = `(january|february|march|april|may|june|july|august|september|october|november|december|jan|feb|mar|apr|jun|jul|aug|sept|sep|oct|nov|dec)\b\.?`
	ordinal    = `(\d{1,2})(?:st|nd|rd|th)?`
	statedYear = `(?:,?\s+(\d{4})\b)?`
	through    = `\s*(?:-|–|—|to|until|through)\s*`
)

var (
	dayMonth      = regexp.MustCompile(`(?i)\b` + ordinal + `\s+(?:of\s+)?` + monthWords + statedYear)
	monthDay      = regexp.MustCompile(`(?i)\b` + monthWords + `\s+` + ordinal + `\b` + statedYear)
	isoDay        = regexp.MustCompile(`\b(\d{4})-(\d{2})-(\d{2})\b`)
	dayToDayMonth = regexp.MustCompile(`(?i)\b` + ordinal + through + ordinal + `\s+(?:of\s+)?` + monthWords + statedYear)
	monthDayToDay = regexp.MustCompile(`(?i)\b` + monthWords + `\s+` + ordinal + through + ordinal + `\b` + statedYear)
)

// NamedDay is a day that words name by its day of the month and its month, where in the words it
// stands, and its year when the words state it, else 0.
type NamedDay struct {
	At    int
	Month time.Month
	Day   int
	Year  int
}

// In is the named day in year, and false when the month has no such day.
func (d NamedDay) In(year int) (time.Time, bool) {
	day := time.Date(year, d.Month, d.Day, 0, 0, 0, 0, time.UTC)
	return day, day.Month() == d.Month
}

// NamedDays reads the days that words name, in the order the words say them: "3 December", "the
// 3rd of Dec.", "December 3rd, 2026", "2026-12-03", and the two ends of "3 to 5 December" or
// "Dec 3-5". A year the words leave out is 0, so each caller settles it by its own rule: a
// question looks back, a due date looks ahead.
func NamedDays(words string) []NamedDay {
	var named []NamedDay
	add := func(at int, month time.Month, day, year int) {
		if month >= time.January && month <= time.December && day >= 1 && day <= 31 {
			named = append(named, NamedDay{At: at, Month: month, Day: day, Year: year})
		}
	}
	ranged := map[int]bool{}
	hold := func(found []int) {
		for at := found[0]; at < found[1]; at++ {
			ranged[at] = true
		}
	}
	for _, found := range dayToDayMonth.FindAllStringSubmatchIndex(words, -1) {
		month, year := monthOf(words[found[6]:found[7]]), numberAt(words, found[8], found[9])
		add(found[0], month, numberAt(words, found[2], found[3]), year)
		add(found[0]+1, month, numberAt(words, found[4], found[5]), year)
		hold(found)
	}
	for _, found := range monthDayToDay.FindAllStringSubmatchIndex(words, -1) {
		month, year := monthOf(words[found[2]:found[3]]), numberAt(words, found[8], found[9])
		add(found[0], month, numberAt(words, found[4], found[5]), year)
		add(found[0]+1, month, numberAt(words, found[6], found[7]), year)
		hold(found)
	}
	for _, found := range dayMonth.FindAllStringSubmatchIndex(words, -1) {
		if !ranged[found[0]] {
			add(found[0], monthOf(words[found[4]:found[5]]), numberAt(words, found[2], found[3]), numberAt(words, found[6], found[7]))
		}
	}
	for _, found := range monthDay.FindAllStringSubmatchIndex(words, -1) {
		if !ranged[found[0]] {
			add(found[0], monthOf(words[found[2]:found[3]]), numberAt(words, found[4], found[5]), numberAt(words, found[6], found[7]))
		}
	}
	for _, found := range isoDay.FindAllStringSubmatchIndex(words, -1) {
		add(found[0], time.Month(numberAt(words, found[4], found[5])), numberAt(words, found[6], found[7]), numberAt(words, found[2], found[3]))
	}
	slices.SortStableFunc(named, func(a, b NamedDay) int { return a.At - b.At })
	return named
}

// Days is each day that words name as NamedDays reads them, on one rule for the year that the words
// leave out: the year of the next day that states one, or the year before it where the day would
// otherwise fall after that next day; with no such day, the year of today, moved a year back where
// back is true and the day would fall after today, or a year ahead where back is false and it
// would fall before today. A day that its month does not hold is left out.
func Days(words string, today time.Time, back bool) []time.Time {
	day := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)
	named := NamedDays(words)
	days := make([]time.Time, 0, len(named))
	for at, each := range named {
		year := each.Year
		for next := at + 1; year == 0 && next < len(named); next++ {
			if stated := named[next]; stated.Year != 0 {
				year = stated.Year
				if on, _ := each.In(year); on.After(time.Date(year, stated.Month, stated.Day, 0, 0, 0, 0, time.UTC)) {
					year--
				}
			}
		}
		if year == 0 {
			year = day.Year()
			on, _ := each.In(year)
			switch {
			case back && on.After(day):
				year--
			case !back && on.Before(day):
				year++
			}
		}
		if on, real := each.In(year); real {
			days = append(days, on)
		}
	}
	return days
}

func monthOf(name string) time.Month {
	name = strings.ToLower(name)
	for month := time.January; month <= time.December; month++ {
		if full := strings.ToLower(month.String()); full == name || full[:3] == name || name == "sept" && month == time.September {
			return month
		}
	}
	return 0
}

func numberAt(words string, from, to int) int {
	if from < 0 {
		return 0
	}
	number, _ := strconv.Atoi(words[from:to])
	return number
}
