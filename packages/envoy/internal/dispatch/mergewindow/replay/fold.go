package replay

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// Fold merges answers into rec, updating rec.Commits, rec.Paths, rec.Answers (in its per-base
// delta form) and rec.ForwardMerges, and invalidates rec's cached answer index.
//
// A base already in rec gains the new questions; an identical second answer to an already
// recorded question or forward-merge pair is a no-op. Fold refuses any Answers produced by a
// method other than conflicts.MethodVersion, any Answers for another repository, and any second,
// different answer to a question or forward-merge pair (naming the base and the answer's place).
// On any error rec is left unchanged. On success rec.Validate() holds.
func Fold(rec *Record, answers ...*Answers) error {
	if rec == nil {
		return errors.New("record is nil")
	}
	if len(answers) == 0 {
		return nil
	}
	for i, ans := range answers {
		if ans == nil {
			return fmt.Errorf("answers[%d] is nil", i)
		}
		if err := ans.Validate(); err != nil {
			return fmt.Errorf("answers[%d]: %w", i, err)
		}
		if ans.Repo != rec.Repo {
			return fmt.Errorf("answers[%d].Repo is %q, does not match the record's Repo %q", i, ans.Repo, rec.Repo)
		}
		if ans.Method != conflicts.MethodVersion {
			return fmt.Errorf("answers[%d].Method is %d; the record uses conflict method %d", i, ans.Method, conflicts.MethodVersion)
		}
		for bi, b := range ans.Bases {
			for qi, a := range b.Answers {
				if a.Method != 0 && a.Method != conflicts.MethodVersion {
					return fmt.Errorf("answers[%d].Bases[%d].Answers[%d] at base %s has method %d; the record uses conflict method %d",
						i, bi, qi, b.Base, a.Method, conflicts.MethodVersion)
				}
			}
		}
	}

	if err := rec.validateAnswers(); err != nil {
		return err
	}

	// Decode existing conflict answers, preserving the record's base order.
	baseOrder := make([]string, 0, len(rec.Answers))
	byBase := make(map[string]map[conflicts.Question]conflicts.Answer, len(rec.Answers))
	prevDecoded := map[[3]int]bool{}
	decodeQuestion := func(q [3]int) conflicts.Question {
		below := ""
		if q[0] > 0 {
			below = rec.Commits[q[0]-1]
		}
		return conflicts.Question{Below: below, Head: rec.Commits[q[1]], Protected: rec.Commits[q[2]]}
	}
	for _, b := range rec.Answers {
		base := rec.Commits[b.Base]
		for _, q := range b.Added {
			prevDecoded[q] = true
		}
		for _, q := range b.Removed {
			delete(prevDecoded, q)
		}
		m := make(map[conflicts.Question]conflicts.Answer, len(prevDecoded))
		for q := range prevDecoded {
			dq := decodeQuestion(q)
			m[dq] = conflicts.Answer{Question: dq, Verdict: conflicts.VerdictClean, Files: []string{}, Method: conflicts.MethodVersion}
		}
		for _, a := range b.Other {
			dq := decodeQuestion(a.Question)
			files := make([]string, len(a.Files))
			for fi, idx := range a.Files {
				files[fi] = rec.Paths[idx]
			}
			m[dq] = conflicts.Answer{
				Question:  dq,
				Verdict:   conflicts.Verdict(a.Verdict),
				Files:     files,
				FileCount: a.FileCount,
				Error:     a.Error,
				Method:    conflicts.MethodVersion,
			}
		}
		baseOrder = append(baseOrder, base)
		byBase[base] = m
	}

	// Decode existing forward-merge answers, preserving order.
	forwardOrder := make([][3]string, 0, len(rec.ForwardMerges))
	forwards := make(map[[3]string]ForwardMerge, len(rec.ForwardMerges))
	for _, fm := range rec.ForwardMerges {
		key := [3]string{fm.Base, fm.From, fm.To}
		if _, exists := forwards[key]; !exists {
			forwardOrder = append(forwardOrder, key)
		}
		forwards[key] = fm
	}

	// Merge incoming answers into the working maps, refusing any differing second answer.
	for ai, ans := range answers {
		for bi, b := range ans.Bases {
			for qi, a := range b.Answers {
				norm := normalizeConflictAnswer(a)
				m := byBase[b.Base]
				if m == nil {
					m = map[conflicts.Question]conflicts.Answer{}
					byBase[b.Base] = m
					baseOrder = append(baseOrder, b.Base)
				}
				if prev, exists := m[norm.Question]; exists {
					if !sameConflictAnswer(prev, norm) {
						return fmt.Errorf("answers[%d].Bases[%d].Answers[%d]: a second, different answer at base %s for question %s: had %s, got %s",
							ai, bi, qi, b.Base, formatQuestion(norm.Question), formatAnswer(prev), formatAnswer(norm))
					}
					continue
				}
				m[norm.Question] = norm
			}
			for pi, p := range b.Pairs {
				key := [3]string{b.Base, p.Pair.From, p.Pair.To}
				fm := ForwardMerge{Base: b.Base, From: p.Pair.From, To: p.Pair.To, Only: p.ForwardMergeOnly, Error: p.Error}
				if prev, exists := forwards[key]; exists {
					if prev.Only != fm.Only || prev.Error != fm.Error {
						return fmt.Errorf("answers[%d].Bases[%d].Pairs[%d]: a second, different forward-merge answer at base %s for pair (%s -> %s): had only=%v error=%q, got only=%v error=%q",
							ai, bi, pi, b.Base, p.Pair.From, p.Pair.To, prev.Only, prev.Error, fm.Only, fm.Error)
					}
					continue
				}
				forwards[key] = fm
				forwardOrder = append(forwardOrder, key)
			}
		}
	}

	// Build updated Commits and Paths tables, keeping existing entries at their indexes.
	commits := slices.Clone(rec.Commits)
	commitIdx := make(map[string]int, len(commits))
	for i, c := range commits {
		if _, exists := commitIdx[c]; !exists {
			commitIdx[c] = i
		}
	}
	addCommit := func(c string) int {
		if idx, ok := commitIdx[c]; ok {
			return idx
		}
		idx := len(commits)
		commits = append(commits, c)
		commitIdx[c] = idx
		return idx
	}

	paths := slices.Clone(rec.Paths)
	pathIdx := make(map[string]int, len(paths))
	for i, p := range paths {
		if _, exists := pathIdx[p]; !exists {
			pathIdx[p] = i
		}
	}
	addPath := func(p string) int {
		if idx, ok := pathIdx[p]; ok {
			return idx
		}
		idx := len(paths)
		paths = append(paths, p)
		pathIdx[p] = idx
		return idx
	}

	// Re-encode every base in baseOrder into delta form.
	encodedBases := make([]BaseAnswers, 0, len(baseOrder))
	prevSet := map[[3]int]bool{}
	for _, base := range baseOrder {
		baseIdx := addCommit(base)
		m := byBase[base]
		questions := make([]conflicts.Question, 0, len(m))
		for q := range m {
			questions = append(questions, q)
		}
		slices.SortFunc(questions, compareQuestions)

		curSet := make(map[[3]int]bool, len(questions))
		otherByQ := map[[3]int]Answer{}
		for _, q := range questions {
			below := 0
			if q.Below != "" {
				below = addCommit(q.Below) + 1
			}
			enc := [3]int{below, addCommit(q.Head), addCommit(q.Protected)}
			curSet[enc] = true
			a := m[q]
			if a.Verdict == conflicts.VerdictClean {
				continue
			}
			var files []int
			if len(a.Files) > 0 {
				files = make([]int, len(a.Files))
				for i, f := range a.Files {
					files[i] = addPath(f)
				}
			}
			otherByQ[enc] = Answer{
				Question:  enc,
				Verdict:   string(a.Verdict),
				Files:     files,
				FileCount: a.FileCount,
				Error:     a.Error,
			}
		}

		var added, removed [][3]int
		for q := range curSet {
			if !prevSet[q] {
				added = append(added, q)
			}
		}
		for q := range prevSet {
			if !curSet[q] {
				removed = append(removed, q)
			}
		}
		slices.SortFunc(added, compareEncodedQuestions)
		slices.SortFunc(removed, compareEncodedQuestions)

		var other []Answer
		if len(otherByQ) > 0 {
			other = make([]Answer, 0, len(otherByQ))
			for _, a := range otherByQ {
				other = append(other, a)
			}
			slices.SortFunc(other, func(a, b Answer) int { return compareEncodedQuestions(a.Question, b.Question) })
		}

		encodedBases = append(encodedBases, BaseAnswers{
			Base:    baseIdx,
			Added:   added,
			Removed: removed,
			Other:   other,
		})
		prevSet = curSet
	}

	encodedForwards := make([]ForwardMerge, 0, len(forwardOrder))
	for _, key := range forwardOrder {
		encodedForwards = append(encodedForwards, forwards[key])
	}

	oldCommits, oldPaths, oldAnswers, oldForwards := rec.Commits, rec.Paths, rec.Answers, rec.ForwardMerges
	rec.Commits = commits
	rec.Paths = paths
	rec.Answers = encodedBases
	rec.ForwardMerges = encodedForwards
	rec.indexOnce = sync.Once{}
	rec.index = nil

	if err := rec.Validate(); err != nil {
		rec.Commits = oldCommits
		rec.Paths = oldPaths
		rec.Answers = oldAnswers
		rec.ForwardMerges = oldForwards
		rec.indexOnce = sync.Once{}
		rec.index = nil
		return err
	}
	return nil
}

