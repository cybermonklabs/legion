//! What the engine does alone between the end of the last unit and the end of the run: it grows no faster than the project. It
//! is counted in steps ([`steps`]), so a busy machine changes nothing in it.
#![cfg(debug_assertions)]
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::facts::steps;
use incremental::message::{Asked, Given, Question, Ran, Unit};
use std::cell::Cell;
use std::time::Duration;

/// A file, and how many units of so many read it.
type Change = (&'static str, fn(usize) -> usize);
const ALL: Change = ("in", |count| count);
const ONE: Change = ("data/10", |_| 1);

/// What the engine did after the last unit of a run.
#[derive(Debug)]
struct Alone {
    ran: usize,
    steps: u64,
    /// The time of the processor, which others that wait for it do not make longer.
    took: Duration,
}

/// The time of the processor that this thread had.
fn worked() -> Duration {
    let mut now = libc::timespec { tv_sec: 0, tv_nsec: 0 };
    // SAFETY: it writes one timespec.
    unsafe { libc::clock_gettime(libc::CLOCK_THREAD_CPUTIME_ID, &raw mut now) };
    Duration::new(now.tv_sec.unsigned_abs(), now.tv_nsec.try_into().unwrap())
}

/// Runs what has to run of these units, with a new engine that is gone at the end.
fn alone<'a>(
    scratch: &Scratch,
    units: Vec<Unit>,
    answer: impl FnMut(Option<&str>, &Question) -> Given + 'a,
    mut run: impl FnMut(&str) -> Ran + 'a,
) -> Alone {
    let last = Cell::new((0, Duration::ZERO));
    let run = |unit: &str| {
        let ran = run(unit);
        last.set((steps(), worked()));
        ran
    };
    let mut plugin = Closures::new(units, answer, run);
    let ends = scratch.drive(&mut plugin);
    let (before, at) = last.get();
    let ran = ends.values().filter(|end| matches!(end, End::Ran(..))).count();
    Alone { ran, steps: steps() - before, took: worked() - at }
}

/// Makes a project of 100 units and larger ones, and runs each from an empty store and then after each of these changes.
/// `files` writes what the project has beside its data, and `run` runs it.
fn grows_with_the_units(files: impl Fn(&Scratch, usize), run: impl Fn(&Scratch, usize) -> Alone, changes: &[Change]) {
    let runs = |count: usize| {
        let scratch = Scratch::new();
        scratch.write("in", "1");
        (0..count).for_each(|no| scratch.write(&format!("data/{no}"), "same"));
        files(&scratch, count);
        let mut runs = vec![run(&scratch, count)];
        assert_eq!(runs[0].ran, count);
        for (path, read_by) in changes {
            scratch.write(path, "other");
            runs.push(run(&scratch, count));
            assert_eq!(runs.last().unwrap().ran, read_by(count), "after a change of {path}");
        }
        runs
    };
    let small = runs(100);
    for count in [400, 800, 1600] {
        let large = runs(count);
        for (small, large) in small.iter().zip(&large) {
            let most = small.steps * count as u64 / 100 * 11 / 10;
            assert!(large.steps <= most, "{count} units: {large:?}, and {most} steps are enough: 100 have {small:?}");
            assert!(count != 800 || large.took < Duration::from_secs(2), "{count} units: {large:?}");
        }
    }
}

