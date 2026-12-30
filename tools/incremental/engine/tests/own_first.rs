//! Several projects share one store. Of two results that hold, one of the project that asks counts, also where another project
//! made a newer one, and the plug-in is asked about it first. All that goes by the time of a result stays as it is.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::engine::Engine;
use incremental::message::{Asked, Given, Question, Unit};
use incremental::store::{Maker, Store};
use incremental::world::World;
use std::cell::Cell;
use std::collections::BTreeMap;
use std::time::{Duration, SystemTime};

/// Projects in directories of their own, each with the same unit `u`, that share a store. `u` reads `in`, and what it writes
/// says which run made it. Each run asks the plug-in "is this a result of this project" ("key", project), as Pivot does.
struct Projects {
    at: Vec<Scratch>,
    /// Whether the plug-in lets a result of another project stand.
    takes_others: bool,
    runs: Cell<usize>,
    /// Whether each run asks one question more from now on.
    asks_more: Cell<bool>,
    carry_runs: usize,
}

/// How a project is run.
#[derive(Clone, Copy, Default)]
struct How<'a> {
    /// The names of its own that the engine is given. None where the engine is not told.
    own: &'a [&'a str],
    /// When the first of these names ended.
    ended: Option<u64>,
    is_forced: bool,
}

const FORCED: How = How { own: &[], ended: None, is_forced: true };