func normalizeConflictAnswer(a conflicts.Answer) conflicts.Answer {
	files := slices.Clone(a.Files)
	if files == nil {
		files = []string{}
	}
	return conflicts.Answer{
		Question:  a.Question,
		Verdict:   a.Verdict,
		Files:     files,
		FileCount: a.FileCount,
		Error:     a.Error,
		Method:    conflicts.MethodVersion,
	}
}

func sameConflictAnswer(a, b conflicts.Answer) bool {
	return a.Verdict == b.Verdict &&
		a.FileCount == b.FileCount &&
		a.Error == b.Error &&
		slices.Equal(a.Files, b.Files)
}

func compareQuestions(a, b conflicts.Question) int {
	return cmp.Or(cmp.Compare(a.Below, b.Below), cmp.Compare(a.Head, b.Head), cmp.Compare(a.Protected, b.Protected))
}

func compareEncodedQuestions(a, b [3]int) int {
	return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1]), cmp.Compare(a[2], b[2]))
}

func formatQuestion(q conflicts.Question) string {
	if q.Below != "" {
		return fmt.Sprintf("(below=%s, head=%s, protected=%s)", q.Below, q.Head, q.Protected)
	}
	return fmt.Sprintf("(head=%s, protected=%s)", q.Head, q.Protected)
}

func formatAnswer(a conflicts.Answer) string {
	var parts []string
	parts = append(parts, string(a.Verdict))
	if len(a.Files) > 0 || a.FileCount > 0 {
		parts = append(parts, fmt.Sprintf("files=%v count=%d", a.Files, a.FileCount))
	}
	if a.Error != "" {
		parts = append(parts, fmt.Sprintf("error=%q", a.Error))
	}
	return strings.Join(parts, " ")
}
