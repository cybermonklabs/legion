package pmdoc

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestLayoutReadersKeepSeparateFenceStates(t *testing.T) {
	t.Parallel()
	ask := ":::ask{#a1 urgency=\"high\" multiple=\"false\"}\nWhich?\n:::\n"
	for _, front := range []string{"---\n~~~\n---", "---\n````\n---"} {
		carry := (blockCarry{}).after(front, true)
		if carry != (blockCarry{}) {
			t.Fatalf("closed front matter %q leaves %+v; want no fence open and the front matter closed, as text.CodeRanges and QuestionBlocks read the whole text", front, carry)
		}
		piece := carry.questionText(ask, false)
		if got, want := QuestionBlocks(piece), QuestionBlocks(front+"\n\n"+ask); !reflect.DeepEqual(got, want) || len(got) != 1 {
			t.Errorf("question reading after %q = %+v; whole %+v", front, got, want)
		}
		next := "ABC-123"
		scan, prefix := carry.mentionText(next, false)
		if got, whole := text.InCode(text.CodeRanges(scan), prefix), text.InCode(text.CodeRanges(front+"\n\n"+next), len(front)+2); got || whole {
			t.Errorf("mention scan after %q keeps the next block in code: %t, whole text %t; want neither", front, got, whole)
		}
	}
	for _, row := range []struct {
		name      string
		blocks    []string
		inCode    bool
		questions int
	}{
		{"a later block that opens with a front matter fence line", []string{"intro", "---\n~~~\n---"}, true, 0},
		{"front matter that a later block closes", []string{"---\nkey: v", "~~~\n---"}, false, 1},
	} {
		carry := blockCarry{}
		for index, block := range row.blocks {
			carry = carry.after(block, index == 0)
		}
		before := strings.Join(row.blocks, "\n\n") + "\n\n"
		wholeQuestions := QuestionBlocks(before + ask)
		if len(wholeQuestions) != row.questions {
			t.Errorf("%s: the whole text holds %d question blocks; want %d", row.name, len(wholeQuestions), row.questions)
			continue
		}
		if got := QuestionBlocks(carry.questionText(ask, false)); !reflect.DeepEqual(got, wholeQuestions) {
			t.Errorf("%s: question reading after %+v = %+v; whole %+v", row.name, carry, got, wholeQuestions)
		}
		next := "ABC-123 `ABC-124`"
		whole := text.CodeRanges(before + next)
		if got := text.InCode(whole, len(before)); got != row.inCode {
			t.Errorf("%s: the whole text keeps the next block in code %t; want %t", row.name, got, row.inCode)
			continue
		}
		scan, prefix := carry.mentionText(next, false)
		piece := text.CodeRanges(scan)
		for offset := range len(next) {
			if got, want := text.InCode(piece, prefix+offset), text.InCode(whole, len(before)+offset); got != want {
				t.Errorf("%s: mention scan after %+v reads byte %d of the next block in code %t; whole %t", row.name, carry, offset, got, want)
				break
			}
		}
	}
	for _, opening := range []string{"~~~", "````"} {
		carry := (blockCarry{}).after(opening, true)
		if carry.fence != carry.questionFence || !carry.fence.open() {
			t.Errorf("ordinary fence %q leaves different reader states: %+v", opening, carry)
		}
		carry = carry.after(opening, false)
		if carry.fence.open() || carry.questionFence.open() {
			t.Errorf("closing fence %q leaves %+v", opening, carry)
		}
	}
	for _, opening := range []string{"> ~~~\n> held", "- item\n\n  ~~~\n  held", "    indented"} {
		carry := (blockCarry{}).after(opening, true)
		if carry.fence.open() || carry.questionFence.open() {
			t.Errorf("container-local code %q escapes its block: %+v", opening, carry)
		}
	}
}

func TestHTMLStartsThatOutliveABlankLineIncludeUnclosedDeclarations(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		value string
		kind  int
	}{
		{"<pre>", 1}, {"<script>", 1}, {"<style>", 1}, {"<textarea>", 1},
		{"<!--", 2}, {"<?php", 3}, {"<!DOCTYPE html", 4}, {"<!a", 4}, {"<!Z", 4}, {"<![CDATA[x", 5},
		{"<!1", 0}, {"<!é", 0}, {"<!", 0}, {"<div>", 0}, {"<span>", 0},
	} {
		if got := HTMLBlockStartOutlivingABlankLine(row.value); got != row.kind {
			t.Errorf("%q: kind %d, want %d", row.value, got, row.kind)
		}
	}
	if got := HTMLBlockStartOutlivingABlankLine("text\n<!a"); !slices.Contains([]int{4}, got) {
		t.Errorf("later declaration line: kind %d, want 4", got)
	}
}
