package scripts_test

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/testwait"
)

func TestMain(m *testing.M) {
	flag.Parse()
	terminated := make(chan os.Signal, 1)
	signal.Notify(terminated, syscall.SIGTERM)
	go func() {
		<-terminated
		os.Exit(1)
	}()

	stage := os.Getenv("FORCED_ORDER_FIXTURE_STAGE")
	listing := flag.Lookup("test.list").Value.String() != ""
	hanging := flag.Lookup("test.run").Value.String() == "^TestForcedOrderAHangs$"
	if stage == "list" && listing || stage == "setup" && hanging {
		fmt.Fprintf(os.Stderr, "fixture: blocked TestMain %s\n", stage)
		<-make(chan struct{})
	}
	status := testwait.Run(m)
	if stage == "teardown" && hanging {
		fmt.Fprintln(os.Stderr, "fixture: blocked TestMain teardown")
		<-make(chan struct{})
	}
	os.Exit(status)
}

func TestForcedOrderAHangs(t *testing.T) {
	switch os.Getenv("FORCED_ORDER_FIXTURE_STAGE") {
	case "test":
		t.Log("fixture: hanging case started")
		<-make(chan struct{})
	case "failed":
		t.Fatal("fixture: selected case failed")
	case "skipped":
		t.Skip("fixture: selected case skipped")
	}
}

func TestForcedOrderBPasses(t *testing.T) {
	t.Log("fixture: passing sibling")
}
