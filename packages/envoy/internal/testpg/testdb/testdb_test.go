package testdb

import (
	"errors"
	"fmt"
	"net/url"
	"runtime"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// plantedPart is the first part of a password that holds an unescaped '#'. url.Parse ends the
// URL's authority at the '#', reads the user, a colon and this part as host:port, and refuses the
// port, quoting this part, in the error it wraps too.
const plantedPart = "plantedfirstpart"

const unparsableDSN = "postgres://u:" + plantedPart + "#rest@db.example:5432/postgres"

type fatalRecorder struct {
	testing.TB
	messages []string
}

func (r *fatalRecorder) Helper() {}

func (r *fatalRecorder) Fatal(args ...any) {
	r.messages = append(r.messages, fmt.Sprint(args...))
	runtime.Goexit()
}

func (r *fatalRecorder) Fatalf(format string, args ...any) {
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
	runtime.Goexit()
}

// A server URL that does not parse fails DatabaseOn with no part of the URL in the message: not
// the password's first part, which even the error url.Parse wraps quotes. The refusal it reads
// comes from WithConnectDeadline, the first thing DatabaseOn does. Control: that wrapped error
// does quote it, so a DatabaseOn that printed it would fail this test.
func TestAServerURLThatDoesNotParseIsNeverPrinted(t *testing.T) {
	t.Parallel()
	_, err := url.Parse(unparsableDSN)
	if err == nil || !strings.Contains(errors.Unwrap(err).Error(), plantedPart) {
		t.Fatalf("control: url.Parse of the planted DSN answers %v; want an error whose wrapped error quotes the password's first part, or this test proves nothing", err)
	}
	recorder := &fatalRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		DatabaseOn(recorder, unparsableDSN, "", "never_made")
	}()
	<-done
	if len(recorder.messages) != 1 || !strings.Contains(recorder.messages[0], "does not parse") {
		t.Fatalf("DatabaseOn of a URL that does not parse failed with %d messages, want one saying it does not parse", len(recorder.messages))
	}
	for _, part := range []string{plantedPart, "rest", "db.example"} {
		if strings.Contains(recorder.messages[0], part) {
			t.Errorf("DatabaseOn's failure prints %q of the URL it could not parse; want no part of it", part)
		}
	}
}

func TestWithApplicationName(t *testing.T) {
	t.Parallel()
	const databaseURL = "postgres://u@h:5432/db"
	for _, row := range []struct{ test, query, name, want string }{
		{"set", "", "worker", "?application_name=worker"},
		{"replace", "?application_name=old&options=-c%20work_mem%3D7MB&application%5Fname=older&sslmode=disable",
			"worker", "?options=-c%20work_mem%3D7MB&sslmode=disable&application_name=worker"},
		{"escape", "?sslmode=disable", "worker/room +&", "?sslmode=disable&application_name=worker%2Froom%20%2B%26"},
	} {
		t.Run(row.test, func(t *testing.T) {
			got := WithApplicationName(t, databaseURL+row.query, row.name)
			if want := databaseURL + row.want; got != want {
				t.Errorf("WithApplicationName = %q, want %q", got, want)
			}
			config, err := pgconn.ParseConfig(got)
			if err != nil {
				t.Fatalf("pgconn.ParseConfig: %v", err)
			}
			if name := config.RuntimeParams["application_name"]; name != row.name {
				t.Errorf("pgconn.ParseConfig application_name = %q, want %q", name, row.name)
			}
		})
	}
	t.Run("unparseable URL", func(t *testing.T) {
		recorder := &fatalRecorder{TB: t}
		done := make(chan struct{})
		go func() {
			defer close(done)
			WithApplicationName(recorder, unparsableDSN, "worker")
		}()
		<-done
		if len(recorder.messages) != 1 || !strings.Contains(recorder.messages[0], "does not parse") {
			t.Fatalf("WithApplicationName failed with %d messages, want one saying the URL does not parse", len(recorder.messages))
		}
		for _, part := range []string{plantedPart, "rest", "db.example"} {
			if strings.Contains(recorder.messages[0], part) {
				t.Errorf("WithApplicationName's failure prints %q of the URL it could not parse", part)
			}
		}
	})
}
