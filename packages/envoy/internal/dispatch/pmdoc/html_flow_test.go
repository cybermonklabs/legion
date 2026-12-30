package pmdoc

import "testing"

func TestHTMLFlowKindReadsEachStartCondition(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		value string
		kind  int
	}{
		{"<pre>", 1}, {"<script>", 1}, {"<style>", 1}, {"<textarea>", 1},
		{"<!--", 2}, {"<?php", 3}, {"<!DOCTYPE html", 4}, {"<!a", 4}, {"<!Z", 4}, {"<![CDATA[x", 5},
		{"<div>", 6}, {"<span>", 7},
		{"<!1", 0}, {"<!é", 0}, {"<!", 0},
	} {
		if got := int(htmlFlowKind(row.value, 0)); got != row.kind {
			t.Errorf("%q: kind %d, want %d", row.value, got, row.kind)
		}
	}
}
