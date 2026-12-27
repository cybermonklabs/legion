package api

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// listening is a message of the server's, which a read composes with msg=.
const listening = "dispatch: listening"

// Each spelling of a raw read of one of the server's messages is reported: quoted, escaped, bare,
// a pattern's optional quote or its boundary, a message of a package the server links, a Cloud
// Logging filter on textPayload, and a value composed of constants, quoted from one or formatted
// from them, by an indexed verb too.
func TestRawReadsOfTheServersMessages(t *testing.T) {
	var out strings.Builder
	_ = strings.Contains(out.String(), `msg="dispatch: request"`)                               // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), "msg=\"dispatch: request\"")                             // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), "msg=dispatch:")                                         // want `reads the server's text form raw`
	_ = regexp.MustCompile(`msg=\\?"dispatch: listening`)                                       // want `reads the server's text form raw`
	_ = regexp.MustCompile(`\bmsg="dispatch: listening"`)                                       // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), `level=INFO msg="envoy nats connected"`)                 // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), "msg=\"ci reconcile pass\"")                             // want `reads the server's text form raw`
	_ = `textPayload:"msg=\"webhook redelivered\""`                                             // want `reads the server's text form raw`
	_ = fmt.Sprintf(`level=WARN msg="dispatch: step %d"`, 1)                                    // want `reads the server's text form raw`
	_ = `[t, l=%^level=ERROR$%, m=%^msg=.dispatch:$%, w2=second]`                               // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), `msg="`+listening+`"`)                                   // want `reads the server's text form raw \("msg=\\"dispatch: listening\\""\)`
	_ = strings.Contains(out.String(), fmt.Sprintf("msg=%q", listening))                        // want `reads the server's text form raw \("msg=\\"dispatch: listening\\""\)`
	_ = strings.Contains(out.String(), "msg="+strconv.Quote(listening))                         // want `reads the server's text form raw \("msg=\\"dispatch: listening\\""\)`
	_ = strings.Contains(out.String(), fmt.Sprintf("msg=%[1]q", listening))                     // want `reads the server's text form raw \("msg=\\"dispatch: listening\\""\)`
	_ = strings.Contains(out.String(), fmt.Sprintf("%[2]s msg=%[1]q", listening, "level=INFO")) // want `reads the server's text form raw \("level=INFO msg=\\"dispatch: listening\\""\)`
	_ = strings.Contains(out.String(), fmt.Sprintf("msg=%s", strconv.Quote(listening)))         // want `reads the server's text form raw \("msg=\\"dispatch: listening\\""\)`
	_ = strings.Contains(out.String(), listening)
	_ = strings.Contains(out.String(), strconv.Quote(listening))
}

// A constant fmt.Sprintf inside a + or strconv.Quote, with a * width or precision too, is folded
// into the value it stands in, and a format's constant argument beside one no constant holds is
// written into its verb; each argument a format does not write in, after a * width no constant
// gives, is read on its own; fmt.Sprintf of a value no constant holds is no read.
func TestReadsOfNestedFormats(t *testing.T) {
	var out strings.Builder
	width := len(out.String())
	_ = strings.Contains(out.String(), "msg="+fmt.Sprintf("%q", listening))                                  // want `reads the server's text form raw \("msg=\\"dispatch: listening\\""\)`
	_ = strings.Contains(out.String(), "msg="+strconv.Quote(fmt.Sprintf("%s: %s", "dispatch", "listening"))) // want `reads the server's text form raw \("msg=\\"dispatch: listening\\""\)`
	_ = strings.Contains(out.String(), "msg="+fmt.Sprintf("%[1]*[2]q", 0, listening))                        // want `reads the server's text form raw \("msg=\\"dispatch: listening\\""\)`
	_ = strings.Contains(out.String(), "msg="+fmt.Sprintf("%.*s", 21, strconv.Quote(listening)))             // want `reads the server's text form raw \("msg=\\"dispatch: listening\\""\)`
	_ = fmt.Sprintf("prefix=%s %s", out.String(), `msg="dispatch: listening"`)                               // want `reads the server's text form raw`
	_ = fmt.Sprintf("%*s %s", width, "level=INFO", fmt.Sprintf("msg=%q", "dispatch: listening"))             // want `reads the server's text form raw \("msg=\\"dispatch: listening\\""\)`
	_ = strings.Contains(out.String(), "msg="+fmt.Sprintf("%q", out.String()))
}

