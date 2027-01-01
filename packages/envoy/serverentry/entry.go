// Package serverentry is the entry of a Legion server: a program that takes no commands.
//
// A server's main calls Server.Run with its arguments before it reads a setting. Run answers
// -h, --help and help with the server's fixed help, and --version with the program's name and its
// version, each with exit 0. It parses the server's own options from the product's flag.FlagSet,
// and it refuses with exit 2 every other word, an unknown option, and a word after a help or
// version word, before the server reads a setting or starts. Only when the options parse and no
// word is left does Run end parsing (EndParsing) and call the server's start function.
//
// The package imports only the standard library, so a server links no cobra and no pflag.
// clikit, the entry of a program with commands, uses the same parse state, settings accessor,
// logger constructor and build identity.
package serverentry

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
)

// Exit codes every server shares. Any other code is one that the server's start function returns.
const (
	ExitDone     = 0
	ExitFailed   = 1
	ExitBadUsage = 2
)

// Server declares a program that takes no commands.
//
// Name is the program's name: its binary, its cmd directory, its usage name and the first word
// that --version prints. Serves says what the server serves, as the object of "serves", such as
// "the Legion daemon's API". SettingsCommand is the command line that prints the settings the
// server reads, such as "legion config check --config FILE". Options holds the server's own
// options; Run sets its name, its error handling and its output, and nil means that the server
// takes no option. ProductionBuild is the build identity that the product's build-metadata owner
// supplies, and its zero value means that the product supplied none (ResolveBuildIdentity).
type Server struct {
	Name            string
	Serves          string
	SettingsCommand string
	Options         *flag.FlagSet
	ProductionBuild BuildIdentity
}

// Run parses args, the program's arguments without its name, and calls start only when they
// parse. It returns the process's exit code: 0 after help or the version, 2 after a usage
// refusal, 1 when the declaration or the build identity is incomplete, and otherwise start's code.
// It writes help and the version to stdout, and each refusal to stderr.
func (s Server) Run(args []string, stdout, stderr io.Writer, start func() int) int {
	if err := s.check(start); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", s.label(), err)
		return ExitFailed
	}
	if len(args) > 0 {
		switch args[0] {
		case "-h", "--help", "help":
			if len(args) > 1 {
				return s.refuse(stderr, fmt.Sprintf("%s takes no word after %s", args[0], args[0]))
			}
			s.writeHelp(stdout)
			return ExitDone
		case "--version":
			if len(args) > 1 {
				return s.refuse(stderr, "--version takes no word after it")
			}
			id, err := ResolveBuildIdentity(s.ProductionBuild)
			if err != nil {
				fmt.Fprintf(stderr, "%s: %v\n", s.Name, err)
				return ExitFailed
			}
			fmt.Fprintf(stdout, "%s %s\n", s.Name, id.VersionText)
			return ExitDone
		}
	}
	options := s.options()
	err := options.Parse(args)
	switch {
	case errors.Is(err, flag.ErrHelp):
		s.writeHelp(stdout)
		return ExitDone
	case err != nil:
		return s.refuse(stderr, err.Error())
	case options.NArg() > 0:
		return s.refuse(stderr, wordsProblem(options.NArg()))
	}
	EndParsing()
	return start()
}

func (s Server) check(start func() int) error {
	var missing []string
	if strings.TrimSpace(s.Name) == "" {
		missing = append(missing, "Name")
	}
	if strings.TrimSpace(s.Serves) == "" {
		missing = append(missing, "Serves")
	}
	if strings.TrimSpace(s.SettingsCommand) == "" {
		missing = append(missing, "SettingsCommand")
	}
	if start == nil {
		missing = append(missing, "the start function")
	}
	if len(missing) > 0 {
		return fmt.Errorf("the server's entry declares no %s", strings.Join(missing, ", "))
	}
	return nil
}

func (s Server) label() string {
	if name := strings.TrimSpace(s.Name); name != "" {
		return name
	}
	return "serverentry"
}

func (s Server) options() *flag.FlagSet {
	options := s.Options
	if options == nil {
		options = flag.NewFlagSet(s.Name, flag.ContinueOnError)
	}
	options.Init(s.Name, flag.ContinueOnError)
	options.SetOutput(io.Discard)
	options.Usage = func() {}
	return options
}

func wordsProblem(n int) string {
	if n == 1 {
		return "it takes no commands, and 1 word is not an option"
	}
	return fmt.Sprintf("it takes no commands, and %d words are not options", n)
}

func (s Server) refuse(stderr io.Writer, problem string) int {
	fmt.Fprintf(stderr, "%s was not started: %s.\nRun \"%s --help\" for its options.\n", s.Name, problem, s.Name)
	return ExitBadUsage
}

func (s Server) writeHelp(stdout io.Writer) {
	var b strings.Builder
	fmt.Fprintf(&b, "%s serves %s.\n\n", s.Name, s.Serves)
	fmt.Fprintf(&b, "Usage:\n  %s [options]\n\n", s.Name)
	fmt.Fprintf(&b, "%s takes no commands. %s prints the settings it reads.\n\n", s.Name, s.SettingsCommand)
	b.WriteString("Options:\n")
	var defaults bytes.Buffer
	options := s.options()
	options.SetOutput(&defaults)
	options.PrintDefaults()
	options.SetOutput(io.Discard)
	b.Write(defaults.Bytes())
	b.WriteString("  -h, --help, help\n    \tprint this help and exit\n")
	b.WriteString("  --version\n    \tprint the program's name and version and exit\n\n")
	b.WriteString("Exit codes:\n  0  done, or help or the version was printed\n  1  failed\n  2  usage refused before the server read a setting or started\n")
	io.WriteString(stdout, b.String())
}
