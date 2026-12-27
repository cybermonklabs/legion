// Command compare holds the store audit's storeaudit build to its untagged one, from the records
// that the targets of both left in their test outputs. It starts no process and no hub.
//
//	compare -manifest <file> <record file or directory>...
//
// It reads each record under the directories, those in Bazel's outputs.zip among them, and compares
// the runs that the register it was built with calls for (storeaudit.CompareReports). It exits 0
// where each pair is equal, 1 where the evidence fails and 2 where its arguments do.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/envoy/internal/storeaudit"
	"github.com/sjawhar/envoy/internal/storesites"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, out, problems io.Writer) int {
	flags := flag.NewFlagSet("compare", flag.ContinueOnError)
	flags.SetOutput(problems)
	flags.Usage = func() {
		fmt.Fprintln(problems, "usage: compare -manifest <file> <record file or directory>...")
		flags.PrintDefaults()
	}
	manifest := flags.String("manifest", "", "the manifest of the build whose binaries the records are of")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		return 0
	} else if err != nil {
		return 2
	}
	if *manifest == "" || flags.NArg() == 0 {
		flags.Usage()
		return 2
	}
	pairs, records, err := compare(*manifest, flags.Args())
	if err != nil {
		fmt.Fprintf(problems, "compare: the builds are not shown equal:\n%v\n", err)
		return 1
	}
	fmt.Fprintf(out, "compare: %d pairs of runs equal, from %d records\n", pairs, records)
	return 0
}

// compare compares the records under paths, and answers how many pairs of runs and records it held
// to one another.
func compare(manifestPath string, paths []string) (int, int, error) {
	manifest, err := storeaudit.ReadBuildManifest(manifestPath)
	if err != nil {
		return 0, 0, err
	}
	list, err := storesites.Load()
	if err != nil {
		return 0, 0, err
	}
	release, err := storesites.R()
	if err != nil {
		return 0, 0, err
	}
	pairs, err := storeaudit.ExpectedPairs(list)
	if err != nil {
		return 0, 0, err
	}
	var records []storeaudit.ReportRecord
	for _, path := range paths {
		read, err := storeaudit.ReadRecords(path)
		if err != nil {
			return 0, 0, err
		}
		records = append(records, read...)
	}
	return len(pairs), len(records), storeaudit.CompareReports(manifest, list, release, records)
}
