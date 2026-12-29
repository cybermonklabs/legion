//! What a unit writes and does not say, while others were decided on what was there before.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::message::{Asked, Question, Ran};
use incremental::place::Below;
use incremental::world::World;
use std::cell::Cell;
use std::collections::BTreeMap;
use std::fs;
use std::thread::sleep;
use std::time::Duration;

fn later() {
    sleep(Duration::from_millis(70));
}

/// A run that asks this alone, and whose output is the answer that it gets.
fn asks(scratch: &Scratch, name: &str, question: &Question) -> Ran {
    let got = World::new(scratch.path("")).answer(question).unwrap();
    scratch.write(&format!("out/{name}"), &format!("{got:?}"));
    with_path(done(name, vec![Asked::Got(question.clone(), got)]), "text", &format!("out/{name}"))
}

/// A run of a host that asks for the look back.
fn looks_back(scratch: &Scratch, plugin: &mut Closures) -> BTreeMap<String, End> {
    let mut engine = scratch.engine(plugin);
    engine.look_back();
    drive(&mut engine, &[], 4).unwrap()
}

/// How often the plug-in is asked for its units in one run, with the look back or without: each round asks as often.
fn asked_for_units(
    scratch: &Scratch,
    plugin: &mut Closures,
    run: fn(&Scratch, &mut Closures) -> BTreeMap<String, End>,
) -> (usize, BTreeMap<String, End>) {
    let before = plugin.times(&Question::Units(None));
    let ends = run(scratch, plugin);
    (plugin.times(&Question::Units(None)) - before, ends)
}

