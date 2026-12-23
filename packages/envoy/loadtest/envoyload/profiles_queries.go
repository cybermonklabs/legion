package envoyload

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/bus"
)

const fromQueriesUsage = "envoy-profiles from-queries -day <YYYY-MM-DD> -query-commit <40-hex> -stored <file> -recipients <file> -fanout-bytes <file> " +
	"-day-flags <file> [-absent <file> -absent-query <repo path>] -out <file>"

// The query files of INFRA-8286's reading of a production day whose answers from-queries reads, by
// their paths in the repository at the commit -query-commit names. The absent sessions' file has
// no fixed path: -absent-query names it.
const (
	queriesBranch       = "legion/INFRA-8286"
	queryStoredMessages = "packages/envoy/docs/queries/stored_messages.sql"
	queryRecipients     = "packages/envoy/docs/queries/recipients.sql"
	queryFanoutBytes    = "packages/envoy/docs/queries/fanout_bytes.sql"
)

// queryDay is the window of every answer: one UTC day of 86,400 seconds.
const queryDay = 24 * time.Hour

var queryCommitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// queryAnswer is one answer file as `duckdb -jsonlines` writes it: its path, its capture (the path
// and the file's SHA-256) and each line's JSON object.
type queryAnswer struct {
	path, capture string
	rows          []queryRow
}

// queryRow is one line of an answer: its line number and its object's fields as written.
type queryRow struct {
	line   int
	fields map[string]json.RawMessage
}

// readQueryAnswer reads path, refusing a line that is no JSON object.
func readQueryAnswer(path string) (queryAnswer, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return queryAnswer{}, err
	}
	sum := sha256.Sum256(data)
	answer := queryAnswer{path: path, capture: path + " sha256:" + hex.EncodeToString(sum[:])}
	var problems []error
	n := 0
	for line := range strings.Lines(string(data)) {
		n++
		text := strings.TrimSpace(line)
		if text == "" {
			continue
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(text), &fields); err != nil || fields == nil {
			problems = append(problems, fmt.Errorf("%s line %d: %q is not a JSON object", path, n, text))
			continue
		}
		answer.rows = append(answer.rows, queryRow{line: n, fields: fields})
	}
	if len(answer.rows) == 0 && len(problems) == 0 {
		problems = append(problems, fmt.Errorf("%s holds no row", path))
	}
	return answer, errors.Join(problems...)
}

// where is the row's place in answer, for a refusal: the file and the line.
func (a queryAnswer) where(row queryRow) string { return fmt.Sprintf("%s line %d", a.path, row.line) }

// raw is field's value as the row writes it, "no value" where it writes none.
func (r queryRow) raw(field string) string {
	if value, ok := r.fields[field]; ok {
		return string(value)
	}
	return "no value"
}

// family is the row's family, refusing one bus.SubjectFamily does not give.
func (a queryAnswer) family(row queryRow) (string, error) {
	var family string
	if json.Unmarshal(row.fields["family"], &family) != nil || !slices.Contains(bus.SubjectFamilies(), family) {
		return "", fmt.Errorf("%s: family %s is no family bus.SubjectFamily gives", a.where(row), row.raw("family"))
	}
	return family, nil
}

// count is the row's field, of what (a family's or a minute's), refusing a value that is not a
// whole number at least 0.
func (a queryAnswer) count(row queryRow, what, field string) (uint64, error) {
	v, err := strconv.ParseFloat(string(row.fields[field]), 64)
	if err != nil || v < 0 || v != math.Trunc(v) || v >= 1<<53 {
		return 0, fmt.Errorf("%s: %s: %s %s is not a whole number at least 0", a.where(row), what, field, row.raw(field))
	}
	return uint64(v), nil
}

// counts is each of fields of row, of family's, refusing each that is not a whole number at least 0.
func (a queryAnswer) counts(row queryRow, what string, fields ...string) (map[string]uint64, error) {
	values := map[string]uint64{}
	var problems []error
	for _, field := range fields {
		v, err := a.count(row, what, field)
		problems = append(problems, err)
		values[field] = v
	}
	return values, errors.Join(problems...)
}

// familyRows reads answer's rows of one family each, by family, with fields, refusing an unknown
// family, a family repeated and a count that is not a whole number at least 0.
func familyRows(answer queryAnswer, fields ...string) (map[string]map[string]uint64, error) {
	byFamily := map[string]map[string]uint64{}
	var problems []error
	for _, row := range answer.rows {
		family, err := answer.family(row)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		values, err := answer.counts(row, fmt.Sprintf("family %q", family), fields...)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		if _, repeated := byFamily[family]; repeated {
			problems = append(problems, fmt.Errorf("%s: family %q is repeated", answer.where(row), family))
			continue
		}
		byFamily[family] = values
	}
	return byFamily, errors.Join(problems...)
}

