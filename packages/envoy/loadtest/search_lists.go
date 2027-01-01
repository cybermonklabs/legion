package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	measureSearchKindLists    = "search.kind_lists_without_reason"
	searchOneListPathPrefix   = "one-"
	searchKeywordReadFinished = "ok"
)

type searchListSort uint8

const (
	searchOfKindListsWithoutReason searchListSort = iota
	searchOfTheOneList
	searchOfAPastTime
	searchOfARestrictedMember
	searchWithoutAKeywordRead
)

func searchListSortOf(keywordRead, asOf, memberKind, namedProject string) searchListSort {
	if asOf != "" {
		return searchOfAPastTime
	}
	read := false
	for entry := range strings.SplitSeq(keywordRead, ";") {
		outcome, path, _ := strings.Cut(entry, " ")
		if strings.HasPrefix(path, searchOneListPathPrefix) {
			return searchOfTheOneList
		}
		read = read || path != "" || outcome == searchKeywordReadFinished
	}
	switch {
	case !read:
		return searchWithoutAKeywordRead
	case memberKind == string(model.MemberRestricted) && namedProject != "true":
		return searchOfARestrictedMember
	}
	return searchOfKindListsWithoutReason
}

type searchListsReading struct {
	Unmeasured    string `json:"unmeasured,omitempty"`
	Searches      int    `json:"searches"`
	OneList       int    `json:"one_list"`
	PastTime      int    `json:"past_time"`
	Restricted    int    `json:"restricted_without_project"`
	NoKeywordRead int    `json:"no_keyword_read"`
	WithoutReason int    `json:"without_reason"`
}

func searchListsOf(step string, ws, we time.Time) *searchListsReading {
	tables, found, err := readStepFile[startTables](filepath.Join(step, startTablesFile), "tables before the load", "a start-tables output", true)
	switch {
	case err != nil:
		return &searchListsReading{Unmeasured: err.Error()}
	case !found || tables.WorkerStart == nil:
		return nil
	}
	all, unread, err := readSlotSearches(step)
	if err != nil {
		return &searchListsReading{Unmeasured: err.Error()}
	}
	r := &searchListsReading{}
	for _, s := range all {
		if s.at.Before(ws) || !s.at.Before(we) {
			continue
		}
		r.Searches++
		switch s.list {
		case searchOfTheOneList:
			r.OneList++
		case searchOfAPastTime:
			r.PastTime++
		case searchOfARestrictedMember:
			r.Restricted++
		case searchWithoutAKeywordRead:
			r.NoKeywordRead++
		case searchOfKindListsWithoutReason:
			r.WithoutReason++
		}
	}
	switch {
	case unread > 0:
		r.Unmeasured = fmt.Sprintf("%d records of %s do not read", unread, searchRecordsFile)
	case r.Searches == 0:
		r.Unmeasured = searchRecordsFile + " holds no search of the measured window"
	}
	return r
}

func searchListMeasures(r *searchListsReading) []measure {
	switch {
	case r == nil:
		return nil
	case r.Unmeasured != "":
		return []measure{{ID: measureSearchKindLists, Unit: unitCount, Limit: new(0.0), Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: r.Unmeasured}}
	}
	share := func(n int) string { return fmt.Sprintf("%d (%.1f%%)", n, 100*float64(n)/float64(r.Searches)) }
	m := atMostMeasure(measureSearchKindLists, float64(r.WithoutReason), 0, unitCount)
	m.Reason = fmt.Sprintf("of the window's %d searches %s read the one keyword list; by rule %s of a past time and %s of a restricted member who named no project did not; "+
		"%s read no keywords; %s read the lists of each kind without such a reason",
		r.Searches, share(r.OneList), share(r.PastTime), share(r.Restricted), share(r.NoKeywordRead), share(r.WithoutReason))
	return []measure{m}
}
