//! What a decision asks the plug-in about a unit that holds does not grow with the runs before it: it asks about one result
//! alone, the newest against which no file speaks. Only where that one does not hold are the others asked about. Which
//! result is used, and why a unit runs, is the same as where all of them are looked at.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, Now, drive, status};
use incremental::message::{
    Answer, Asked, Complete, Ended, Given, Output, Question, Ran, Seen, Two, Unit, Used, Verdict, Why,
};
use incremental::store::Withdrawal;
use serde_json::json;
use std::cell::{Cell, RefCell};
use std::collections::BTreeMap;

/// A unit `u` that reads `in`, `mode` and `size` and writes `out`. The plug-in answers the last two. Each run names a result of
/// its own ("key", N), of which the plug-in says later whether it may stand, as Pivot does of the lock that a result wrote. It
/// asks that before `in`.
struct Project {
    scratch: Scratch,
    runs: Cell<usize>,
    /// The results that the plug-in does not let stand.
    refused: RefCell<Vec<String>>,
    /// How the next runs end.
    ends: Cell<(Ended, bool)>,
}

impl Project {
    fn new() -> Self {
        let scratch = Scratch::new();
        scratch.write("mode", "a");
        scratch.write("size", "1");
        Self { scratch, runs: Cell::new(0), refused: RefCell::default(), ends: Cell::new((Ended::Done, true)) }
    }

    fn plugin(&self) -> Closures<'_> {
        let run = |name: &str| {
            let run = self.runs.replace(self.runs.get() + 1);
            let (ended, is_whole) = self.ends.get();
            self.scratch.write("out", &format!("made by run {run}"));
            let of = |name: &str| got(own(name, ""), &self.scratch.read(name));
            let asked =
                vec![got(own("key", &run.to_string()), "yes"), of("mode"), of("size"), Asked::Alone(file("in"))];
            let mut ran: Ran = with_path(done(name, asked), "text", "out");
            ran.ended = ended;
            if !is_whole {
                ran.complete = Complete::No("it says so".into());
            }
            ran
        };
        let answer = |_: Option<&str>, asked: &Question| -> Given {
            match asked {
                Question::Own(kind, run) if kind == "key" => {
                    found(if self.refused.borrow().contains(run) { "no" } else { "yes" })
                }
                Question::Own(kind, _) => found(&self.scratch.read(kind)),
                _ => yes(asked),
            }
        };
        Closures::new(vec![unit("u")], answer, run)
    }

    /// Runs the project, and gives how the unit ended and the results that the plug-in was asked about.
    fn drive(&self) -> (End, Vec<usize>) {
        std::thread::sleep(std::time::Duration::from_millis(30));
        let mut plugin = self.plugin();
        let end = self.scratch.drive(&mut plugin).remove("u").unwrap();
        let mut keys: Vec<usize> = Vec::new();
        for (_, question) in plugin.asked.borrow().iter() {
            if let Question::Own(kind, run) = question
                && kind == "key"
            {
                keys.push(run.parse().unwrap());
            }
        }
        keys.sort_unstable();
        (end, keys)
    }

    /// Runs it with this in `in`.
    fn with(&self, text: &str) -> (End, Vec<usize>) {
        self.scratch.write("in", text);
        self.drive()
    }

    /// Makes so many results of which each has another content of `in`.
    fn made(&self, count: usize) {
        for run in 0..count {
            assert!(matches!(self.with(&format!("content {run}")).0, End::Ran(..)), "run {run}");
        }
    }

    fn out(&self) -> String {
        self.scratch.read("out")
    }
}

#[test]
fn what_is_asked_does_not_grow_with_the_runs_before() {
    let mut asked = BTreeMap::new();
    for runs in [1, 12, 16] {
        let project = Project::new();
        project.made(runs);
        let nothing = project.drive();
        assert_eq!(nothing, (KEPT, vec![runs - 1]), "{runs} runs before: only the newest is asked about");
        let (end, keys) = project.with("content 0");
        assert_eq!(
            (end, keys),
            (if runs == 1 { KEPT } else { RESTORED }, vec![0]),
            "{runs} runs before, and one came back"
        );
        assert_eq!(project.drive(), (KEPT, vec![0]), "{runs} runs before, and it stays the one that came back");
        // All that it can use say on what the others rest that this run starts, and each is asked about once.
        let (end, keys) = project.with("never seen before");
        assert!(ran_for(&end, &file("in")), "{end:?}");
        asked.insert(runs, keys.len());
    }
    assert_eq!(asked, BTreeMap::from([(1, 1), (12, 12), (16, 16)]), "questions about results where the unit starts");
}

