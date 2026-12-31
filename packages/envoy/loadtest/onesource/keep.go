package onesource

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Keep is one run of the check c-values-kept: it shows that a migration loses no value.
type Keep struct {
	*Station
	Saver        Saver
	Builds       []Build
	Expected     Expected
	Domain       string
	ShortAnswers int
	RepairsAct   bool
	Alone, After time.Duration
	Settled      time.Duration
	Longest      time.Duration
}

const shortAnswersStay = time.Hour

type verdict struct {
	log   *Log
	wrong []Word
}

func (v *verdict) want(good bool, what Word) {
	if !good {
		v.wrong = append(v.wrong, what)
		v.log.Say("not as the check wants", Name("why", what))
	}
}

const (
	rowsNamed = 40
	wantRun   = "the values are not all kept"
)

// Run is the whole check, but for the cases on which the migration stops and the read on production.
func (k *Keep) Run(ctx context.Context) (err error) {
	began := time.Now()
	if len(k.Builds) < 2 {
		return Refuse("a run needs an older build and the head")
	}
	if err := onDatabase(ctx, k.Database, func(db *pgx.Conn) error { return k.Expected.Ready(ctx, k.Log, db) }); err != nil {
		return err
	}
	older, head := k.Builds[len(k.Builds)-2], k.Builds[len(k.Builds)-1]
	for _, build := range k.Builds[:len(k.Builds)-1] {
		k.Log.Say("a build migrates first", Name("build", Word(build)))
		if err := k.Migrate(ctx, build); err != nil {
			return err
		}
		if err := k.settle(ctx, build); err != nil {
			return err
		}
	}
	serving, err := k.serve(ctx, older)
	if err != nil {
		return err
	}
	defer func() {
		if serving != nil {
			err = errors.Join(err, serving.Stop())
		}
	}()
	acts, seeded, err := k.seed(ctx, serving)
	if err != nil {
		return Fail("the rows of the first step", err)
	}
	shorts := time.Now()
	if k.ShortAnswers > 0 {
		if err := acts.ShortAnswers(ctx, k.ShortAnswers); err != nil {
			return Fail("the short answers", err)
		}
	}
	if k.RepairsAct {
		if err := k.fault(ctx, seeded); err != nil {
			return err
		}
	}
	v := &verdict{log: k.Log}
	first, err := k.save(ctx, older, serving, acts, nil)
	if err != nil {
		return err
	}
	if k.RepairsAct {
		for _, id := range []string{seeded.ByAgent, seeded.Again} {
			v.want(names(first[aQuestion].Differ, id, factAct), "the program does not see a fault that was made by hand")
		}
	}
	stored, err := k.stored(ctx)
	if err != nil {
		return err
	}
	if err := k.migrate(ctx, v, acts, head); err != nil {
		return err
	}
	if err := serving.Stop(); err != nil {
		return err
	}
	if serving, err = k.serve(ctx, head); err != nil {
		return err
	}
	second, err := k.save(ctx, head, serving, acts, first)
	if err != nil {
		return err
	}
	k.judge(v, first, second)
	lost, err := k.deleted(ctx, stored)
	if err != nil {
		return err
	}
	v.want(len(lost) == 0, "a deleted value is nowhere in the graph")
	if err := k.control(v, first, second); err != nil {
		return err
	}
	if k.ShortAnswers > 0 {
		v.want(time.Since(shorts) < shortAnswersStay, "the short answers were older than the hour after which the server removes them")
	}
	k.Log.Say("the result", Yes("kept", len(v.wrong) == 0), Count("faults", len(v.wrong)), Millis("took", time.Since(began)))
	if len(v.wrong) > 0 {
		return Refuse(wantRun)
	}
	return nil
}

func (k *Keep) serve(ctx context.Context, build Build) (*Serving, error) {
	serving, err := k.Station.Serve(ctx, build, "all", k.dsn())
	if err != nil {
		return nil, err
	}
	k.Log.Say("a server runs", Name("build", Word(build)))
	return serving, nil
}

func (k *Keep) settle(ctx context.Context, build Build) error {
	return onDatabase(ctx, k.Database, func(db *pgx.Conn) error {
		copies, err := column(ctx, db, `select 'yes' where to_regclass('public.moved_posts_copy') is not null`)
		if err != nil {
			return Fail("the copying of the old messages", err)
		}
		if len(copies) == 0 {
			return nil
		}
		serving, err := k.serve(ctx, build)
		if err != nil {
			return err
		}
		began := time.Now()
		err = Settle(ctx, k.Log, db, k.Settled)
		k.Log.Say("the old messages are copied", Millis("took", time.Since(began)))
		return errors.Join(err, serving.Stop())
	})
}

