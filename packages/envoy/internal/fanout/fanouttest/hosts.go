package fanouttest

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// RightsWithin is how long before and after the time in which a session stood signed in with some rights its
// copies may be stored under them: fan-out learns of a change only from the list that the session stores after
// it, and a whole return may take this long.
const RightsWithin = LostAfter

// The files of a load driver's record that hold what the judge asks of it. Each is a table with a line of names
// first, and each time in one is nanoseconds since 1970, or empty for one that never came.
const (
	hostsSignIns  = "sign-ins.tsv"
	hostsMessages = "messages.tsv"
)

// Hosts is what the record of a load driver says of the sessions that it plays: with which rights each signed
// in and when, and which messages its host got.
type Hosts struct {
	signIns map[string][]signIn
	got     map[string][]uint64
}

type signIn struct {
	at     int64
	rights string
}

// ReadHosts reads the records in dirs, one for each driver of a play that shared its sessions out.
func ReadHosts(dirs []string) (*Hosts, error) {
	h := &Hosts{signIns: map[string][]signIn{}, got: map[string][]uint64{}}
	for _, dir := range dirs {
		err := readTable(filepath.Join(dir, hostsSignIns), []string{"session", "at_ns", "rights"}, func(row []string) error {
			at, err := strconv.ParseInt(row[1], 10, 64)
			h.signIns[row[0]] = append(h.signIns[row[0]], signIn{at, row[2]})
			return err
		})
		if err != nil {
			return nil, err
		}
		err = readTable(filepath.Join(dir, hostsMessages), []string{"session", "log_seq", "got_ns"}, func(row []string) error {
			if row[2] == "" {
				return nil
			}
			seq, err := strconv.ParseUint(row[1], 10, 64)
			h.got[row[0]] = append(h.got[row[0]], seq)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	for _, signIns := range h.signIns {
		slices.SortFunc(signIns, func(a, b signIn) int { return cmp.Compare(a.at, b.at) })
	}
	for _, seqs := range h.got {
		slices.Sort(seqs)
	}
	return h, nil
}

// readTable gives take the values under names of each line of the table at path, whose first line names its columns.
func readTable(path string, names []string, take func(row []string) error) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	lines, columns, places := bufio.NewReaderSize(file, 1<<20), 0, make([]int, len(names))
	for n := 1; ; n++ {
		line, err := lines.ReadString('\n')
		if errors.Is(err, io.EOF) && line == "" && n > 1 {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s ends within line %d, so its driver had not written it out: %w", path, n, err)
		}
		row := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if n == 1 {
			columns = len(row)
			for i, name := range names {
				if places[i] = slices.Index(row, name); places[i] < 0 {
					return fmt.Errorf("%s has the columns %q, and none is %s", path, row, name)
				}
			}
			continue
		}
		if len(row) != columns {
			return fmt.Errorf("line %d of %s has %d columns, want %d", n, path, len(row), columns)
		}
		values := make([]string, len(places))
		for i, place := range places {
			values[i] = row[place]
		}
		if err := take(values); err != nil {
			return fmt.Errorf("line %d of %s: %w", n, path, err)
		}
	}
}

func (h *Hosts) ownContext(c StoredCopy) (own, known bool) {
	signIns := h.signIns[c.Session]
	for i, s := range signIns {
		from, until := int64(math.MinInt64), int64(math.MaxInt64)
		if i > 0 {
			from = s.at - RightsWithin.Nanoseconds()
		}
		if i+1 < len(signIns) {
			until = signIns[i+1].at + RightsWithin.Nanoseconds()
		}
		own = own || s.rights == c.Context && c.StoredAt >= from && c.LogTime <= until
	}
	return own, len(signIns) > 0
}

func (h *Hosts) reached(c StoredCopy) bool {
	_, got := slices.BinarySearch(h.got[c.Session], c.LogSeq)
	return got
}
