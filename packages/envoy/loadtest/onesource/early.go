package onesource

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"
)

const lookForMinutes = 20 * time.Second

const (
	keptAll        Word = "every limit is kept"
	brokeOff       Word = "the hour broke off"
	missedATime    Word = "a p95 or a p99 misses its limit"
	missedACPU     Word = "the database's processors miss a limit"
	unknownMinutes Word = "a minute of the database's processors is not known yet, which counts as missed for the choice of the hours and never for the result"
)

var cloneName = regexp.MustCompile(`\A[a-z][a-z0-9-]{0,97}\z`)

var (
	errNoPlace = Refuse("nobody names where the minutes of the clones are")
	errNotYet  = Refuse("the ConfigMap with the minutes of the clones is not there")
)

func nameOf(clone string) Word {
	if !cloneName.MatchString(clone) {
		return heldBack
	}
	return Word(clone)
}

// Loaded is one hour of the load on one clone.
type Loaded struct {
	Clone string    `json:"clone"`
	From  time.Time `json:"from"`
	To    time.Time `json:"to"`
}

func minutesOf(clone string, files map[string][]byte) (minutes []Minute, others int, err error) {
	var all Minutes
	for _, name := range slices.Sorted(maps.Keys(files)) {
		mine, unread := ReadMinutes(files[name])
		switch {
		case unread != nil:
			err = unread
		case mine.Clone != clone:
			others++
		default:
			if all, unread = all.and(mine); unread != nil {
				return nil, others, unread
			}
		}
	}
	return all.All, others, err
}

// Minutes reads the minutes that a clone has up to now from the files *.json of the directory, and counts the files of other clones.
func (h *Here) Minutes(_ context.Context, clone string) (minutes []Minute, others int, err error) {
	if h.Early == "" {
		return nil, 0, errNoPlace
	}
	paths, err := filepath.Glob(filepath.Join(h.Early, "*.json"))
	files := map[string][]byte{}
	for _, path := range paths {
		if files[path], err = os.ReadFile(path); err != nil {
			return nil, 0, Fail("a file with the minutes of a clone", err)
		}
	}
	return minutesOf(clone, files)
}

// Minutes reads the minutes that a clone has up to now from the ConfigMap that gains them, and counts the keys of other clones.
func (t *There) Minutes(ctx context.Context, clone string) (minutes []Minute, others int, err error) {
	if t.Early == "" {
		return nil, 0, errNoPlace
	}
	raw, err := t.got(ctx, "get", "configmap", t.Early, "-o", "json")
	if notThere(err) {
		return nil, 0, errNotYet
	}
	var object struct {
		Data map[string]string `json:"data"`
	}
	if err == nil {
		err = json.Unmarshal(raw, &object)
	}
	if err != nil {
		return nil, 0, Fail("the ConfigMap with the minutes of the clones", err)
	}
	files := map[string][]byte{}
	for key, value := range object.Data {
		files[key] = []byte(value)
	}
	return minutesOf(clone, files)
}

func (r *run) processors(ctx context.Context, of Loaded, result *Result) Word {
	var gaps []Gap
	hour, others := Hour{From: of.From, To: of.To}, 0
	for until := r.now().Add(r.options.MinutesWithin); ; {
		minutes, elsewhere, err := r.rig.Minutes(ctx, of.Clone)
		gaps, others = hour.use(minutes), elsewhere
		known := len(gaps) == 0 || len(hour.Missed()) > 0 || of.Clone == ""
		if left := until.Sub(r.now()); !known && left > 0 && r.wait(ctx, min(left, lookForMinutes)) == nil {
			continue
		}
		if err != nil {
			r.log.Say("a file with the minutes of a clone is not read", Failure("why", err))
		}
		break
	}
	r.log.Say("the database's processors in an hour, read early", Name("clone", nameOf(of.Clone)), At("from", of.From), At("to", of.To),
		Yes("complete", len(gaps) == 0), Count("files_of_other_clones", others))
	for _, gap := range gaps {
		r.log.Say("minutes of the database's processors are missing", At("after", gap.After), At("before", gap.Before))
	}
	result.MissingMinutes = append(result.MissingMinutes, gaps...)
	for _, n := range hour.Numbers {
		r.sayNumber("a number of the database's processors, read early", n)
	}
	switch {
	case len(hour.Missed()) > 0:
		return missedACPU
	case len(gaps) > 0 || of.Clone == "":
		return unknownMinutes
	}
	return keptAll
}

func (r *run) wait(ctx context.Context, long time.Duration) error {
	if r.options.Pause != nil {
		return r.options.Pause(ctx, long)
	}
	return pause(ctx, long)
}
