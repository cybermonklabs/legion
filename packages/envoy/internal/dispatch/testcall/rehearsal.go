package testcall

import (
	"cmp"
	"fmt"
	"net/http"
	"os"
	"time"
)

// Note writes a request that got the 410 of an ended route to the log of the server and to a file.
func Note(r *http.Request) {
	line := fmt.Sprintf("REHEARSAL-410 %s %s %s agent=%q referer=%q test=%t\n", time.Now().UTC().Format("15:04:05.000"), r.Method, r.URL.RequestURI(), r.UserAgent(), r.Referer(), Sent(r))
	_, _ = os.Stderr.WriteString(line)
	file, err := os.OpenFile(cmp.Or(os.Getenv("TEST_TMPDIR"), "/work/tmp")+"/rehearsal-410.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o666)
	if err == nil {
		_, _ = file.WriteString(line)
		_ = file.Close()
	}
}
