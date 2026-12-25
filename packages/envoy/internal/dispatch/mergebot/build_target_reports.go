package mergebot

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// BuildReportMember is the pull request head in the tested staging.
type BuildReportMember struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
}

// BuildTestCase is one result from a JUnit testcase element.
type BuildTestCase struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

// BuildTargetReport is the evidence of one planned test target.
type BuildTargetReport struct {
	Target        string              `json:"target"`
	Result        string              `json:"result"`
	Cached        bool                `json:"cached"`
	External      bool                `json:"external"`
	Cases         []BuildTestCase     `json:"cases" nullable:"false"`
	Failure       string              `json:"failure,omitempty"`
	MissingOutput bool                `json:"missing_output,omitempty"`
	Members       []BuildReportMember `json:"members" nullable:"false"`
}

// BuildTargetSelection records the selected tests of a full staging run.
type BuildTargetSelection struct {
	Commit      string              `json:"commit"`
	Base        string              `json:"base"`
	Reached     []string            `json:"reached" nullable:"false"`
	Universe    []string            `json:"universe" nullable:"false"`
	NotSelected []string            `json:"not_selected" nullable:"false"`
	Members     []BuildReportMember `json:"members" nullable:"false"`
}

// BuildTargetReportBatch is the target evidence of one staging push.
type BuildTargetReportBatch struct {
	Run       string                `json:"run"`
	Commit    string                `json:"commit"`
	Reports   []BuildTargetReport   `json:"reports" nullable:"false"`
	Selection *BuildTargetSelection `json:"selection"`
}

// BuildTargetRun names the staging push whose Build Service jobs produced the reports.
func BuildTargetRun(s Staging, push int) string {
	return s.ID.String() + "/" + strconv.Itoa(push)
}

const buildTargetTags = "target-tags.json"

type buildTestPosition struct{ run, shard int }

var buildTestLogPosition = regexp.MustCompile(`^(?:shard_([1-9][0-9]*)_of_([1-9][0-9]*)(?:_|$))?(?:run_([1-9][0-9]*)_of_([1-9][0-9]*))?$`)

func buildTestLogRoot(label string) string {
	pkg, name, ok := strings.Cut(strings.TrimPrefix(label, "//"), ":")
	if !strings.HasPrefix(label, "//") || !ok || name == "" {
		return ""
	}
	rel := name
	if pkg != "" {
		rel = pkg + "/" + name
	}
	if !validBuildObjectPath(rel) {
		return ""
	}
	return "testlogs/" + rel
}

func validBuildObjectPath(name string) bool {
	return name == path.Clean(name) && name != "." && name != ".." && !strings.HasPrefix(name, "../") && !path.IsAbs(name) && !strings.ContainsAny(name, "\\\x00\r\n")
}

func buildXMLPath(name string) bool {
	return strings.HasPrefix(name, "testlogs/") && strings.Count(name, "/") >= 2 && path.Base(name) == "test.xml" && validBuildObjectPath(name)
}

func testLogPosition(dir string) (buildTestPosition, bool) {
	match := buildTestLogPosition.FindStringSubmatch(dir)
	if len(match) == 0 || strings.HasSuffix(dir, "_") {
		return buildTestPosition{}, false
	}
	p := buildTestPosition{run: 1, shard: 1}
	for i, n := range []*int{&p.shard, &p.run} {
		if match[1+i*2] == "" {
			continue
		}
		position, posErr := strconv.Atoi(match[1+i*2])
		total, totalErr := strconv.Atoi(match[2+i*2])
		if posErr != nil || totalErr != nil || position > total {
			return buildTestPosition{}, false
		}
		*n = position
	}
	return p, true
}