#[test]
fn an_older_result_whose_input_is_back_is_asked_about_and_comes_back() {
    let project = Project::new();
    project.made(9);
    let (end, keys) = project.with("content 3");
    assert_eq!((end, project.out().as_str()), (RESTORED, "made by run 3"));
    assert_eq!(keys, [3], "the one whose content of `in` is there");
    // It stays so, though the newest does not hold, and no run after it asks more.
    for run in 0..5 {
        assert_eq!(project.drive(), (KEPT, vec![3]), "run {run} after it came back");
    }
}

/// However many results came after the one that holds, it comes back, and is the only one asked about, also in the runs after
/// that. Where none holds, the content of a file speaks against all but the newest ones, so no more are asked about than those
/// and the one whose outputs are there, which says why the unit runs.
#[test]
fn no_number_of_later_results_hides_the_one_that_holds() {
    let mut asked = BTreeMap::new();
    for runs in [20, 21, 25, 60] {
        let project = Project::new();
        project.made(runs);
        assert_eq!(project.drive(), (KEPT, vec![runs - 1]), "{runs} runs before, nothing changed");
        assert_eq!(project.with("content 0"), (RESTORED, vec![0]), "{runs} runs before");
        assert_eq!(project.out(), "made by run 0", "{runs} runs before");
        assert_eq!(project.drive(), (KEPT, vec![0]), "{runs} runs before, and it stays the one that came back");
        let (end, keys) = project.with("never seen before");
        assert!(ran_for(&end, &file("in")), "{end:?}");
        asked.insert(runs, keys.len());
    }
    assert_eq!(asked, BTreeMap::from([(20, 20), (21, 21), (25, 21), (60, 21)]), "questions where none holds");
}

/// The same where no file says which result fits, but an answer of the plug-in does.
#[test]
fn no_number_of_later_results_hides_one_that_only_the_plug_in_tells_apart() {
    let project = Project::new();
    project.scratch.write("in", "one");
    for mode in 0..30 {
        project.scratch.write("mode", &mode.to_string());
        assert!(matches!(project.drive().0, End::Ran(..)), "mode {mode}");
    }
    project.scratch.write("mode", "0");
    assert_eq!(project.drive(), (RESTORED, vec![0, 29]), "what is said of the newest one chooses the next");
    assert_eq!(project.out(), "made by run 0");
    // Nothing that was asked says which one the plug-in lets stand, so all are asked about, and each counts.
    project.scratch.write("mode", "0");
    for run in 30..60 {
        project.refused.borrow_mut().push(if run == 30 { "0".to_owned() } else { (run - 1).to_string() });
        assert!(matches!(project.drive().0, End::Ran(..)), "run {run}");
    }
    project.refused.borrow_mut().retain(|run| run != "31");
    project.refused.borrow_mut().push("59".to_owned());
    let (end, keys) = project.drive();
    assert_eq!((end, project.out().as_str()), (RESTORED, "made by run 31"), "{keys:?}");
}

/// A run can set an answer itself that is known before it, as a forced one is sent something else than what counts from then on.
/// Its result has that answer behind the others, and is found all the same.
#[test]
fn a_result_whose_run_set_what_is_known_before_it_is_found() {
    let sent = || own("sent", "");
    for forced in [false, true] {
        let scratch = Scratch::new();
        scratch.write("sent", if forced { "forced" } else { "code" });
        let runs = Cell::new(0);
        let run = |name: &str| {
            let run = runs.replace(runs.get() + 1);
            scratch.write("sent", "code");
            scratch.write("out", &format!("made by run {run}"));
            let beside = got(own("beside", ""), &scratch.read("beside"));
            let asked = vec![got(sent(), "code"), got(own("name", ""), "u"), beside];
            let mut ran = with_path(done(name, asked), "text", "out");
            ran.sets = vec![sent()];
            ran
        };
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Asks(_) => value(json!({"asks": [sent(), own("name", "")]})),
            Question::Own(kind, _) if kind == "name" => found("u"),
            Question::Own(kind, _) => found(&scratch.read(kind)),
            _ => yes(asked),
        };
        let mut plugin = Closures::new(vec![unit("u")], answer, run);
        for beside in 0..30 {
            std::thread::sleep(std::time::Duration::from_millis(30));
            scratch.write("beside", &beside.to_string());
            assert!(matches!(scratch.drive(&mut plugin)["u"], End::Ran(..)), "{beside}, forced: {forced}");
        }
        std::thread::sleep(std::time::Duration::from_millis(30));
        scratch.write("beside", "0");
        assert_eq!(scratch.drive(&mut plugin)["u"], RESTORED, "forced: {forced}");
        assert_eq!(scratch.read("out"), "made by run 0", "forced: {forced}");
    }
}

