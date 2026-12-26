package enum

import (
	"github.com/sjawhar/legion/tools/reuse"
)

func separators() []string {
	all := []string{""}
	for c := range byte(128) {
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
		if !letter && (c < '0' || c > '9') {
			all = append(all, string(rune(c)))
		}
	}
	return all
}

func (w *Walker) joinedRequests() []reuse.Request {
	var all []reuse.Request
	send := func(unit reuse.Unit, world reuse.AnswerMap, records ...reuse.Record) {
		all = append(all, reuse.Request{
			Unit: unit, Records: w.set(records, nil), Answers: world,
			Trust: reuse.TrustedWriters{trustedWriter}, Freshness: oneRun.value,
		})
	}
	record := func(name []string, run string, reads ...reuse.Read) reuse.Record {
		return w.build(reuse.Unit{Kind: reuse.UnitTest, Name: name}, results[0], run, "commit", trustedWriter, reads, true)
	}
	reading := func(q reuse.Question, hash string) reuse.Read {
		return reuse.Read{Question: q, Answer: reuse.Answer{Hash: hash}}
	}
	for _, s := range separators() {
		for _, names := range [][2][]string{
			{{"u", "a", "b"}, {"u", "a" + s + "b"}},
			{{"u" + s + "a", "b"}, {"u", "a" + s + "b"}},
		} {
			for at := range names {
				send(reuse.Unit{Kind: reuse.UnitTest, Name: names[at]}, nil, record(names[1-at], "run-j"))
			}
		}
		unit := asked(reuse.UnitTest)
		one, two := reuse.Question{Kind: "k" + s + "m", Name: "n"}, reuse.Question{Kind: "k", Name: "m" + s + "n"}
		send(unit, reuse.AnswerMap{one: {Hash: "h0"}, two: {Hash: "h1"}}, record(unit.Name, "run-j", reading(one, "h0"), reading(two, "h1")))
		send(unit, reuse.AnswerMap{one: {Hash: "h0"}, two: {Hash: "h1"}}, record(unit.Name, "run-j", reading(one, "h0"), reading(two, "h0")))
		send(unit, reuse.AnswerMap{one: {Hash: "h1"}, two: {Hash: "h0"}}, record(unit.Name, "run-j", reading(two, "h0"), reading(one, "h0")))
		send(unit, reuse.AnswerMap{one: {Hash: "h0"}, two: {Hash: "h1"}},
			record(unit.Name, "run-j", reading(one, "gone")), record(unit.Name, "run-k", reading(two, "h1")))
	}
	return all
}

func (w *Walker) walkJoined(send func(reuse.Request) bool) bool {
	for _, req := range w.joined {
		if !send(req) {
			return false
		}
	}
	return true
}