func (k *Keep) seed(ctx context.Context, serving *Serving) (acts *Acts, seeded Seeded, err error) {
	client := NewClient(serving.Base, k.Agent, k.people())
	err = onDatabase(ctx, k.Database, func(db *pgx.Conn) error {
		if acts, err = OpenActs(ctx, db, client, k.Domain); err != nil {
			return err
		}
		seeded, err = acts.Seed(ctx)
		return err
	})
	if err != nil {
		return nil, seeded, err
	}
	k.Log.Say("the rows of the first step are there", ID("project", acts.Project), Count("bytes_of_the_address", acts.LongBytes), ID("answered_for_a_person", seeded.ByAgent), ID("answered_again", seeded.Again))
	return acts, seeded, nil
}

func (k *Keep) fault(ctx context.Context, seeded Seeded) error {
	return onDatabase(ctx, k.Database, func(db *pgx.Conn) error {
		for _, one := range []struct{ statement, id string }{
			{`delete from public.graph_tuples where from_kind = 'ask' and from_id = $1 and kind = 'answer_act'`, seeded.ByAgent},
			{`delete from public.graph_tuples where from_kind = 'ask' and from_id = $1 and kind = 'answer_act' and not asserted`, seeded.Again},
			{`insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				select 'ask', $1, 'answer_act', 'value', '{"session": "values-kept-answers"}', at, who, 0, true from public.graph_tuples t
				where from_kind = 'ask' and from_id = $1 and kind = 'answered_at'
					and not exists (select from public.graph_tuples a where a.from_kind = 'ask' and a.from_id = $1 and a.kind = 'answer_act') order by seq limit 1`, seeded.Again},
		} {
			if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, one.statement, one.id)
				return err
			}); err != nil {
				return Fail("the faults that the migration repairs", err)
			}
		}
		return nil
	})
}

func (k *Keep) kinds() []Word {
	kinds := []Word{aComment, aQuestion, aQueuedRun}
	if k.ShortAnswers > 0 {
		kinds = append(kinds, aShortAnswer)
	}
	return kinds
}

func (k *Keep) save(ctx context.Context, build Build, serving *Serving, acts *Acts, first map[Word]*Saving) (map[Word]*Saving, error) {
	saver := k.Saver
	saver.Client, saver.Database, saver.Log = NewClient(serving.Base, k.Agent, k.people()), k.Database, k.Log
	saver.Tokens = map[string]string{acts.Person: acts.Token}
	out := map[Word]*Saving{}
	for _, kind := range k.kinds() {
		began := time.Now()
		var keep Rows
		if first != nil {
			keep = first[kind].Rows
		}
		saving, err := saver.Save(ctx, kind, keep)
		if err != nil {
			return nil, err
		}
		for _, id := range acts.Changed {
			delete(saving.Rows, id)
		}
		out[kind] = saving
		k.Log.Say("a kind is saved", Name("kind", kind), Name("build", Word(build)), Count("rows", len(saving.Rows)), Count("shown", saving.Read), Millis("took", time.Since(began)))
		for _, code := range slices.Sorted(maps.Keys(saving.Refused)) {
			k.Log.Say("the server shows some rows to nobody", Name("kind", kind), Name("answer", Word(code)), Count("rows", saving.Refused[code]))
		}
		k.differences("rows against the graph", kind, build, saving.Read, saving.Differ)
	}
	return out, nil
}

func (k *Keep) differences(what, kind Word, build Build, of int, differ []Difference) {
	k.Log.Say(what, Name("kind", kind), Name("build", Word(build)), Count("rows", of), Count("differ", len(differ)))
	fields := map[string]int{}
	for _, one := range differ {
		for _, field := range one.Fields {
			fields[field]++
		}
	}
	for _, field := range slices.Sorted(maps.Keys(fields)) {
		k.Log.Say("a field that differs", Name("kind", kind), Name("field", k.Saver.Marks.printed(field)), Count("rows", fields[field]))
	}
	for _, one := range differ[:min(rowsNamed, len(differ))] {
		var all []string
		for _, field := range one.Fields {
			all = append(all, string(k.Saver.Marks.printed(field)))
		}
		k.Log.Say("a row that differs", Name("kind", kind), ID("id", one.ID), Name("fields", Word(strings.Join(all, " "))))
	}
}

