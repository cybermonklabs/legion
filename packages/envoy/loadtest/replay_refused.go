package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
)

// The product lets only an issue architect's proven session move a Legion root to testing or
// needs_review. The recording is older than that rule, so the recorded daemon's own moves of that
// kind get this refusal from every build that holds it.
const (
	refusedStatusRoute = "/api/v1/issues/{key}"
	refusedStatusCode  = "STATUS_WRITE_NOT_PERMITTED"
	refusedStatusText  = "only the issue architect's proven session can move it"
)

// replayRefusedWrite names one such write by its place in the recording: the id of the event that
// the write made there, and that event's offset in the window.
type replayRefusedWrite struct {
	EventID int64   `json:"event_id"`
	OffsetS float64 `json:"offset_s"`
}

// refusedToday reports whether the answer res to r, a request of act, is that refusal. Any other
// answer outside 2xx is a failed write.
func refusedToday(act *replayAction, r *replayReq, res callResult) bool {
	if act.Kind != rkDaemon || r.Method != http.MethodPatch || r.Path != refusedStatusRoute || res.err != nil || res.status != http.StatusForbidden {
		return false
	}
	var body struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	return json.Unmarshal(res.body, &body) == nil && body.Code == refusedStatusCode && strings.Contains(body.Error, refusedStatusText)
}

func sortedRefused(writes []replayRefusedWrite) []replayRefusedWrite {
	out := append([]replayRefusedWrite{}, writes...)
	slices.SortFunc(out, func(a, b replayRefusedWrite) int { return cmp.Compare(a.EventID, b.EventID) })
	return out
}

func readRefusedWrites(dir string) ([]replayRefusedWrite, error) {
	var sum struct {
		Replay *struct {
			Refused []replayRefusedWrite `json:"refused"`
		} `json:"replay"`
	}
	if err := readJSONFile(filepath.Join(dir, "summary.json"), &sum); err != nil {
		return nil, fmt.Errorf("step %s: %w", dir, err)
	}
	if sum.Replay == nil {
		return nil, nil
	}
	return sortedRefused(sum.Replay.Refused), nil
}

// refusedDiffer names each refused write that one side alone lists.
func refusedDiffer(base, head []replayRefusedWrite) []string {
	out := []string{}
	alone := func(of, other []replayRefusedWrite, side string) {
		for _, w := range of {
			if !slices.Contains(other, w) {
				out = append(out, fmt.Sprintf("%d (%s alone)", w.EventID, side))
			}
		}
	}
	alone(base, head, "base")
	alone(head, base, "head")
	return out
}

// sameRefusedWrites holds the steps dirs to one list of refused writes and prints its length to w,
// beside the comparative report, whose lines are read back.
func sameRefusedWrites(w io.Writer, dirs []string) error {
	var first []replayRefusedWrite
	for i, dir := range dirs {
		refused, err := readRefusedWrites(dir)
		if err != nil {
			return err
		}
		if i == 0 {
			first = refused
		} else if differ := refusedDiffer(first, refused); len(differ) > 0 {
			return fmt.Errorf("no verdict: %s (base) and %s (head) list different refused writes: %s", dirs[0], dir, strings.Join(differ, ", "))
		}
	}
	fmt.Fprintf(w, "writes refused as the product now refuses them, in no family's times: %d in each of %d steps\n", len(first), len(dirs))
	return nil
}

// isRefusedLine reports whether an access line is of a refused write. The line holds the status and
// not the refusal's code, so the caller holds the number of such lines to the writes that the step
// lists: any other 403 there makes the two differ.
func isRefusedLine(r requestLine) bool {
	return r.method == http.MethodPatch && r.route == refusedStatusRoute && r.status == http.StatusForbidden
}
