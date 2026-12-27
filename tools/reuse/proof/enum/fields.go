package enum

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"unicode/utf8"

	"github.com/sjawhar/legion/tools/reuse"
	"github.com/sjawhar/legion/tools/reuse/internal/fields"
)

const thirdWriter = "third-writer"

var behind = fields.Behind{
	reflect.TypeFor[reuse.Answers](): reflect.TypeFor[reuse.AnswerMap](),
	reflect.TypeFor[reuse.Trust]():   reflect.TypeFor[reuse.TrustedWriters](),
}

func (w *Walker) startingRequests() []reuse.Request {
	short := reuse.Unit{Kind: reuse.UnitTest, Name: []string{"u"}}
	test, module := asked(reuse.UnitTest), asked(reuse.UnitModuleBuild)
	record := func(unit reuse.Unit, result reuse.Result, run, writer string, complete bool, reads ...reuse.Read) reuse.Record {
		rec := w.build(unit, result, run, "commit", writer, reads, complete)
		w.register(rec)
		return rec
	}
	read := func(at int, hash string) reuse.Read {
		return reuse.Read{Question: questions[at], Answer: reuse.Answer{Hash: hash}}
	}
	world := reuse.AnswerMap{questions[0]: {Hash: "h0"}, questions[1]: {Hash: "h1"}, questions[2]: {Hash: "h2"}}
	cause := reuse.Cause{Run: "weekly", Commit: "commit", Reason: "wrong"}

	holds := record(test, results[0], "run-f0", trustedWriter, true, read(0, "h0"), read(1, "h1"), read(2, "h2"))
	withdrawn := record(short, results[1], "run-f1", trustedWriter, true, read(1, "h1"))
	readsNothing := record(short, results[2], "run-f2", otherWriter, true)
	differs := record(module, results[3], "run-f3", otherWriter, true, read(0, "h0"), read(2, "moved"))
	unfinished := record(module, results[0], "run-f4", thirdWriter, false, read(0, "h0"))
	stillAbsent := record(module, reuse.Result{Kind: reuse.ResultValue}, "run-f5", trustedWriter, true,
		reuse.Read{Question: questions[1], Answer: reuse.Answer{Absent: true}})

	subtest := reuse.Unit{Kind: reuse.UnitTest, Name: []string{"u", "here", "TestX", "sub", "case"}}
	wide, readsFive := reuse.AnswerMap{}, []reuse.Read{}
	for i := range 5 {
		one := reuse.Read{Question: reuse.Question{Kind: "env", Name: fmt.Sprintf("e%d", i)}, Answer: reuse.Answer{Hash: fmt.Sprintf("v%d", i)}}
		wide[one.Question] = one.Answer
		readsFive = append(readsFive, one)
	}
	reads := record(subtest, results[0], "run-f6", trustedWriter, true, readsFive...)
	var several []reuse.Record
	var writers reuse.TrustedWriters
	for i := range 5 {
		hash := "moved"
		if i == 4 {
			hash = "h0"
		}
		writers = append(writers, fmt.Sprintf("writer-%d", i))
		several = append(several, record(short, results[0], "run-f7", writers[i], true, read(0, hash)))
	}

	of := func(unit reuse.Unit, records []reuse.Record, unreadable []string, answers reuse.AnswerMap, trust reuse.TrustedWriters, invalid reuse.Invalidations) reuse.Request {
		return reuse.Request{
			Unit: unit, Records: reuse.RecordSetFrom(records, unreadable), Answers: answers,
			Trust: trust, Invalid: invalid, Freshness: oneRun.value,
		}
	}
	return []reuse.Request{
		of(test, []reuse.Record{holds}, nil, world, reuse.TrustedWriters{trustedWriter}, nil),
		of(short, []reuse.Record{withdrawn, readsNothing}, nil, world,
			reuse.TrustedWriters{trustedWriter, otherWriter}, reuse.Invalidations{withdrawn.ID: cause}),
		of(module, []reuse.Record{differs, unfinished, stillAbsent}, nil,
			reuse.AnswerMap{questions[0]: {Hash: "h0"}, questions[2]: {Hash: "h2"}},
			reuse.TrustedWriters{otherWriter, thirdWriter, trustedWriter}, reuse.Invalidations{"another": cause, "a third": cause}),
		of(test, []reuse.Record{holds}, []string{"unreadable.json"}, world, reuse.TrustedWriters{trustedWriter}, nil),
		of(asked(reuse.UnitAnalysisStep), nil, nil, reuse.AnswerMap{}, reuse.TrustedWriters{}, reuse.Invalidations{}),
		of(subtest, []reuse.Record{reads}, nil, wide, reuse.TrustedWriters{trustedWriter}, nil),
		of(short, several, nil, reuse.AnswerMap{questions[0]: {Hash: "h0"}}, writers, nil),
	}
}

