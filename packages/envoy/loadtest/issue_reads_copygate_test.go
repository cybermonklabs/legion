package main

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

// copyGateFixture is census-r7-jsonl@v2's lines links_by_rank and links_spread, and the numbers of
// census.sql's issue part of its three issues, each key a placeholder.
var copyGateFixture = filepath.Join(issueReadsFixtures, "census-r7-links.jsonl")

// passingCopy is a copy that holds exactly the read's floors: an issue at each size of the ahead
// list, the three at their ranks with the links the read floors them at, as many more issues as the
// read's issues with links, of the rows left, each below the last of the three, the three's census
// lines the read's own, and copyFillerDraw filler issues drawn, each in the first issue's mix of
// arms and of the total its record gives.
func passingCopy(t *testing.T, read copyRead) (map[string]int, copyCounts) {
	t.Helper()
	links := map[string]int{}
	byRank := map[int]copyRankedIssue{}
	for _, issue := range read.Three {
		byRank[issue.Rank] = issue
	}
	rows := 0
	for rank, size := range read.Ahead {
		key := "AAA-" + strconv.Itoa(rank+1)
		if issue, held := byRank[rank+1]; held {
			key, size = issue.Key, read.linksFloor(issue)
		}
		links[key] = size
		rows += size
	}
	last := read.Three[len(read.Three)-1]
	links[last.Key] = read.linksFloor(last)
	rows += links[last.Key]
	rest := read.IssuesWithLinks - len(links)
	for n := range rest {
		share := (read.Rows - rows) / rest
		if n < (read.Rows-rows)%rest {
			share++
		}
		if share < 1 || share >= links[last.Key] {
			t.Fatalf("the read's rows give an issue behind %s %d links", last.Key, share)
		}
		links["AAB-"+strconv.Itoa(n+1)] = share
	}
	counts := copyCounts{Three: map[string]censusIssueLine{}}
	for key, line := range read.Issues {
		counts.Three[key] = line
	}
	mix := read.Issues[read.Three[0].Key].BacklinkArms
	for n := range copyFillerDraw {
		arms := map[string]int{}
		total := 0
		for _, arm := range copyLinkArms {
			arms[arm] = mix[arm]
			total += mix[arm]
		}
		lineArms := maps.Clone(arms)
		lineArms["total"] = total
		counts.Filler = append(counts.Filler, drawnFillerIssue{
			Record: copyFillerRecord{Key: "AAA-" + strconv.Itoa(n+1), Links: total, Arms: arms},
			Line:   censusIssueLine{Key: "AAA-" + strconv.Itoa(n+1), BacklinkArms: lineArms},
		})
	}
	return links, counts
}

// ranked is links in the fill's order.
func ranked(links map[string]int) []copyIssueLinks {
	issues := make([]copyIssueLinks, 0, len(links))
	for key, n := range links {
		issues = append(issues, copyIssueLinks{Key: key, Links: n})
	}
	fillOrder(issues)
	return issues
}

// failing is the names of verdicts that fail.
func failing(verdicts []gateVerdict) []string {
	var names []string
	for _, v := range verdicts {
		if v.Fails {
			names = append(names, v.Name)
		}
	}
	return names
}

// withSize is line with the size named name lowered by one.
func withSize(t *testing.T, line censusIssueLine, name string) censusIssueLine {
	t.Helper()
	line.BacklinkArms = maps.Clone(line.BacklinkArms)
	switch name {
	case "documents":
		line.Documents.Count--
	case "document versions":
		line.Documents.Versions--
	case "files":
		line.Files.Count--
	case "file versions":
		line.Files.Versions--
	case "images":
		line.Images.Count--
	case "image versions":
		line.Images.Versions--
	case "versions":
		line.Versions--
	case "comments":
		line.Comments--
	case "asks":
		line.Asks.All--
	case "answered asks":
		line.Asks.Answered--
	case "resolved asks":
		line.Asks.Resolved--
	case "children":
		line.Children--
	case "subtree size":
		line.Subtree.Size--
	case "subtree depth":
		line.Subtree.Depth--
	case "blocked issues":
		line.Blocks--
	default:
		arm, ok := cutPrefix(name, "arm ")
		if !ok {
			t.Fatalf("no size is named %q", name)
		}
		line.BacklinkArms[arm]--
	}
	return line
}

