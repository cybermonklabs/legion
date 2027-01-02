package citargets

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

const archiveLabel = "//pkg:widget_test"

var widgetCase = Selector{Label: archiveLabel, Case: "TestWidget"}

func bigReport(padding int) string {
	return `<testsuites><testsuite name="pkg"><testcase classname="pkg" name="TestWidget"><system-out>` +
		strings.Repeat("x", padding) + `</system-out></testcase></testsuite></testsuites>`
}

type archiveResult struct {
	label string
	path  int
}

func archiveOf(t *testing.T, reports []string, paths []int) *zip.Reader {
	t.Helper()
	results := make([]archiveResult, len(paths))
	for i, path := range paths {
		results[i] = archiveResult{label: archiveLabel, path: path}
	}
	return readerOf(t, archiveBytes(t, reports, results))
}

func readerOf(t *testing.T, raw []byte) *zip.Reader {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return archive
}

func archiveBytes(t *testing.T, reports []string, results []archiveResult) []byte {
	t.Helper()
	lines := []string{
		`{"id":{"started":{}},"started":{"command":"test","uuid":"u1"}}`,
		`{"id":{"buildMetadata":{}},"buildMetadata":{"metadata":{"LEGION_PACKAGE_RECEIPT":"500:1:none"}}}`,
	}
	index := map[string]string{}
	var labels []string
	for shard, result := range results {
		uri := fmt.Sprintf("bytestream://cas/blobs/%d", result.path)
		index[uri] = fmt.Sprintf("test-reports/%d/test.xml", result.path)
		lines = append(lines, fmt.Sprintf(`{"id":{"testResult":{"label":%q,"run":1,"shard":%d,"attempt":1}},"testResult":{"status":"PASSED","testActionOutput":[{"name":"test.xml","uri":%q}]}}`,
			result.label, shard+1, uri))
		if !slices.Contains(labels, result.label) {
			labels = append(labels, result.label)
		}
	}
	for _, label := range labels {
		lines = append(lines, fmt.Sprintf(`{"id":{"testSummary":{"label":%q}},"testSummary":{"overallStatus":"PASSED"}}`, label))
	}
	lines = append(lines, `{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"SUCCESS","code":0}},"lastMessage":true}`)
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	write := func(name string, body []byte) {
		entry, err := writer.Create(name)
		if err == nil {
			_, err = entry.Write(body)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	write(bepFile, []byte(strings.Join(lines, "\n")+"\n"))
	encoded, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	write(xmlIndexFile, encoded)
	for path, report := range reports {
		write(fmt.Sprintf("test-reports/%d/test.xml", path), []byte(report))
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func withReportBudget(t *testing.T, budget uint64) {
	held := reportBudget
	reportBudget = budget
	t.Cleanup(func() { reportBudget = held })
}

func TestReadArchiveReadsAReportThatManyResultsShareOnce(t *testing.T) {
	report := bigReport(1 << 20)
	withReportBudget(t, uint64(len(report))+1024)
	archive := archiveOf(t, []string{report}, []int{0, 0, 0, 0, 0, 0, 0, 0})
	answers, err := ReadArchive(t.Context(), archive, []Selector{widgetCase}, "500:1:none")
	if err != nil {
		t.Fatal(err)
	}
	if got := answers[widgetCase]; got.State != Passed {
		t.Fatalf("eight test results that name one report within the budget answer %+v, want a pass", got)
	}
}

func TestReadArchiveStopsAtATargetsReportBudget(t *testing.T) {
	report := bigReport(1 << 20)
	withReportBudget(t, uint64(len(report))*3/2)
	archive := archiveOf(t, []string{report, report}, []int{0, 1})
	answers, err := ReadArchive(t.Context(), archive, []Selector{widgetCase}, "500:1:none")
	if err != nil {
		t.Fatal(err)
	}
	if got := answers[widgetCase]; got.State != NoResult || !strings.Contains(got.Detail, "more than") {
		t.Fatalf("two reports of one target past the budget answer %+v, want no result", got)
	}
}

func TestReadArchiveGivesEachTargetItsOwnReportBudget(t *testing.T) {
	report := bigReport(1 << 20)
	withReportBudget(t, uint64(len(report))*3/2)
	labels := []string{"//pkg:a_test", "//pkg:b_test", "//pkg:c_test"}
	var results []archiveResult
	var asked []Selector
	for i, label := range labels {
		results = append(results, archiveResult{label: label, path: i})
		asked = append(asked, Selector{Label: label, Case: "TestWidget"})
	}
	raw := archiveBytes(t, []string{report, report, report}, results)
	together, err := ReadArchive(t.Context(), readerOf(t, raw), asked, "500:1:none")
	if err != nil {
		t.Fatal(err)
	}
	for _, selector := range asked {
		alone, err := ReadArchive(t.Context(), readerOf(t, raw), []Selector{selector}, "500:1:none")
		if err != nil {
			t.Fatal(err)
		}
		if together[selector].State != Passed || alone[selector] != together[selector] {
			t.Fatalf("%s read with the other targets answers %+v and alone %+v, want the same pass", selector, together[selector], alone[selector])
		}
	}
}

func TestReadArchiveStopsWhenItsContextEnds(t *testing.T) {
	archive := archiveOf(t, []string{bigReport(16)}, []int{0})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if answers, err := ReadArchive(ctx, archive, []Selector{widgetCase}, "500:1:none"); !errors.Is(err, context.Canceled) {
		t.Fatalf("a read whose context ended answered %+v, %v; want context.Canceled", answers, err)
	}
}
