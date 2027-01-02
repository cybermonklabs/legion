//go:build testhooks

package docs

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/metrics"
)

func TestTheGoCopyCountsWhatTheEditorsCodeReadsOfAnUpload(t *testing.T) {
	t.Parallel()
	const text = "# Title\n\nOne.\n\n1. a\n2. b\n3. c\n\nTwo.\n"
	counted := map[bool]string{}
	for _, edits := range []bool{false, true} {
		rig := newUploadRig(t)
		if edits {
			rig.countReads()
		}
		artifactID, series := rig.stored(t, text, true), metrics.New()
		rig.service.uploadMetered.register(series)
		for _, upload := range []string{
			strings.Replace(text, "Two", "Three", 1),
			strings.Replace(text, "Two", "Four", 1),
			strings.Replace(text, "2. b\n", "2. new\n3. b\n", 1),
			"---\n\n" + text,
			text,
			strings.Replace(text, "2. b\n", "2. new\n\n3. b\n", 1),
		} {
			rig.replace(t, t.Context(), artifactID, upload)
		}
		counted[edits] = string(series.Text(uploadReadBytes))
		for reason, count := range map[string]string{"the parts that differ": "3", "a list with more or fewer items": "1", "a text that opens with a horizontal rule": "2"} {
			if want := uploadReadBytes + `_count{reason="` + reason + `"} ` + count; !strings.Contains(counted[edits], want) {
				t.Errorf("with the editor's code %t, the series has no %s:\n%s", edits, want, counted[edits])
			}
		}
	}
	if counted[false] != counted[true] {
		t.Errorf("the Go copy counts\n%s\nand the editor's code reads\n%s", counted[false], counted[true])
	}
}