func cutPrefix(s, prefix string) (string, bool) {
	if len(s) < len(prefix) || s[:len(prefix)] != prefix {
		return s, false
	}
	return s[len(prefix):], true
}

// TestTheCopyGateFailsEachShortCount holds the copy's gate to failing a copy short of its read by
// any one count, and that count alone, with the numbers of census-r7-jsonl@v2 as its read: a copy
// that holds exactly the read's floors passes (passingCopy), and each fixture changes one count of
// it, keeping every other: an issue with links fewer, a row fewer, one of the three a link fewer or
// ranked nearer the front, any size or arm of one of the three one fewer, a link fewer ahead of the
// last of the three, a drawn filler issue's links as bare refs rows (every link an unheld mention),
// and a filler issue whose total is not the seed's. A size whose floor is 0 can fall short of
// nothing and has no fixture.
func TestTheCopyGateFailsEachShortCount(t *testing.T) {
	read, err := readCopyRead(copyGateFixture)
	if err != nil {
		t.Fatal(err)
	}
	links, counts := passingCopy(t, read)
	counts.Ranked = ranked(links)
	passing := judgeCopy(read, counts)
	if names := failing(passing); len(names) > 0 {
		t.Fatalf("the copy that holds the read's floors fails %q, so no fixture below says anything", names)
	}
	type fixture struct {
		name   string
		change func(links map[string]int, counts *copyCounts)
	}
	first, last := read.Three[0], read.Three[len(read.Three)-1]
	tail := "AAB-" + strconv.Itoa(read.IssuesWithLinks-last.Rank)
	fixtures := []fixture{
		// An issue with links fewer: the last issue goes, its links to another behind the three.
		{"issues with links", func(links map[string]int, _ *copyCounts) {
			links["AAB-1"] += links[tail]
			delete(links, tail)
		}},
		{"rows of refs and block_refs into an issue", func(links map[string]int, _ *copyCounts) { links["AAB-1"]-- }},
		{"links ahead of " + last.Key + " in the fill's order", func(links map[string]int, _ *copyCounts) {
			links["AAA-1"]--
			links["AAB-1"]++
		}},
		{last.Key + " links", func(links map[string]int, _ *copyCounts) {
			links[last.Key]--
			links["AAB-1"]++
		}},
		// The issue just ahead of the last of the three moves behind it, and the first issue takes
		// its links, so the links ahead of the last stay and only the rank moves.
		{last.Key + " rank", func(links map[string]int, _ *copyCounts) {
			moved := "AAA-" + strconv.Itoa(last.Rank-1)
			links["AAA-1"] += links[moved]
			links[moved] = links[last.Key] - 1
		}},
	}
	for index, drawn := range counts.Filler {
		// The drawn issue's links as bare refs rows, every link an unheld mention of the same total;
		// then a total the seed did not write.
		fixtures = append(fixtures, fixture{drawn.Record.Key + " arms in the mix of " + first.Key, func(_ map[string]int, counts *copyCounts) {
			arms := counts.Filler[index].Line.BacklinkArms
			bare := maps.Clone(arms)
			for _, arm := range copyLinkArms {
				bare[arm] = 0
			}
			bare["unheld_mentions"] = arms["total"]
			counts.Filler[index].Line.BacklinkArms = bare
		}}, fixture{drawn.Record.Key + " arms total", func(_ map[string]int, counts *copyCounts) {
			arms := maps.Clone(counts.Filler[index].Line.BacklinkArms)
			arms["total"]++
			counts.Filler[index].Line.BacklinkArms = arms
		}})
	}
	for _, issue := range read.Three[:len(read.Three)-1] {
		// A link fewer, given to the issue ahead of it in the ahead list, keeps the rows, the rank and
		// the links ahead of the last of the three.
		fixtures = append(fixtures, fixture{issue.Key + " links", func(links map[string]int, _ *copyCounts) {
			links[issue.Key]--
			links["AAA-1"]++
		}}, fixture{issue.Key + " rank", func(links map[string]int, _ *copyCounts) {
			ahead := "AAA-" + strconv.Itoa(issue.Rank-1)
			links["AAA-1"] += links[ahead] - (links[issue.Key] - 1)
			links[ahead] = links[issue.Key] - 1
		}})
	}
	for _, issue := range read.Three {
		for _, size := range read.Issues[issue.Key].sizes() {
			if size.count == 0 {
				continue
			}
			fixtures = append(fixtures, fixture{issue.Key + " " + size.name, func(_ map[string]int, counts *copyCounts) {
				counts.Three[issue.Key] = withSize(t, counts.Three[issue.Key], size.name)
			}})
		}
	}
	var covered []string
	for _, f := range fixtures {
		t.Run(f.name, func(t *testing.T) {
			links, counts := passingCopy(t, read)
			f.change(links, &counts)
			counts.Ranked = ranked(links)
			if got := failing(judgeCopy(read, counts)); !slices.Equal(got, []string{f.name}) {
				t.Errorf("a copy short by %s alone fails %q, want that count alone", f.name, got)
			}
		})
		covered = append(covered, f.name)
	}
	for _, v := range passing {
		if v.Floor > 0 && !slices.Contains(covered, v.Name) {
			t.Errorf("the gate's count %q has no fixture that falls short of it", v.Name)
		}
	}
	t.Logf("%d counts, %d of them each failed by a fixture of its own", len(passing), len(fixtures))
}

