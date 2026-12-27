package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"runtime"
	"syscall"

	"github.com/nats-io/nats.go"
)

func recoveredNil() { defer func() { recover() }(); panic(nil) }
func exercise(name string) ([]string, error) {
	var conn *nats.Conn
	publish := conn.PublishMsg
	var effects []string
	invoke := func() { effects = append(effects, publish(&nats.Msg{Subject: "fixture.nil"}).Error()) }
	switch name {
	case "nonnil", "default-nil":
		func() {
			defer func() {
				value := recover()
				switch value.(type) {
				case nil:
					effects = append(effects, "recover:nil")
				case *runtime.PanicNilError:
					effects = append(effects, "recover:PanicNilError")
				default:
					effects = append(effects, "recover:"+fmt.Sprint(value))
				}
			}()
			if name == "nonnil" {
				panic("sentinel")
			}
			panic(nil)
		}()
	case "legacy-startup-no-nil":
	case "setenv-no-nil":
		if err := os.Setenv("GODEBUG", "panicnil=1"); err != nil {
			return nil, err
		}
	case "syscall-no-nil":
		if err := syscall.Setenv("GODEBUG", "panicnil=1"); err != nil {
			return nil, err
		}
	case "legacy-nil":
		if err := os.Setenv("GODEBUG", "panicnil=1"); err != nil {
			return nil, err
		}
		recoveredNil()
	case "restored-after-nil":
		if err := os.Setenv("GODEBUG", "panicnil=1"); err != nil {
			return nil, err
		}
		recoveredNil()
		if err := os.Setenv("GODEBUG", "panicnil=0"); err != nil {
			return nil, err
		}
	case "unsetenv":
		if err := os.Setenv("GODEBUG", "panicnil=1"); err != nil {
			return nil, err
		}
		recoveredNil()
		if err := os.Unsetenv("GODEBUG"); err != nil {
			return nil, err
		}
	case "clearenv":
		if err := os.Setenv("GODEBUG", "panicnil=1"); err != nil {
			return nil, err
		}
		recoveredNil()
		os.Clearenv()
	default:
		return nil, fmt.Errorf("unknown panicplain case %q", name)
	}
	invoke()
	return effects, nil
}
func run() error {
	flag.String("nats", "", "unused hub URL")
	flag.String("records", "", "request evidence destination")
	flag.Parse()
	if flag.NArg() != 1 {
		return fmt.Errorf("usage: panicplain CASE")
	}
	effects, err := exercise(flag.Arg(0))
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(effects)
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