/// Where the newest result fails for what it saw in part, the older ones are compared by the looks that are there: a file is
/// looked at as often as where that newest one is not there. One of the others that holds comes back, however many results came
/// after it, and where none does the unit runs.
#[test]
fn where_the_newest_one_saw_another_list_nothing_is_looked_at_twice() {
    let looks = [(20, 1), (20, 2), (20, 30)].map(|(files, results)| {
        let scratch = Scratch::new();
        (0..files).for_each(|one| scratch.write(&format!("in {one}"), "x"));
        let runs = Cell::new(0);
        let run = |name: &str| {
            let run = runs.replace(runs.get() + 1);
            scratch.write("out", &format!("made by run {run}"));
            let asked = (0..files).map(|one| Asked::Alone(file(&format!("in {one}")))).collect();
            let used = Some(Used { keys: vec![(vec![1], vec![1])], list: false });
            Ran { used, ..with_path(done(name, asked), "text", "out") }
        };
        let sees = || {
            let seen = Seen::Got(own("seen", ""), Answer::Found(scratch.read("seen")));
            Unit { sees: Some(vec![seen]), ..unit("u") }
        };
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Units(None) => value(json!([sees()])),
            _ => yes(asked),
        };
        let mut plugin = Closures::new(Vec::new(), answer, run);
        plugin.differs = Box::new(|_| Some(vec![(vec![1], vec![1])]));
        for seen in 0..results {
            std::thread::sleep(std::time::Duration::from_millis(30));
            scratch.write("seen", &seen.to_string());
            assert!(matches!(scratch.drive(&mut plugin)["u"], End::Ran(..)), "{seen}");
        }
        let mut looks = Vec::new();
        for (seen, holds) in [("0", true), ("never seen before", false)] {
            std::thread::sleep(std::time::Duration::from_millis(30));
            scratch.write("seen", seen);
            let mut engine = scratch.engine(&mut plugin);
            let verdicts = engine.hold(&[sees()]).unwrap();
            assert_eq!(!matches!(verdicts[..], [Verdict::Run(_)]), holds, "{seen}, {results} results: {verdicts:?}");
            looks.push(engine.paths_looked_at() + engine.looked_again());
            // The one that holds saw the same list, so it is not compared: each of the others is, once.
            assert_eq!(
                engine.results_compared(),
                results - usize::from(holds),
                "{seen}, {results} results: how often one was compared"
            );
        }
        looks
    });
    // Each run read 20 files. What lies in the place of the output is looked at for each result that is compared.
    let is_as_alone = |more: &[usize]| more.iter().zip(&looks[0]).all(|(more, alone)| *more < alone + 5);
    assert!(is_as_alone(&looks[1]) && is_as_alone(&looks[2]), "looks at paths with 1 result, 2 and 30: {looks:?}");
}

