package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

const webhookIdentityLine = "github delivery identity "

const webhookLineTime = "2006/01/02 15:04:05"

func webhookDelivered(line string) (at time.Time, event, action string, ok bool, err error) {
	_, fields, found := strings.Cut(line, webhookIdentityLine)
	if !found {
		return at, "", "", false, nil
	}
	if len(line) < len(webhookLineTime) {
		return at, "", "", false, fmt.Errorf("the line begins with no time: %.60q", line)
	}
	if at, err = time.Parse(webhookLineTime, line[:len(webhookLineTime)]); err != nil {
		return at, "", "", false, fmt.Errorf("the line begins with no time: %.60q", line)
	}
	values := map[string]string{}
	for rest := fields; rest != ""; {
		key, after, found := strings.Cut(rest, "=")
		if !found {
			break
		}
		quoted, err := strconv.QuotedPrefix(after)
		if err != nil {
			break
		}
		values[key], _ = strconv.Unquote(quoted)
		rest = strings.TrimPrefix(after[len(quoted):], " ")
	}
	event, has := values["event"]
	if !has || event == "" {
		return at, "", "", false, fmt.Errorf("the identity line names no event: %.120q", line)
	}
	return at, event, values["action"], true, nil
}

func countWebhookRates(in io.Reader, from, to time.Time, source string) (webhookRates, int, error) {
	rates := webhookRates{From: from.UTC(), To: to.UTC(), Source: source}
	counts := map[[2]string]*webhookRate{}
	outside := 0
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	for n := 1; scanner.Scan(); n++ {
		at, event, action, ok, err := webhookDelivered(scanner.Text())
		if err != nil {
			return rates, 0, fmt.Errorf("line %d: %w", n, err)
		}
		if !ok {
			continue
		}
		if at.Before(from) || !at.Before(to) {
			outside++
			continue
		}
		key := [2]string{event, action}
		r := counts[key]
		if r == nil {
			r = &webhookRate{Event: event, Action: action}
			counts[key] = r
		}
		r.Count++
		r.Hours[at.UTC().Hour()]++
		rates.Lines++
	}
	if err := scanner.Err(); err != nil {
		return rates, 0, err
	}
	for _, key := range slices.SortedFunc(maps.Keys(counts), func(a, b [2]string) int {
		return strings.Compare(a[0]+" "+a[1], b[0]+" "+b[1])
	}) {
		rates.Deliveries = append(rates.Deliveries, *counts[key])
	}
	return rates, outside, nil
}

func relayVolume(in io.Reader, from, to time.Time) (hours mixHours, total, outside int, err error) {
	scanner := bufio.NewScanner(in)
	for n := 1; scanner.Scan(); n++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		at, perr := time.Parse(time.RFC3339Nano, line)
		if perr != nil {
			return hours, 0, 0, fmt.Errorf("line %d: %q is no RFC3339 time of a relay access line", n, line)
		}
		if at.Before(from) || !at.Before(to) {
			outside++
			continue
		}
		hours[at.UTC().Hour()]++
		total++
	}
	return hours, total, outside, scanner.Err()
}

func splitByDay(volume mixHours, total int, split webhookRates, from, to time.Time, source, why string) webhookRates {
	rates := webhookRates{From: from.UTC(), To: to.UTC(), Source: source, Lines: total,
		Split: &webhookSplit{From: split.From, To: split.To, Source: split.Source, Lines: split.Lines, Why: why}}
	for _, r := range split.Deliveries {
		share := float64(r.Count) / float64(split.Lines)
		out := webhookRate{Event: r.Event, Action: r.Action}
		var sum float64
		for h, n := range volume {
			out.Hours[h] = n * share
			sum += out.Hours[h]
		}
		out.Count = int(math.Round(sum))
		rates.Deliveries = append(rates.Deliveries, out)
	}
	return rates
}

func runWebhookRates(args []string) error {
	fs := newCommandFlagSet("webhook-rates", "-from <RFC3339> -to <RFC3339> -source <text> [-split <file> -split-why <text>] -out <file> < lines",
		"Reads the listener's `github delivery identity` lines of a day on standard input, as production's log holds them\n"+
			"(one line each, the line's own time first), and writes the day's deliveries by event and action:\n"+
			`{"from","to","source","lines","deliveries":[{"event","action","count","hours":[24 counts]}]}, which loadgen webhooks reads.`+"\n"+
			"With -split, standard input holds the relay's access times of the named day (one RFC3339 time for each delivery it\n"+
			"passed to the listener's GitHub route), whose count by hour is the day's volume, and each event and action takes\n"+
			`its share of -split's whole day of each hour; the file then names that day under "split", with -split-why, why the`+"\n"+
			"named day's own identity lines give no shares.")
	from := fs.String("from", "", "the day's start, RFC3339 UTC (required)")
	to := fs.String("to", "", "the day's end, RFC3339 UTC, past from (required)")
	source := fs.String("source", "", "where the lines were read, which the record and the report name (required)")
	splitPath := fs.String("split", "", "a day's rates of this command, read from the identity lines, whose shares of each event and action split the named day's volume")
	splitWhy := fs.String("split-why", "", "with -split, required: why the named day's own identity lines give no shares, which the file and the report state")
	out := fs.String("out", "", "where the rates are written (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	start, err := time.Parse(time.RFC3339, *from)
	if err != nil {
		return fmt.Errorf("-from %q is not an RFC3339 time", *from)
	}
	end, err := time.Parse(time.RFC3339, *to)
	if err != nil || !end.After(start) {
		return fmt.Errorf("-to %q is not an RFC3339 time past -from", *to)
	}
	switch {
	case *source == "":
		return errors.New("-source is required: where the lines were read")
	case *out == "":
		return errors.New("-out is required: where the rates are written")
	case *splitPath != "" && strings.TrimSpace(*splitWhy) == "":
		return errors.New("-split needs -split-why: the named day's rates take another day's shares only with the reason its own identity lines give none")
	case *splitPath == "" && *splitWhy != "":
		return errors.New("-split-why is the reason of a -split, and no -split is given")
	}
	lg := newLogger("webhook-rates")
	if *splitPath != "" {
		split, err := readWebhookRates(*splitPath)
		if err != nil {
			return fmt.Errorf("-split: %w", err)
		}
		if split.Split != nil || split.Lines == 0 {
			return fmt.Errorf("-split %s is no day read from the identity lines: its shares would come from another split", *splitPath)
		}
		volume, total, outside, err := relayVolume(os.Stdin, start, end)
		if err != nil {
			return err
		}
		if total == 0 {
			return fmt.Errorf("no relay access time falls in [%s, %s) (%d outside it): the record holds no delivery of the day", *from, *to, outside)
		}
		if err := writeIndentedJSON(*out, splitByDay(volume, total, split, start, end, *source, *splitWhy)); err != nil {
			return err
		}
		lg.Printf("wrote %s: %d deliveries of the day split by %d events and actions of %s to %s, %d times outside the day", *out, total, len(split.Deliveries),
			split.From.Format(time.RFC3339), split.To.Format(time.RFC3339), outside)
		return nil
	}
	rates, outside, err := countWebhookRates(os.Stdin, start, end, *source)
	if err != nil {
		return err
	}
	if rates.Lines == 0 {
		return fmt.Errorf("no identity line falls in [%s, %s) (%d outside it): the record holds no delivery of the day", *from, *to, outside)
	}
	if err := writeIndentedJSON(*out, rates); err != nil {
		return err
	}
	lg.Printf("wrote %s: %d deliveries of %d events and actions, %d lines outside the day", *out, rates.Lines, len(rates.Deliveries), outside)
	return nil
}
