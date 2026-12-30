//! What a decision asks the plug-in about a unit that holds does not grow with the runs before it: it asks about one result
//! alone, the newest against which no file speaks. Only where that one does not hold are the others asked about. Which
//! result is used, and why a unit runs, is the same as where all of them are looked at.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, Now, status};
use incremental::message::{Asked, Complete, Ended, Given, Output, Question, Ran, Why};
use incremental::store::Withdrawal;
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
    let project = Project::new();
    project.made(6);
    assert_eq!(project.with("content 2").0, RESTORED);
    project.refused.borrow_mut().push("2".to_owned());
    let (end, keys) = project.with("never seen before");
    assert!(ran_for(&end, &own("key", "2")), "{end:?}");
    assert_eq!(keys, [0, 1, 2, 3, 4, 5], "no file lets one hold, so all are asked about in one request");
    let End::Ran(Why::Changed { then, now, .. }, _) = end else { panic!("{end:?}") };
    assert_eq!((then, now), (found_of("yes"), found_of("no")));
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
