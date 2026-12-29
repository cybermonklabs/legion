package pmdoc

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestLayoutReadersKeepSeparateFenceStates(t *testing.T) {
	t.Parallel()
	ask := ":::ask{#a1 urgency=\"high\" multiple=\"false\"}\nWhich?\n:::\n"
	for _, front := range []string{"---\n~~~\n---", "---\n````\n---"} {
		carry := (blockCarry{}).after(front, true)
		if !carry.fence.open() || carry.questionFence.open() || carry.frontMatter {
			t.Fatalf("closed front matter %q leaves %+v; want only the mention fence open", front, carry)
		}
		piece := carry.questionText(ask, false)
		if got, want := QuestionBlocks(piece), QuestionBlocks(front+"\n\n"+ask); !reflect.DeepEqual(got, want) || len(got) != 1 {
			t.Errorf("question reading after %q = %+v; whole %+v", front, got, want)
		}
		scan, prefix := carry.mentionText("ABC-123", false)
		if !text.InCode(text.CodeRanges(scan), prefix) {
			t.Errorf("mention scan after %q does not keep the next block in code", front)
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
