package api

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// Each spelling of a raw read of one of the server's messages is reported: quoted, escaped, bare,
// a pattern's optional quote, a message of a package the server links, and a Cloud Logging filter
// on textPayload.
func TestRawReadsOfTheServersMessages(t *testing.T) {
	var out strings.Builder
	_ = strings.Contains(out.String(), `msg="dispatch: request"`)               // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), "msg=\"dispatch: request\"")             // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), "msg=dispatch:")                         // want `reads the server's text form raw`
	_ = regexp.MustCompile(`msg=\\?"dispatch: listening`)                       // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), `level=INFO msg="envoy nats connected"`) // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), "msg=\"ci reconcile pass\"")             // want `reads the server's text form raw`
	_ = `textPayload:"msg=\"webhook redelivered\""`                             // want `reads the server's text form raw`
	_ = fmt.Sprintf(`level=WARN msg="dispatch: step %d"`, 1)                    // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), " route=/api/v1/issues ")                // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), "path=/ws/doc/")                         // want `reads the server's text form raw`
	_ = `[t, l=%^level=ERROR$%, m=%^msg=.dispatch:$%, w2=second]`               // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), "dispatch: request status=500")          // want `reads the server's text form raw`
}

// The access line's method= and status= alone, which the daemon's own lines hold too, a flag, a
// metric's labels, a listener path and a JSON member read no access line.
func TestReadsOfOtherKeys(t *testing.T) {
	var out strings.Builder
	_ = strings.Contains(out.String(), "method=GET status=500 path=/v1/legion/agents")
	_ = []string{"api", "--method=GET", "repos/acme/widgets/pulls"}
	_ = `_count{method="GET",route="/api/v1/issues",code="2xx"} 1`
	_ = `jsonPayload.route="/api/v1/issues"`
}

// A level alone, a message that no line of messages.txt names (the daemon's own), and a member
// named msg of a JSON payload are no read of the server's text form.
func TestReadsOfOtherLines(t *testing.T) {
	var out strings.Builder
	_ = strings.Count(out.String(), "level=WARN")
	_ = strings.Contains(out.String(), `level=ERROR msg="outbox row failed"`)
	_ = `jsonPayload.msg="checks settlement published"`
}

// A captured line the test feeds a reader, by its stamp or a verb in its place, is a line, and a
// read on a line that names the Cloud form reads both forms.
func TestLinesAndReadsOfBothForms(t *testing.T) {
	var out strings.Builder
	captured := `time=2026-12-20T19:41:43.223Z level=INFO msg="dispatch: request" status=200`
	stepped := fmt.Sprintf(`time=%s level=INFO msg="dispatch: step %d"`, "2026-12-20T19:41:43.223Z", 1)
	_ = strings.Contains(out.String(), `msg="dispatch: listening"`) || strings.Contains(out.String(), `"message":"dispatch: listening"`)
	_ = `textPayload:"msg=\"dispatch: listening\"" OR jsonPayload.message="dispatch: listening"`
	_, _ = captured, stepped
}

// A table's rows are read line by line: a text row on a line of its own is reported though the row
// below names the Cloud form.
func TestATableOfBothForms(t *testing.T) {
	for _, form := range []string{
		`msg="dispatch: listening"`, // want `reads the server's text form raw`
		`"message":"dispatch: listening"`,
	} {
		_ = form
	}
}