/// After going back to an older list, the newer result that does not hold by it is compared once. The runs after that do not
/// compare it again with the same lists, and the older result counts in each, as where nothing of that is noted. Once the newer
/// one held by another list, it is compared with that one too.
#[test]
fn a_result_that_does_not_hold_by_the_list_of_now_is_compared_once() {
    let scratch = Scratch::new();
    scratch.write("in", "x");
    let run = |name: &str| {
        scratch.write("out", &format!("made with {}", scratch.read("seen")));
        let used = Some(Used { keys: vec![(vec![1], vec![1])], list: false });
        Ran { used, ..with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "out") }
    };
    let sees = || {
        let seen = Seen::Got(own("seen", ""), Answer::Found(scratch.read("seen")));
        Unit { sees: Some(vec![seen]), ..unit("u") }
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => value(json!([sees()])),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(Vec::new(), answer, run);
    // From "1" to "1 again" only a key that no run used gives something else.
    plugin.differs = Box::new(|two: &Two| {
        let is_one = |answer: &Answer| matches!(answer, Answer::Found(text) if text.starts_with('1'));
        let key = if is_one(&two.then.answer) && is_one(&two.now.answer) { 2 } else { 1 };
        Some(vec![(vec![1], vec![key])])
    });
    let mut with = |seen: &str| {
        std::thread::sleep(std::time::Duration::from_millis(30));
        scratch.write("seen", seen);
        let mut engine = scratch.engine(&mut plugin);
        let end = drive(&mut engine, &[], 1).unwrap().remove("u").unwrap();
        (end, scratch.read("out"), engine.results_compared())
    };
    let forget = || {
        let notes = names(&scratch.store_dir()).into_iter().filter(|name| name.starts_with("refused-"));
        notes.for_each(|name| std::fs::remove_file(scratch.store_dir().join(name)).unwrap());
    };
    for seen in ["0", "1"] {
        assert!(matches!(with(seen).0, End::Ran(..)), "{seen}");
    }
    let kept = |end: End, compared: usize| (end, "made with 0".to_owned(), compared);
    assert_eq!(with("0"), kept(RESTORED, 1), "back");
    assert_eq!(with("0"), kept(KEPT, 0), "nothing changed after going back");
    assert_eq!(with("0"), kept(KEPT, 0), "nothing changed once more");
    forget();
    assert_eq!(with("0"), kept(KEPT, 1), "the same without the note");
    assert_eq!(with("0"), kept(KEPT, 0), "and after that");
    assert_eq!(with("1"), (RESTORED, "made with 1".to_owned(), 0), "forward, where the newer one saw the same list");
    assert_eq!(with("0"), kept(RESTORED, 0), "back once more");
    // The newer one holds by the list of "1 again", which it is compared from too from then on.
    assert_eq!(with("1 again"), (RESTORED, "made with 1".to_owned(), 1), "another list by which the newer one holds");
    assert_eq!(with("0"), kept(RESTORED, 2), "back, compared from the list of its run and from that one");
    assert_eq!(with("0"), kept(KEPT, 0), "nothing changed after that");
}

/// Among those that are many results back the order is the same: of two that hold the newer one counts, one that was withdrawn
/// does not, and a unit that is to run whatever holds has nothing asked about them.
#[test]
fn what_counts_of_two_results_does_not_depend_on_how_far_back_they_are() {
    let project = Project::new();
    project.with("same");
    project.refused.borrow_mut().push("0".to_owned());
    project.with("same");
    project.refused.borrow_mut().clear();
    project.made(23);
    assert_eq!(project.runs.get(), 25);
    assert_eq!(project.with("same"), (RESTORED, vec![1]));
    assert_eq!(project.out(), "made by run 1");
    let store = project.scratch.store();
    let id = |run: &str| {
        let all = store.records("u").iter().chain(store.older("u"));
        let asked = |record: &&std::rc::Rc<incremental::store::Record>| {
            let notes = record.notes.iter().flat_map(|list| list.iter()).map(|note| store.facts.question(*note));
            notes.into_iter().any(|question| *question == own("key", run))
        };
        all.filter(asked).map(|record| record.first().to_owned()).next().expect("a record of that run")
    };
    store.withdraw(&Withdrawal::Record { id: id("1"), why: "a test".to_owned() }).unwrap();
    assert_eq!(project.drive(), (RESTORED, vec![0]));
    assert_eq!(project.out(), "made by run 0");
    store.withdraw(&Withdrawal::Record { id: id("0"), why: "a test".to_owned() }).unwrap();
    let (end, keys) = project.drive();
    assert!(matches!(end, End::Ran(..)) && !keys.contains(&0) && !keys.contains(&1), "{end:?} {keys:?}");
}