func names(differ []Difference, id, field string) bool {
	return slices.ContainsFunc(differ, func(one Difference) bool { return one.ID == id && slices.Contains(one.Fields, field) })
}

func (k *Keep) migrate(ctx context.Context, v *verdict, acts *Acts, head Build) error {
	before := len(acts.Done())
	watched, err := Watch(ctx, k.Database)
	if err != nil {
		return err
	}
	began, ended, err := acts.Beside(ctx, k.Alone, k.After, func() error { return k.Migrate(ctx, head) })
	seen, watching := watched()
	if err := errors.Join(err, watching); err != nil {
		return Fail("the migration", err)
	}
	k.Log.Say("the head has migrated", Name("build", Word(head)), Millis("took", ended.Sub(began)), Count("migrations", len(seen.Versions)), Count("looks", seen.Looks))
	last := began
	for _, version := range seen.Versions {
		k.Log.Say("a migration", Count("version", version.Version), Millis("took", version.Seen.Sub(last)))
		last = version.Seen
	}
	for _, held := range seen.Held {
		k.Log.Say("the strongest lock of the migration", Name("table", Word(held.Table)), Name("mode", Word(held.Mode)), Millis("for", held.For))
	}
	for _, blocked := range []struct {
		what Word
		Blocked
	}{{"the longest wait for a lock of the migration", seen.Behind}, {"the longest wait of the migration for a lock", seen.Itself}} {
		k.Log.Say(blocked.what, Millis("for", blocked.For), Name("at", Word(blocked.Table)))
	}
	for _, one := range WaitedFor(acts.Done()[before:], began, ended) {
		fields := []Field{Name("act", one.Name), Count("inside", one.Inside), Count("outside", one.Outside), Count("failed", one.Failed), Millis("longest_inside", one.LongestIn), Millis("longest_outside", one.LongestOut)}
		if one.Why != nil {
			fields = append(fields, Failure("first_failure", one.Why))
		}
		k.Log.Say("an act through the older build", fields...)
		v.want(one.Failed == 0, "an act through the older build failed")
		v.want(one.LongestIn <= k.Longest, "an act through the older build waited for longer than it may")
	}
	v.want(len(seen.Versions) > 0, "the head brought no migration")
	return nil
}

func (k *Keep) judge(v *verdict, first, second map[Word]*Saving) {
	for _, kind := range k.kinds() {
		differ := k.Saver.Marks.Compare(kind, first[kind].Rows, second[kind].Rows)
		k.differences("rows before and after the migration", kind, k.Builds[len(k.Builds)-1], len(first[kind].Rows), differ)
		v.want(first[kind].Read > 0, "the server showed no row of a kind")
		v.want(len(differ) == 0, "a row is another one after the migration")
		v.want(len(second[kind].Differ) == 0, "a fact by the server is another one than by the graph")
	}
}

func (k *Keep) control(v *verdict, first, second map[Word]*Saving) error {
	for kind, path := range map[Word]string{aComment: "comment.author.id", aQuestion: "ask.state"} {
		rows, id := first[kind].Rows, ""
		before := map[string]bool{}
		for _, one := range k.Saver.Marks.Compare(kind, rows, second[kind].Rows) {
			before[one.ID] = true
		}
		for _, one := range slices.Sorted(maps.Keys(rows)) {
			if before[one] {
				continue
			}
			if changed, err := k.Saver.Marks.changed(rows[one], path); err != nil {
				return err
			} else if changed != nil {
				rows, id = maps.Clone(rows), one
				rows[one] = changed
				break
			}
		}
		if id == "" {
			v.want(false, "no row is left for the control")
			continue
		}
		var more []Difference
		for _, one := range k.Saver.Marks.Compare(kind, rows, second[kind].Rows) {
			if !before[one.ID] {
				more = append(more, one)
			}
		}
		named := len(more) == 1 && more[0].ID == id && slices.Contains(more[0].Fields, path)
		k.Log.Say("the control", Name("kind", kind), ID("changed", id), Name("field", Word(path)), Count("named", len(more)), Yes("as_wanted", named))
		v.want(named, "the comparison does not name the row that the control changed, and it alone")
	}
	return nil
}
