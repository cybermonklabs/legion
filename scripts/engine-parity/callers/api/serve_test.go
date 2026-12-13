//go:build engineparity

package api

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// parityReleaseChunkCaches is pmdoc's release with the footnote parses this package keeps of the
// texts it read; it answers the bytes all of them held before the drop.
func parityReleaseChunkCaches() int64 {
	held := footnoteParses.Held()
	footnoteParses = bytelru.New[footnoteParseKey, []byte](footnoteParsesBytes)
	return held + pmdoc.EngineParityReleaseChunkCaches()
}

func parityServeUsage(extra string) string {
	var usage syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
	return fmt.Sprintf(`{"cpu":%d,"rss":%d%s}`, (usage.Utime.Nano()+usage.Stime.Nano())/1000, int64(usage.Maxrss)*1024, extra)
}

// parityServe answers each request line of standard input with dump (serve.ts), and after each
// drops what the chunk left in the caches.
func parityServe(t *testing.T, dump func(in, out string) error) {
	fmt.Printf("engine-parity-ready %s\n", parityServeUsage(""))
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var request struct{ In, Out string }
		if json.Unmarshal(scanner.Bytes(), &request) != nil {
			t.Fatal("request is no JSON object")
		}
		if err := dump(request.In, request.Out); err != nil {
			t.Fatal(err)
		}
		held := parityReleaseChunkCaches()
		fmt.Printf("engine-parity-done %s\n", parityServeUsage(fmt.Sprintf(`,"held":%d`, held)))
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
}