/// Behind more runs that failed than the engine looks at first, one result is asked about at a time too, the newest first.
#[test]
fn one_result_is_asked_about_behind_many_runs_that_failed() {
    let project = Project::new();
    for mode in ["a", "b", "c"] {
        project.scratch.write("mode", mode);
        assert!(matches!(project.with("one").0, End::Ran(..)), "{mode}");
    }
    project.ends.set((Ended::Failed, true));
    for run in 0..24 {
        assert!(!matches!(project.with("two").0, End::Kept(_) | End::Restored(_)), "run {run} after them");
    }
    assert_eq!(project.with("one"), (RESTORED, vec![2]));
}

/// A unit that is to run whatever holds runs, so nothing is asked about results that would come after the newest ones.
#[test]
fn a_forced_unit_has_nothing_asked_about_its_older_results() {
    let project = Project::new();
    project.scratch.write("in", "one");
    for mode in 0..30 {
        project.scratch.write("mode", &mode.to_string());
        assert!(matches!(project.drive().0, End::Ran(..)), "mode {mode}");
    }
    std::thread::sleep(std::time::Duration::from_millis(30));
    let mut plugin = project.plugin();
    let mut engine = project.scratch.engine(&mut plugin);
    engine.force(["u".to_owned()]);
    let end = drive(&mut engine, &[], 1).unwrap().remove("u").unwrap();
    drop(engine);
    assert!(matches!(end, End::Ran(..)), "{end:?}");
    let mut old = Vec::new();
    for (_, question) in plugin.asked.borrow().iter() {
        if let Question::Own(kind, run) = question {
            old.extend((kind == "key" && run.parse::<usize>().unwrap() < 10).then(|| run.clone()));
        }
    }
    assert!(old.is_empty(), "{old:?}");
}

/// `make` writes `made.txt`, and `use` reads it. Both go back to their first result. A status says the same of the two however
/// many results came between, and the run puts both back. Where the first one of `use` alone has the plug-in say what is in
/// that file, nobody can say it before the file is back, and the status says that.
#[test]
fn a_status_knows_a_result_that_is_many_results_back() {
    for by_plugin in [false, true] {
        let mut said = BTreeMap::new();
        for runs in [5, 25] {
            let scratch = Scratch::new();
            let made = || std::fs::read_to_string(scratch.path("made.txt")).unwrap_or_default();
            let run = |name: &str| {
                let (from, to) = if name == "make" { ("in", "made.txt") } else { ("made.txt", "use.txt") };
                scratch.write(to, &format!("{name} of {}", scratch.read(from)));
                let is_first = name == "use" && by_plugin && scratch.read("in") == "0";
                let asked = if is_first { got(own("made", ""), &made()) } else { Asked::Alone(file(from)) };
                with_path(done(name, vec![asked]), "text", to)
            };
            let answer = |_: Option<&str>, asked: &Question| -> Given {
                if matches!(asked, Question::Own(..)) { layer(&made(), &[file("made.txt")]) } else { yes(asked) }
            };
            let mut plugin = Closures::new(vec![unit("make"), needs("use", &["make"])], answer, run);
            for text in 0..runs {
                std::thread::sleep(std::time::Duration::from_millis(30));
                scratch.write("in", &text.to_string());
                assert!(matches!(scratch.drive(&mut plugin)["use"], End::Ran(..)), "{text}");
            }
            std::thread::sleep(std::time::Duration::from_millis(30));
            scratch.write("in", "0");
            said.insert(runs, status(&mut scratch.engine(&mut plugin), &[]).unwrap());
            let ends = scratch.drive(&mut plugin);
            assert_eq!((&ends["make"], &ends["use"]), (&RESTORED, &RESTORED), "{runs} runs before, {by_plugin}");
            assert_eq!(scratch.read("use.txt"), "use of make of 0");
        }
        assert_eq!(said[&5], said[&25], "{by_plugin}");
        let waits = matches!(&said[&5]["use"], Now::Waits(unit) if unit == "make");
        assert!(if by_plugin { waits } else { matches!(said[&5]["use"], Now::Restores(..)) }, "{said:?}");
    }
}

