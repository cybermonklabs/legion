package benchtime

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/sjawhar/envoy/pgdsn"
)

// RunCommand checks the required database flag and runs one operator measurement.
func RunCommand(flags *flag.FlagSet, args []string, stdout, stderr io.Writer, run func(context.Context, string, io.Writer) error) int {
	databaseURL := flags.String("database-url", "", "URL of the seeded PostgreSQL database (required)")
	// A refused argument can contain the database password.
	flags.SetOutput(io.Discard)
	if err := flags.Parse(args); err != nil {
		flags.SetOutput(stderr)
		if errors.Is(err, flag.ErrHelp) {
			flags.PrintDefaults()
			return 0
		}
		fmt.Fprintf(stderr, "%s: %s\n", flags.Name(), pgdsn.FlagRefusal(flags.Name(), err))
		flags.PrintDefaults()
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(stderr, "%s: unexpected positional arguments; give the database as --database-url\n", flags.Name())
		return 2
	}
	if err := pgdsn.CheckFlag("--database-url", *databaseURL); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", flags.Name(), err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *databaseURL, stdout); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", flags.Name(), err)
		return 1
	}
	return 0
}
