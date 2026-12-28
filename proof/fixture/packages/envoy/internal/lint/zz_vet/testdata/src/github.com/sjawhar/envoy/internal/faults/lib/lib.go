package lib

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/sjawhar/envoy/internal/faults/dep"
)

type TypeL struct{ N int }

func LogfL(format string, args ...any) string { return fmt.Sprintf(format, args...) }

func appendsL() []dep.Pair { var s []dep.Pair; s = append(s); return s }

func assignL() { dep.Var = dep.Var }

func atomicL() { dep.Counter = atomic.AddInt32(&dep.Counter, 1) }

func boolsL() bool { return dep.Var == 1 || dep.Var == 1 }

func compositeL() dep.Pair { return dep.Pair{1, 2} }

func copylockL(l dep.Locked) int { return l.N }

func defersL(start time.Time) { defer fmt.Println(time.Since(start)) }

func errorsasL(err error) bool { return errors.As(err, dep.Var) }

func hostportL() (net.Conn, error) { return net.Dial("tcp", fmt.Sprintf("%s:%d", "::1", dep.Var)) }

func httpresponseL() {
	res, err := http.Get("")
	defer res.Body.Close()
	if err != nil {
		return
	}
}

func ifaceassertL(r dep.Reader) bool { _, ok := r.(dep.Writer); return ok }

func lostcancelL() context.Context { ctx, _ := context.WithCancel(context.Background()); return ctx }

func lostcancelFactL(stop bool) context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	if stop {
		dep.Stop()
	} else {
		cancel()
		return ctx
	}
	panic("not reached")
}

func nilfuncL() bool { return dep.Func == nil }

func printfL() string { return dep.Logf("%d", "planted") }

func shiftL(n dep.Int) dep.Int { return n << 40 }

func sigchanyzerL() {
	c := make(chan os.Signal)
	signal.Notify(c, os.Interrupt)
}

func slogL() { slog.Info("planted", "key") }

func (TypeL) ReadByte() byte { return 0 }

func stringintconvL(n dep.Count) string { return string(n) }

type structtagL struct {
	A int `json:planted`
}

func testinggoroutineL(t *testing.T) {
	go func() { t.Fatal(dep.Var) }()
}

func testmainrunL(m *testing.M) int { return m.Run() }

func timeformatL(t time.Time) string { return t.Format("2006-02-01") }

func unmarshalL() error { var p dep.Pair; return json.Unmarshal(nil, p) }

func unreachableL() int {
	return dep.Var
	dep.Func()
	return 0
}

func unsafeptrL() unsafe.Pointer { return unsafe.Pointer(uintptr(dep.Var)) }

func unusedresultL() { fmt.Sprintf("planted %d", dep.Var) }

func waitgroupL() {
	var wg sync.WaitGroup
	go func() {
		wg.Add(1)
		defer wg.Done()
		dep.Func()
	}()
	wg.Wait()
}
