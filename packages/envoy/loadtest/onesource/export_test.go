package onesource

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Pattern lets a test see which item each request of a list asks for.
var Pattern = pattern

// LongFor is how long the load of an hour lasts.
var LongFor = longFor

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

// Smaller gives both sizes where the first of the places is clearly smaller than the largest.
func Smaller(p Places) *Met { return p.smaller() }

// SharesIn gives the share of each pass in an hour, and the numbers that a limit judges beside it.
func SharesIn(b *Beside, uses map[string]Use, long time.Duration) (map[string]float64, []Number) {
	numbers, _, _, shares := b.numbers(nil, uses, long)
	return shares, numbers
}
