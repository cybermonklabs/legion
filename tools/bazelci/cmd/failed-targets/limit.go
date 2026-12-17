package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/sjawhar/envoy/cievidence"
)

// limited is file's JSON, which writeEvidence ends with a newline, within limit bytes with that
// newline, and the file it encodes. A file past the limit keeps whole the failed targets whose
// entries are smallest that fit, in label order, and is not complete: a target it leaves out is a
// failure it does not explain, so the bot never lands the group on it, and each target it keeps
// still names every member whose change reaches it. Not one target fitting is an error, and no
// file.
func limited(file cievidence.FailedTargetsFile, limit int) ([]byte, cievidence.FailedTargetsFile, error) {
	data, err := json.Marshal(file)
	if err != nil || len(data) < limit {
		return data, file, err
	}
	// Each target's bytes in the targets array, with the comma before it. The sum below is the
	// cut file's exact size: head encodes "targets":[] (an empty slice, which a nil one would
	// encode as null), and the first kept target brings no comma, hence the -1. As above, it fits
	// when it is under limit by one, the newline's byte.
	sizes := make([]int, len(file.Targets))
	smallest := make([]int, len(file.Targets))
	for i, target := range file.Targets {
		encoded, err := json.Marshal(target)
		if err != nil {
			return nil, file, err
		}
		sizes[i], smallest[i] = len(encoded)+1, i
	}
	slices.SortStableFunc(smallest, func(a, b int) int { return cmp.Compare(sizes[a], sizes[b]) })
	all := len(file.Targets)
	for keep := all - 1; keep > 0; keep-- {
		cut := file
		cut.Complete, cut.Targets = false, []cievidence.FailedTarget{}
		cut.Reason = fmt.Sprintf("%d of the leg's %d failed targets are left out, those whose entries are largest, so the file fits within the %d bytes the merge bot reads", all-keep, all, limit)
		if file.Reason != "" {
			cut.Reason = file.Reason + "; " + cut.Reason
		}
		head, err := json.Marshal(cut)
		if err != nil {
			return nil, file, err
		}
		size := len(head) - 1
		for _, i := range smallest[:keep] {
			size += sizes[i]
		}
		if size >= limit {
			continue
		}
		kept := slices.Clone(smallest[:keep])
		slices.Sort(kept)
		for _, i := range kept {
			cut.Targets = append(cut.Targets, file.Targets[i])
		}
		data, err := json.Marshal(cut)
		return data, cut, err
	}
	return nil, file, fmt.Errorf("not one of the leg's %d failed targets fits, with its inputs, within the %d bytes the merge bot reads", all, limit)
}

// writeEvidence writes data and a newline to out, whole or not at all.
func writeEvidence(out string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(out), "."+filepath.Base(out)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if _, err := f.WriteString("\n"); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), out)
}
