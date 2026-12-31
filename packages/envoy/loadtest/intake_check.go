package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"
)

const intakeCheckNamed = 20

type intakeCheckRecord struct {
	Accepted     int           `json:"accepted"`
	Listed       int           `json:"listed"`
	Missing      int           `json:"missing"`
	MissingFirst []string      `json:"missing_first"`
	NotProvable  int           `json:"not_provable,omitempty"`
	Repeated     intakeRepeats `json:"repeated"`
}

type intakeRepeats struct {
	Twice       int      `json:"twice"`
	Others      int      `json:"others"`
	OthersFirst []string `json:"others_first"`
}

func eachLine(r io.Reader, what string, take func(string) error) error {
	n := 0
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		n++
		if err := take(scanner.Text()); err != nil {
			return fmt.Errorf("line %d of %s: %w", n, what, err)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read %s after line %d: %w", what, n, err)
	}
	if n == 0 {
		return fmt.Errorf("%s is empty, so it shows nothing", what)
	}
	return nil
}

func checkIntake(accepted, ids io.Reader) (intakeCheckRecord, error) {
	return compareIntake(accepted, ids, func(acceptedDelivery) bool { return true })
}

func compareIntake(accepted, ids io.Reader, provable func(acceptedDelivery) bool) (intakeCheckRecord, error) {
	record := intakeCheckRecord{MissingFirst: []string{}, Repeated: intakeRepeats{OthersFirst: []string{}}}
	var owed []string
	twice, unprovable := map[string]bool{}, map[string]bool{}
	if err := eachLine(accepted, "-accepted", func(line string) error {
		var d acceptedDelivery
		if err := json.Unmarshal([]byte(line), &d); err != nil {
			return err
		}
		if d.ID == "" {
			return errors.New("it names no delivery")
		}
		if _, seen := twice[d.ID]; !seen {
			owed = append(owed, d.ID)
		}
		twice[d.ID] = d.Twice
		if !provable(d) {
			unprovable[d.ID] = true
		}
		return nil
	}); err != nil {
		return record, err
	}
	listed := map[string]int{}
	var repeated []string
	if err := eachLine(ids, "-ids", func(id string) error {
		if id == "" || strings.ContainsFunc(id, unicode.IsSpace) {
			return fmt.Errorf("%q is not one id", id)
		}
		listed[id]++
		if listed[id] == 2 {
			repeated = append(repeated, id)
		}
		return nil
	}); err != nil {
		return record, err
	}
	record.Accepted, record.Listed = len(owed), len(listed)
	for _, id := range owed {
		if listed[id] > 0 {
			continue
		}
		if unprovable[id] {
			record.NotProvable++
			continue
		}
		record.Missing++
		if len(record.MissingFirst) < intakeCheckNamed {
			record.MissingFirst = append(record.MissingFirst, id)
		}
	}
	for _, id := range repeated {
		if twice[id] {
			record.Repeated.Twice++
			continue
		}
		record.Repeated.Others++
		if len(record.Repeated.OthersFirst) < intakeCheckNamed {
			record.Repeated.OthersFirst = append(record.Repeated.OthersFirst, id)
		}
	}
	return record, nil
}

func runIntakeCheck(args []string, stdin io.Reader, stdout io.Writer) error {
	fs := newCommandFlagSet("intake-check", "-accepted <file> -ids <file|-> -out <file>",
		"Compares the deliveries that loadgen webhooks -accepted wrote, each of which got a 2xx on at least one of its posts,\n"+
			"with a list of the ids that the intake handled. It writes and prints {\"accepted\",\"listed\",\"missing\",\"missing_first\",\n"+
			"\"repeated\":{\"twice\",\"others\",\"others_first\"}}: the distinct ids of each side, those with a 2xx that the list lacks, and\n"+
			"those that the list holds more than once, apart for the deliveries that the sender posted twice.\n"+
			"It ends with an error if an id is missing, if either side is empty and at a line that it cannot read.")
	acceptedPath := fs.String("accepted", "", "loadgen webhooks' -accepted file (required)")
	idsPath := fs.String("ids", "", "the handled deliveries, one id a line, from any source; - reads standard input (required)")
	out := fs.String("out", "", "where the record is written (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *acceptedPath == "" || *idsPath == "" || *out == "":
		return errors.New("-accepted, -ids and -out are required")
	}
	accepted, err := os.Open(*acceptedPath)
	if err != nil {
		return err
	}
	defer func() { _ = accepted.Close() }()
	ids := stdin
	if *idsPath != "-" {
		f, err := os.Open(*idsPath)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		ids = f
	}
	record, err := checkIntake(accepted, ids)
	if err != nil {
		return err
	}
	if err := writeIndentedJSON(*out, record); err != nil {
		return err
	}
	if err := json.NewEncoder(stdout).Encode(record); err != nil {
		return err
	}
	if record.Missing > 0 {
		return fmt.Errorf("%d of %d deliveries with a 2xx are not in the list, the first %s", record.Missing, record.Accepted, record.MissingFirst[0])
	}
	return nil
}
