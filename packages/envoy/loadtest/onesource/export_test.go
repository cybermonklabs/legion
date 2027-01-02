package onesource

import (
	"context"
	"errors"
	"flag"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Pattern lets a test see which item each request of a list asks for.
var Pattern = pattern

// EveryStatement gives what the database has counted so far of each statement.
func EveryStatement(ctx context.Context, db *pgx.Conn) (map[string]Statement, error) {
	entries, err := everyCount(ctx, db)
	uses, _ := gained(nil, entries)
	all := map[string]Statement{}
	for id, use := range uses {
		all[id] = Statement{Use: use}
	}
	return all, err
}

// OptionsOf gives what loadgen one-source-lists hands to its run.
func OptionsOf(args ...string) (Options, error) {
	options, _, err := optionsAndExpected(args)
	return options, err
}

// ExpectedOf gives what loadgen one-source-lists expects of its clones.
func ExpectedOf(args ...string) (Expected, error) {
	_, expected, err := optionsAndExpected(args)
	return expected, err
}

func optionsAndExpected(args []string) (Options, Expected, error) {
	var in listsInputs
	fs := flag.NewFlagSet("one-source-lists", flag.ContinueOnError)
	in.flags(fs)
	if err := fs.Parse(args); err != nil {
		return Options{}, Expected{}, err
	}
	hours, err := stepHours(in.steps)
	if err != nil {
		return Options{}, Expected{}, err
	}
	err = in.checked()
	return in.options(hours), in.expected, err
}

// SeeOthers is what the requests of a route without a list send, and how many of them send nothing.
func SeeOthers(ctx context.Context, b *Bench, asked []Asked) (map[string]Seen, int, error) {
	return b.seeOthers(ctx, asked)
}

// LongFor is how long the load of an hour lasts.
var LongFor = longFor

// KnownSessions is the list whose route reads what ControlSubject reads as a statement.
const KnownSessions = knownSessions

// DrainedWithin is the wait for the queues of the search.
var DrainedWithin = drainedWithin

// Choose gives a station the items that it measures.
func Choose(s *Station, reader string, asked []Asked) {
	s.chosen = &Chosen{Reader: reader, Asked: asked}
}

// ChooseOn lets a station choose the items that it measures on a copy.
func ChooseOn(ctx context.Context, s *Station, db *pgx.Conn, client *Client) error {
	return s.choice(ctx, db, client)
}

// ChooseAt gives a station the items that it measures, and the moments that their lists take.
func ChooseAt(s *Station, reader string, times Times, asked []Asked) {
	s.chosen = &Chosen{Reader: reader, Times: times, Asked: asked}
}

// Parted are the lists that can be compared at this moment, and those that cannot.
var Parted = parted

// Comparable are the items that a station measures at this moment, and the lists that it leaves out.
func Comparable(s *Station, only ...Word) ([]Asked, []Item) { return s.comparable(only...) }

// AnswersOf gives a station the sessions whose answers it counts.
func AnswersOf(s *Station, times Times, sessions ...string) {
	s.chosen.Times, s.chosen.Sessions = times, sessions
}

// WithAnswers gives the sessions that have the most answers.
func WithAnswers(ctx context.Context, db *pgx.Conn, times Times) ([]string, error) {
	return withAnswers(ctx, db, times)
}

// PaceOf is how often and with what an hour asks for this list.
func PaceOf(s *Station, name Word, client *Client) Pace {
	all := s.paces(&known{asked: s.chosen.Asked}, client, nil, nil, nil, Pacing{})
	return all[slices.IndexFunc(all, func(p Pace) bool { return p.Name == name })]
}

// PicksOf gives the form in which a record keeps the items, and ChosenBy the items of a record.
func PicksOf(c *Chosen) (*Picks, error) { return c.picks() }

// ChosenBy finds the items of a record on a clone.
func ChosenBy(ctx context.Context, p *Picks, db *pgx.Conn) (*Chosen, error) { return p.chosen(ctx, db) }

// AsKept gives a record as the next pod reads it.
func AsKept(record Record) (kept Record, err error) {
	for i, half := range record {
		if half == nil {
			continue
		}
		raw, err := encode(half)
		if err != nil {
			return kept, err
		}
		if kept[i], err = decode(raw); err != nil {
			return kept, err
		}
	}
	return kept, nil
}

// Worked is the time that PostgreSQL's own processes have used so far, in seconds.
func Worked(ctx context.Context, db *pgx.Conn) *float64 { return worked(ctx, db) }

// Unanswered is a fault that another answer can end.
func Unanswered(err error) error { return unanswered{err} }

// CanBeAnswered says whether another answer can end this fault.
func CanBeAnswered(err error) bool { return errors.As(err, new(unanswered)) }

// ListenWhile listens for as long as during runs, and so to everything that it sends.
func ListenWhile(b *Bench, during func() error) error { return b.listen(during) }

// EachRow is what one request takes for each row that it returns.
func EachRow(r Request, before, after float64) Request { return r.each(before, after) }

// WorkedIn is the time of PostgreSQL's own processes in these hours.
var WorkedIn = workedIn

// CalmFor is how long the server has to be silent.
const CalmFor = calmFor

// HoldFor makes the proxy hold each statement of one request for that long.
func HoldFor(tap *Tap, held time.Duration) {
	tap.mu.Lock()
	defer tap.mu.Unlock()
	tap.held = held
}

// TextsOf are the texts of what a server sent.
func TextsOf(sent []Sent) (texts []string) {
	for _, one := range sent {
		texts = append(texts, one.text)
	}
	return texts
}

// SaysTheSame says whether a server that sent this text sent the statement that the database counts.
func SaysTheSame(sent, counted string) bool { return withoutValues(sent) == withoutValues(counted) }

// MiddleUse gives for each statement the middle of what these runs took.
var MiddleUse = middleUse

// OfAnother gives the values of a statement of one run as the same statement of another run sends them.
func OfAnother(was, id string, values ...[]byte) (names bool, others [][]byte) {
	sent := Sent{values: values}
	return sent.names(was), sent.instead(was, id).values
}

// Restarts is how often a server starts anew before a list counts as answered from its memory.
const Restarts = restarts

// TakenTogether gives the pages and the time of one request.
func TakenTogether(taken Taken) (pages, work float64) { return taken.pages(), taken.work() }

// NamesOneRun says whether a statement with these values names one short answer.
func NamesOneRun(types []uint32, values ...[]byte) bool {
	return Sent{types: types, values: values}.ofOneRun()
}

// Apart names the facts that are not the same in both.
func Apart(a, b map[string]string, without ...string) []string { return apart(a, b, without) }

// Stream reads a short answer to its end as one of the acts.
func Stream(ctx context.Context, a *Acts, who, id string) error { return a.stream(ctx, who, id) }

// Lost gives the values that a change deletes from the rows and that the graph does not have.
func Lost(ctx context.Context, k *Keep, change func()) ([]Difference, error) {
	stored, err := k.stored(ctx)
	if err != nil {
		return nil, err
	}
	change()
	return k.deleted(ctx, stored)
}

// AgainstGraph gives the rows of a kind whose columns say something else than the graph.
func AgainstGraph(ctx context.Context, k *Keep, db *pgx.Conn, kind Word) ([]Difference, error) {
	differ, _, err := k.againstGraph(ctx, db, kind, "public."+tableOf[kind], k.Saver.Later, nil)
	return differ, err
}

// TablesOf gives what the check has to say about the tables after a change.
func TablesOf(ctx context.Context, k *Keep, changed []string, change func()) ([]Word, error) {
	if err := k.copyTables(ctx); err != nil {
		return nil, err
	}
	change()
	v := &verdict{log: k.Log}
	err := k.tables(ctx, v, changed)
	if err == nil {
		k.leftOut(v)
	}
	return v.wrong, err
}

// WentEarly gives what the check has to say about the rows of the start after a change.
func WentEarly(ctx context.Context, k *Keep, change func()) ([]Word, error) {
	if err := k.noted(ctx); err != nil {
		return nil, err
	}
	change()
	v := &verdict{log: k.Log}
	err := k.still(ctx, v)
	return v.wrong, err
}

// AnswerOf is a short answer that a stream gives, and RunOf says which.
func AnswerOf(run string) Target { return Target{run: run} }

// RunOf says which short answer a stream gives.
func RunOf(t Target) string { return t.run }

// FollowsInTurn is one round after the other of a session that follows a question and leaves it.
func FollowsInTurn(a *Acts) func(ctx context.Context) error { return a.followsInTurn() }

// WrongActs gives what the check has to say about the acts beside a migration.
func WrongActs(k *Keep, acts []Act, began, ended time.Time) []Word {
	v := &verdict{log: k.Log}
	k.beside(v, acts, began, ended)
	return v.wrong
}

// WrongAnswers gives what the check has to say about the answers that were given beside a migration.
func WrongAnswers(ctx context.Context, k *Keep, given map[string]Given) ([]Word, error) {
	v := &verdict{log: k.Log}
	err := k.answered(ctx, v, k.Saver.Client, "a person", given)
	return v.wrong, err
}

// BesideActs are the acts that have to meet the migration.
var BesideActs = besideActs

// ComparedAndNamed says whether these words are an error that the migration raises itself and that names one of the rows.
func ComparedAndNamed(said string, names ...string) bool { return comparedAndNamed(said, names...) }

// Say writes these differences as the program does.
func Say(k *Keep, differ []Difference) { k.differences("rows", aComment, "head", len(differ), differ) }

// HoldTheCleaning gives the function that ends the hold.
func HoldTheCleaning(ctx context.Context, k *Keep) (func(), error) { return k.holdTheCleaning(ctx) }

// Printed is the name of a field in the log.
func Printed(m *Marks, path string) string { return string(m.printed(path)) }

// WrongOf gives what the check has to say about two sets of rows, its control included.
func WrongOf(k *Keep, first, second map[Word]*Saving) ([]Word, error) {
	v := &verdict{log: k.Log}
	k.judge(v, first, second)
	err := k.control(v, first, second)
	return v.wrong, err
}

// MarksOf gives the marks of a row, and none where it is no JSON.
func MarksOf(m *Marks, raw string) []mark {
	marks, _ := m.Fields([]byte(raw))
	return marks
}

// NewerPace is the pace at which an hour asks for a newer short answer.
func NewerPace(n Newer, shop *Shop, direct *Direct) Pace {
	lend := make(lending, 1)
	lend <- direct
	return n.pace(shop, lend, time.Second)
}

// WhileItGoes does something while a short answer goes on.
func WhileItGoes(ctx context.Context, n Newer, shop *Shop, direct *Direct, do func(run string) error) error {
	return (&opened{Bench: &Bench{Direct: direct}, shop: shop}).whileItGoes(ctx, n, do)
}

// Holding makes as many short answers stand as the pass over them has to find, and counts them.
func Holding(ctx context.Context, db *pgx.Conn, shop *Shop, answers int64) (int64, error) {
	return (&opened{Bench: &Bench{DB: db}, shop: shop}).holding(ctx, answers)
}

// OfOneRun tells a statement that names a short answer.
func OfOneRun(s Sent) bool { return s.ofOneRun() }

// WrittenOn gives the issues on which the writes of two passes ran.
func WrittenOn(before, after []Item) []Written { return writtenOn(before, after) }

// Begun starts a load and says how long it took to get ready, or that it did not.
func Begun(ctx context.Context, s *Station, load Load, pacing Pacing) (Hour, error) {
	_, _, ready, err := s.begun(ctx, load, "one", "", pacing)
	return ready, err
}

// Freed ends what runs for longer than after.
func Freed(ctx context.Context, db *pgx.Conn, after time.Duration) (int64, error) {
	return freed(ctx, db, after)
}

// WriteInTurn makes a write ready as it is beside the load.
func WriteInTurn(ctx context.Context, shop *Shop, write Write) (Timed, error) {
	return shop.beside(ctx, write)
}

// Smaller gives both sizes where the first of the places is clearly smaller than the largest.
func Smaller(p Places) *Met { return p.smaller() }

// SharesIn gives the share of each pass in an hour, and the numbers that a limit judges beside it.
func SharesIn(b *Beside, uses map[string]Use, long time.Duration) (map[string]float64, []Number) {
	numbers, _, _, shares := b.numbers(nil, uses, long)
	return shares, numbers
}

// Together is the one request that several make.
var Together = together

// Entry is what the database counted of a statement for one login since a moment.
type Entry struct {
	ID, Of string
	Since  int64
	Use    Use
}

// Gained is what each statement gained between two readings of the counters, and what the database forgot.
func Gained(before, after []Entry) (map[string]Use, []string) {
	entries := func(all []Entry) map[entry]counter {
		out := map[entry]counter{}
		for _, one := range all {
			out[entry{one.ID, one.Of}] = counter{one.Use, time.Unix(one.Since, 0)}
		}
		return out
	}
	return gained(entries(before), entries(after))
}

// WhyGone says by what a column that goes is compared, or why it is not.
func WhyGone(table, column string) Word {
	why, _ := goneWith(goneColumn{table: table, column: column})
	return why
}

// WrongRun gives what the check has to say about a migration beside acts that broke off.
func WrongRun(k *Keep, acts *Acts) []Word {
	v := &verdict{log: k.Log}
	k.broke(v, acts)
	return v.wrong
}

// GiveAnswer gives an answer as one of the acts.
func GiveAnswer(ctx context.Context, a *Acts, id, selected string, agent bool) error {
	return a.answer(ctx, id, selected, agent)
}

// Breaks runs a loop of the acts that always fails, until do has ended.
func Breaks(ctx context.Context, a *Acts, do func() error) error {
	_, _, err := a.repeat(ctx, []func(context.Context) error{func(context.Context) error { return Refuse("it broke") }}, 0, 0, do)
	return err
}

// OfReads is the group of the items that only read.
const OfReads = ofReads

// The reasons for which an item reads more.
const (
	MorePages = morePages
	OnAverage = onAverage
	OfOnePlan = ofOnePlan
	OfOneSet  = ofOneSet
	NotTold   = notTold
	OfUnseen  = ofOneUnseen
)

// NewTurn makes an item whose rounds a test gives: the time and the pages of each run of a round.
func NewTurn(subject string, group int, round func(runs int) (took, pages float64)) *Turn {
	return &Turn{item: Item{Subject: subject, Item: "#1"}, group: group, plans: map[string]Plan{}, run: func(_ context.Context, _ *Turn, runs int) (part, error) {
		took, pages := round(runs)
		return part{took: slices.Repeat([]float64{took}, runs), pages: slices.Repeat([]float64{pages}, runs), requests: slices.Repeat([]float64{took}, runs)}, nil
	}}
}

// KnownBy gives a turn the plans that its first calls showed.
func KnownBy(turn *Turn, plans map[string]Plan) *Turn {
	turn.plans = plans
	return turn
}

// AsWrite makes the item of a turn a write whose whole request takes ms, whatever its statements take.
func AsWrite(turn *Turn, ms float64) *Turn {
	run := turn.run
	turn.item.Write, turn.run = true, func(ctx context.Context, turn *Turn, runs int) (part, error) {
		one, err := run(ctx, turn, runs)
		one.requests = slices.Repeat([]float64{ms}, runs)
		return one, err
	}
	return turn
}

// SayBuilt prints what the log of a worker says of each index that it built.
func SayBuilt(log *Log, said string) { log.built(linesWith(strings.NewReader(said), indexBuilt)) }

// AtBest says what the fixed calculation of a machine has taken at its best.
func AtBest(m *Machine, best float64) { m.best = best }

func (s *Station) CalmForTest() *Machine { return s.calm() }

// Column reads the one column of a query.
func Column(ctx context.Context, db *pgx.Conn, sql string) ([]string, error) {
	return column(ctx, db, sql)
}

// OtherThan names the statistics that are not those of a kept set.
func OtherThan(ctx context.Context, db *pgx.Conn, set int) ([]string, error) {
	return otherThan(ctx, db, set)
}

// PutSent gives a turn the statements that the server sent for it.
func PutSent(turn *Turn, sent []Sent, plans map[string]Plan) {
	turn.sent, turn.item.Plans = sent, plans
}

// AtStart says of each statement that runs another plan what it would run with the statistics of the start.
func AtStart(verdicts []Verdict, items []Item) { plansAtStart(verdicts, items) }

// SearchesOwedIn is SearchesOwed for whole logs.
func SearchesOwedIn(logs []string, looked, now time.Time) []string {
	lines := make([][][]byte, len(logs))
	for i, log := range logs {
		lines[i] = linesWith(strings.NewReader(log), searchIndexes)
	}
	return SearchesOwed(lines, looked, now)
}

// WithSpeed runs an hour between two fixed calculations.
func WithSpeed(ctx context.Context, log *Log, config *pgx.ConnConfig, run func() (Hour, error)) (Hour, error) {
	return withSpeed(ctx, log, config, run)
}

// PutAt names the item of a turn.
func PutAt(turn *Turn, item string, stands ...Stand) { turn.item.Item, turn.item.Stands = item, stands }

// Owed says what a build leaves to its worker.
func Owed(ctx context.Context, db *pgx.Conn) ([]string, error) { return owed(ctx, db) }

// FirstBuild runs the migrations of an earlier build, and SettleBuild then lets its worker do what it owes.
func FirstBuild(ctx context.Context, k *Keep, build Build) error { return k.first(ctx, build) }

// Running looks at what the migrate step of a build runs until it is stopped.
func Running(ctx context.Context, s *Station, build Build) (stop func()) {
	return s.running(ctx, build)
}

// SettleBuild starts the worker of a build that leaves work to it and waits for that work.
func SettleBuild(ctx context.Context, k *Keep, build Build) error { return k.settle(ctx, build) }

// EndedBy gives an hour what ended it.
func EndedBy(ctx context.Context, h *Hour, what Word, failed error) { h.endedBy(ctx, what, failed) }

// Finished ends the load of an hour and gives the hour what its judge says.
func Finished(ctx context.Context, h *Hour, log *Log, load Load) { h.finished(ctx, log, load, nil) }

func (s *Station) ToOwn(base string) *Client { return s.toOwn(base) }

// StationOf gives the measuring as loadgen one-source-lists makes it.
func StationOf(args ...string) (*Station, error) {
	var in listsInputs
	fs := flag.NewFlagSet("one-source-lists", flag.ContinueOnError)
	in.flags(fs)
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	return in.measuring(nil, nil)
}

// ThereOf gives the rig of a run in the cluster as loadgen one-source-lists makes it.
func ThereOf(args ...string) (*There, error) {
	var in listsInputs
	fs := flag.NewFlagSet("one-source-lists", flag.ContinueOnError)
	in.flags(fs)
	if err := errors.Join(fs.Parse(args), in.checked()); err != nil {
		return nil, err
	}
	return in.there(nil, nil, Also{})
}

// MostRows gives the most rows of a table that one step of a plan reads.
func MostRows(plan Plan, table string) float64 { return plan.mostRows(table) }
