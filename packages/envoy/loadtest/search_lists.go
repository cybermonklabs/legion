package main

import "time"

const measureSearchKindLists = "search.kind_lists_without_reason"

type searchListsReading struct {
	Unmeasured    string
	Searches      int
	OneList       int
	PastTime      int
	Restricted    int
	NoKeywordRead int
	WithoutReason int
}

func searchListsOf(string, time.Time, time.Time) *searchListsReading { return nil }

func searchListMeasures(*searchListsReading) []measure { return nil }
