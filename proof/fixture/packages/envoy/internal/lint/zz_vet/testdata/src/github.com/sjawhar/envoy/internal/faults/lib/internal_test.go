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

type TypeI struct{ N int }

func LogfI(format string, args ...any) string { return fmt.Sprintf(format, args...) }

func appendsI() []dep.Pair { var s []dep.Pair; s = append(s); return s }

func assignI() { dep.Var = dep.Var }

func atomicI() { dep.Counter = atomic.AddInt32(&dep.Counter, 1) }

func boolsI() bool { return dep.Var == 1 || dep.Var == 1 }

func compositeI() dep.Pair { return dep.Pair{1, 2} }

func copylockI(l dep.Locked) int { return l.N }

func defersI(start time.Time) { defer fmt.Println(time.Since(start)) }

func errorsasI(err error) bool { return errors.As(err, dep.Var) }

func hostportI() (net.Conn, error) { return net.Dial("tcp", fmt.Sprintf("%s:%d", "::1", dep.Var)) }

func httpresponseI() {
	res, err := http.Get("")
	defer res.Body.Close()
	if err != nil {
		return
	}
}

func ifaceassertI(r dep.Reader) bool { _, ok := r.(dep.Writer); return ok }

func lostcancelI() context.Context { ctx, _ := context.WithCancel(context.Background()); return ctx }

func lostcancelFactI(stop bool) context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	if stop {
		dep.Stop()
	} else {
		cancel()
		return ctx
	}
	panic("not reached")
}

func nilfuncI() bool { return dep.Func == nil }

func printfI() string { return dep.Logf("%d", "planted") }

func shiftI(n dep.Int) dep.Int { return n << 40 }

func sigchanyzerI() {
	c := make(chan os.Signal)
	signal.Notify(c, os.Interrupt)
}

func slogI() { slog.Info("planted", "key") }

func (TypeI) ReadByte() byte { return 0 }

func stringintconvI(n dep.Count) string { return string(n) }

type structtagI struct {
	A int `json:planted`
}

func testinggoroutineI(t *testing.T) {
	go func() { t.Fatal(dep.Var) }()
}

func testmainrunI(m *testing.M) int { return m.Run() }

func timeformatI(t time.Time) string { return t.Format("2006-02-01") }

func unmarshalI() error { var p dep.Pair; return json.Unmarshal(nil, p) }

func unreachableI() int {
	return dep.Var
	dep.Func()
	return 0
}

func unsafeptrI() unsafe.Pointer { return unsafe.Pointer(uintptr(dep.Var)) }

func unusedresultI() { fmt.Sprintf("planted %d", dep.Var) }

func waitgroupI() {
	var wg sync.WaitGroup
	go func() {
		wg.Add(1)
		defer wg.Done()
		dep.Func()
	}()
	wg.Wait()
}

func Testmalformed(t *testing.T) { t.Log(dep.Var) }

func (*TypeL) OnlyInTest() int { return 1 }
