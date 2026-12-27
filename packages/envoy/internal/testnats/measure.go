package testnats

import (
	"fmt"
	"os"
	"runtime"
	"time"
)

func measureStop(server string, stop func()) {
	began := time.Now()
	fmt.Fprintf(os.Stderr, "\nSTOPBEGAN server=%s unix_ms=%d\n", server, began.UnixMilli())
	slow := time.AfterFunc(4*time.Second, func() {
		dump := make([]byte, 16<<20)
		n := runtime.Stack(dump, true)
		fmt.Fprintf(os.Stderr, "\nSTOPSLOW server=%s after_ms=%d\n%s\nSTOPSLOWEND\n", server, time.Since(began).Milliseconds(), dump[:n])
	})
	stop()
	slow.Stop()
	fmt.Fprintf(os.Stderr, "\nSTOPDONE server=%s ms=%d\n", server, time.Since(began).Milliseconds())
}