func (w *Walker) fieldRequests() [][]reuse.Request {
	starting := w.startingRequests()
	values := fields.Values{}
	for _, req := range starting {
		values.Collect(req)
		for _, rec := range req.Records.Records() {
			values.Add(".Invalid{key}", reflect.ValueOf(rec.ID))
		}
	}
	for _, kind := range kinds {
		values.Add(".Unit.Kind", reflect.ValueOf(kind))
		values.Add(".Records.records[].Unit.Kind", reflect.ValueOf(kind))
	}
	for _, f := range freshnesses {
		for path, moment := range map[string]any{".Freshness.Newest": f.value.Newest, ".Freshness.Now": f.value.Now} {
			values.Add(path, reflect.ValueOf(moment))
		}
	}
	groups := make([][]reuse.Request, 0, len(starting))
	for _, first := range starting {
		var group []reuse.Request
		seen := map[string]bool{}
		add := func(req reuse.Request) {
			if text := fields.Text(req); !seen[text] {
				seen[text] = true
				group = append(group, req)
				w.refuseUnreadable(req)
			}
		}
		add(first)
		for _, edited := range fields.Edits(first, values) {
			add(edited)
			if renamed, moved := w.renamed(edited); moved {
				add(renamed)
			}
		}
		groups = append(groups, group)
	}
	return groups
}

func (w *Walker) register(rec reuse.Record) {
	if held, taken := w.content[rec.ID]; taken && !sameRecord(held, rec) {
		w.failed(fmt.Errorf("two records of the bound share the identity %s:\n%+v\n%+v", rec.ID, held, rec))
		return
	}
	w.content[rec.ID] = rec
}

func (w *Walker) renamed(req reuse.Request) (reuse.Request, bool) {
	records := slices.Clone(req.Records.Records())
	moved := map[reuse.RecordID]reuse.RecordID{}
	for i, rec := range records {
		id := reuse.NewRecord(rec.Unit, rec.Result, rec.Run, rec.Commit, rec.Writer, rec.Reads, rec.Complete).ID
		if id == rec.ID {
			continue
		}
		moved[rec.ID] = id
		records[i].ID = id
		w.register(records[i])
	}
	if len(moved) == 0 {
		return req, false
	}
	req.Records = reuse.RecordSetFrom(records, req.Records.Unreadable())
	req.Invalid = maps.Clone(req.Invalid)
	for from, to := range moved {
		cause, withdrawn := req.Invalid[from]
		stays := slices.ContainsFunc(records, func(rec reuse.Record) bool { return rec.ID == from })
		if withdrawn && !stays {
			delete(req.Invalid, from)
			req.Invalid[to] = cause
		}
	}
	return req, true
}

func (w *Walker) refuseUnreadable(req reuse.Request) {
	for _, rec := range req.Records.Records() {
		if !w.ownIdentity(rec) || !storable(rec) {
			w.refuse(rec)
		}
	}
}

func (w *Walker) refuse(rec reuse.Record) {
	refused := w.refusedByID[rec.ID]
	if !slices.ContainsFunc(refused, func(other reuse.Record) bool { return sameRecord(other, rec) }) {
		w.refusedByID[rec.ID] = append(refused, rec)
	}
}

func (w *Walker) ownIdentity(rec reuse.Record) bool {
	held, registered := w.content[rec.ID]
	return registered && sameRecord(held, rec)
}

func storable(rec reuse.Record) bool {
	texts := append(slices.Clone(rec.Unit.Name), rec.Result.Hash, rec.Run, rec.Commit, rec.Writer)
	answered := map[reuse.Question]reuse.Answer{}
	for _, read := range rec.Reads {
		texts = append(texts, read.Question.Kind, read.Question.Name, read.Answer.Hash)
		if read.Answer.Absent && read.Answer.Hash != "" {
			return false
		}
		if earlier, twice := answered[read.Question]; twice && !sameAnswer(earlier, read.Answer) {
			return false
		}
		answered[read.Question] = read.Answer
	}
	known := []reuse.ResultKind{reuse.ResultPass, reuse.ResultFailure, reuse.ResultValue}
	return slices.Contains(kinds, rec.Unit.Kind) && len(rec.Unit.Name) > 0 && slices.Contains(known, rec.Result.Kind) &&
		rec.Run != "" && rec.Commit != "" && rec.Writer != "" &&
		!slices.ContainsFunc(texts, func(text string) bool { return !utf8.ValidString(text) })
}

func (w *Walker) walkFields(send func(reuse.Request) bool) bool {
	for _, group := range w.fields {
		for _, req := range group {
			if !send(req) {
				return false
			}
		}
	}
	return true
}
