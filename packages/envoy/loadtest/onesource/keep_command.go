package onesource

import (
	"context"
	"flag"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// KeptSynopsis and KeptHelp say what loadgen values-kept takes and does.
const (
	KeptSynopsis = "-database-file <file> -server <build>=<file> -server <build>=<file>... -environment-file <file> -dir <dir> [flags]"
	KeptHelp     = `Shows that the migrations of the last build given lose no value of a comment, a question or a request
of the command bar, by the check c-values-kept. The builds before it migrate first. The last of those
serves: every row is saved through it, people and agents write through it while the last build
migrates, and every row is saved again through the last build. The two sets are compared, and the
facts of each row with the graph, which is read by itself. Because the server does not show each row, and each column of a row, to
everybody, the program also keeps a copy of the tables in the database until the migration is there.
It compares every column that both have, and the columns that repeat a fact with the graph. A saved
row is a fingerprint of each field. While it runs, no server deletes old runs of the command bar. The program prints one JSON object on each line. A line holds names of the program, of the
server's own fields and of the database's tables, ids, keys of issues, counts and times, and never a
text, a login or a path of the database.`
)

type keptInputs struct {
	serversInputs
	database, reader, domain string
	workers, batch, short    int
	later, stops             places
	deletes, ours            places
	server                   string
	repairs, masked, again   bool
	alone, after, longest    time.Duration
}

func (in *keptInputs) flags(fs *flag.FlagSet) {
	in.serversInputs.flags(fs, "the server of a build as <build>=<file>, in the order in which the copy meets them: the last one is the head, and the one before it serves while the head migrates (required, two times or more)")
	fs.StringVar(&in.database, "database-file", "", "a file with the address of the copy as postgres://..., whose login may set session_replication_role where -repairs-act is given (required)")
	fs.StringVar(&in.reader, "reader-file", "", "a file with the login of the person who reads the comments and the questions; without it the agents' token reads them")
	fs.StringVar(&in.domain, "domain", "measures.invalid", "the domain of the people who write")
	fs.IntVar(&in.workers, "workers", 16, "the requests at one time while the rows are saved")
	fs.IntVar(&in.batch, "batch", 2000, "the rows whose facts are read from the graph at one time")
	fs.BoolVar(&in.again, "own-short-answers", false, "an earlier run of this program made the short answers that the database holds, so they may stay")
	fs.IntVar(&in.short, "short-answers", 0, "ask for so many short answers, at least 3, and keep them too: such a run ends within one hour, after which the server removes them")
	fs.Var(&in.later, "later-fact", "a fact that the graph lacks for older rows until a later migration brings it, once for each, such as answer.act; it is compared before and after the migration, and not with the graph")
	fs.Var(&in.deletes, "main-deletes", "a table or a column that a migration of somebody else deletes with its values, as <table>[.<column>]=<migration>, where the migration is its file name without .up.sql, once for each; the run leaves it out and names it, and fails for every other deleted value that nobody compares")
	fs.Var(&in.ours, "our-migration", "with -main-deletes, each migration that this run is to judge, by its file name without .up.sql; -main-deletes names none of them, and each has to run")
	fs.StringVar(&in.server, "stops-on", "", "a file with the address of a database on a server of made-up rows, as postgres://...; then the program does nothing but show, each in a new database there, that the last build stops on each fault of -stop and names its row, and needs no -database-file")
	fs.Var(&in.stops, "stop", "the name of a fault on which the head has to stop, once for each: "+stopNames())
	fs.BoolVar(&in.repairs, "repairs-act", false, "the head repairs who acted for the person who answered: make one row of each fault by hand")
	fs.BoolVar(&in.masked, "masked", false, "the copy holds masked rows of production: stop unless the database's log keeps every row out")
	fs.DurationVar(&in.alone, "alone", 10*time.Second, "how long people and agents write before the head migrates, for their own times")
	fs.DurationVar(&in.after, "after", 3*time.Second, "how long they go on writing after it")
	fs.DurationVar(&in.longest, "longest", longestWait, "how long one of their requests may take beside the migration, and with -masked at most 2s")
}

const longestWait = 2 * time.Second

var (
	migrationName = regexp.MustCompile(`\A[0-9]{14}_[a-z0-9_]+\z`)
	deletedByMain = regexp.MustCompile(`\A([a-z_][a-z0-9_]*)(?:\.([a-z_][a-z0-9_]*))?=([0-9]{14}_[a-z0-9_]+)\z`)
)

func (in *keptInputs) byMain() ([]Deletion, error) {
	if (len(in.deletes) > 0) != (len(in.ours) > 0) {
		return nil, Refuse("-main-deletes and -our-migration are given together")
	}
	for _, name := range in.ours {
		if !migrationName.MatchString(name) {
			return nil, Refuse("-our-migration is the file name of a migration without .up.sql")
		}
	}
	var all []Deletion
	for _, entry := range in.deletes {
		parts := deletedByMain.FindStringSubmatch(entry)
		switch {
		case parts == nil:
			return nil, Refuse("-main-deletes is <table>[.<column>]=<migration>, without .up.sql")
		case comparesTable(parts[1]):
			return nil, Refuse("-main-deletes names a table that this run compares")
		case slices.Contains(in.ours, parts[3]):
			return nil, Refuse("-main-deletes names a migration that this run is to judge")
		}
		all = append(all, Deletion{parts[1], parts[2], parts[3]})
	}
	return all, nil
}

func (in *keptInputs) keep(log *Log, names map[string]bool) (*Keep, error) {
	if in.dir == "" {
		return nil, Refuse("-dir is required")
	}
	if in.workers < 1 || in.batch < 1 || in.short < 0 || in.short > 0 && in.short < 3 {
		return nil, Refuse("-workers and -batch are at least 1, and -short-answers is 0 or at least 3")
	}
	deletes, err := in.byMain()
	if err != nil {
		return nil, err
	}
	station, builds, err := in.station(log)
	if err != nil {
		return nil, err
	}
	if err := station.searching(); err != nil {
		return nil, err
	}
	if len(builds) < 2 {
		return nil, Refuse("-server is required two times or more")
	}
	address, err := contentOf("-database-file", in.database)
	if err != nil {
		return nil, err
	}
	if station.Database, err = pgx.ParseConfig(address); err != nil {
		return nil, Refuse("-database-file holds no address of a database")
	}
	for name, value := range map[string]string{"row_security": "off", "timezone": "UTC"} {
		station.Database.RuntimeParams[name] = value
	}
	marks := NewMarks()
	marks.Names = names
	keep := &Keep{
		Station: station, Builds: builds, Domain: in.domain, ShortAnswers: in.short, RepairsAct: in.repairs,
		Alone: in.alone, After: in.after, Settled: in.settle, Upkept: upkeptWithin, Longest: in.longest, Expected: Expected{Bare: true, Ours: in.again},
		Saver:       Saver{Marks: marks, Workers: in.workers, Batch: in.batch, Later: in.later},
		MainDeletes: deletes, Ours: in.ours,
	}
	if in.masked {
		if keep.Longest > longestWait {
			return nil, Refuse("-longest is at most 2s with -masked")
		}
		if err := encrypted(station.Database); err != nil {
			return nil, err
		}
		keep.Expected.Logs, keep.Expected.Follows = SilentServer, true
	}
	if in.reader != "" {
		if keep.Saver.Reader, err = contentOf("-reader-file", in.reader); err != nil {
			return nil, err
		}
	}
	return keep, nil
}

// RunKept is loadgen values-kept. names are the keys that it may print.
func RunKept(ctx context.Context, fs *flag.FlagSet, parse func(*flag.FlagSet, []string) error, names map[string]bool, args []string, out io.Writer) (err error) {
	log := NewLog(out, time.Now)
	defer func() { err = log.Whole(err) }()
	var in keptInputs
	in.flags(fs)
	if err := parse(fs, args); err != nil {
		return err
	}
	if in.server != "" {
		stopping, err := in.stopping(log)
		if err != nil {
			return err
		}
		return stopping.Run(ctx)
	}
	keep, err := in.keep(log, names)
	if err != nil {
		return err
	}
	return keep.Run(ctx)
}

func stopNames() string {
	var names []string
	for _, stop := range Stops() {
		names = append(names, string(stop.Name))
	}
	return strings.Join(names, "; ")
}

func (in *keptInputs) stopping(log *Log) (*Stopping, error) {
	if in.dir == "" || in.masked || len(in.stops) == 0 {
		return nil, Refuse("-stops-on needs -dir and -stop, and never works beside -masked")
	}
	station, builds, err := in.station(log)
	if err != nil {
		return nil, err
	}
	if err := station.searching(); err != nil {
		return nil, err
	}
	if len(builds) != 2 {
		return nil, Refuse("-stops-on takes two servers: the older one and the head")
	}
	stopping := &Stopping{Station: station, Older: builds[0], Head: builds[1], Domain: in.domain}
	for _, name := range in.stops {
		at := slices.IndexFunc(Stops(), func(stop Stop) bool { return string(stop.Name) == name })
		if at < 0 {
			return nil, Refuse("-stop names no fault that the program knows")
		}
		stopping.Stops = append(stopping.Stops, Stops()[at])
	}
	address, err := contentOf("-stops-on", in.server)
	if err != nil {
		return nil, err
	}
	if stopping.Admin, err = pgx.ParseConfig(address); err != nil {
		return nil, Refuse("-stops-on holds no address of a database")
	}
	return stopping, nil
}