#[test]
fn of_two_results_that_hold_the_newer_one_counts() {
    let project = Project::new();
    project.made(3);
    // The same content of `in` again, with a result of its own.
    project.refused.borrow_mut().push("1".to_owned());
    assert!(matches!(project.with("content 1").0, End::Ran(..)));
    project.refused.borrow_mut().clear();
    assert!(matches!(project.with("something else").0, End::Ran(..)));
    // Runs 1 and 3 hold now, and what lies in `out` is of run 4.
    let (end, keys) = project.with("content 1");
    assert_eq!((end, project.out().as_str()), (RESTORED, "made by run 3"));
    assert_eq!(keys, [3]);
    // The older one counts only where the newer one may not stand.
    project.refused.borrow_mut().push("3".to_owned());
    let (end, keys) = project.drive();
    assert_eq!((end, project.out().as_str()), (RESTORED, "made by run 1"));
    assert_eq!(keys, [1, 3], "each is asked about by itself");
}

#[test]
fn an_older_result_holds_where_the_newest_may_not_be_used() {
    for how in ["incomplete", "failed", "withdrawn", "refused by the plug-in"] {
        let project = Project::new();
        project.made(2);
        match how {
            "incomplete" => project.ends.set((Ended::Done, false)),
            "failed" => project.ends.set((Ended::Failed, true)),
            _ => {}
        }
        project.refused.borrow_mut().push("1".to_owned());
        project.with("content 1");
        project.refused.borrow_mut().clear();
        match how {
            "withdrawn" => {
                let store = project.scratch.store();
                let id = store.records("u")[0].first().to_owned();
                store.withdraw(&Withdrawal::Record { id, why: "a test".to_owned() }).unwrap();
            }
            "refused by the plug-in" => project.refused.borrow_mut().push("2".to_owned()),
            _ => {}
        }
        assert_eq!(project.runs.get(), 3, "{how}");
        let (end, keys) = project.drive();
        assert_eq!((end, project.out().as_str()), (RESTORED, "made by run 1"), "{how}");
        let is_asked = how == "refused by the plug-in";
        assert_eq!(keys.contains(&2), is_asked, "{how}: nobody asks about a result that may not be used: {keys:?}");
    }
}

/// The outputs of an older result lie in their places, so what changed since that one is why the unit runs, and of what
/// changed the first as the record has it. The plug-in answers that, and is asked it for this one alone.
#[test]
fn why_a_unit_runs_is_said_by_the_result_whose_outputs_are_there() {
    for runs in [6, 30] {
        let project = Project::new();
        project.made(runs);
        assert_eq!(project.with("content 2").0, RESTORED);
        project.refused.borrow_mut().push("2".to_owned());
        let (end, keys) = project.with("never seen before");
        assert!(ran_for(&end, &own("key", "2")), "{runs} runs before: {end:?}");
        let asked = [2].into_iter().chain(10..30).collect::<Vec<usize>>();
        assert_eq!(
            keys,
            if runs == 6 { (0..6).collect() } else { asked },
            "no file lets one hold, so all in one request"
        );
        let End::Ran(Why::Changed { then, now, .. }, _) = end else { panic!("{end:?}") };
        assert_eq!((then, now), (found_of("yes"), found_of("no")));
    }
}

fn found_of(text: &str) -> incremental::message::Answer {
    incremental::message::Answer::Found(text.to_owned())
}

/// Where an answer of the plug-in was set back, no file says which result fits. The newest one is asked about, and what the
/// plug-in answers then says which one is asked about next.
#[test]
fn an_answer_of_the_plug_in_that_was_set_back_brings_an_older_result_back() {
    let project = Project::new();
    project.scratch.write("in", "one");
    for mode in ["a", "b", "c", "d", "d"] {
        project.scratch.write("mode", mode);
        // The second run with `d` is one because the first is refused.
        project.refused.borrow_mut().extend((project.runs.get() == 4).then(|| "3".to_owned()));
        assert!(matches!(project.drive().0, End::Ran(..)));
    }
    project.refused.borrow_mut().clear();
    project.scratch.write("mode", "b");
    // Run 4 fails for its mode, and run 1 is the newest that has the one of now.
    let (end, keys) = project.drive();
    assert_eq!((end, project.out().as_str()), (RESTORED, "made by run 1"));
    assert_eq!(keys, [1, 4]);
    for run in 0..5 {
        assert_eq!(project.drive(), (KEPT, vec![1, 4]), "run {run} after it came back");
    }
    // Where that one does not stand either, all count, and the next one that holds is found: none is passed over.
    project.refused.borrow_mut().push("1".to_owned());
    let (end, keys) = project.drive();
    assert!(ran_for(&end, &own("key", "1")), "{end:?}");
    assert_eq!(keys, [0, 1, 1, 2, 3, 4, 4], "each once more, in one request");
}

