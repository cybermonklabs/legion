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

type recoveringStore struct {
	nats.KeyValue
	effects *[]string
}

func (store recoveringStore) Status() (nats.KeyValueStatus, error) {
	value := recover()
	switch value.(type) {
	case nil:
		*store.effects = append(*store.effects, "recover:nil")
	case *runtime.PanicNilError:
		*store.effects = append(*store.effects, "recover:PanicNilError")
	default:
		*store.effects = append(*store.effects, "recover:"+fmt.Sprint(value))
	}
	return nil, nil
}
func recoveredNil() { defer func() { recover() }(); panic(nil) }
func invokePanic(callback func() (nats.KeyValueStatus, error), value any) {
	defer callback()
	panic(value)
}
func exercise(name string) ([]string, error) {
	var effects []string
	var store nats.KeyValue = recoveringStore{effects: &effects}
	read := store.Status
	switch name {
	case "nonnil":
		invokePanic(read, "sentinel")
	case "default-nil":
		invokePanic(read, nil)
	case "legacy-startup-no-nil":
		read()
	case "setenv-no-nil":
		if err := os.Setenv("GODEBUG", "panicnil=1"); err != nil {
			return nil, err
		}
		read()
	case "setenv-nonnil":
		if err := os.Setenv("GODEBUG", "panicnil=1"); err != nil {
			return nil, err
		}
		invokePanic(read, "sentinel")
	case "syscall-no-nil":
		if err := syscall.Setenv("GODEBUG", "panicnil=1"); err != nil {
			return nil, err
		}
		read()
	case "legacy-nil":
		if err := os.Setenv("GODEBUG", "panicnil=1"); err != nil {
			return nil, err
		}
		invokePanic(read, nil)
	case "restored-after-nil":
		if err := os.Setenv("GODEBUG", "panicnil=1"); err != nil {
			return nil, err
		}
		recoveredNil()
		if err := os.Setenv("GODEBUG", "panicnil=0"); err != nil {
			return nil, err
		}
		read()
	case "unsetenv":
		if err := os.Setenv("GODEBUG", "panicnil=1"); err != nil {
			return nil, err
		}
		recoveredNil()
		if err := os.Unsetenv("GODEBUG"); err != nil {
			return nil, err
		}
		read()
	case "clearenv":
		if err := os.Setenv("GODEBUG", "panicnil=1"); err != nil {
			return nil, err
		}
		recoveredNil()
		os.Clearenv()
		read()
	case "unsetenv-before-nil":
		if err := os.Unsetenv("GODEBUG"); err != nil {
			return nil, err
		}
		invokePanic(read, nil)
	case "clearenv-before-nil":
		os.Clearenv()
		invokePanic(read, nil)
	default:
		return nil, fmt.Errorf("unknown panicrelay case %q", name)
	}
	return effects, nil
}
func run() error {
	flag.String("nats", "", "unused hub URL")
	flag.String("records", "", "request evidence destination")
	flag.Parse()
	if flag.NArg() != 1 {
		return fmt.Errorf("usage: panicrelay CASE")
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