fn told<'a>(own: &'a [&'a str]) -> How<'a> {
    How { own, ended: None, is_forced: false }
}

impl Projects {
    fn new(count: usize, takes_others: bool) -> Self {
        let at: Vec<Scratch> = (0..count).map(|_| Scratch::new()).collect();
        at.iter().for_each(|one| one.write("in", "same"));
        Self { at, takes_others, runs: Cell::new(0), asks_more: Cell::new(false), carry_runs: 0 }
    }

    /// Runs project `no`, whose results are named `name`. Gives how `u` ended, what lies in its output, and how many questions
    /// about results the plug-in got.
    fn run_as(&self, no: usize, name: &str, how: How) -> (End, String, usize) {
        std::thread::sleep(Duration::from_millis(30));
        let here = &self.at[no];
        let run = |unit: &str| {
            here.write("out", &format!("run {}", self.runs.replace(self.runs.get() + 1)));
            let mut asked = vec![got(own("key", &no.to_string()), "yes"), Asked::Alone(file("in"))];
            if self.asks_more.get() {
                asked.push(got(own("more", ""), "yes"));
            }
            with_path(done(unit, asked), "text", "out")
        };
        let answer = |_: Option<&str>, asked: &Question| -> Given {
            match asked {
                Question::Own(kind, of) if kind == "key" && !self.takes_others && *of != no.to_string() => found("no"),
                Question::Own(..) => found("yes"),
                _ => yes(asked),
            }
        };
        let mut plugin = Closures::new(vec![Unit { carry_runs: self.carry_runs, ..unit("u") }], answer, run);
        plugin.root = Some(here.path(""));
        let end = {
            let maker = Maker { by: BTreeMap::from([("project".to_owned(), name.to_owned())]), ..Maker::default() };
            let store = Store::open(&self.at[0].store_dir()).unwrap();
            let mut engine = Engine::new(World::new(here.path("")), store, Some(&mut plugin), maker).unwrap();
            if !how.own.is_empty() {
                let end = |place: usize| how.ended.filter(|_| place == 0);
                let names = how.own.iter().enumerate().map(|(place, &name)| (name.to_owned(), end(place)));
                let names: BTreeMap<String, Option<u64>> = names.collect();
                engine.own_first(BTreeMap::from([("project".to_owned(), names)]));
            }
            if how.is_forced {
                engine.force_all();
            }
            drive(&mut engine, &[], 4).unwrap().remove("u").unwrap()
        };
        let is_key =
            |(_, asked): &&(Option<String>, Question)| matches!(asked, Question::Own(kind, _) if kind == "key");
        let asked = plugin.asked.borrow().iter().filter(is_key).count();
        (end, here.read("out"), asked)
    }

    fn run(&self, no: usize, how: How) -> (End, String, usize) {
        self.run_as(no, &format!("project {no}"), how)
    }
}

#[test]
fn of_two_results_that_hold_the_one_of_this_project_counts() {
    for (own, end, out) in [(&["project 0"][..], KEPT, "run 0"), (&[], RESTORED, "run 1")] {
        let projects = Projects::new(2, true);
        assert!(matches!(projects.run(0, told(own)).0, End::Ran(..)));
        // The other project made the same anew, and its result is the newer one.
        assert!(matches!(projects.run(1, FORCED).0, End::Ran(..)));
        assert_eq!(projects.run(0, told(own)), (end, out.to_owned(), 1), "own first: {own:?}");
        // So it stays.
        assert_eq!(projects.run(0, told(own)), (KEPT, out.to_owned(), 1), "own first: {own:?}, once more");
    }
}

/// Where no result of its own holds, the newest that holds of the others counts, as ever.
#[test]
fn a_result_of_another_project_counts_where_none_of_its_own_holds() {
    let projects = Projects::new(3, true);
    projects.at[0].write("in", "other");
    for no in [0, 1] {
        assert!(matches!(projects.run(no, told(&["project 0", "project 1"])).0, End::Ran(..)));
    }
    assert!(matches!(projects.run(2, FORCED).0, End::Ran(..)));
    projects.at[0].write("in", "same");
    assert_eq!(projects.run(0, told(&["project 0"])), (RESTORED, "run 2".to_owned(), 1));
}

/// A project that was moved has another name since, and what it made under the one before is its own as well.
#[test]
fn a_result_under_an_earlier_name_is_one_of_this_project() {
    let projects = Projects::new(2, true);
    assert!(matches!(projects.run_as(0, "before the move", told(&["before the move"])).0, End::Ran(..)));
    assert!(matches!(projects.run(1, FORCED).0, End::Ran(..)));
    let own = ["after the move", "before the move"];
    assert_eq!(projects.run_as(0, "after the move", told(&own)), (KEPT, "run 0".to_owned(), 1));
}

/// A project was copied with all that it has, so both had one name until then. What the first one makes after that is not
/// of the copy, and what it made before is.
#[test]
fn what_was_made_under_a_name_after_its_end_is_of_another_project() {
    for is_after in [true, false] {
        let projects = Projects::new(2, true);
        let now =
            || u64::try_from(SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap().as_millis()).unwrap();
        let copied = if is_after { Some(now()) } else { None };
        // The first project, after the copy or before it, and then the copy itself, and a third one.
        assert!(matches!(projects.run_as(0, "the first", How::default()).0, End::Ran(..)));
        let copied = copied.unwrap_or_else(now);
        assert!(matches!(projects.run_as(1, "a third", FORCED).0, End::Ran(..)));
        let own = How { own: &["the first", "the copy"], ended: Some(copied), is_forced: false };
        let (end, out) = if is_after { (RESTORED, "run 1") } else { (KEPT, "run 0") };
        assert_eq!(projects.run_as(0, "the copy", own), (end, out.to_owned(), 1), "made after the copy: {is_after}");
    }
}

/// Nothing changed in a project whose stage has a result of its own below those of all others. With more of them than a
/// decision looks at, the own one was not even found, and the unit ran in each project after each round of the others.
#[test]
fn how_many_projects_share_the_store_does_not_change_what_is_asked() {
    for (count, before) in [(2, 2), (13, 15), (25, 27)] {
        let projects = Projects::new(count, false);
        for no in 0..count {
            assert!(matches!(projects.run(no, How::default()).0, End::Ran(..)), "project {no} of {count}");
        }
        let own = ["project 0"];
        assert_eq!(projects.run(0, told(&own)), (KEPT, "run 0".to_owned(), 1), "{count} projects, own first");
        let (end, _, asked) = projects.run(0, How::default());
        assert_eq!((end, asked), (KEPT, before), "{count} projects by time alone");
    }
}

/// What the last runs asked goes by the time of the runs, whoever made them: an own result that says nothing of what the last
/// one asked does not hold, also where it comes first.
#[test]
fn an_own_result_without_what_a_later_run_of_another_project_asked_does_not_hold() {
    let mut projects = Projects::new(2, true);
    projects.carry_runs = 1;
    assert!(matches!(projects.run(0, told(&["project 0"])).0, End::Ran(..)));
    projects.asks_more.set(true);
    assert!(matches!(projects.run(1, FORCED).0, End::Ran(..)));
    let (end, out, _) = projects.run(0, told(&["project 0"]));
    assert_eq!((end, out.as_str()), (RESTORED, "run 1"));
}
