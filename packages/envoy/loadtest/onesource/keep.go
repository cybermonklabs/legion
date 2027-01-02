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
	Upkept       time.Duration
	Longest      time.Duration
	MainDeletes  []Deletion
	Ours         []string

	unkept bool
	owed   int
}

const shortAnswersStay = time.Hour

type verdict struct {
	log     *Log
	wrong   []Word
	leftOut []int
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
	for _, fact := range k.Saver.Later {
		if !slices.Contains(comparedFacts, fact) {
			return Refuse("-later-fact names no fact that the program compares")
		}
		k.Log.Say("left out of each comparison with the graph", Name("fact", Word(fact)))
	}
	if err := onDatabase(ctx, k.Database, func(db *pgx.Conn) error { return k.Expected.Ready(ctx, k.Log, db) }); err != nil {
		return err
	}
	if err := onDatabase(ctx, k.Database, func(db *pgx.Conn) error { return k.Restored.Shut(ctx, k.Log, db) }); err != nil {
		return err
	}
	k.Log.Say("what this run makes by itself", Yes("faults_that_the_head_repairs", k.RepairsAct), Count("short_answers", k.ShortAnswers))
	if k.ShortAnswers == 0 {
		k.Log.Say("a kind is compared by its tables alone, since no server shows its rows in this run", Name("kind", aShortAnswer))
	}
	free, err := k.holdTheCleaning(ctx)
	if err != nil {
		return err
	}
	defer free()
	older, head := k.Builds[len(k.Builds)-2], k.Builds[len(k.Builds)-1]
	if err := k.noted(ctx); err != nil {
		return err
	}
	for _, build := range k.Builds[:len(k.Builds)-1] {
		if err := k.first(ctx, build); err != nil {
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
	if err := k.still(ctx, v); err != nil {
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
	if err := k.copyTables(ctx); err != nil {
		return err
	}
	if err := k.migrate(ctx, v, acts, head); err != nil {
		return err
	}
	if err := serving.Stop(); err != nil {
		return err
	}
	if err := errors.Join(k.tables(ctx, v, acts.Changed[:]), k.dropCopies(ctx)); err != nil {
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
	if err := k.answered(ctx, v, NewClient(serving.Base, k.Agent, k.people()), acts.Person, acts.Answered()); err != nil {
		return err
	}
	lost, err := k.deleted(ctx, stored)
	if err != nil {
		return err
	}
	v.want(len(lost) == 0, "a value of before the migration is nowhere in the graph")
	if err := k.control(v, first, second); err != nil {
		return err
	}
	if k.ShortAnswers > 0 {
		v.want(time.Since(shorts) < shortAnswersStay, "the short answers were older than the hour after which the server removes them")
	}
	k.leftOut(v)
	k.Log.Say("the result", Yes("kept", len(v.wrong) == 0), Count("faults", len(v.wrong)), Count("left_out", len(k.MainDeletes)), Yes("the_servers_kept_the_search_up", !k.unkept), Count("comments_without_a_node_yet", k.owed), Millis("took", time.Since(began)))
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

func (k *Keep) first(ctx context.Context, build Build) error {
	if err := Followed(ctx, k.Log, k.Database, k.Expected.Follows); err != nil {
		return err
	}
	k.Log.Say("a build migrates first", Name("build", Word(build)))
	watched, err := WatchVersions(ctx, k.Database)
	if err != nil {
		return err
	}
	began := time.Now()
	err = k.Migrate(ctx, build)
	seen, watching := watched()
	if err != nil {
		return err
	}
	k.Log.Say("the build has migrated", Name("build", Word(build)), Millis("took", time.Since(began)), Count("migrations", len(seen.Versions)), Yes("watched_to_its_end", watching == nil))
	for _, version := range seen.Versions {
		k.Log.Say("a migration of an earlier build", Name("build", Word(build)), Count("version", version.Version), Millis("took", version.Seen.Sub(began)))
		began = version.Seen
	}
	return nil
}

func (k *Keep) settle(ctx context.Context, build Build) error {
	return onDatabase(ctx, k.Database, func(db *pgx.Conn) error {
		owes, err := owed(ctx, db)
		if err != nil {
			return err
		}
		if len(owes) == 0 {
			_, err := Upkept(ctx, k.Log, db, 0, 0)
			return err
		}
		k.Log.Say("a build leaves work to its worker, for which the next one waits", Name("build", Word(build)), Name("work", Word(strings.Join(owes, ", "))))
		serving, err := k.serve(ctx, build)
		if err != nil {
			return err
		}
		began := time.Now()
		if slices.Contains(owes, owesEvents) {
			err = Delivered(ctx, k.Log, db, builtStill, deliveredEvery)
		}
		if err == nil && slices.Contains(owes, owesCopies) {
			err = Settle(ctx, k.Log, db, k.Settled, settledEvery)
		}
		if err == nil && slices.Contains(owes, owesIndexes) {
			err = Built(ctx, k.Log, db, builtStill, settledEvery, nil)
		}
		if err == nil {
			err = k.upkept(ctx, db)
		}
		k.Log.Say("the worker of the build has done it", Yes("whole", err == nil), Millis("took", time.Since(began)))
		return errors.Join(err, serving.Stop())
	})
}

func (k *Keep) upkept(ctx context.Context, db *pgx.Conn) error {
	within := k.Upkept
	if k.unkept {
		within = 0
	}
	whole, err := Upkept(ctx, k.Log, db, within, min(within, searchedEvery))
	k.unkept = k.unkept || !whole
	return err
}

const (
	owesEvents  = deliveryStep
	owesCopies  = "the copying of the old messages"
	owesIndexes = "the building of indexes"
)

func owed(ctx context.Context, db *pgx.Conn) ([]string, error) {
	there, err := column(ctx, db, `select name from unnest(array['moved_posts_copy', 'index_build_declarations']) name where to_regclass('public.' || name) is not null`)
	if err != nil {
		return nil, Fail("what a build leaves to its worker", err)
	}
	var owes []string
	events, err := seeding(ctx, db)
	if err != nil {
		return nil, Fail(owesEvents, err)
	}
	if events {
		owes = append(owes, owesEvents)
	}
	upkeep, err := upkeepOf(ctx, db)
	if err != nil {
		return nil, err
	}
	if !upkeep.whole() {
		owes = append(owes, owesUpkeep)
	}
	if slices.Contains(there, "moved_posts_copy") {
		owes = append(owes, owesCopies)
	}
	if slices.Contains(there, "index_build_declarations") {
		missing, err := column(ctx, db, notBuilt, []string{""})
		if err != nil {
			return nil, Fail(owesIndexes, err)
		}
		if len(missing) > 0 {
			owes = append(owes, owesIndexes)
		}
	}
	return owes, nil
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
	k.Log.Say("the rows of the first step are there", ID("project", acts.Project), Count("bytes_of_the_address", acts.LongBytes), ID("answered_for_a_person", seeded.ByAgent), ID("answered_again", seeded.Again),
		ID("quotes_a_passage", acts.Quotes), ID("stands_in_a_block", acts.InBlock))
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

var everyKind = []Word{aComment, aQuestion, aQueuedRun, aShortAnswer}

func (k *Keep) kinds() []Word {
	if k.ShortAnswers > 0 {
		return everyKind
	}
	return everyKind[:len(everyKind)-1]
}

func (k *Keep) save(ctx context.Context, build Build, serving *Serving, acts *Acts, first map[Word]*Saving) (map[Word]*Saving, error) {
	if err := onDatabase(ctx, k.Database, func(db *pgx.Conn) error {
		return Indexed(ctx, k.Log, db, IndexWait{Still: indexedStill, Most: indexedMost, Every: searchedEvery})
	}); err != nil {
		return nil, err
	}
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
		k.differences("rows that the server failed to show", kind, build, len(saving.Rows), saving.Failed)
		k.differences("rows against the graph", kind, build, saving.Read, saving.Differ)
		k.owes(saving.Owed)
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
	if more := len(differ) - rowsNamed; more > 0 {
		k.Log.Say("the list of these rows is cut", Name("kind", kind), Count("named", rowsNamed), Count("not_named", more))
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
	if err := Followed(ctx, k.Log, k.Database, k.Expected.Follows); err != nil {
		return err
	}
	before := len(acts.Done())
	watched, err := Watch(ctx, k.Database)
	if err != nil {
		return err
	}
	began, ended, err := acts.Beside(ctx, k.Alone, k.After, func() error { return k.Migrate(ctx, head) })
	seen, watching := watched()
	if err != nil {
		return Fail("the migration", err)
	}
	if watching != nil {
		k.Log.Say("the locks were not watched to the end", Failure("why", watching))
	}
	v.want(watching == nil, "nobody watched the locks of the migration to its end")
	k.Log.Say("the head has migrated", Name("build", Word(head)), Millis("took", ended.Sub(began)), Count("migrations", len(seen.Versions)), Count("looks", seen.Looks), Count("starts", k.Starts))
	last, met := began, AlongsideEach(acts.Done()[before:], began, seen.Versions)
	for i, version := range seen.Versions {
		k.Log.Say("a migration", Count("version", version.Version), Millis("took", version.Seen.Sub(last)), Count("acts", met[i].Acts), Count("longest_act_ms", met[i].Longest), Name("act", Word(met[i].Kind)))
		last = version.Seen
	}
	for _, held := range seen.Held {
		k.Log.Say("the strongest lock of a migration", Count("version", held.Version), Name("table", Word(held.Table)), Name("mode", Word(held.Mode)), Millis("for", held.For))
	}
	for _, blocked := range []struct {
		what Word
		Blocked
	}{{"the longest wait for a lock of the migration", seen.Behind}, {"the longest wait of the migration for a lock", seen.Itself}} {
		k.Log.Say(blocked.what, Millis("for", blocked.For), Name("at", Word(blocked.Table)))
	}
	k.beside(v, acts.Done()[before:], began, ended)
	k.broke(v, acts)
	v.want(len(seen.Versions) > 0, "the head brought no migration")
	return nil
}

func (k *Keep) broke(v *verdict, acts *Acts) {
	all := acts.Broken()
	for _, broke := range all {
		k.Log.Say("the acts of one kind stopped and began again", Failure("why", broke))
	}
	v.want(len(all) == 0, "acts through the older build stopped at a failure")
}

func (k *Keep) beside(v *verdict, acts []Act, began, ended time.Time) {
	waited := WaitedFor(acts, began, ended)
	for _, name := range besideActs {
		if !slices.ContainsFunc(waited, func(one Waited) bool { return one.Name == name }) {
			waited = append(waited, Waited{Name: name})
		}
	}
	for _, one := range waited {
		fields := []Field{Name("act", one.Name), Count("inside", one.Inside), Count("outside", one.Outside), Count("failed", one.Failed), Millis("longest_inside", one.LongestIn), Millis("longest_outside", one.LongestOut)}
		if one.Why != nil {
			fields = append(fields, Failure("first_failure", one.Why))
		}
		k.Log.Say("an act through the older build", fields...)
		v.want(one.Inside > 0, "an act through the older build never met the migration")
		v.want(one.Failed == 0, "an act through the older build failed")
		v.want(one.LongestIn <= k.Longest, "an act through the older build waited for longer than it may")
	}
}

func (k *Keep) answered(ctx context.Context, v *verdict, client *Client, person string, all map[string]Given) error {
	wrong := 0
	err := onDatabase(ctx, k.Database, func(db *pgx.Conn) error {
		for _, id := range slices.Sorted(maps.Keys(all)) {
			last := all[id]
			answer, err := client.Again(ctx, get(person, onAsk(id)))
			if err != nil {
				return Fail("an answer of beside the migration", err)
			}
			items, err := fromGraph(ctx, db, nodeOf[aQuestion], []string{id})
			if err != nil {
				return err
			}
			byServer, byGraph := apart(last.facts(), ofAnswer(shown(aQuestion, object(answer.Body), map[string]string{})), nil), []string{factNode}
			if item := items[id]; item.stands(aQuestion) {
				byGraph = apart(last.facts(), ofAnswer(item.stated(aQuestion)), k.Saver.Later)
			}
			if len(byServer)+len(byGraph) > 0 {
				wrong++
				k.Log.Say("an answer of beside the migration is another one", ID("id", id), Yes("by_an_agent_for_a_person", last.Session != ""),
					Name("by_the_server", Word(strings.Join(byServer, " "))), Name("by_the_graph", Word(strings.Join(byGraph, " "))))
			}
		}
		return nil
	})
	k.Log.Say("answers of beside the migration", Count("questions", len(all)), Count("wrong", wrong))
	v.want(len(all) > 0 && wrong == 0, "an answer that was given beside the migration is not kept")
	return err
}

func (g Given) facts() facts {
	out := facts{factSelected: canonical([]string{g.Selected}), factText: canonical(g.Text), factAnswered: g.At, factAnswerer: listed([]string{lowered(g.Person)}), factAct: nothing}
	if g.Session != "" {
		out[factAct] = g.Act
	}
	return out
}

func ofAnswer(all facts) facts {
	out := facts{}
	for _, fact := range []string{factSelected, factText, factAnswered, factAnswerer, factAct} {
		out[fact] = all[fact]
	}
	return out
}

func (k *Keep) judge(v *verdict, first, second map[Word]*Saving) {
	for _, kind := range k.kinds() {
		differ := k.Saver.Marks.Compare(kind, first[kind].Rows, second[kind].Rows)
		k.differences("rows before and after the migration", kind, k.Builds[len(k.Builds)-1], len(first[kind].Rows), differ)
		v.want(first[kind].Read > 0, "the server showed no row of a kind")
		v.want(len(differ) == 0, "a row is another one after the migration")
		v.want(len(second[kind].Differ) == 0, "a fact by the server is another one than by the graph")
		v.want(len(first[kind].Failed)+len(second[kind].Failed) == 0, "the server failed to show a row, so nobody compared what it shows")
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
