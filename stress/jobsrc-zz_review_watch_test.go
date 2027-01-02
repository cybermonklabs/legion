package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"runtime/pprof"
	"sync"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
)

var reviewSink uint64

func reviewLabel(seed int) {
	pprof.SetGoroutineLabels(pprof.WithLabels(context.Background(), pprof.Labels("seed", fmt.Sprint(seed))))
}

// reviewCanary uses nothing of the listener: plain work, a plain echo and a plain server of its own.
func reviewCanary(out io.Writer) {
	pprof.SetGoroutineLabels(context.Background())
	dir, _ := os.MkdirTemp("", "canary")
	server, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: dir, NoSigs: true})
	if err != nil {
		fmt.Fprintln(out, "CANARY server", err)
		return
	}
	go server.Start()
	server.ReadyForConnections(20 * time.Second)
	conn, err := natsgo.Connect(server.ClientURL())
	if err != nil {
		fmt.Fprintln(out, "CANARY connect", err)
		return
	}
	conn.Subscribe("echo", func(m *natsgo.Msg) { m.Respond(m.Data) })
	js, _ := conn.JetStream(natsgo.MaxWait(60 * time.Second))
	js.AddStream(&natsgo.StreamConfig{Name: "C", Subjects: []string{"c.>"}, MaxMsgs: 100})
	listener, _ := net.Listen("tcp", "127.0.0.1:0")
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			go io.Copy(c, c)
		}
	}()
	work := func() {
		for i := uint64(0); i < 20_000_000; i++ {
			reviewSink += i ^ reviewSink<<1
		}
	}
	probe := func(name string, usual time.Duration, do func() error) {
		go func() {
			var slow time.Time
			var worst time.Duration
			for {
				start := time.Now()
				err := do()
				took := time.Since(start)
				if took > usual || err != nil {
					if slow.IsZero() {
						slow, worst = start, 0
					}
					worst = max(worst, took)
					if err != nil {
						fmt.Fprintf(out, "CANARY %s %s error %v\n", start.UTC().Format("15:04:05.0"), name, err)
					}
				} else if !slow.IsZero() {
					fmt.Fprintf(out, "CANARY %s to %s %s slow, worst %.1fs\n", slow.UTC().Format("15:04:05.0"), start.UTC().Format("15:04:05.0"), name, worst.Seconds())
					slow = time.Time{}
				}
				time.Sleep(200 * time.Millisecond)
			}
		}()
	}
	probe("plain work", 400*time.Millisecond, func() error { work(); return nil })
	probe("new connection and echo", 700*time.Millisecond, func() error {
		c, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			return err
		}
		defer c.Close()
		c.Write([]byte("0123456789"))
		_, err = io.ReadFull(c, make([]byte, 10))
		return err
	})
	probe("plain request", 700*time.Millisecond, func() error { _, err := conn.Request("echo", []byte("x"), 60*time.Second); return err })
	probe("plain stored message", 700*time.Millisecond, func() error { _, err := js.Publish("c.x", []byte("x")); return err })
}

var reviewQuiet struct {
	once  sync.Once
	mu    sync.Mutex
	since map[string]time.Time
}

func reviewWatch(name string) func() {
	reviewQuiet.once.Do(func() {
		reviewQuiet.since = map[string]time.Time{}
		go func() {
			out, _ := os.OpenFile("/work/tmp/gwatch.log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
			reviewCanary(out)
			last, dumps, dumped := time.Now(), 0, time.Time{}
			var before runtime.MemStats
			runtime.ReadMemStats(&before)
			for {
				time.Sleep(200 * time.Millisecond)
				now := time.Now()
				if gap := now.Sub(last); gap > 1500*time.Millisecond {
					fmt.Fprintf(out, "GGAP %s the whole process slept %.1fs\n", now.UTC().Format("15:04:05.0"), gap.Seconds())
				}
				last = now
				long := 0
				reviewQuiet.mu.Lock()
				all := len(reviewQuiet.since)
				names := ""
				for name, at := range reviewQuiet.since {
					if now.Sub(at) > 8*time.Second {
						long++
						names += " " + name[len(name)-5:]
					}
				}
				reviewQuiet.mu.Unlock()
				if long >= 8 && dumps < 12 && now.Sub(dumped) > 4*time.Second {
					dumps++
					dumped = now
					var m runtime.MemStats
					runtime.ReadMemStats(&m)
					var b bytes.Buffer
					pprof.Lookup("goroutine").WriteTo(&b, 1)
					file := fmt.Sprintf("/work/tmp/gdump-%s.txt", now.UTC().Format("150405"))
					os.WriteFile(file, b.Bytes(), 0o644)
					fmt.Fprintf(out, "GDUMP %s quiet %d, over 8s %d, goroutines %d, heap %dMiB, gcs %d pause %.1fs took %.1fs file %s SEEDS%s\n", now.UTC().Format("15:04:05.0"), all, long, runtime.NumGoroutine(), m.HeapAlloc>>20, m.NumGC-before.NumGC, float64(m.PauseTotalNs-before.PauseTotalNs)/1e9, time.Since(now).Seconds(), file, names)
				}
			}
		}()
	})
	reviewQuiet.mu.Lock()
	reviewQuiet.since[name] = time.Now()
	reviewQuiet.mu.Unlock()
	return func() { reviewQuiet.mu.Lock(); delete(reviewQuiet.since, name); reviewQuiet.mu.Unlock() }
}
