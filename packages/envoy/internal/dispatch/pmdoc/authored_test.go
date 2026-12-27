package pmdoc

import (
	"reflect"
	"testing"
)

func TestAuthoredTextWithoutTakesOutTheRunsOfGoneBlockByBlock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		want, gone AuthoredText
		left       AuthoredText
	}{
		{
			name: "nothing gone leaves every run",
			want: AuthoredText{"a": {{From: 0, To: 4}}},
			gone: AuthoredText{},
			left: AuthoredText{"a": {{From: 0, To: 4}}},
		},
		{
			name: "a whole run gone drops its block",
			want: AuthoredText{"a": {{From: 0, To: 4}}, "b": {{From: 4, To: 9}}},
			gone: AuthoredText{"a": {{From: 0, To: 4}}},
			left: AuthoredText{"b": {{From: 4, To: 9}}},
		},
		{
			name: "a middle cut leaves both ends",
			want: AuthoredText{"a": {{From: 0, To: 10}}},
			gone: AuthoredText{"a": {{From: 3, To: 6}}},
			left: AuthoredText{"a": {{From: 0, To: 3}, {From: 6, To: 10}}},
		},
		{
			name: "gone runs past either end cut only what overlaps",
			want: AuthoredText{"a": {{From: 2, To: 5}, {From: 8, To: 12}}},
			gone: AuthoredText{"a": {{From: 0, To: 3}, {From: 11, To: 20}}},
			left: AuthoredText{"a": {{From: 3, To: 5}, {From: 8, To: 11}}},
		},
		{
			name: "a gone run of another block cuts nothing",
			want: AuthoredText{"a": {{From: 0, To: 4}}},
			gone: AuthoredText{"b": {{From: 0, To: 4}}},
			left: AuthoredText{"a": {{From: 0, To: 4}}},
		},
		{
			name: "every run gone leaves nothing",
			want: AuthoredText{"a": {{From: 0, To: 4}}},
			gone: AuthoredText{"a": {{From: 0, To: 2}, {From: 2, To: 4}}},
			left: AuthoredText{},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if left := row.want.Without(row.gone); !reflect.DeepEqual(left, row.left) {
				t.Fatalf("Without = %v, want %v", left, row.left)
			}
		})
	}
}