/// What `reader` asks, by what kind of question it is.
fn questions() -> [(&'static str, Question); 6] {
    [
        ("a file", file("data/file")),
        ("a file that was not there", file("data/new")),
        ("the entries", Question::Dir("data".into())),
        ("the other entries", Question::OthersIn("data".into(), vec!["file".into()])),
        ("the tree", Question::Tree("data".into())),
        ("where a link leads", file("link")),
    ]
}

/// A project with what `reader` asks about, and the source of `writer`.
fn project() -> Scratch {
    let scratch = Scratch::new();
    scratch.write("data/file", "one");
    scratch.write("writer.src", "one");
    std::os::unix::fs::symlink("data/file", scratch.path("link")).unwrap();
    later();
    scratch
}

/// The runs of `reader`, and of `writer`, which waits for it: so `reader` is decided before, whatever the order of the rest.
/// `writer` renames files to where `reader` read once its source says "two", and says nothing of it, as compile-time code of a
/// language can. `is_hidden` gives the new file the time of the old one.
fn writes_unsaid(scratch: &Scratch, unit: &str, question: &Question, is_hidden: bool) -> Ran {
    if unit != "writer" {
        return asks(scratch, unit, question);
    }
    if scratch.read("writer.src") == "two" {
        for name in ["file", "new"] {
            scratch.write("aside", "two");
            if is_hidden {
                let was = fs::metadata(scratch.path("data/file")).unwrap().modified().unwrap();
                fs::File::options().append(true).open(scratch.path("aside")).unwrap().set_modified(was).unwrap();
            }
            fs::rename(scratch.path("aside"), scratch.path("data").join(name)).unwrap();
        }
    }
    asks(scratch, unit, &file("writer.src"))
}

/// Whoever read there before was kept on what was there, and nothing showed it before the next run.
#[test]
fn whoever_read_what_a_later_unit_wrote_unsaid_is_decided_again_in_that_run() {
    for (name, question) in questions() {
        for (keeps_layers, is_hidden) in [(true, false), (true, true), (false, false), (false, true)] {
            let scratch = project();
            let run = |unit: &str| writes_unsaid(&scratch, unit, &question, is_hidden);
            let units = vec![unit("reader"), needs("writer", &["reader"])];
            let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
            looks_back(&scratch, &mut plugin);
            if keeps_layers {
                later();
                looks_back(&scratch, &mut plugin);
            }
            scratch.write("writer.src", "two");
            later();
            let ends = looks_back(&scratch, &mut plugin);
            let what = format!("{name}, layers {keeps_layers}, hidden {is_hidden}");
            assert!(matches!(ends["writer"], End::Ran(..)), "{what}: {ends:?}");
            let now = World::new(scratch.path("")).answer(&question).unwrap();
            assert_eq!(scratch.read("out/reader"), format!("{now:?}"), "{what}: {ends:?}");
            // So the next run finds nothing to do.
            let ends = looks_back(&scratch, &mut plugin);
            assert!(ends.values().all(|end| *end == KEPT), "{what}: {ends:?}");
        }
    }
}

/// What a unit says that it made or wrote is no reason for another round: the order of the units sees to that. Nor is what
/// came into a directory on the way, or what an output is that was put back.
#[test]
fn a_run_in_which_every_unit_says_what_it_wrote_decides_once() {
    let runs = |scratch: &Scratch, name: &str| {
        scratch.write(&format!("beside-{name}"), "");
        if name == "c" {
            return asks(scratch, name, &Question::Dir("said".into()));
        }
        let mut ran = asks(scratch, name, &file(&format!("{name}.src")));
        let path = format!("said/{}", scratch.read(&format!("{name}.src")));
        scratch.write(&path, "");
        ran.touched.push(Below { place: String::new(), path });
        ran
    };
    type Run = fn(&Scratch, &mut Closures) -> BTreeMap<String, End>;
    let counts = |run: Run| {
        let scratch = Scratch::new();
        ["a.src", "b.src"].iter().for_each(|name| scratch.write(name, "0"));
        later();
        let units = vec![unit("c"), unit("a"), needs("b", &["a"])];
        let mut plugin = Closures::new(units, |_, asked| yes(asked), |name| runs(&scratch, name));
        let mut counts = vec![asked_for_units(&scratch, &mut plugin, run)];
        for (turn, source) in ["a.src", "b.src", "a.src"].into_iter().enumerate() {
            scratch.write(source, &(turn + 1).to_string());
            later();
            counts.push(asked_for_units(&scratch, &mut plugin, run));
        }
        fs::remove_file(scratch.path("out/a")).unwrap();
        counts.push(asked_for_units(&scratch, &mut plugin, run));
        counts
    };
    let (with, without) = (counts(looks_back), counts(|scratch, plugin| scratch.drive(plugin)));
    assert_eq!(with, without);
    assert!(matches!(with[4].1["a"], End::Restored(_)), "{with:?}");
}

/// A host that does not ask for it gets one round, and the next run decides with nothing else changed: right one run late, and
/// never wrong for good. Also where the late write comes in the same tick of the clock as the look, leaves the size and sets
/// the time of the content back.
#[test]
fn a_host_that_does_not_ask_for_it_has_the_next_run_decide() {
    for (name, question) in questions() {
        for (keeps_layers, is_hidden) in [(true, false), (true, true), (false, false), (false, true)] {
            let scratch = project();
            let run = |unit: &str| writes_unsaid(&scratch, unit, &question, is_hidden);
            let units = vec![unit("reader"), needs("writer", &["reader"])];
            let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
            scratch.drive(&mut plugin);
            if keeps_layers {
                later();
                scratch.drive(&mut plugin);
            }
            scratch.write("writer.src", "two");
            let ends = scratch.drive(&mut plugin);
            let what = format!("{name}, layers {keeps_layers}, hidden {is_hidden}");
            assert_eq!(ends["reader"], KEPT, "{what}: {ends:?}");
            let ends = scratch.drive(&mut plugin);
            assert!(matches!(ends["reader"], End::Ran(..)) && ends["writer"] == KEPT, "{what}: {ends:?}");
            let now = World::new(scratch.path("")).answer(&question).unwrap();
            assert_eq!(scratch.read("out/reader"), format!("{now:?}"), "{what}");
        }
    }
}

/// The output of a unit that was kept is no known write of the one that ran: who writes over it is found, and it comes back.
#[test]
fn an_output_that_another_unit_wrote_over_comes_back_in_that_run() {
    let scratch = Scratch::new();
    ["a.src", "b.src"].iter().for_each(|name| scratch.write(name, "0"));
    let run = |name: &str| {
        let ran = asks(&scratch, name, &file(&format!("{name}.src")));
        if name == "b" && scratch.read("b.src") == "1" {
            scratch.write("out/a", "over it");
        }
        ran
    };
    let units = vec![unit("a"), needs("b", &["a"])];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    looks_back(&scratch, &mut plugin);
    let made = scratch.read("out/a");
    scratch.write("b.src", "1");
    later();
    let ends = looks_back(&scratch, &mut plugin);
    assert_eq!(scratch.read("out/a"), made, "{ends:?}");
    let ends = looks_back(&scratch, &mut plugin);
    assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
}

/// Two units that each write what the other has read, and say nothing of it: each run ends, after one more round at most, and
/// the next one decides again.
#[test]
fn two_units_that_write_what_the_other_read_end_each_run() {
    let scratch = Scratch::new();
    ["a.src", "b.src"].iter().for_each(|name| scratch.write(name, "0"));
    later();
    let count = Cell::new(0);
    let run = |name: &str| {
        count.set(count.get() + 1);
        assert!(count.get() < 50, "the run does not end");
        let (mine, other) = if name == "a" { ("a.src", "b.src") } else { ("b.src", "a.src") };
        let ran = asks(&scratch, name, &file(mine));
        scratch.write(other, &count.get().to_string());
        ran
    };
    let mut plugin = Closures::new(vec![unit("a"), unit("b")], |_, asked| yes(asked), run);
    for turn in 0..4 {
        let before = count.get();
        let ends = looks_back(&scratch, &mut plugin);
        assert!(ends.values().all(End::is_good), "turn {turn}: {ends:?}");
        assert!((1..=4).contains(&(count.get() - before)), "turn {turn}: {} runs", count.get() - before);
    }
}
