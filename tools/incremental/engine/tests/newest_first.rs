//! What a decision asks about does not grow with the runs before it: the newest result of a unit comes first, and an older one
//! only where that one does not hold and nothing that is known by then speaks against it. Which result is used, and why a
//! unit runs, is the same as where all of them are looked at.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::{Asked, Complete, Ended, Given, Question, Ran};
use incremental::store::Withdrawal;
use std::cell::{Cell, RefCell};
use std::collections::BTreeMap;

/// A unit `u` that reads `in` and `mode` and writes `out`. Each run names a result of its own ("key", N), of which the plug-in says
/// later whether it may stand, as Pivot does of the lock that a result wrote. It asks that before `in`.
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
        Self { scratch, runs: Cell::new(0), refused: RefCell::default(), ends: Cell::new((Ended::Done, true)) }
    }

    fn plugin(&self) -> Closures<'_> {
        let run = |name: &str| {
            let run = self.runs.replace(self.runs.get() + 1);
            let (ended, is_whole) = self.ends.get();
            self.scratch.write("out", &format!("made by run {run}"));
            let mode = self.scratch.read("mode");
            let asked =
                vec![got(own("key", &run.to_string()), "yes"), got(own("mode", ""), &mode), Asked::Alone(file("in"))];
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
                Question::Own(..) => found(&self.scratch.read("mode")),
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
    for runs in [1, 12, 40] {
        let project = Project::new();
        project.made(runs);
        let nothing = project.drive();
        assert_eq!(nothing, (KEPT, vec![runs - 1]), "{runs} runs before: only the newest is asked about");
        // Each older one has another content of `in`, which is known once the newest is looked at.
        let (end, keys) = project.with("never seen before");
        assert!(ran_for(&end, &file("in")), "{end:?}");
        asked.insert(runs, keys.len());
    }
    assert_eq!(asked, BTreeMap::from([(1, 1), (12, 1), (40, 1)]), "questions about results where the unit starts");
}

#[test]
fn an_older_result_whose_input_is_back_is_asked_about_and_comes_back() {
    let project = Project::new();
    project.made(9);
    let (end, keys) = project.with("content 3");
    assert_eq!((end, project.out().as_str()), (RESTORED, "made by run 3"));
    assert_eq!(keys, [3, 8], "the newest, and the one whose content of `in` is there");
    // It stays so, though the newest does not hold.
    assert_eq!(project.drive(), (KEPT, vec![3, 8]));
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
    assert_eq!(keys, [1, 3, 4]);
    // The older one counts only where the newer one may not stand.
    project.refused.borrow_mut().push("3".to_owned());
    let (end, _) = project.drive();
    assert_eq!((end, project.out().as_str()), (RESTORED, "made by run 1"));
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

/// Another answer of the plug-in that is known by then speaks against an older result as one of the engine does.
#[test]
fn an_answer_of_the_plug_in_that_is_known_speaks_against_an_older_result() {
    let project = Project::new();
    project.scratch.write("in", "one");
    for mode in ["a", "b", "c", "d"] {
        project.scratch.write("mode", mode);
        assert!(matches!(project.drive().0, End::Ran(..)));
    }
    project.scratch.write("mode", "b");
    assert_eq!(project.drive(), (RESTORED, vec![1, 3]));
    assert_eq!(project.out(), "made by run 1");
}
