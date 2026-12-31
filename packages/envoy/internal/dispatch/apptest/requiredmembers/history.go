package requiredmembers

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strings"
)

const MismatchPath = "packages/envoy/internal/dispatch/app/testdata/required-members-mismatches.txt"

func Allowed(data []byte) ([]string, error) {
	var rows []string
	for index, line := range strings.Split(string(data), "\n") {
		if line == "" {
			continue
		}
		if strings.TrimSpace(line) != line {
			return nil, fmt.Errorf("mismatch line %d has surrounding whitespace", index+1)
		}
		if fields := strings.Split(line, "\t"); len(fields) != 4 || slices.Contains(fields, "") {
			return nil, fmt.Errorf("mismatch line %d must name operation, form, pointer and problem", index+1)
		}
		rows = append(rows, line)
	}
	if !slices.IsSorted(rows) {
		return nil, fmt.Errorf("mismatches must be sorted")
	}
	if len(slices.Compact(slices.Clone(rows))) != len(rows) {
		return nil, fmt.Errorf("mismatches repeat a line")
	}
	return rows, nil
}

func Unlisted(observed []Mismatch, allowed []string) []Mismatch {
	var unexpected []Mismatch
	for _, mismatch := range observed {
		if !slices.Contains(allowed, mismatch.String()) {
			unexpected = append(unexpected, mismatch)
		}
	}
	return unexpected
}

func Capture(observed []Mismatch) []byte {
	rows := make([]string, len(observed))
	for index, mismatch := range observed {
		rows[index] = mismatch.String()
	}
	slices.Sort(rows)
	rows = slices.Compact(rows)
	if len(rows) == 0 {
		return []byte{}
	}
	return []byte(strings.Join(rows, "\n") + "\n")
}

func History(ctx context.Context, repository, kit string) error {
	git := func(arguments ...string) ([]byte, error) {
		command := exec.CommandContext(ctx, "git", append([]string{"-C", repository}, arguments...)...)
		output, err := command.CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("git %s: %w: %s", strings.Join(arguments, " "), err, bytes.TrimSpace(output))
		}
		return output, nil
	}
	if kit == "" {
		return fmt.Errorf("kit commit is required for mismatch history")
	}
	full, err := git("rev-parse", "--verify", kit+"^{commit}")
	if err != nil {
		return err
	}
	kit = strings.TrimSpace(string(full))
	if _, err := git("merge-base", "--is-ancestor", kit, "HEAD"); err != nil {
		return fmt.Errorf("mismatch history needs kit %s in this checkout's ancestry: %w", kit, err)
	}
	baseline, err := git("show", kit+":"+MismatchPath)
	if err != nil {
		return fmt.Errorf("read actual kit mismatch capture: %w", err)
	}
	if _, err := Allowed(baseline); err != nil {
		return fmt.Errorf("kit mismatch capture: %w", err)
	}
	history, err := git("log", "--format=%H", "--reverse", "--full-history", kit+"..HEAD", "--", MismatchPath)
	if err != nil {
		return err
	}
	for _, commit := range strings.Fields(string(history)) {
		parents, err := git("rev-list", "--parents", "-n", "1", commit)
		if err != nil {
			return err
		}
		for _, parent := range strings.Fields(string(parents))[1:] {
			if _, err := git("merge-base", "--is-ancestor", kit, parent); err != nil {
				continue
			}
			diff, err := git("diff", "--no-ext-diff", "--no-color", "--unified=0", parent, commit, "--", MismatchPath)
			if err != nil {
				return err
			}
			for _, line := range strings.Split(string(diff), "\n") {
				if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") && line != "+" {
					return fmt.Errorf("mismatch history added line at %s: %s", commit, strings.TrimPrefix(line, "+"))
				}
			}
		}
	}
	working, err := git("diff", "--no-ext-diff", "--no-color", "--unified=0", kit, "--", MismatchPath)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(working), "\n") {
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") && line != "+" {
			return fmt.Errorf("mismatch history adds a line after kit %s: %s", kit, strings.TrimPrefix(line, "+"))
		}
	}
	return nil
}
