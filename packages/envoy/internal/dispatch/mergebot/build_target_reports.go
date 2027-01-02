package mergebot

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	wire "github.com/sjawhar/envoy/dispatchwire/mergebot"
	"github.com/sjawhar/envoy/internal/junit"
)

// BuildReportMember is the pull request head in the tested staging.
type BuildReportMember = wire.BuildReportMember

// BuildTestCase is a test case as identified in a Bazel target report.
type BuildTestCase = wire.BuildTestCase

// AppendJUnitCases keeps Bazel's qualified test names and appends nothing for an unreadable report.
func AppendJUnitCases(dst []BuildTestCase, body []byte) ([]BuildTestCase, error) {
	read, err := junit.Parse(body)
	if err != nil {
		return dst, err
	}
	for _, c := range read {
		name := c.Name
		if c.Class != "" {
			name = c.Class + "." + name
		}
		dst = append(dst, BuildTestCase{Name: name, Status: c.Status})
	}
	return dst, nil
}

// BuildTargetReport is the evidence of one planned test target.
type BuildTargetReport = wire.BuildTargetReport

// BuildTargetSelection records the selected tests of a full staging run.
type BuildTargetSelection = wire.BuildTargetSelection

// BuildTargetReportBatch is the target evidence of one staging push.
type BuildTargetReportBatch = wire.BuildTargetReportBatch

// BuildTargetRun names the staging push whose Build Service jobs produced the reports.
func BuildTargetRun(s Staging, push int) string {
	return s.ID.String() + "/" + strconv.Itoa(push)
}

// ParseBuildTargetRun reads the staging and the push back from a name that BuildTargetRun made, and refuses
// every other text.
func ParseBuildTargetRun(run string) (staging uuid.UUID, push int, err error) {
	id, number, _ := strings.Cut(run, "/")
	staging, idErr := uuid.Parse(id)
	push, pushErr := strconv.Atoi(number)
	if idErr != nil || pushErr != nil || run != BuildTargetRun(Staging{ID: staging}, push) {
		return uuid.Nil, 0, fmt.Errorf("%q names no staging push of the Build Service", run)
	}
	return staging, push, nil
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
	tagBody, found := objects[buildTargetTags]
	if !found {
		return nil, "the part did not store its test tags and output inventory"
	}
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
		if label == "" || !bep[label].positions[position] {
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
		case target.status == "" || len(target.positions) == 0 || len(target.positions) < target.summaryPositions ||
			len(target.positions) != len(outputs[label]):
			r.MissingOutput = true
		default:
			r.Result = target.status
			r.Cached = target.cached && !target.ran
			for _, data := range outputs[label] {
				cases, err := AppendJUnitCases(r.Cases, data)
				if err != nil {
					r.Result, r.MissingOutput, r.Cases = "", true, []BuildTestCase{}
					break
				}
				r.Cases = cases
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