/// Each answer that the plug-in gives of the newest one speaks against the others, and not only the first that is another
/// one: of two results with the mode of now, the one with the size of now is asked about next.
#[test]
fn all_that_the_plug_in_said_of_one_result_chooses_the_next() {
    let project = Project::new();
    project.scratch.write("in", "one");
    for (mode, size) in [("a", "1"), ("b", "1"), ("a", "2"), ("b", "2")] {
        project.scratch.write("mode", mode);
        project.scratch.write("size", size);
        assert!(matches!(project.drive().0, End::Ran(..)));
    }
    project.scratch.write("mode", "a");
    project.scratch.write("size", "1");
    let (end, keys) = project.drive();
    assert_eq!((end, project.out().as_str()), (RESTORED, "made by run 0"));
    assert_eq!(keys, [0, 3]);
}

/// `make` copies `in` to `made.txt`, and `use` goes as the file `mode` says: where it reads, it asks the plug-in what `make`
/// made, whose answer says that it rests on that file. Nothing else orders the two. Where only an older result of `use` has
/// that question, no run asks it while a newer one holds. Once `use` has to read again it waits for `make` all the same: it
/// reads what that makes now, once, and nothing that was there before.
#[test]
fn a_unit_waits_for_what_only_an_older_result_read() {
    for before in [
        &["1 alone", "1 reads"][..],
        &["1 alone", "1 reads", "2 alone"][..],
        &["1 alone", "1 reads", "2 alone", "3 alone", "4 alone"][..],
        &["1 reads", "2 alone", "3 new", "4 alone"][..],
    ] {
        for (mode, is_asked) in [("reads", true), ("reads anew", true), ("alone", false)] {
            let scratch = Scratch::new();
            let read = RefCell::new(Vec::new());
            let made = || std::fs::read_to_string(scratch.path("made.txt")).unwrap_or_default();
            let run = |name: &str| {
                if name == "make" {
                    let text = scratch.read("in");
                    if text == "9" {
                        // So a `use` that does not wait has read by then.
                        std::thread::sleep(std::time::Duration::from_millis(300));
                    }
                    scratch.write("made.txt", &text);
                    return with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "made.txt");
                }
                let mut asked = vec![Asked::Alone(file("mode"))];
                if scratch.read("mode").starts_with("reads") {
                    read.borrow_mut().push(made());
                    asked.push(got(own("made", ""), &made()));
                }
                scratch.write("use.txt", &format!("{} {}", scratch.read("mode"), made()));
                with_path(done(name, asked), "text", "use.txt")
            };
            let answer = |_: Option<&str>, asked: &Question| -> Given {
                if matches!(asked, Question::Own(..)) { layer(&made(), &[file("made.txt")]) } else { yes(asked) }
            };
            // `use` comes first where nothing orders the two.
            let mut plugin = Closures::new(vec![unit("use"), unit("make")], answer, run);
            let write = |text: &str, mode: &str| {
                std::thread::sleep(std::time::Duration::from_millis(30));
                scratch.write("in", text);
                scratch.write("mode", mode);
            };
            for one in before {
                let (text, mode) = one.split_once(' ').unwrap();
                write(text, mode);
                scratch.drive(&mut plugin);
            }
            write("9", mode);
            read.borrow_mut().clear();
            let now = status(&mut scratch.engine(&mut plugin), &[]).unwrap().remove("use").unwrap();
            let ends = scratch.drive(&mut plugin);
            let what = format!("{before:?} and then {mode}: {now:?}, {:?}", ends["use"]);
            assert!(matches!(ends["make"], End::Ran(..)), "{what}");
            if is_asked {
                assert_eq!(now, Now::Waits("make".to_owned()), "{what}");
                assert_eq!(*read.borrow(), ["9"], "{what}");
            } else {
                assert!(read.borrow().is_empty() && ends["use"].is_good(), "{what}");
            }
            assert_eq!(scratch.drive(&mut plugin)["use"], KEPT, "{what}, and then");
        }
    }
}