// TestTheCopyGateRanksAsTheFill pins the gate's copy of the fill's order (refs'
// backlinkFillRankSQL, which is unexported): the most links first, then by key collate "C", byte
// by byte, where AA-1 sorts before AAA-10 and AAA-10 before AAA-9, as a natural or a linguistic
// order of keys would not. So a filler issue of project AAA with as many links as one of the
// three ranks ahead of it, and the three's ranks the gate reads are the fill's.
func TestTheCopyGateRanksAsTheFill(t *testing.T) {
	issues := []copyIssueLinks{
		{"PRJA-1", 5}, {"AAA-9", 5}, {"ZZZ-1", 6}, {"AAB-1", 5}, {"AAA-10", 5}, {"AA-1", 5}, {"PRJA-10", 4}, {"PRJA-2", 4},
	}
	fillOrder(issues)
	var keys []string
	for _, issue := range issues {
		keys = append(keys, issue.Key)
	}
	want := []string{"ZZZ-1", "AA-1", "AAA-10", "AAA-9", "AAB-1", "PRJA-1", "PRJA-10", "PRJA-2"}
	if !slices.Equal(keys, want) {
		t.Errorf("the gate ranks %q, and the fill's order is %q", keys, want)
	}
	read := copyRead{IssuesWithLinks: 1, Three: []copyRankedIssue{{Key: "PRJA-1", Links: 5, Rank: 5}},
		Ahead:  []int{6, 5, 5, 5},
		Issues: map[string]censusIssueLine{"PRJA-1": {Key: "PRJA-1"}}}
	verdicts := judgeCopy(read, copyCounts{Ranked: issues, Three: read.Issues})
	for _, v := range verdicts {
		if v.Name == "PRJA-1 rank" && (v.Copy != 6 || v.Fails) {
			t.Errorf("PRJA-1 ranks %d by the gate (fails %v), and %d by the fill's order behind five issues of as many links or more",
				v.Copy, v.Fails, 6)
		}
	}
	if got := fmt.Sprint(failing(verdicts)); got != "[]" {
		t.Errorf("the ranks' read fails %s", got)
	}
}