// The access line read by route= or path= under each of the server's own roots, by / alone, with
// an escaped slash, or by the router's own route values, is reported, and so is status= beside the
// access line's message.
func TestReadsOfTheAccessLine(t *testing.T) {
	var out strings.Builder
	_ = strings.Contains(out.String(), " route=/api/v1/issues ")           // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), "path=/ws/doc/")                    // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), "route=/auth/start")                // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), "path=/healthz")                    // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), "path=/readyz status=503")          // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), "route=/livez ")                    // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), "path=/metrics")                    // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), "route=/debug/pprof/")              // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), "path=/ status=200")                // want `reads the server's text form raw`
	_ = strings.HasSuffix(out.String(), " path=/")                         // want `reads the server's text form raw`
	_ = `textPayload:"route=/"`                                            // want `reads the server's text form raw`
	_ = regexp.MustCompile(`route=\/api\/v1\/issues`)                      // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), "route=unmatched")                  // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), "route=refused status=403")         // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), fmt.Sprintf("route=%s", "refused")) // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), "dispatch: request status=500")     // want `reads the server's text form raw`
}

// A statement that names the access line's message in one constant and reads status= in another
// on the same line reads the access line; status= in a statement of its own, beside the message
// only in a block the statement holds, or in a table's row of its own below the message's row,
// does not.
func TestReadsOfTheAccessLineAcrossAStatement(t *testing.T) {
	var out strings.Builder
	_ = strings.Contains(out.String(), "dispatch: request") && strings.Contains(out.String(), "status=500") // want `reads the server's text form raw \("status=500"\)`
	_ = strings.Contains(out.String(), "dispatch: request")
	_ = strings.Contains(out.String(), "status=500")
	if strings.Contains(out.String(), "status=500") {
		_ = strings.Contains(out.String(), "dispatch: request")
	}
	rows := []string{
		"dispatch: request",
		"method=GET status=500 path=/v1/legion/agents",
	}
	_ = rows
}

// A pattern's alternation before a key, in a value that holds no shell's quotes, is no shell's
// pipe.
func TestReadsAfterAPatternsAlternation(t *testing.T) {
	_ = regexp.MustCompile("dispatch: request.*( elapsed_ms=[0-9]{4,}| status=5[0-9]{2})") // want `reads the server's text form raw`
}

// The access line's method= and status= alone, which the daemon's own lines hold too, a daemon's
// path under /v1/, a flag, a metric's labels, a JSON member, a shell's declaration and its
// status=$?, a route that names no path, a query's status, a format of a status and a path that
// only starts like a probe's read no access line.
func TestReadsOfOtherKeys(t *testing.T) {
	var out strings.Builder
	_ = strings.Contains(out.String(), "method=GET status=500 path=/v1/legion/agents")
	_ = []string{"api", "--method=GET", "repos/acme/widgets/pulls"}
	_ = `_count{method="GET",route="/api/v1/issues",code="2xx"} 1`
	_ = `_count{method="GET",route="unmatched",code="4xx"} 1`
	_ = `jsonPayload.route="/api/v1/issues"`
	_ = "set -e\nreadonly route=/api/v1/issues\n"
	_ = "run || echo status=$?"
	_ = `route="group"`
	_ = "https://dispatch.example/api/v1/issues?status=open"
	t.Errorf("status=%d", 500)
	_ = strings.Contains(out.String(), "path=/metricsd")
	_ = strings.Contains(out.String(), "route=unmatchedness")
}

// A level alone, a message that no line of messages.txt names (the daemon's own), and a member
// named msg of a JSON payload are no read of the server's text form.
func TestReadsOfOtherLines(t *testing.T) {
	var out strings.Builder
	_ = strings.Count(out.String(), "level=WARN")
	_ = strings.Contains(out.String(), `level=ERROR msg="outbox row failed"`)
	_ = `jsonPayload.msg="checks settlement published"`
}

// A captured line the test feeds a reader, by its whole stamp, or by a verb fmt.Sprintf writes a
// stamp into, is a line. A bare literal whose stamp is a verb, filled by whatever the code passes,
// is a read, and so is a read of the text form beside a read of the Cloud form.
func TestLinesAndReadsOfBothForms(t *testing.T) {
	var out strings.Builder
	captured := `time=2026-12-20T19:41:43.223Z level=INFO msg="dispatch: request" status=200`
	stepped := fmt.Sprintf(`time=%s level=INFO msg="dispatch: step %d"`, "2026-12-20T19:41:43.223Z", 1)
	stamped := fmt.Sprintf(`time=%s level=INFO msg="dispatch: listening"`, out.String())
	unfilled := `time=%s level=INFO msg="dispatch: listening"`                                                                           // want `reads the server's text form raw`
	_ = strings.Contains(out.String(), `msg="dispatch: listening"`) || strings.Contains(out.String(), `"message":"dispatch: listening"`) // want `reads the server's text form raw`
	_ = `textPayload:"msg=\"dispatch: listening\"" OR jsonPayload.message="dispatch: listening"`                                         // want `reads the server's text form raw`
	_, _, _, _ = captured, stepped, stamped, unfilled
}