// readHistograms reads recipients.sql's histogram part, each family's messages by their count of
// session recipients, refusing an unknown family, a count that is not a whole number at least 0, a
// bucket repeated and a part it does not know. Its recipients and left_out parts count every
// message and every recipient kind, so no axis reads them.
func readHistograms(answer queryAnswer) (map[string]map[uint64]uint64, error) {
	histograms := map[string]map[uint64]uint64{}
	var problems []error
	for _, row := range answer.rows {
		var part string
		_ = json.Unmarshal(row.fields["part"], &part)
		if part == "recipients" || part == "left_out" {
			continue
		}
		if part != "histogram" {
			problems = append(problems, fmt.Errorf("%s: part %s is none of histogram, recipients and left_out", answer.where(row), row.raw("part")))
			continue
		}
		family, err := answer.family(row)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		values, err := answer.counts(row, fmt.Sprintf("family %q", family), "messages", "recipients")
		if err != nil {
			problems = append(problems, err)
			continue
		}
		buckets := histograms[family]
		if buckets == nil {
			buckets = map[uint64]uint64{}
			histograms[family] = buckets
		}
		if _, repeated := buckets[values["recipients"]]; repeated {
			problems = append(problems, fmt.Errorf("%s: family %q: the histogram bucket of %d recipients is repeated", answer.where(row), family, values["recipients"]))
			continue
		}
		buckets[values["recipients"]] = values["messages"]
	}
	return histograms, errors.Join(problems...)
}

// requireNonNativeDay refuses day unless the measurement's day flags name it with native false: a
// day whose readings saw the native path's bucket is no reading of the listener's traffic alone.
func requireNonNativeDay(answer queryAnswer, day string) error {
	named := false
	for _, row := range answer.rows {
		var flagged string
		if json.Unmarshal(row.fields["day"], &flagged) != nil || flagged != day {
			continue
		}
		named = true
		var native bool
		if err := json.Unmarshal(row.fields["native"], &native); err != nil {
			return fmt.Errorf("%s: day %s: native %s is no true or false", answer.where(row), day, row.raw("native"))
		}
		if native {
			return fmt.Errorf("%s: day %s is flagged native: a reading of the native path's bucket is no measured day", answer.where(row), day)
		}
	}
	if !named {
		return fmt.Errorf("%s names no row of day %s", answer.path, day)
	}
	return nil
}

// readAbsent reads the absent sessions of each minute of the day that starts at day, answering
// the most of any minute, and refuses a minute that is not one of the day's, a minute repeated, a
// count that is not a whole number at least 0, and a day it does not hold every minute of.
func readAbsent(answer queryAnswer, day time.Time) (uint64, error) {
	seen := map[time.Time]bool{}
	var most uint64
	var problems []error
	for _, row := range answer.rows {
		var text string
		_ = json.Unmarshal(row.fields["minute"], &text)
		minute, err := time.Parse(time.RFC3339, text)
		switch {
		case err != nil || minute.Truncate(time.Minute) != minute:
			problems = append(problems, fmt.Errorf("%s: minute %s is no RFC 3339 minute", answer.where(row), row.raw("minute")))
			continue
		case minute.Before(day) || !minute.Before(day.Add(queryDay)):
			problems = append(problems, fmt.Errorf("%s: minute %s is outside the day %s", answer.where(row), text, day.Format(time.DateOnly)))
			continue
		case seen[minute.UTC()]:
			problems = append(problems, fmt.Errorf("%s: minute %s is repeated", answer.where(row), text))
			continue
		}
		seen[minute.UTC()] = true
		absent, err := answer.count(row, "minute "+text, "absent")
		if err != nil {
			problems = append(problems, err)
			continue
		}
		most = max(most, absent)
	}
	minutes := int(queryDay / time.Minute)
	if len(seen) != minutes {
		var lacked []string
		for m := day; m.Before(day.Add(queryDay)); m = m.Add(time.Minute) {
			if !seen[m] {
				lacked = append(lacked, m.Format(time.RFC3339))
			}
		}
		problems = append(problems, fmt.Errorf("%s holds %d of the day's %d minutes, and lacks %s", answer.path, len(seen), minutes, strings.Join(lacked, ", ")))
	}
	return most, errors.Join(problems...)
}

