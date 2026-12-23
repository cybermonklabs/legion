package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/envoy/internal/bus"
)

// keeper checks the keeper consumer the rig's stream holds: `keeper -consumer <file>` reads the
// consumer's info as `nats consumer info --json` writes it, and writes its verdict to out once it
// has judged the input, so a captured run holds the count it judged and not an empty file. It passes where the keeper has a filter
// and none of its filters reaches a CI copy (keeperLeavesOutCI), fails where one does, and answers
// errKeeperUnknown where it cannot judge: the info cannot be read, or names no filter.
func keeper(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("keeper", flag.ContinueOnError)
	file := flags.String("consumer", "", "the keeper consumer's info, as nats consumer info --json writes it")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *file == "" {
		return errors.New("keeper: -consumer is required")
	}
	data, err := os.ReadFile(*file)
	if err != nil {
		return fmt.Errorf("%w: %w", errKeeperUnknown, err)
	}
	filters, err := keeperFilters(data)
	if err != nil {
		return fmt.Errorf("%w: %w", errKeeperUnknown, err)
	}
	if len(filters) == 0 {
		return fmt.Errorf("%w: the keeper has no filter, so it keeps every subject", errKeeperUnknown)
	}
	if reaching, ok := keeperLeavesOutCI(filters); !ok {
		return fmt.Errorf("keeper: the filters %q reach the CI copies (%s): %q", filters, ciCopyFilter, reaching)
	}
	fmt.Fprintf(out, "keeper: %d filters, none reaching %s\n", len(filters), ciCopyFilter)
	return nil
}

// errKeeperUnknown is keeper's answer where it cannot judge the keeper: its info cannot be read, or
// names no filter. The command then exits 2, as the rig's UNKNOWN does (exitCode).
var errKeeperUnknown = errors.New("keeper: cannot judge the keeper")

// exitCode is the command's exit code for err: 0 for none, 2 for errKeeperUnknown, 1 for any other.
func exitCode(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errKeeperUnknown):
		return 2
	}
	return 1
}

// keeperFilters is the filter subjects of a consumer's info, its filter_subjects and its
// filter_subject, the empty ones left out.
func keeperFilters(info []byte) ([]string, error) {
	var consumer struct {
		Config struct {
			FilterSubject  string   `json:"filter_subject"`
			FilterSubjects []string `json:"filter_subjects"`
		} `json:"config"`
	}
	if err := json.Unmarshal(info, &consumer); err != nil {
		return nil, fmt.Errorf("read the consumer's info: %w", err)
	}
	var filters []string
	for _, filter := range append(consumer.Config.FilterSubjects, consumer.Config.FilterSubject) {
		if filter != "" {
			filters = append(filters, filter)
		}
	}
	return filters, nil
}

// keeperLeavesOutCI reports whether filters holds at least one filter and none that some CI copy's
// subject matches, and the filters that one does.
func keeperLeavesOutCI(filters []string) ([]string, bool) {
	var reaching []string
	for _, filter := range filters {
		if bus.SubjectsOverlap(filter, ciCopyFilter) {
			reaching = append(reaching, filter)
		}
	}
	return reaching, len(filters) > 0 && len(reaching) == 0
}
