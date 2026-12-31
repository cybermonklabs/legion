//! A unit whose result that holds is older than the newest that a decision looks at first. Each of these comes back without a
//! run, as often as it would where all records are read at once, and each record that the store reads later is the record that
//! its file has.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::file::Unread;
use incremental::message::{Asked, Question, Ran};
use incremental::store::Record;
use std::cell::Cell;
use std::collections::BTreeMap;
use std::fs;

/// More than a decision looks at first, and more than the older ones it looks at after those.
const RUNS: usize = 24;

/// Units that each read `in-UNIT` and write `out-UNIT`, which says which run made it.
struct Project {
    scratch: Scratch,
    units: Vec<&'static str>,
    starts: Cell<usize>,
}

impl Project {
    fn new(units: &[&'static str]) -> Self {
        let project = Self { scratch: Scratch::new(), units: units.to_vec(), starts: Cell::new(0) };
        units.iter().for_each(|unit| project.set(unit, "content 0"));
        project
    }

    fn set(&self, unit: &str, text: &str) {
        self.scratch.write(&format!("in-{unit}"), text);
    }

    fn out(&self, unit: &str) -> String {
        self.scratch.read(&format!("out-{unit}"))
    }

    /// Settles all units with a new engine, and gives how each ended and how many runs started.
    fn drive(&self) -> (BTreeMap<String, End>, usize) {
        std::thread::sleep(std::time::Duration::from_millis(30));
        let before = self.starts.get();
        let run = |name: &str| -> Ran {
            let run = self.starts.replace(self.starts.get() + 1);
            let out = format!("out-{name}");
            self.scratch.write(&out, &format!("made by run {run}"));
            with_path(done(name, vec![Asked::Alone(file(&format!("in-{name}")))]), "text", &out)
        };
        let answer = |_: Option<&str>, asked: &Question| yes(asked);
        let mut plugin = Closures::new(self.units.iter().map(|name| unit(name)).collect(), answer, run);
        let ends = self.scratch.drive(&mut plugin);
        (ends, self.starts.get() - before)
    }

    /// Runs `unit` once for each content `content N`, N from `from`, and gives the run that made each.
    fn made(&self, unit: &str, from: usize, count: usize) -> Vec<usize> {
        let mut made = Vec::new();
        for content in from..from + count {
            self.set(unit, &format!("content {content}"));
            let (ends, starts) = self.drive();
            assert!(matches!(ends[unit], End::Ran(..)), "content {content}: {:?}", ends[unit]);
            assert_eq!(starts, 1, "content {content}: only {unit} runs");
            made.push(self.starts.get() - 1);
        }
        made
    }
}

/// A, then many others, then A again: the result of A comes back and nothing starts. So also for one in between.
#[test]
fn a_then_others_then_a_again_starts_nothing() {
    let project = Project::new(&["u"]);
    let made = project.made("u", 0, RUNS);
    for content in [5, 0] {
        project.set("u", &format!("content {content}"));
        let (ends, starts) = project.drive();
        let out = project.out("u");
        assert_eq!((&ends["u"], starts), (&RESTORED, 0), "content {content} again");
        assert_eq!(out, format!("made by run {}", made[content]), "content {content} again");
        let (ends, starts) = project.drive();
        assert_eq!((&ends["u"], starts), (&KEPT, 0), "content {content}, and nothing changed");
    }
    project.set("u", "never seen before");
    let (ends, starts) = project.drive();
    assert!(matches!(ends["u"], End::Ran(..)) && starts == 1, "{ends:?} {starts}");
}

/// A checkout of an older state of the project, which has the input and the output as that result left them: nothing starts,
/// and the output stays as it is.
#[test]
fn a_checkout_of_an_older_result_starts_nothing() {
    let project = Project::new(&["u"]);
    let made = project.made("u", 0, RUNS);
    let older = format!("made by run {}", made[3]);
    project.set("u", "content 3");
    project.scratch.write("out-u", &older);
    let (ends, starts) = project.drive();
    assert!(!matches!(ends["u"], End::Ran(..)), "{:?}", ends["u"]);
    assert_eq!((starts, project.out("u")), (0, older));
    let (ends, starts) = project.drive();
    assert_eq!((&ends["u"], starts), (&KEPT, 0), "and nothing changed");
}

/// One stage of several goes back to an older result while the others stay: that one comes back, the others are kept, and
/// nothing starts.
#[test]
fn one_stage_back_beside_others_starts_nothing() {
    let project = Project::new(&["s1", "s2", "s3"]);
    let (ends, starts) = project.drive();
    assert_eq!(starts, 3, "{ends:?}");
    let first = project.out("s2");
    project.made("s2", 1, RUNS);
    let (s1, s3) = (project.out("s1"), project.out("s3"));
    project.set("s2", "content 0");
    let (ends, starts) = project.drive();
    let expected: BTreeMap<String, End> =
        [("s1", KEPT), ("s2", RESTORED), ("s3", KEPT)].into_iter().map(|(unit, end)| (unit.to_owned(), end)).collect();
    assert_eq!((ends, starts), (expected, 0));
    assert_eq!((project.out("s1"), project.out("s2"), project.out("s3")), (s1, first, s3));
}

/// Each record of a unit, however old, is the record that its file has, read alone.
#[test]
fn each_record_is_the_one_that_its_file_has() {
    let project = Project::new(&["u"]);
    project.made("u", 0, RUNS);
    project.set("u", "content 2");
    assert_eq!(project.drive().1, 0, "it comes back");
    let mut store = project.scratch.store();
    let all: Vec<Record> =
        store.records("u").iter().chain(store.older("u")).map(|record| Record::clone(record)).collect();
    assert!(all.len() >= RUNS, "{}", all.len());
    for record in &all {
        let (name, place) = record.id.split_once(':').unwrap();
        let bytes = fs::read(project.scratch.store_dir().join("records").join(name)).unwrap();
        let Ok(file) = Unread::new(name.to_owned(), bytes) else { panic!("{name} is refused") };
        let read = file.records(&mut store.facts).unwrap();
        assert_eq!(&read[place.parse::<usize>().unwrap()], record, "{}", record.id);
    }
}