// queryAxes is the document from-queries writes: the axes it built, in the profiles file's form.
type queryAxes struct {
	StoredPerSByFamily           *MapAxis              `yaml:"stored_per_s_by_family"`
	RecipientsPerMessageByFamily *FamilyRecipientsAxis `yaml:"recipients_per_message_by_family,omitempty"`
	AbsentSessions               *ScalarAxis           `yaml:"absent_sessions,omitempty"`
	CopiedBodyBytesPerSByFamily  *MapAxis              `yaml:"copied_body_bytes_per_s_by_family"`
}

// runFromQueries is envoy-profiles from-queries: it reads one day's answers of INFRA-8286's query
// files and writes the axes they measure, each with its source and capture, to -out, and prints one
// line for each axis it has no answer for. It refuses, writing nothing, answers that are not one
// day's reading of one stream.
func runFromQueries(args []string, output io.Writer) error {
	flags := flag.NewFlagSet("envoy-profiles from-queries", flag.ContinueOnError)
	flags.SetOutput(output)
	dayFlag := flags.String("day", "", "the measured UTC day, YYYY-MM-DD (required)")
	commit := flags.String("query-commit", "", "the legion/INFRA-8286 commit the query files ran at, 40 hex digits (required)")
	storedPath := flags.String("stored", "", "stored_messages.sql's answer, duckdb -jsonlines (required)")
	recipientsPath := flags.String("recipients", "", "recipients.sql's answer, duckdb -jsonlines (required)")
	fanoutPath := flags.String("fanout-bytes", "", "fanout_bytes.sql's answer, duckdb -jsonlines (required)")
	absentPath := flags.String("absent", "", "the answer of the absent sessions of each minute, duckdb -jsonlines")
	absentQuery := flags.String("absent-query", "", "the repository path of the query file -absent answers (required with -absent)")
	dayFlagsPath := flags.String("day-flags", "", "the measurement's day flags, JSON lines of day and native (required)")
	out := flags.String("out", "", "the YAML document of the axes to write (required)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	var problems []error
	if flags.NArg() != 0 {
		problems = append(problems, fmt.Errorf("envoy-profiles from-queries: positional arguments %q are not accepted", flags.Args()))
	}
	day, err := time.Parse(time.DateOnly, *dayFlag)
	if err != nil {
		problems = append(problems, fmt.Errorf("envoy-profiles from-queries: -day %q is no YYYY-MM-DD day", *dayFlag))
	}
	if !queryCommitPattern.MatchString(*commit) {
		problems = append(problems, fmt.Errorf("envoy-profiles from-queries: -query-commit %q is no 40-hex commit id", *commit))
	}
	for _, f := range []struct{ name, value string }{{"stored", *storedPath}, {"recipients", *recipientsPath}, {"fanout-bytes", *fanoutPath}, {"day-flags", *dayFlagsPath}, {"out", *out}} {
		if f.value == "" {
			problems = append(problems, fmt.Errorf("envoy-profiles from-queries: -%s is required", f.name))
		}
	}
	if (*absentPath == "") != (*absentQuery == "") {
		problems = append(problems, errors.New("envoy-profiles from-queries: -absent and -absent-query go together: -absent-query names the query file whose answer -absent is"))
	}
	if err := errors.Join(problems...); err != nil {
		return fmt.Errorf("%w\nusage: %s", err, fromQueriesUsage)
	}

	stored, storedErr := readQueryAnswer(*storedPath)
	recipients, recipientsErr := readQueryAnswer(*recipientsPath)
	fanout, fanoutErr := readQueryAnswer(*fanoutPath)
	dayFlags, dayFlagsErr := readQueryAnswer(*dayFlagsPath)
	if err := errors.Join(storedErr, recipientsErr, fanoutErr, dayFlagsErr); err != nil {
		return err
	}
	storedRows, storedErr := familyRows(stored, "messages", "data_bytes")
	fanoutRows, fanoutErr := familyRows(fanout, "messages", "data_bytes", "session_recipients", "bytes_times_recipients")
	histograms, recipientsErr := readHistograms(recipients)
	problems = append(problems, requireNonNativeDay(dayFlags, *dayFlag), storedErr, fanoutErr, recipientsErr)
	var absent *ScalarAxis
	if *absentPath != "" {
		answer, err := readQueryAnswer(*absentPath)
		if err == nil {
			var most uint64
			most, err = readAbsent(answer, day)
			absent = &ScalarAxis{Value: float64(most), Source: querySource(*absentQuery, *commit, *dayFlag, "the most absent sessions of any minute of the day"), Capture: answer.capture}
		}
		problems = append(problems, err)
	}
	if err := errors.Join(problems...); err != nil {
		return err
	}

	// stored_messages.sql and fanout_bytes.sql count every message one day's read of the stream
	// stored, so they name the same families and count each alike; the histogram leaves dead letters
	// out, so it counts at most as many. A difference is another window or another read.
	storedMessages := map[string]uint64{}
	for family, row := range storedRows {
		storedMessages[family] = row["messages"]
	}
	for _, family := range slices.Sorted(maps.Keys(storedRows)) {
		if row, ok := fanoutRows[family]; !ok {
			problems = append(problems, fmt.Errorf("%s holds no row of family %q, which %s counts %d messages of", fanout.path, family, stored.path, storedMessages[family]))
		} else if row["messages"] != storedMessages[family] {
			problems = append(problems, fmt.Errorf("family %q: %s counts %d stored messages, and %s counts %d", family, fanout.path, row["messages"], stored.path, storedMessages[family]))
		}
	}
	for _, family := range slices.Sorted(maps.Keys(fanoutRows)) {
		if _, ok := storedRows[family]; !ok {
			problems = append(problems, fmt.Errorf("%s holds no row of family %q, which %s counts %d messages of", stored.path, family, fanout.path, fanoutRows[family]["messages"]))
		}
	}
	histogramMessages := map[string]uint64{}
	for _, family := range slices.Sorted(maps.Keys(histograms)) {
		for _, messages := range histograms[family] {
			histogramMessages[family] += messages
		}
		if want, ok := storedMessages[family]; !ok {
			problems = append(problems, fmt.Errorf("%s holds no row of family %q, which %s (its histogram part) counts %d messages of", stored.path, family, recipients.path, histogramMessages[family]))
		} else if histogramMessages[family] > want {
			problems = append(problems, fmt.Errorf("family %q: %s (its histogram part) counts %d messages, more than the %d %s counts stored", family, recipients.path, histogramMessages[family], want, stored.path))
		}
		if slices.Contains(nativeSessionFamilies, family) {
			for _, count := range slices.Sorted(maps.Keys(histograms[family])) {
				if count > 1 {
					problems = append(problems, fmt.Errorf("%s (its histogram part): family %q has a bucket of %d recipient sessions, and a subject of %s names one session", recipients.path, family, count, family))
				}
			}
		}
	}
	if err := errors.Join(problems...); err != nil {
		return err
	}

	seconds := queryDay.Seconds()
	axes := queryAxes{
		StoredPerSByFamily: &MapAxis{Value: map[string]float64{}, Capture: stored.capture,
			Source: querySource(queryStoredMessages, *commit, *dayFlag, "each family's stored messages over the day's 86,400 s")},
		AbsentSessions: absent,
		CopiedBodyBytesPerSByFamily: &MapAxis{Value: map[string]float64{}, Capture: fanout.capture,
			Source: querySource(queryFanoutBytes, *commit, *dayFlag, "each family's data bytes times session recipients over the day's 86,400 s")},
	}
	for family, messages := range storedMessages {
		axes.StoredPerSByFamily.Value[family] = float64(messages) / seconds
	}
	for family, row := range fanoutRows {
		axes.CopiedBodyBytesPerSByFamily.Value[family] = float64(row["bytes_times_recipients"]) / seconds
	}
	if len(histograms) > 0 {
		axes.RecipientsPerMessageByFamily = &FamilyRecipientsAxis{Value: map[string][]RecipientBucket{}, Capture: recipients.capture,
			Source: querySource(queryRecipients, *commit, *dayFlag, "each family's stored messages but dead letters by their session recipients, each count's share of those messages")}
		for family, buckets := range histograms {
			for _, count := range slices.Sorted(maps.Keys(buckets)) {
				if buckets[count] > 0 {
					axes.RecipientsPerMessageByFamily.Value[family] = append(axes.RecipientsPerMessageByFamily.Value[family],
						RecipientBucket{Recipients: float64(count), Share: float64(buckets[count]) / float64(histogramMessages[family])})
				}
			}
		}
	}
	document, err := yaml.Marshal(axes)
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, document, 0o644); err != nil {
		return err
	}
	if axes.RecipientsPerMessageByFamily == nil {
		if _, err := fmt.Fprintf(output, "%s: missing: %s holds no histogram part of recipients.sql, and no mean stands in for it\n", axisRecipientsByFamily, recipients.path); err != nil {
			return err
		}
	}
	if axes.AbsentSessions == nil {
		if _, err := fmt.Fprintf(output, "%s: missing: no -absent answer\n", axisAbsentSessions); err != nil {
			return err
		}
	}
	return nil
}

// querySource is an axis's source: the query file at its path, on legion/INFRA-8286 at commit, run
// over day, and what of its answer the axis is.
func querySource(query, commit, day, what string) string {
	return fmt.Sprintf("%s on %s at %s, run over %s UTC: %s", query, queriesBranch, commit, day, what)
}