/// As the tests of a Go project. Each second one is in the binary of the program, whose answer rests on a file of each package,
/// so it rests on more in a larger project. Each other one has a binary of its own, and so an asker of its own, over files that
/// all of these share and a package that imports others, ten in a row. What a test asks about its code rests on its binary, and
/// some of it no other test asks.
#[test]
fn after_the_last_test_of_a_go_project_the_engine_works_no_longer_for_each_test_in_a_larger_one() {
    const CODES: usize = 8;
    const SHARED: usize = 20;
    let binary = |no: usize| if no % 2 == 1 { "program".to_owned() } else { no.to_string() };
    let files = |scratch: &Scratch, count| {
        (0..count).for_each(|no| scratch.write(&format!("package/{no}"), "same"));
        (0..SHARED).for_each(|no| scratch.write(&format!("shared/{no}"), "same"));
    };
    let run = |scratch: &Scratch, count: usize| {
        let answer = |asker: Option<&str>, asked: &Question| {
            let Question::Own(kind, of) = asked else { return yes(asked) };
            let source = |no: usize| file(&format!("package/{no}"));
            let rests_on = match (kind.as_str(), asker, of.parse::<usize>()) {
                ("code", None, _) => return by_asker(),
                ("code", Some(asker), _) => vec![own("binary", asker)],
                ("binary", _, Ok(_)) => {
                    let shared = (0..SHARED).map(|no| file(&format!("shared/{no}")));
                    shared.chain([own("package", of)]).collect()
                }
                (_, _, Ok(no)) if no % 10 > 0 => vec![source(no), own("package", &(no - 1).to_string())],
                (_, _, Ok(no)) => vec![source(no)],
                _ => (0..count).map(source).collect(),
            };
            layer("same", &rests_on)
        };
        let run = |name: &str| {
            let no: usize = name.parse().unwrap();
            let codes = (0..CODES).map(|code| got(own("code", &(no + code).to_string()), "same"));
            let asked = codes.chain([file("in"), file(&format!("data/{name}"))].map(Asked::Alone));
            let ran = done(name, asked.collect());
            if no > 0 {
                return ran;
            }
            scratch.write("out", &scratch.read("in"));
            with_path(ran, "out", "out")
        };
        alone(scratch, (0..count).map(|no| asker(&no.to_string(), &binary(no))).collect(), answer, run)
    };
    grows_with_the_units(files, run, &[ALL, ONE]);
}

/// As the stages of a Python project: chains of ten, where each step reads what the step before made and is mapped over thirty
/// items, with a module for each step. Most answers rest on nothing, or on the one file of the module.
#[test]
fn after_the_last_stage_of_a_python_project_the_engine_works_no_longer_for_each_stage_in_a_larger_one() {
    const CODES: usize = 12;
    let module = |no: usize| format!("m{}_{}", no / 300, no % 10);
    let out = |no: usize| if no % 5 == 4 { format!("out/{no}.d") } else { format!("out/{no}") };
    let files =
        |scratch: &Scratch, count| (0..count).for_each(|no| scratch.write(&format!("{}.py", module(no)), "same"));
    let run = |scratch: &Scratch, count: usize| {
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Own(kind, of) => match kind.as_str() {
                "code" | "names" => layer("same", &[file(&format!("{}.py", of.split('.').next().unwrap()))]),
                "tool" | "inherited" | "startup" | "before_python" | "umask" | "started_with" => layer("same", &[]),
                _ => found("same"),
            },
            _ => yes(asked),
        };
        let run = |name: &str| {
            let (no, module) = (name.parse::<usize>().unwrap(), module(name.parse().unwrap()));
            let for_all =
                ["tool", "inherited", "startup", "before_python", "umask", "started_with"].map(|kind| own(kind, ""));
            let of_module =
                (0..CODES).map(|code| own("code", &format!("{module}.f{code}"))).chain([own("names", &module)]);
            let of_stage = ["decl", "sent", "params", "run_key", "used"].map(|kind| own(kind, name));
            let told = for_all.into_iter().chain(of_module).chain(of_stage).map(|question| got(question, "same"));
            let read = match no % 10 {
                0 => file(&format!("data/{no}")),
                5 => Question::Tree(out(no - 1)),
                _ => file(&out(no - 1)),
            };
            let looked = [read, file(&format!("{module}.py")), file("in")].map(Asked::Alone);
            let (made, text) = (out(no), scratch.read("in"));
            scratch.write(&if no % 5 == 4 { format!("{made}/part") } else { made.clone() }, &text);
            with_path(done(name, told.chain(looked).collect()), "out", &made)
        };
        let units = (0..count).map(|no| match no % 10 {
            0 => unit(&no.to_string()),
            _ => needs(&no.to_string(), &[&(no - 1).to_string()]),
        });
        alone(scratch, units.collect(), answer, run)
    };
    grows_with_the_units(files, run, &[ALL, ONE]);
}
