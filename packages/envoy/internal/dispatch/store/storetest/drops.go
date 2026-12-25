package storetest

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	dropWindow = 15 * time.Second
	dropPause  = 200 * time.Millisecond
)

type dropTiming struct {
	wait, statements time.Duration
	tries            int
}

func (d dropTiming) print(w io.Writer, database string, took time.Duration, failed bool) {
	ended := "dropped " + database + " in"
	if failed {
		ended = "drop of " + database + " failed after"
	}
	fmt.Fprintf(w, "storetest: %s %s; pool wait %s, statements %s, tries %d\n", ended, took.Round(time.Microsecond),
		d.wait.Round(time.Microsecond), d.statements.Round(time.Microsecond), d.tries)
}

func forceDrop(name string, timing *dropTiming) string {
	if err := retryDrop(name, "drop database "+name+" with (force)", timing); err != nil {
		return fmt.Sprintf("drop isolated database %s: %v", name, err)
	}
	return ""
}

func retryDrop(database, statement string, timing *dropTiming) error {
	deadline := time.Now().Add(dropWindow)
	for {
		err := teardownExec(database, statement, timing)
		if !store.ReadSQLState(err).Is(pgerrcode.ObjectInUse) || time.Now().Add(dropPause).After(deadline) {
			return err
		}
		time.Sleep(dropPause)
	}
}

func ownServer() (bool, error) {
	switch value := os.Getenv(OwnServerEnv); value {
	case "":
		return false, nil
	case "1":
		return true, nil
	default:
		return false, fmt.Errorf("%s is %q: set it to 1 on a server the test action owns, or leave it unset", OwnServerEnv, value)
	}
}

func dropApplicationName() string {
	return "storetest drops " + strconv.Itoa(os.Getpid())
}
