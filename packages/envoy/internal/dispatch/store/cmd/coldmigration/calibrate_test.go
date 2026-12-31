package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/cmd/coldmigration/calibration"
)

var (
	calibratedCommit = flag.String("commit", "", "the commit that the record of the calibration names")
	calibratedJob    = flag.String("job", "", "the run that the record of the calibration names")
	calibratedClass  = flag.String("class", "", "the class of the machines that the record of the calibration names")
)

func TestACalibrationIsRecordedWhereTheStoresTestsRun(t *testing.T) {
	if *calibratedCommit == "" && *calibratedJob == "" && *calibratedClass == "" {
		t.Skip("only a calibration runs this test: it gives -commit, -job and -class")
	}
	record := filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), "calibration.json")
	var stdout, stderr bytes.Buffer
	code := run([]string{urlFlag, os.Getenv(databaseURLEnv), "--calibrate", record, "--commit", *calibratedCommit, "--job", *calibratedJob, "--runner", *calibratedClass}, &stdout, &stderr)
	for _, out := range []*bytes.Buffer{&stdout, &stderr} {
		for line := range strings.Lines(out.String()) {
			t.Log(strings.TrimSuffix(line, "\n"))
		}
	}
	if code != exitWithin {
		t.Fatalf("the calibration exited %d: the lines above say why no record is written", code)
	}
	text, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	switch written, err := calibration.Read(text); {
	case err != nil:
		t.Errorf("baseline cut refuses the record: %v", err)
	case written.Processor == "" || written.Load == "":
		t.Errorf("the record names the processor %q and the load %q; want both", written.Processor, written.Load)
	}
}