/// `u` asks `one` and `two`, and `three` where `two` is 1, else `four`. The plug-in names no ground for an answer. Somebody
/// edits right before one request of a decision, whichever that is: what was before the edit and what is after it was never
/// there together, so no result may hold by both.
#[test]
fn no_result_holds_by_answers_from_before_and_after_an_edit() {
    let names = |two: &str| ["one", "two", if two == "1" { "three" } else { "four" }];
    let mut came = 0;
    for at in 1..=12 {
        let scratch = Scratch::new();
        let (requests, edits) = (Cell::new(0), Cell::new(0));
        let run = |name: &str| {
            let asked = names(&scratch.read("two")).map(|one| got(own("value", one), &scratch.read(one)));
            let text = names(&scratch.read("two")).map(|one| scratch.read(one)).join(" ");
            let mut ran = done(name, asked.to_vec());
            ran.outputs.insert("text".to_owned(), Output::Text(text));
            ran
        };
        let answer = |_: Option<&str>, question: &Question| -> Given {
            let Question::Own(_, one) = question else { return yes(question) };
            found(&scratch.read(one))
        };
        let mut plugin = Closures::new(vec![unit("u")], answer, run);
        plugin.begin = Some(Box::new(|| {
            requests.set(requests.get() + 1);
            if requests.get() == edits.get() {
                scratch.write("one", "9");
                scratch.write("three", "1");
            }
        }));
        let mut drive = |values: &[(&str, &str)]| {
            std::thread::sleep(std::time::Duration::from_millis(30));
            values.iter().for_each(|(name, value)| scratch.write(name, value));
            requests.set(0);
            scratch.drive(&mut plugin).remove("u").unwrap()
        };
        assert!(matches!(drive(&[("one", "1"), ("two", "1"), ("three", "1"), ("four", "1")]), End::Ran(..)));
        assert!(matches!(drive(&[("two", "2")]), End::Ran(..)));
        // The first result was made of `1 1 1`. There is `1 1 9` now, and `9 1 1` after the edit.
        edits.set(at);
        let end = drive(&[("two", "1"), ("three", "9")]);
        assert!(matches!(end, End::Ran(..)), "an edit before request {at}: {end:?}");
        came += usize::from(requests.get() >= at);
        edits.set(0);
        // An edit while it ran has the next run start it, and then it holds.
        let ends = [drive(&[]), drive(&[])];
        assert_eq!(ends[1], KEPT, "an edit before request {at}: {ends:?}");
    }
    assert!(came >= 3, "the edit came {came} times");
}

/// Somebody withdraws a result of no unit here right before one request of a decision, whichever that is. `v` holds by its
/// newest result and `u` by an older one, which is asked about later: neither starts for that.
#[test]
fn a_withdrawal_between_two_picks_starts_nothing() {
    for at in 1..=12 {
        let scratch = Scratch::new();
        scratch.write("v in", "same");
        let (requests, withdraws) = (Cell::new(0), Cell::new(0));
        let run = |name: &str| {
            let mode = scratch.read("mode");
            let asked = if name == "u" { got(own("mode", ""), &mode) } else { Asked::Alone(file("v in")) };
            scratch.write(name, &format!("{name} by {mode}"));
            with_path(done(name, vec![asked]), "text", name)
        };
        let answer = |_: Option<&str>, question: &Question| -> Given {
            if matches!(question, Question::Own(..)) { found(&scratch.read("mode")) } else { yes(question) }
        };
        let mut plugin = Closures::new(vec![unit("u"), unit("v")], answer, run);
        plugin.begin = Some(Box::new(|| {
            requests.set(requests.get() + 1);
            if requests.get() == withdraws.get() {
                let (id, why) = ("no such file:0".to_owned(), "a test".to_owned());
                scratch.store().withdraw(&Withdrawal::Record { id, why }).unwrap();
            }
        }));
        let mut drive = |mode: &str| {
            std::thread::sleep(std::time::Duration::from_millis(30));
            scratch.write("mode", mode);
            requests.set(0);
            scratch.drive(&mut plugin)
        };
        assert!(matches!(drive("a")["u"], End::Ran(..)));
        assert!(matches!(drive("b")["u"], End::Ran(..)));
        withdraws.set(at);
        let ends = drive("a");
        assert_eq!((&ends["u"], &ends["v"]), (&RESTORED, &KEPT), "a withdrawal before request {at}");
    }
}
