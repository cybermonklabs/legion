package migrationid

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"
)

const timestampLayout = "20060102150405"

const NarrowerThanATimestamp = 10_000_000_000_000

var closings = []struct {
	series   string
	file     string
	closedAt int
}{
	{series: "the Legion daemon (packages/daemon/internal/store/migrations)", file: "0067_phase_assignment.up.sql", closedAt: 67},
	{series: "Dispatch (packages/envoy/internal/dispatch/store/migrations)", file: "0161_delivery_run_warnings.up.sql", closedAt: 161},
}

func ClosedAt(versions map[int]string) (int, error) {
	var matched []int
	for i, closing := range closings {
		if versions[closing.closedAt] == closing.file {
			matched = append(matched, i)
		}
	}
	switch len(matched) {
	case 1:
		return closings[matched[0]].closedAt, nil
	case 0:
		return 0, errors.New("the migration set holds none of the files a numbered series closed at, so it is no runner's set this rule knows: a runner whose migrations moved to timestamps records its closing file in migrationid's closings, and a crafted set is checked with CheckClosedAt")
	default:
		names := make([]string, 0, len(matched))
		for _, i := range matched {
			names = append(names, closings[i].file)
		}
		return 0, fmt.Errorf("the migration set holds the closing files of %d series (%v), so it belongs to none of them alone", len(matched), names)
	}
}

func Check(versions map[int]string) error {
	closedAt, err := ClosedAt(versions)
	if err != nil {
		return err
	}
	return CheckClosedAt(versions, closedAt)
}

func CheckClosedAt(versions map[int]string, closedAt int) error {
	if closedAt < 1 {
		return fmt.Errorf(
			"the migration set was checked against closing number %d: the number a set's numbered series closed at is 1 or more, so this is a mistake in the caller that declares it, not in the set",
			closedAt)
	}

	numbers := make([]int, 0, len(versions))
	timestamps := make([]int, 0, len(versions))
	for version := range versions {
		if version < NarrowerThanATimestamp {
			numbers = append(numbers, version)
			continue
		}
		timestamps = append(timestamps, version)
	}
	slices.Sort(numbers)
	slices.Sort(timestamps)

	var problems []error
	split := slices.IndexFunc(numbers, func(version int) bool { return version > closedAt })
	if split < 0 {
		split = len(numbers)
	}
	numbered, beyond := numbers[:split], numbers[split:]
	for _, version := range beyond {
		problems = append(problems, fmt.Errorf(
			"migration %s takes version %d: the numbered migrations ended at %d, and every migration added since is named for the UTC moment it was created, 14 digits YYYYMMDDHHMMSS (date -u +%%Y%%m%%d%%H%%M%%S), so two branches open at once cannot take one version",
			versions[version], version, closedAt))
	}
	for i := range closedAt {
		if i < len(numbered) && numbered[i] == i+1 {
			continue
		}
		if i < len(numbered) {
			problems = append(problems, fmt.Errorf(
				"migration %s is numbered %d where %04d comes next: the numbered migrations of a set are versions 1 to %d, each taken once, and every migration added since is named for the UTC moment it was created, 14 digits YYYYMMDDHHMMSS (date -u +%%Y%%m%%d%%H%%M%%S)",
				versions[numbered[i]], numbered[i], i+1, closedAt))
			break
		}
		problems = append(problems, fmt.Errorf(
			"no migration is numbered %04d: the numbered migrations of a set are versions 1 to %d, each taken once, and every migration added since is named for the UTC moment it was created, 14 digits YYYYMMDDHHMMSS (date -u +%%Y%%m%%d%%H%%M%%S)",
			i+1, closedAt))
		break
	}
	for _, version := range timestamps {
		if isUTCTimestamp(version) {
			continue
		}
		problems = append(problems, fmt.Errorf(
			"migration %s takes version %d: a migration past the numbered series is named for the UTC moment it was created, 14 digits YYYYMMDDHHMMSS (date -u +%%Y%%m%%d%%H%%M%%S), an instant that exists",
			versions[version], version))
	}
	return errors.Join(problems...)
}

func isUTCTimestamp(version int) bool {
	digits := strconv.Itoa(version)
	if len(digits) != len(timestampLayout) {
		return false
	}
	stamp, err := time.ParseInLocation(timestampLayout, digits, time.UTC)
	return err == nil && stamp.Format(timestampLayout) == digits
}