func partTargetReports(want []string, tests map[string]bool, bep map[string]bepTarget, objects map[string][]byte) ([]BuildTargetReport, string) {
	tagBody, modern := objects[buildTargetTags]
	outputs := make(map[string]map[buildTestPosition][]byte)
	roots := make(map[string]string)
	var planned []string
	for _, label := range want {
		if !tests[label] {
			continue
		}
		planned = append(planned, label)
		roots[buildTestLogRoot(label)] = label
	}
	for name, data := range objects {
		if !buildXMLPath(name) {
			continue
		}
		dir := path.Dir(name)
		label := roots[dir]
		position := buildTestPosition{run: 1, shard: 1}
		if p, ok := testLogPosition(path.Base(dir)); ok && roots[path.Dir(dir)] != "" {
			if label != "" {
				return nil, fmt.Sprintf("test XML %s matches two planned targets", name)
			}
			label, position = roots[path.Dir(dir)], p
		}
		if !modern || label == "" || !bep[label].positions[position] {
			return nil, fmt.Sprintf("test XML %s names no attempt of a planned test in this part", name)
		}
		if outputs[label] == nil {
			outputs[label] = make(map[buildTestPosition][]byte)
		}
		if _, seen := outputs[label][position]; seen {
			return nil, fmt.Sprintf("test XML %s repeats a run and shard of %s", name, label)
		}
		outputs[label][position] = data
	}
	if !modern {
		return nil, ""
	}
	var tags map[string][]string
	if err := json.Unmarshal(tagBody, &tags); err != nil || tags == nil || len(tags) != len(planned) {
		return nil, "target-tags.json must name exactly the planned tests in this part"
	}
	reports := make([]BuildTargetReport, 0, len(planned))
	for _, label := range planned {
		targetTags, ok := tags[label]
		if !ok || targetTags == nil {
			return nil, fmt.Sprintf("target-tags.json does not give the tags of %s", label)
		}
		target := bep[label]
		r := BuildTargetReport{Target: label, External: slices.Contains(targetTags, "external"), Cases: []BuildTestCase{}}
		switch {
		case len(target.positions) == 0 && target.failure != "":
			r.Failure = target.failure
		case target.status == "" || len(target.positions) == 0 || len(target.positions) != len(outputs[label]):
			r.MissingOutput = true
		default:
			r.Result = target.status
			r.Cached = target.cached && !target.ran
			for _, data := range outputs[label] {
				cases, err := buildJUnitCases(data)
				if err != nil {
					r.Result, r.MissingOutput, r.Cases = "", true, []BuildTestCase{}
					break
				}
				r.Cases = append(r.Cases, cases...)
			}
			slices.SortFunc(r.Cases, func(a, b BuildTestCase) int {
				if order := strings.Compare(a.Name, b.Name); order != 0 {
					return order
				}
				return strings.Compare(a.Status, b.Status)
			})
		}
		reports = append(reports, r)
	}
	return reports, ""
}

func buildJUnitCases(body []byte) ([]BuildTestCase, error) {
	decoder := xml.NewDecoder(bytes.NewReader(body))
	cases := []BuildTestCase{}
	var parents []string
	root := false
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) && root && len(parents) == 0 {
			return cases, nil
		}
		if err != nil {
			return nil, fmt.Errorf("unreadable JUnit test.xml: %w", err)
		}
		switch tok := token.(type) {
		case xml.StartElement:
			if len(parents) == 0 {
				if root || (tok.Name.Local != "testsuites" && tok.Name.Local != "testsuite") {
					return nil, errors.New("test.xml must contain one JUnit suite or suite list")
				}
				root = true
			}
			if tok.Name.Local != "testcase" || parents[len(parents)-1] != "testsuite" {
				parents = append(parents, tok.Name.Local)
				continue
			}
			var c struct {
				Name    string    `xml:"name,attr"`
				Class   string    `xml:"classname,attr"`
				Failure *struct{} `xml:"failure"`
				Error   *struct{} `xml:"error"`
				Skipped *struct{} `xml:"skipped"`
			}
			if err := decoder.DecodeElement(&c, &tok); err != nil || c.Name == "" {
				return nil, errors.New("test.xml contains an unreadable JUnit testcase")
			}
			name := c.Name
			if c.Class != "" {
				name = c.Class + "." + name
			}
			status := "PASSED"
			switch {
			case c.Failure != nil || c.Error != nil:
				status = "FAILED"
			case c.Skipped != nil:
				status = "SKIPPED"
			}
			cases = append(cases, BuildTestCase{Name: name, Status: status})
		case xml.EndElement:
			parents = parents[:len(parents)-1]
		case xml.CharData:
			if len(parents) == 0 && len(bytes.TrimSpace(tok)) > 0 {
				return nil, errors.New("test.xml contains text outside the JUnit suite")
			}
		}
	}
}

func buildTargetBatch(s Staging, push int, plan []buildTarget, reports []BuildTargetReport) *BuildTargetReportBatch {
	members := make([]BuildReportMember, 0, len(s.Members))
	for _, member := range s.Members {
		members = append(members, BuildReportMember{Number: member.Number, Head: member.Head})
	}
	reached := make([]string, 0, len(reports))
	for _, target := range plan {
		if target.Test {
			reached = append(reached, target.Label)
		}
	}
	slices.Sort(reached)
	slices.SortFunc(reports, func(a, b BuildTargetReport) int { return strings.Compare(a.Target, b.Target) })
	for i := range reports {
		reports[i].Members = members
	}
	return &BuildTargetReportBatch{
		Run: BuildTargetRun(s, push), Commit: s.SHA, Reports: reports,
		Selection: &BuildTargetSelection{Commit: s.SHA, Base: s.BaseSHA, Reached: reached, Universe: slices.Clone(reached), NotSelected: []string{}, Members: members},
	}
}
