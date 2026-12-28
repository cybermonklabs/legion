package lib_test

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
	"github.com/sjawhar/envoy/internal/faults/lib"
	"github.com/sjawhar/envoy/internal/faults/mid"
)

type TypeE struct{ N int }

func LogfE(format string, args ...any) string { return fmt.Sprintf(format, args...) }

func appendsE() []dep.Pair { var s []dep.Pair; s = append(s); return s }

func assignE() { dep.Var = dep.Var }

func atomicE() { dep.Counter = atomic.AddInt32(&dep.Counter, 1) }

func boolsE() bool { return dep.Var == 1 || dep.Var == 1 }

func compositeE() dep.Pair { return dep.Pair{1, 2} }

func copylockE(l dep.Locked) int { return l.N }

func defersE(start time.Time) { defer fmt.Println(time.Since(start)) }

func errorsasE(err error) bool { return errors.As(err, dep.Var) }

func hostportE() (net.Conn, error) { return net.Dial("tcp", fmt.Sprintf("%s:%d", "::1", dep.Var)) }

func httpresponseE() {
	res, err := http.Get("")
	defer res.Body.Close()
	if err != nil {
		return
	}
}

func ifaceassertE(r dep.Reader) bool { _, ok := r.(dep.Writer); return ok }

func lostcancelE() context.Context { ctx, _ := context.WithCancel(context.Background()); return ctx }

func lostcancelFactE(stop bool) context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	if stop {
		dep.Stop()
	} else {
		cancel()
		return ctx
	}
	panic("not reached")
}

func nilfuncE() bool { return dep.Func == nil }

func printfE() string { return dep.Logf("%d", "planted") }

func shiftE(n dep.Int) dep.Int { return n << 40 }

func sigchanyzerE() {
	c := make(chan os.Signal)
	signal.Notify(c, os.Interrupt)
}

func slogE() { slog.Info("planted", "key") }

func (TypeE) ReadByte() byte { return 0 }

func stringintconvE(n dep.Count) string { return string(n) }

type structtagE struct {
	A int `json:planted`
}

func testinggoroutineE(t *testing.T) {
	go func() { t.Fatal(dep.Var) }()
}

func testmainrunE(m *testing.M) int { return m.Run() }

func timeformatE(t time.Time) string { return t.Format("2006-02-01") }

func unmarshalE() error { var p dep.Pair; return json.Unmarshal(nil, p) }

func unreachableE() int {
	return dep.Var
	dep.Func()
	return 0
}

func unsafeptrE() unsafe.Pointer { return unsafe.Pointer(uintptr(dep.Var)) }

func unusedresultE() { fmt.Sprintf("planted %d", dep.Var) }

func waitgroupE() {
	var wg sync.WaitGroup
	go func() {
		wg.Add(1)
		defer wg.Done()
		dep.Func()
	}()
	wg.Wait()
}

func Testmalformed(t *testing.T) { t.Log(dep.Var) }

func ExampleNoSuchName() {}

var (
	_ = lib.LogfL("%d", "planted through the package")
	_ = lib.LogfI("%d", "planted through its internal test file")
	_ = mid.Logf("%d", "planted through a dependency built on it")
	_ = mid.New().OnlyInTest()
)
