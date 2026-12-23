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

var errKeeperUnknown = errors.New("keeper: cannot judge the keeper")

func exitCode(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errKeeperUnknown):
		return 2
	}
	return 1
}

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

func keeperLeavesOutCI(filters []string) ([]string, bool) {
	var reaching []string
	for _, filter := range filters {
		if bus.SubjectsOverlap(filter, ciCopyFilter) {
			reaching = append(reaching, filter)
		}
	}
	return reaching, len(filters) > 0 && len(reaching) == 0
}
