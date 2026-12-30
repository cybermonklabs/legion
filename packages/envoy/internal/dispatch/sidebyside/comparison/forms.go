package comparison

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
)

type twoTimes struct {
	use
	texts  [2]string
	digits [2]int
}

// TimeForm is how finely each side wrote the times that differ and pass at one place of Route: the most
// digits of a second's fraction, and up to two of the times. Request is the first request at which one side
// wrote a whole group of three digits more than the other.
type TimeForm struct {
	Route, Place, Table string
	Request             int
	Digits              [2]int
	Times               [2][]string
}

// groups counts a fraction's digits by threes, since a clock's or an encoder's resolution is a
// millisecond, a microsecond or a nanosecond and a time is written without its last zeros.
func groups(digits int) int { return (digits + 2) / 3 }

func (f *TimeForm) add(other TimeForm) {
	if f.Request < 0 {
		f.Request = other.Request
	}
	for which := range f.Digits {
		f.Digits[which] = max(f.Digits[which], other.Digits[which])
		for _, text := range other.Times[which] {
			if len(f.Times[which]) < 2 && !slices.Contains(f.Times[which], text) {
				f.Times[which] = append(f.Times[which], text)
			}
		}
	}
}

func (c *Context) noteTimes(table, place string, times twoTimes) {
	if c.quiet {
		return
	}
	request := -1
	if groups(times.digits[Base]) != groups(times.digits[Head]) {
		request = c.request
	}
	at := passedAt{place: place, route: c.route}
	if c.finest[at] == nil {
		c.finest[at] = &TimeForm{Route: c.route, Place: place, Table: table, Request: -1}
	}
	c.finest[at].add(TimeForm{Request: request, Digits: times.digits, Times: [2][]string{{times.texts[Base]}, {times.texts[Head]}}})
}

// TimeForms answers how finely each side wrote its times at each place, for TimeFormDifferences.
func (c *Context) TimeForms() []TimeForm {
	forms := make([]TimeForm, 0, len(c.finest))
	for _, form := range c.finest {
		forms = append(forms, *form)
	}
	slices.SortFunc(forms, TimeForm.order)
	return forms
}

func (f TimeForm) order(other TimeForm) int {
	return cmp.Or(cmp.Compare(f.Route, other.Route), cmp.Compare(f.Place, other.Place))
}

// TimeFormDifferences joins the forms of several sequences of requests and answers each place where one
// side wrote its times a whole group of three digits finer than the other. Where the coarser side wrote one
// time alone, that time can end in zeros by chance, so the place is answered as passed.
func TimeFormDifferences(forms []TimeForm) ([]Difference, []Passed) {
	joined := map[passedAt]*TimeForm{}
	for _, form := range forms {
		at := passedAt{place: form.Place, route: form.Route}
		if joined[at] == nil {
			joined[at] = &TimeForm{Route: form.Route, Place: form.Place, Table: form.Table, Request: -1}
		}
		joined[at].add(form)
	}
	var found []Difference
	var alone []Passed
	for _, form := range slices.SortedFunc(maps.Values(joined), func(l, r *TimeForm) int { return l.order(*r) }) {
		coarser := Base
		switch l, r := groups(form.Digits[Base]), groups(form.Digits[Head]); {
		case l == r:
			continue
		case r < l:
			coarser = Head
		}
		if len(form.Times[coarser]) < 2 {
			alone = append(alone, Passed{Rule: aLoneTime.Name, Why: aLoneTime.Why, Place: form.Place, Table: form.Table, Route: form.Route, Count: 1})
			continue
		}
		said := func(which Side) string {
			return fmt.Sprintf("%d digits of a second's fraction at most, as in %s", form.Digits[which], form.Times[which][0])
		}
		found = append(found, Difference{Request: form.Request, Where: form.Place, Base: said(Base), Head: said(Head)})
	}
	return found, alone
}
