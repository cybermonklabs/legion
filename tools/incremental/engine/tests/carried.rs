//! A unit with `"older": N` rests on what its last N runs with a complete record asked (contract, draft 21, cases 52 and
//! 53). Its units are given as a plug-in gives them, so this file names no field of the engine that is new with the word.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::engine::Engine;
use incremental::facts::Facts;
use incremental::file::write_records;
use incremental::message::{Answer, Asked, Complete, Full, Given, Question, Ran, Verdict, Why};
use incremental::store::{ENGINE, Maker, Store};
use incremental::world::World;
use serde_json::{Value, json};
use std::cell::Cell;
use std::fs;
use std::io::{Read as _, Write as _};
use std::os::fd::{AsRawFd as _, FromRawFd as _};
use std::os::unix::fs::OpenOptionsExt as _;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::time::{Duration, Instant, SystemTime};

/// The units of the project: `u`, with `"older": N` where N is not 0.
fn units(older: usize) -> Given {
    let unit = if older == 0 { json!({"unit": "u"}) } else { json!({"unit": "u", "older": older}) };
    value(json!([unit]))
}

/// A plug-in whose unit `u` asks each file that `asks` names when it runs, as a test that goes by the clock takes another
/// way each time.
fn plugin<'a>(older: usize, asks: &'a Cell<&'static [&'static str]>) -> Closures<'a> {
    let answer = move |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => units(older),
        _ => yes(asked),
    };
    let run = |name: &str| done(name, asks.get().iter().map(|path| Asked::Alone(file(path))).collect());
    Closures::new(Vec::new(), answer, run)
}

/// The records of `u` as `show` prints them, the newest first.
fn shown(scratch: &Scratch) -> Vec<Value> {
    let shown = Command::new(env!("CARGO_BIN_EXE_incremental-engine"))
        .args(["show", "u", "--store"])
        .arg(scratch.store_dir())
        .output()
        .unwrap();
    assert!(shown.status.success(), "{}", String::from_utf8_lossy(&shown.stderr));
    String::from_utf8(shown.stdout).unwrap().lines().map(|line| serde_json::from_str(line).unwrap()).collect()
}

/// What a record carries, as `show` prints it: each question with its answer.
fn carried(record: &Value) -> Vec<(Value, Value)> {
    let pairs = record.get("carried").and_then(Value::as_array).cloned().unwrap_or_default();
    pairs.into_iter().map(|pair| (pair[0].clone(), pair[1].clone())).collect()
}

/// How many runs before that of this record each question was asked last that it carries, as `show` prints it.
fn runs_ago(record: &Value) -> Vec<(Value, u64)> {
    let carried = record.get("carried").and_then(Value::as_array).cloned().unwrap_or_default();
    carried.into_iter().map(|one| (one[0].clone(), one[2].as_u64().unwrap())).collect()
}

/// Runs `u` with a new engine on this store, whatever its records say.
fn force(scratch: &Scratch, store: Store, plugin: &mut Closures) {
    plugin.root = Some(scratch.path(""));
    let mut engine = Engine::new(World::new(scratch.path("")), store, Some(plugin), Maker::default()).unwrap();
    engine.force(vec!["u".to_owned()]);
    let ends = drive(&mut engine, &[], 1).unwrap();
    assert!(matches!(ends["u"], End::Ran(..)), "{ends:?}");
}

/// The files of the records of `u`, that of the newest first.
fn files(scratch: &Scratch) -> Vec<PathBuf> {
    let name = |record: &Value| record["id"].as_str().unwrap().split(':').next().unwrap().to_owned();
    shown(scratch).iter().map(|record| scratch.store_dir().join("records").join(name(record))).collect()
}

/// Leaves half of a file.
fn damage(file: &Path) {
    let bytes = fs::read(file).unwrap();
    fs::remove_file(file).unwrap();
    fs::write(file, &bytes[..bytes.len() / 2]).unwrap();
}

/// The answer of the engine to a file question today, as `show` prints it.
fn now(scratch: &Scratch, path: &str) -> Value {
    json!(World::new(scratch.path("")).answer(&file(path)).unwrap())
}

#[test]
fn a_unit_with_older_runs_when_what_only_an_earlier_run_asked_changes() {
    for older in [2, 0] {
        let scratch = Scratch::new();
        scratch.write("a", "1");
        scratch.write("b", "1");
        let asks = Cell::new(&["a", "b"][..]);
        let mut plugin = plugin(older, &asks);
        assert_eq!(scratch.drive(&mut plugin)["u"], End::Ran(Why::NoRecord, None));
        asks.set(&["b"]);
        scratch.write("b", "2");
        assert!(ran_for(&scratch.drive(&mut plugin)["u"], &file("b")));
        scratch.write("a", "2");
        let ends = scratch.drive(&mut plugin);
        if older == 0 {
            // Without the word it rests on what its last run asked, as before.
            assert_eq!(ends["u"], KEPT, "{ends:?}");
        } else {
            assert!(ran_for(&ends["u"], &file("a")), "a changed, which its run before the last asked: {ends:?}");
        }
    }
}

#[test]
fn a_carried_question_ends_after_n_runs() {
    let scratch = Scratch::new();
    scratch.write("a", "1");
    scratch.write("b", "1");
    let asks = Cell::new(&["a", "b"][..]);
    let mut plugin = plugin(2, &asks);
    scratch.drive(&mut plugin);
    asks.set(&["b"]);
    for b in ["2", "3", "4"] {
        scratch.write("b", b);
        assert!(ran_for(&scratch.drive(&mut plugin)["u"], &file("b")));
    }
    let records = shown(&scratch);
    let carries_a: Vec<bool> =
        records.iter().map(|record| carried(record).iter().any(|(q, _)| *q == json!(file("a")))).collect();
    // The newest first: the fourth run carries nothing, the third and the second carry a, which the first asked itself.
    assert_eq!(carries_a, [false, true, true, false], "{records:#?}");
    assert!(records[0].get("carried").is_none(), "a record that carries nothing is shown as before: {:#}", records[0]);
    scratch.write("a", "2");
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends["u"], KEPT, "more than 2 runs since a was asked: {ends:?}");
}

#[test]
fn a_carried_question_has_the_answer_of_today_and_not_that_of_the_older_record() {
    let scratch = Scratch::new();
    scratch.write("a", "1");
    scratch.write("b", "1");
    let asks = Cell::new(&["a", "b"][..]);
    let mut plugin = plugin(2, &asks);
    scratch.drive(&mut plugin);
    let then = now(&scratch, "a");
    asks.set(&["b"]);
    scratch.write("a", "2");
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &file("a")));
    let records = shown(&scratch);
    assert_eq!(carried(&records[0]), [(json!(file("a")), now(&scratch, "a"))], "{:#}", records[0]);
    assert_ne!(now(&scratch, "a"), then);
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends["u"], KEPT, "the next decision compares a with the answer of the run that carried it: {ends:?}");
}

#[test]
fn a_question_that_the_run_asked_itself_is_not_carried_again() {
    let scratch = Scratch::new();
    scratch.write("a", "1");
    scratch.write("b", "1");
    let asks = Cell::new(&["a", "b"][..]);
    let mut plugin = plugin(2, &asks);
    scratch.drive(&mut plugin);
    scratch.write("b", "2");
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &file("b")));
    let records = shown(&scratch);
    assert!(records[0].get("carried").is_none(), "{:#}", records[0]);
    let asked = records[0]["asked"].as_array().unwrap();
    assert_eq!(asked.iter().filter(|pair| pair[0] == json!(file("a"))).count(), 1, "{:#}", records[0]);
}

/// A decision looks at the newest records only, so nobody has asked yet what an older one asked.
#[test]
fn what_is_carried_from_a_record_that_no_decision_looks_at_has_the_answer_of_today() {
    let scratch = Scratch::new();
    scratch.write("a", "1");
    scratch.write("b", "0");
    let asks = Cell::new(&["a", "b"][..]);
    scratch.drive(&mut plugin(0, &asks));
    asks.set(&["b"]);
    for b in 1..=20 {
        scratch.write("b", &b.to_string());
        assert!(ran_for(&scratch.drive(&mut plugin(0, &asks))["u"], &file("b")));
    }
    scratch.write("a", "2");
    scratch.write("b", "21");
    let mut plugin = plugin(30, &asks);
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &file("b")));
    assert_eq!(carried(&shown(&scratch)[0]), [(json!(file("a")), now(&scratch, "a"))]);
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends["u"], KEPT, "nothing changed: {ends:?}");
}

#[test]
fn nothing_is_carried_from_an_incomplete_record() {
    let scratch = Scratch::new();
    scratch.write("a", "1");
    scratch.write("b", "1");
    let asks = Cell::new(&["a", "b"][..]);
    let complete = Cell::new(false);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => units(2),
        _ => yes(asked),
    };
    let run = |name: &str| {
        let ran = done(name, asks.get().iter().map(|path| Asked::Alone(file(path))).collect());
        if complete.get() { ran } else { Ran { complete: Complete::No("it skipped a part".into()), ..ran } }
    };
    let mut plugin = Closures::new(Vec::new(), answer, run);
    scratch.drive(&mut plugin);
    asks.set(&["b"]);
    complete.set(true);
    assert!(ran_without(&scratch.drive(&mut plugin)["u"], "incomplete/said", "it skipped a part"));
    assert!(shown(&scratch)[0].get("carried").is_none());
    scratch.write("a", "2");
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends["u"], KEPT, "only an incomplete record asked a: {ends:?}");
}

#[test]
fn an_incomplete_record_is_not_one_of_the_last_n() {
    let scratch = Scratch::new();
    scratch.write("a", "1");
    scratch.write("b", "1");
    let asks = Cell::new(&["a", "b"][..]);
    let complete = Cell::new(true);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => units(1),
        _ => yes(asked),
    };
    let run = |name: &str| {
        let ran = done(name, asks.get().iter().map(|path| Asked::Alone(file(path))).collect());
        if complete.get() { ran } else { Ran { complete: Complete::No("it skipped a part".into()), ..ran } }
    };
    let mut plugin = Closures::new(Vec::new(), answer, run);
    scratch.drive(&mut plugin);
    asks.set(&["b"]);
    complete.set(false);
    scratch.write("b", "2");
    scratch.drive(&mut plugin);
    complete.set(true);
    scratch.drive(&mut plugin);
    // The last complete record before the third run is that of the first, which asked a.
    assert_eq!(carried(&shown(&scratch)[0]), [(json!(file("a")), now(&scratch, "a"))]);
}

#[test]
fn a_carried_question_that_changes_during_the_run_makes_the_next_run() {
    let scratch = Scratch::new();
    scratch.write("a", "1");
    scratch.write("b", "1");
    let asks = Cell::new(&["a", "b"][..]);
    let edits = Cell::new(false);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => units(2),
        _ => yes(asked),
    };
    let run = |name: &str| {
        if edits.replace(false) {
            scratch.write("a", "2");
        }
        done(name, asks.get().iter().map(|path| Asked::Alone(file(path))).collect())
    };
    let mut plugin = Closures::new(Vec::new(), answer, run);
    scratch.drive(&mut plugin);
    asks.set(&["b"]);
    edits.set(true);
    scratch.write("b", "2");
    scratch.drive(&mut plugin);
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["u"], &file("a")), "the record has the answer of before its run: {ends:?}");
    assert_eq!(carried(&shown(&scratch)[0]), [(json!(file("a")), now(&scratch, "a"))]);
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends["u"], KEPT, "{ends:?}");
}

/// A plug-in whose unit `u` asks `["decl", X]` for each X that `asks` names, an answer that rests on the file X. `edit`
/// names a file that the next run changes before it ends.
fn declarations<'a>(
    scratch: &'a Scratch,
    asks: &'a Cell<&'static [&'static str]>,
    edit: &'a Cell<Option<&'static str>>,
) -> Closures<'a> {
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => units(2),
        Question::Own(kind, of) if kind == "decl" => layer(&scratch.read(of), &[file(of)]),
        _ => yes(asked),
    };
    let run = |name: &str| {
        let asked = asks.get().iter().map(|of| got(own("decl", of), &scratch.read(of))).collect();
        if let Some(path) = edit.take() {
            scratch.write(path, "edited while it ran");
        }
        done(name, asked)
    };
    Closures::new(Vec::new(), answer, run)
}

#[test]
fn a_carried_question_of_the_plugin_decides_with_the_answer_of_today() {
    let scratch = Scratch::new();
    scratch.write("f", "1");
    scratch.write("g", "1");
    let (asks, edit) = (Cell::new(&["f", "g"][..]), Cell::new(None));
    let mut plugin = declarations(&scratch, &asks, &edit);
    scratch.drive(&mut plugin);
    asks.set(&["g"]);
    scratch.write("g", "2");
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &own("decl", "g")));
    assert_eq!(carried(&shown(&scratch)[0]), [(json!(own("decl", "f")), json!("1"))]);
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends["u"], KEPT, "{ends:?}");
    scratch.write("f", "2");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["u"], &own("decl", "f")), "{ends:?}");
}

/// A test makes a directory with another name in each run. The question whether the one of the run before is there goes on,
/// and nobody can tell if it was there for a moment while others were made beside it.
#[test]
fn a_carried_question_that_nobody_can_follow_through_the_run_leaves_the_record_whole() {
    let scratch = Scratch::new();
    scratch.write("b", "1");
    scratch.write("made/x", "");
    let asks = Cell::new(&["made/one", "b"][..]);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => units(2),
        _ => yes(asked),
    };
    let run = |name: &str| {
        if asks.get().len() == 1 {
            scratch.write("made/two", "");
            std::fs::remove_file(scratch.path("made/two")).unwrap();
        }
        done(name, asks.get().iter().map(|path| Asked::Alone(file(path))).collect())
    };
    let mut plugin = Closures::new(Vec::new(), answer, run);
    scratch.drive(&mut plugin);
    asks.set(&["b"]);
    scratch.write("b", "2");
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &file("b")));
    assert_eq!(carried(&shown(&scratch)[0]), [(json!(file("made/one")), now(&scratch, "made/one"))]);
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends["u"], KEPT, "{ends:?}");
}

#[test]
fn a_carried_question_of_the_plugin_that_changes_during_the_run_makes_the_next_run() {
    let scratch = Scratch::new();
    scratch.write("f", "1");
    scratch.write("g", "1");
    let (asks, edit) = (Cell::new(&["f", "g"][..]), Cell::new(None));
    let mut plugin = declarations(&scratch, &asks, &edit);
    scratch.drive(&mut plugin);
    asks.set(&["g"]);
    edit.set(Some("f"));
    scratch.write("g", "2");
    scratch.drive(&mut plugin);
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["u"], &Question::Own("decl".to_owned(), "f".to_owned())), "{ends:?}");
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends["u"], KEPT, "{ends:?}");
}

/// The name of a file of the newest record of `u`, written anew at a fixed time.
/// Case 52: the record that asked `a` is gone before the next run, which takes `a` from the record between them.
#[test]
fn a_record_that_is_gone_takes_no_question_away() {
    for how in ["removed", "damaged"] {
        let scratch = Scratch::new();
        scratch.write("a", "1");
        scratch.write("b", "1");
        let asks = Cell::new(&["a", "b"][..]);
        let mut plugin = plugin(3, &asks);
        scratch.drive(&mut plugin);
        asks.set(&["b"]);
        scratch.write("b", "2");
        assert!(ran_for(&scratch.drive(&mut plugin)["u"], &file("b")));
        let first = files(&scratch).pop().unwrap();
        if how == "removed" {
            fs::remove_file(first).unwrap()
        } else {
            damage(&first)
        }
        scratch.write("b", "3");
        assert!(matches!(scratch.drive(&mut plugin)["u"], End::Ran(..)), "{how}");
        assert_eq!(runs_ago(&shown(&scratch)[0]), [(json!(file("a")), 2)], "{how}");
        scratch.write("a", "2");
        let ends = scratch.drive(&mut plugin);
        assert!(ran_for(&ends["u"], &file("a")), "{how}: a changed, which its third last run asked: {ends:?}");
    }
}

/// Only the newest record is left each time, and the number is above that of the records that a decision looks at.
#[test]
fn a_question_goes_after_n_runs_also_where_only_the_newest_record_is_left() {
    let scratch = Scratch::new();
    scratch.write("a", "1");
    scratch.write("b", "0");
    let asks = Cell::new(&["a", "b"][..]);
    let mut plugin = plugin(20, &asks);
    scratch.drive(&mut plugin);
    asks.set(&["b"]);
    for run in 1..=21_u64 {
        force(&scratch, scratch.store(), &mut plugin);
        let expected = if run <= 20 { vec![(json!(file("a")), run)] } else { Vec::new() };
        assert_eq!(runs_ago(&shown(&scratch)[0]), expected, "run {run} after the one that asked a");
        files(&scratch).into_iter().skip(1).for_each(|file| fs::remove_file(file).unwrap());
    }
}

#[test]
fn a_question_that_a_later_run_asked_again_counts_from_there() {
    let scratch = Scratch::new();
    scratch.write("a", "1");
    scratch.write("b", "1");
    let asks = Cell::new(&[][..]);
    let mut plugin = plugin(5, &asks);
    for asked in [&["a", "b"][..], &["b"], &["a", "b"], &["b"]] {
        asks.set(asked);
        force(&scratch, scratch.store(), &mut plugin);
    }
    assert_eq!(runs_ago(&shown(&scratch)[0]), [(json!(file("a")), 1)]);
}

/// Two engines with one store run the unit at once: neither record has what the other run asked.
#[test]
fn two_runs_at_once_take_no_question_from_each_other() {
    let scratch = Scratch::new();
    for name in ["a", "b", "c"] {
        scratch.write(name, "1");
    }
    let asks = Cell::new(&["b"][..]);
    let mut plugin = plugin(3, &asks);
    scratch.drive(&mut plugin);
    let beside = scratch.path("../beside");
    drop(Store::open(&beside).unwrap());
    let records = |store: &Path| names(&store.join("records"));
    let copy = |from: &Path, to: &Path| {
        let there = records(to);
        for name in records(from).into_iter().filter(|name| !there.contains(name)) {
            fs::copy(from.join("records").join(&name), to.join("records").join(&name)).unwrap();
        }
    };
    copy(&scratch.store_dir(), &beside);
    asks.set(&["a", "b"]);
    force(&scratch, scratch.store(), &mut plugin);
    asks.set(&["b", "c"]);
    force(&scratch, Store::open(&beside).unwrap(), &mut plugin);
    copy(&beside, &scratch.store_dir());
    assert_eq!(records(&scratch.store_dir()).len(), 3);
    asks.set(&["b"]);
    let ends = scratch.drive(&mut plugin);
    assert!(ran_without(&ends["u"], "lacks", "another run asked"), "no record has what both asked: {ends:?}");
    let mut both: Vec<Value> = carried(&shown(&scratch)[0]).into_iter().map(|(question, _)| question).collect();
    both.sort_by_key(ToString::to_string);
    assert_eq!(both, [json!(file("a")), json!(file("c"))]);
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends["u"], KEPT, "its new record has both: {ends:?}");
}

/// Case 53: after a step back, the record of the first run says nothing of `b`, which a later run asked.
#[test]
fn an_earlier_record_does_not_hold_without_what_a_later_run_asked() {
    for older in [10, 0] {
        let scratch = Scratch::new();
        scratch.write("a", "1");
        scratch.write("b", "1");
        let asks = Cell::new(&["a"][..]);
        let mut plugin = plugin(older, &asks);
        scratch.drive(&mut plugin);
        asks.set(&["b"]);
        scratch.write("a", "2");
        assert!(ran_for(&scratch.drive(&mut plugin)["u"], &file("a")));
        asks.set(&["a"]);
        scratch.write("a", "1");
        scratch.write("b", "2");
        let ends = scratch.drive(&mut plugin);
        if older == 0 {
            assert_eq!(ends["u"], KEPT, "without the word the first record holds, as before: {ends:?}");
            continue;
        }
        assert!(matches!(ends["u"], End::Ran(..)), "b changed, which its last run asked: {ends:?}");
        assert_eq!(carried(&shown(&scratch)[0]), [(json!(file("b")), now(&scratch, "b"))]);
        let ends = scratch.drive(&mut plugin);
        assert_eq!(ends["u"], KEPT, "it runs once, and the new record has both: {ends:?}");
    }
}

#[test]
fn an_earlier_record_that_has_all_the_questions_holds_after_a_step_back() {
    let scratch = Scratch::new();
    scratch.write("a", "1");
    scratch.write("b", "1");
    let asks = Cell::new(&["a", "b"][..]);
    let mut plugin = plugin(10, &asks);
    scratch.drive(&mut plugin);
    asks.set(&["b"]);
    scratch.write("a", "2");
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &file("a")));
    scratch.write("a", "1");
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends["u"], KEPT, "all is as at the first run, which asked both: {ends:?}");
}

/// Writes a file of records anew as an engine of another form of records writes it: its first line names that form and the
/// digest of the rest, which is still its name, so the file is whole.
fn of_form(file: &Path, form: &str) {
    let bytes = fs::read(file).unwrap();
    let end = bytes.iter().position(|byte| *byte == b'\n').unwrap();
    let name = file.file_name().unwrap().to_str().unwrap().to_owned();
    fs::remove_file(file).unwrap();
    fs::write(file, [format!("incremental records {form} {name}").as_bytes(), &bytes[end..]].concat()).unwrap();
}

/// Writes each file of records of this store anew in another form.
fn all_of_form(scratch: &Scratch, form: &str) {
    for path in fs::read_dir(scratch.store_dir().join("records")).unwrap().map(|entry| entry.unwrap().path()) {
        if fs::read(&path).unwrap().starts_with(b"incremental records 8 ") {
            of_form(&path, form);
        }
    }
}

/// Case 52, where it is the last run whose record is gone. A damaged file says that something was there, and so does a whole
/// one that another version wrote: a missing record never means fewer questions.
#[test]
fn a_unit_runs_where_a_file_that_it_cannot_read_can_have_its_last_run() {
    for (older, how, runs) in [
        (3, "damaged", true),
        (0, "damaged", false),
        (3, "of another version", true),
        (0, "of another version", false),
        (3, "removed", false),
    ] {
        let scratch = Scratch::new();
        scratch.write("a", "1");
        scratch.write("b", "1");
        let asks = Cell::new(&["b"][..]);
        let mut plugin = plugin(older, &asks);
        scratch.drive(&mut plugin);
        asks.set(&["a", "b"]);
        force(&scratch, scratch.store(), &mut plugin);
        let last = files(&scratch).remove(0);
        match how {
            "damaged" => damage(&last),
            "removed" => fs::remove_file(&last).unwrap(),
            _ => of_form(&last, "9"),
        }
        scratch.write("a", "2");
        let ends = scratch.drive(&mut plugin);
        let words = if how == "damaged" { "is damaged" } else { "is of another version" };
        assert_eq!(ran_without(&ends["u"], "lacks", words), runs, "older {older}, {how}: {ends:?}");
        let ends = scratch.drive(&mut plugin);
        assert_eq!(ends["u"], KEPT, "older {older}, {how}: it runs once: {ends:?}");
    }
}

/// Engines of two forms of records on one store, as "older": 10 of the Go plug-in has it: up and back in one checkout, then two
/// branches in turns. Each time the engine of the newer form runs last and asks `a` too, `a` changes, and the older engine
/// decides. It cannot read that file, so it has to take it for a run that asked more (case 52), and it runs once; from then on
/// its own record is the later one.
#[test]
fn a_unit_with_older_runs_runs_once_where_a_file_of_another_form_can_have_its_last_run() {
    let scratch = Scratch::new();
    scratch.write("a", "1");
    scratch.write("b", "1");
    let asks = Cell::new(&["b"][..]);
    let mut plugin = plugin(10, &asks);
    scratch.drive(&mut plugin);
    for turn in 0..3 {
        asks.set(&["a", "b"]);
        force(&scratch, scratch.store(), &mut plugin);
        of_form(&files(&scratch).remove(0), "9");
        asks.set(&["b"]);
        scratch.write("a", &(turn + 2).to_string());
        let ends = scratch.drive(&mut plugin);
        assert!(ran_without(&ends["u"], "lacks", "is of another version"), "turn {turn}: {ends:?}");
        let ends = scratch.drive(&mut plugin);
        assert_eq!(ends["u"], KEPT, "turn {turn}: it runs once: {ends:?}");
    }
}

/// Files of another form that are older than the unit's own records start nothing: one that another engine wrote before, and
/// all files of the store after an ordinary upgrade. The unit runs as without them: once, as it has no record, then for what
/// changes.
#[test]
fn a_file_of_another_form_older_than_the_last_record_starts_nothing() {
    for (how, form) in [("an older file of a newer form", "9"), ("an upgrade", "6")] {
        let scratch = Scratch::new();
        scratch.write("a", "1");
        scratch.write("b", "1");
        let asks = Cell::new(&["a", "b"][..]);
        let mut plugin = plugin(10, &asks);
        scratch.drive(&mut plugin);
        if form == "6" {
            scratch.write("a", "2");
            scratch.drive(&mut plugin);
        }
        all_of_form(&scratch, form);
        asks.set(&["b"]);
        assert_eq!(scratch.drive(&mut plugin)["u"], End::Ran(Why::NoRecord, None), "{how}");
        assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "{how}");
        scratch.write("b", "2");
        assert!(ran_for(&scratch.drive(&mut plugin)["u"], &file("b")), "{how}");
        assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "{how}");
    }
}

/// The name of a file with the record of `u`, without the commit of the engine that made it: with it, each commit has another name.
fn written_anew(scratch: &Scratch) -> String {
    let store = scratch.store();
    let record = store.records("u")[0].clone();
    let mut maker = Maker::clone(&record.maker);
    assert_eq!(maker.by.remove(ENGINE).as_deref(), Some(incremental::COMMIT));
    write_records(&store.facts, &maker, 1, &[(*record).clone()]).0
}

#[test]
fn without_the_word_a_record_is_written_as_before_it() {
    let scratch = Scratch::new();
    scratch.write("a", "1");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(..) => found("x"),
        _ => yes(asked),
    };
    let run = |name: &str| done(name, vec![Asked::Alone(file("a")), got(own("decl", "f"), "x")]);
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    scratch.drive(&mut plugin);
    // Written by the same test on ff37d003d07, before the word and with what a unit sees in part.
    assert_eq!(written_anew(&scratch), "8d55f42d6d571dfe0e2cc5157b5088405698f92ba386f75010165e17ede56796");
}

/// What the record of `u` carries after one more run of it.
fn carried_by(scratch: &Scratch, plugin: &mut Closures) -> Vec<(Value, Value)> {
    force(scratch, scratch.store(), plugin);
    carried(&shown(scratch)[0])
}

#[test]
fn nothing_is_carried_from_a_run_of_another_version_of_the_plugin() {
    for (version, carries) in [("1", true), ("2", false)] {
        let scratch = Scratch::new();
        scratch.write("a", "1");
        scratch.write("b", "1");
        let asks = Cell::new(&["a", "b"][..]);
        let mut plugin = plugin(2, &asks);
        assert_eq!(carried_by(&scratch, &mut plugin), []);
        asks.set(&["b"]);
        plugin.version = version;
        // It has to run whatever its records say, so nothing has asked for the answer of `a` before.
        let carried = carried_by(&scratch, &mut plugin);
        let of_a = [(json!(file("a")), now(&scratch, "a"))];
        assert_eq!(carried, if carries { &of_a[..] } else { &[] }, "version {version}");
    }
}

#[test]
fn a_record_that_only_states_a_run_anew_is_not_one_of_the_last_n() {
    let scratch = Scratch::new();
    scratch.write("a", "1");
    scratch.write("b", "1");
    let all = Cell::new("x");
    let asks = Cell::new(&["a", "b"][..]);
    let gives = own("who gives", "C");
    let answer = |asker: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => {
            value(json!([{"unit": "u", "asker": "A", "standpoint": own("view", "A"), "older": 2}]))
        }
        Question::Own(kind, _) if kind == "view" => steady("x"),
        Question::Own(..) if asker.is_none() => {
            let (answer, rests_on) = (Some(Answer::Found(all.get().to_owned())), vec![Question::Made(())]);
            Given::Full(Full { answer, by_asker: true, rests_on, complete: Complete::Yes, ..full() })
        }
        Question::Own(..) => steady("x"),
        _ => yes(asked),
    };
    let run = |name: &str| {
        let files = asks.get().iter().map(|path| Asked::Alone(file(path)));
        done(name, files.chain([got(gives.clone(), "x")]).collect())
    };
    let mut plugin = Closures::new(Vec::new(), answer, run);
    scratch.drive(&mut plugin);
    asks.set(&["b"]);
    scratch.write("b", "2");
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &file("b")));
    // The answer for all changes twice and the one for the asker does not: each time the record is stated anew.
    let files = || names(&scratch.store_dir().join("records")).len();
    for text in ["x y", "x y z"] {
        let before = files();
        all.set(text);
        assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
        assert_eq!(files(), before + 1);
    }
    scratch.write("b", "3");
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &file("b")));
    assert_eq!(carried(&shown(&scratch)[0]), [(json!(file("a")), now(&scratch, "a"))]);
}

/// What the word costs on a project with the size of the tests of one Go package (cistore): 284 units, each of which asks
/// about 2,500 of 9,837 questions of the plug-in, about 500 of them others in each run. Each answer rests on one of 63 files.
/// Every unit runs 12 times, and then all are decided once more, with nothing changed. Run it with
/// `cargo test --release --test carried -- --ignored --nocapture`.
#[test]
#[ignore = "a measurement of a minute or more"]
fn what_older_costs() {
    const UNITS: usize = 284;
    const QUESTIONS: usize = 9_837;
    const FILES: usize = 63;
    const RUNS: usize = 12;
    let median = |mut all: Vec<Duration>| {
        all.sort();
        all[all.len() / 2]
    };
    for older in [0, 10] {
        let scratch = Scratch::new();
        for number in 0..FILES {
            scratch.write(&format!("p/{number}"), &number.to_string());
        }
        let names: Vec<String> = (0..UNITS).map(|number| format!("u{number:03}")).collect();
        let units: Vec<Value> = names.iter().map(|name| json!({"unit": name, "older": older})).collect();
        let text = |question: usize| format!("{question} in {}", question % FILES);
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Units(None) => value(json!(units)),
            Question::Own(kind, of) if kind == "decl" => {
                let of: usize = of.parse().unwrap();
                layer(&text(of), &[file(&format!("p/{}", of % FILES))])
            }
            _ => yes(asked),
        };
        let run = Cell::new(0_u64);
        let ran = |name: &str| {
            let unit: usize = name[1..].parse().unwrap();
            let mut seed = (unit as u64 + 1).wrapping_mul(0x9E37_79B9_7F4A_7C15) ^ (run.get() + 1) << 32;
            let mut random = || {
                seed ^= seed << 13;
                seed ^= seed >> 7;
                seed ^= seed << 17;
                seed as usize % QUESTIONS
            };
            let same = (0..2_000).map(|place| (unit * 34 + place) % QUESTIONS);
            let mut asked: Vec<usize> = same.chain((0..500).map(|_| random())).collect();
            asked.sort_unstable();
            asked.dedup();
            done(name, asked.into_iter().map(|one| got(own("decl", &one.to_string()), &text(one))).collect())
        };
        let mut plugin = Closures::new(Vec::new(), answer, ran);
        let mut runs = Vec::new();
        for number in 0..RUNS {
            run.set(number as u64);
            let mut engine = scratch.engine(&mut plugin);
            engine.force(names.clone());
            let started = Instant::now();
            let ends = drive(&mut engine, &[], 4).unwrap();
            runs.push(started.elapsed());
            assert!(ends.values().all(|end| matches!(end, End::Ran(..))), "{ends:?}");
        }
        let mut decisions = Vec::new();
        for _ in 0..5 {
            let mut engine = scratch.engine(&mut plugin);
            let units = engine.units(None).unwrap();
            let started = Instant::now();
            let verdicts = engine.hold(&units).unwrap();
            decisions.push(started.elapsed());
            assert!(verdicts.iter().all(|verdict| matches!(verdict, Verdict::Keep { .. })), "{verdicts:?}");
        }
        let store = scratch.store();
        let newest = names.iter().map(|name| store.records(name)[0].clone());
        let alone: usize = newest
            .clone()
            .map(|record| write_records(&store.facts, &record.maker, 1, &[(*record).clone()]).1.len())
            .sum();
        let notes: usize = newest.map(|record| record.notes.iter().map(|list| list.len()).sum::<usize>()).sum();
        let files = std::fs::read_dir(scratch.store_dir().join("records")).unwrap();
        let written: u64 = files.map(|file| file.unwrap().metadata().unwrap().len()).sum();
        println!(
            "older {older}: {} questions in the newest record of a unit on average, {} bytes for it in a file of its own; \
             {} bytes for each of the {} records in the store; deciding about all {UNITS} units with nothing changed: {:?} \
             (median of 5); a round that runs all: {:?} (median of {RUNS})",
            notes / UNITS,
            alone / UNITS,
            written / (UNITS * RUNS) as u64,
            UNITS * RUNS,
            median(decisions),
            median(runs),
        );
    }
}

/// Where these files of records come when somebody lists the directory.
fn places(scratch: &Scratch, files: [&Path; 3]) -> [usize; 3] {
    let all = fs::read_dir(scratch.store_dir().join("records")).unwrap();
    let all: Vec<PathBuf> = all.map(|entry| entry.unwrap().path()).collect();
    files.map(|file| all.iter().position(|one| one == file).unwrap())
}

/// Puts a pipe into `records/` that whoever lists the directory comes to after the first file and before the second. It has the
/// name of a whole file of records, whose bytes this gives: who gets them from the pipe has read a file like any other. None
/// where the names of the two do not let one come between: how a directory is listed goes by the names or by who came last.
fn pipe_between(scratch: &Scratch, first: &Path, second: &Path) -> Option<(PathBuf, Vec<u8>)> {
    let aside = scratch.path("aside");
    (1..50).find_map(|turn| {
        let (named, bytes) = write_records(&Facts::default(), &Maker::default(), turn, &[]);
        let pipe = scratch.store_dir().join("records").join(&named);
        let text = std::ffi::CString::new(pipe.to_str().unwrap()).unwrap();
        // SAFETY: the text ends with its zero and lives until the call returns.
        assert_eq!(unsafe { libc::mkfifo(text.as_ptr(), 0o600) }, 0);
        fs::copy(first, &aside).unwrap();
        fs::remove_file(first).unwrap();
        fs::copy(&aside, first).unwrap();
        let [one, between, other] = places(scratch, [first, &pipe, second]);
        if one < between && between < other {
            return Some((pipe, bytes));
        }
        fs::remove_file(&pipe).unwrap();
        None
    })
}

/// The last run asked `b`, and the one before it only `a`. An engine has read the record of the earlier run when another
/// process removes both, as nobody used them for long, and does not find the later one any more. `b` changed meanwhile. By the
/// record that it has `u` would be kept, although its last run asked `b`.
#[test]
fn a_record_does_not_hold_because_a_later_one_went_while_the_store_was_read() {
    let asks = Cell::new(&["a"][..]);
    let mut plugin = plugin(2, &asks);
    let scene = (0..100).find_map(|_| {
        let scratch = Scratch::new();
        scratch.write("a", "1");
        scratch.write("b", "1");
        asks.set(&["a"]);
        assert_eq!(scratch.drive(&mut plugin)["u"], End::Ran(Why::NoRecord, None));
        asks.set(&["b"]);
        force(&scratch, scratch.store(), &mut plugin);
        let [later, earlier] = files(&scratch).try_into().unwrap();
        let (pipe, bytes) = pipe_between(&scratch, &earlier, &later)?;
        Some((scratch, earlier, later, pipe, bytes))
    });
    let (scratch, earlier, later, pipe, bytes) = scene.expect("no pipe came between two files");
    for file in [&later, &earlier] {
        let long_ago = SystemTime::now() - Duration::from_secs(40 * 24 * 60 * 60);
        fs::File::options().append(true).open(file).unwrap().set_modified(long_ago).unwrap();
    }
    scratch.write("b", "2");
    let store = scratch.store_dir();
    let ends = std::thread::scope(|scope| {
        scope.spawn(|| {
            // A pipe that nobody reads can not be opened to write at once, so here the engine has come to it.
            let mut to = loop {
                match fs::File::options().write(true).custom_flags(libc::O_NONBLOCK).open(&pipe) {
                    Ok(to) => break to,
                    Err(error) => assert_eq!(error.raw_os_error(), Some(libc::ENXIO), "{error}"),
                }
                std::thread::sleep(Duration::from_millis(1));
            };
            fs::remove_file(&pipe).unwrap();
            let mut collect = Command::new(env!("CARGO_BIN_EXE_incremental-engine"));
            let ran = collect.args(["collect", "--days", "30", "--store"]).arg(&store).output().unwrap();
            assert!(ran.status.success(), "{}", String::from_utf8_lossy(&ran.stderr));
            assert_eq!([earlier.exists(), later.exists()], [false; 2], "{}", String::from_utf8_lossy(&ran.stdout));
            to.write_all(&bytes).unwrap();
        });
        scratch.drive(&mut plugin)
    });
    assert_eq!(ends["u"], End::Ran(Why::NoRecord, None));
}

/// Another process writes a file of records anew and removes the old one, before or after this store looks for new files. What
/// is in it stays known, once, whichever of the two names comes first in the order of names. What is gone is forgotten.
#[test]
fn a_store_that_looks_again_has_what_is_there() {
    let mut orders = [0; 2];
    for turn in 0..40 {
        let scratch = Scratch::new();
        scratch.write("a", "1");
        let asks = Cell::new(&["a"][..]);
        scratch.drive(&mut plugin(0, &asks));
        let mut store = scratch.store();
        let packed = store.packed("u").unwrap().unwrap();
        let [old] = files(&scratch).try_into().unwrap();
        let new = scratch.store_dir().join("records").join(&packed.name);
        assert_ne!(old, new);
        orders[usize::from(old < new)] += 1;
        fs::write(&new, &packed.bytes).unwrap();
        if turn % 2 == 0 {
            store.refresh().unwrap();
            assert_eq!(store.records("u").len(), 1);
        }
        fs::remove_file(&old).unwrap();
        for _ in 0..2 {
            store.refresh().unwrap();
            let ids: Vec<&str> = store.records("u").iter().map(|record| record.id.as_str()).collect();
            assert_eq!(ids, [format!("{}:0", packed.name)]);
        }
        fs::remove_file(&new).unwrap();
        store.refresh().unwrap();
        assert_eq!((store.records("u").len(), store.units().count()), (0, 0));
    }
    assert!(orders.iter().all(|count| *count > 0), "{orders:?}");
}

/// What `work` does in `records/`, in its order: the name of each file that comes, with true, or goes, with false.
fn steps(scratch: &Scratch, work: impl FnOnce()) -> Vec<(bool, String)> {
    let text = std::ffi::CString::new(scratch.store_dir().join("records").to_str().unwrap()).unwrap();
    // SAFETY: it takes no memory of this process.
    let events = unsafe { libc::inotify_init1(libc::IN_CLOEXEC | libc::IN_NONBLOCK) };
    assert!(events >= 0);
    // SAFETY: nobody else has this descriptor.
    let mut events = unsafe { fs::File::from_raw_fd(events) };
    let kinds = libc::IN_DELETE | libc::IN_MOVED_TO | libc::IN_CREATE;
    // SAFETY: the text ends with its zero and lives until the call returns.
    assert!(unsafe { libc::inotify_add_watch(events.as_raw_fd(), text.as_ptr(), kinds) } >= 0);
    work();
    let mut told = [0; 1 << 14];
    let length = events.read(&mut told).unwrap();
    // Each event is four numbers, the second says its kind and the last how long the name after it is, with zeros at its end.
    let (mut rest, mut steps) = (&told[..length], Vec::new());
    while let Some((head, after)) = rest.split_at_checked(size_of::<libc::inotify_event>()) {
        let number = |place: usize| u32::from_ne_bytes(head[4 * place..][..4].try_into().unwrap());
        let (named, next) = after.split_at(number(3) as usize);
        let name = named.iter().copied().take_while(|byte| *byte != 0).collect();
        steps.push((number(1) & libc::IN_DELETE == 0, String::from_utf8(name).unwrap()));
        rest = next;
    }
    steps
}

fn name_of(file: &Path) -> String {
    file.file_name().unwrap().to_str().unwrap().to_owned()
}

/// Makes a copy of a directory, with its times.
fn copy_dir(from: &Path, to: &Path) {
    assert!(Command::new("cp").arg("-a").args([from, to]).status().unwrap().success());
}

/// Says that these files were written or used last 40 days ago.
fn long_ago(files: &[&PathBuf]) {
    for file in files {
        let then = SystemTime::now() - Duration::from_secs(40 * 24 * 60 * 60);
        fs::File::options().append(true).open(file).unwrap().set_modified(then).unwrap();
    }
}

/// Collecting removes the oldest records first: another process can read the store at any moment of it, or this one can be
/// stopped, and then a unit must not have an earlier record without a later one.
#[test]
fn collecting_removes_the_oldest_first() {
    let scratch = Scratch::new();
    let asks = Cell::new(&["a"][..]);
    let mut plugin = plugin(2, &asks);
    for content in ["1", "2", "3", "4", "5", "6"] {
        scratch.write("a", content);
        scratch.drive(&mut plugin);
    }
    let oldest_first: Vec<_> = files(&scratch).iter().rev().map(|file| (false, name_of(file))).collect();
    let removed = steps(&scratch, || {
        assert_eq!(scratch.store().collect(Duration::ZERO, 16).unwrap().records, 6);
    });
    assert_eq!(removed, oldest_first);
}

/// One run has recorded `u` and `v` in one file, and `u` ran once more and asked `b`. Then only `v` was in use. All that `u` has
/// goes, also what is in the file that `v` keeps: by its earlier record it would be kept when `b` changes. That is so after
/// each step of the collection too, since it can be stopped there.
#[test]
fn collecting_takes_all_of_a_unit_also_from_a_file_that_another_one_keeps() {
    let scratch = Scratch::new();
    ["a", "b", "c"].iter().for_each(|name| scratch.write(name, "1"));
    let asks = Cell::new(&["a"][..]);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => value(json!([{"unit": "u", "older": 2}, {"unit": "v", "older": 2}])),
        _ => yes(asked),
    };
    let run = |name: &str| {
        let asks = if name == "u" { asks.get() } else { &["c"] };
        done(name, asks.iter().map(|path| Asked::Alone(file(path))).collect())
    };
    let mut plugin = Closures::new(Vec::new(), answer, run);
    scratch.drive(&mut plugin);
    asks.set(&["b"]);
    force(&scratch, scratch.store(), &mut plugin);
    scratch.write("c", "2");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    let [later, both] = files(&scratch).try_into().unwrap();
    let of_v = scratch.store().records("v").to_vec();
    assert_eq!([of_v.len(), 2], [2, names(&scratch.store_dir().join("records")).len() - 1]);
    assert!(of_v[1].id.starts_with(&name_of(&both)), "one file has the first record of each");
    long_ago(&[&both, &later]);
    let used = fs::metadata(&both).unwrap().modified().unwrap();
    let before = scratch.path("before");
    copy_dir(&scratch.store_dir(), &before);

    let steps = steps(&scratch, || {
        assert_eq!(scratch.store().collect(Duration::from_secs(30 * 24 * 60 * 60), 16).unwrap().records, 1);
    });
    let store = scratch.store();
    assert!(store.records("u").is_empty());
    let same =
        |one: &incremental::store::Record| (one.first().to_owned(), one.at_ms, one.notes.len(), one.maker.clone());
    let left: Vec<_> = store.records("v").iter().map(|one| same(one)).collect();
    assert_eq!(left, of_v.iter().map(|one| same(one)).collect::<Vec<_>>());
    let new = scratch.store_dir().join("records").join(store.records("v")[1].id.split(':').next().unwrap());
    assert_eq!(fs::metadata(&new).unwrap().modified().unwrap(), used);
    assert_eq!(steps, [(true, name_of(&new)), (false, name_of(&both)), (false, name_of(&later))]);

    let after = scratch.path("after");
    copy_dir(&scratch.store_dir(), &after);
    scratch.write("b", "2");
    for done in 0..=steps.len() {
        fs::remove_dir_all(scratch.store_dir()).unwrap();
        copy_dir(&before, &scratch.store_dir());
        for (comes, name) in &steps[..done] {
            let place = scratch.store_dir().join("records").join(name);
            if *comes {
                fs::copy(after.join("records").join(name), place).unwrap();
            } else {
                fs::remove_file(place).unwrap();
            }
        }
        assert_eq!(scratch.store().records("v").len(), 2);
        let ends = scratch.drive(&mut plugin);
        assert!(matches!(ends["u"], End::Ran(..)), "b changed, which its last run asked: {ends:?} after {done} steps");
        assert_eq!(ends["v"], KEPT, "after {done} steps");
    }
}

/// A step back: an earlier record is in use, and nobody used the last one for long. Neither goes.
#[test]
fn collecting_leaves_all_of_a_unit_where_an_earlier_record_is_in_use() {
    let scratch = Scratch::new();
    let asks = Cell::new(&["a"][..]);
    let mut plugin = plugin(0, &asks);
    for text in ["1", "2"] {
        scratch.write("a", text);
        assert!(matches!(scratch.drive(&mut plugin)["u"], End::Ran(..)));
    }
    let [later, _] = files(&scratch).try_into().unwrap();
    long_ago(&[&later]);
    assert_eq!(scratch.store().collect(Duration::from_secs(30 * 24 * 60 * 60), 16).unwrap().records, 0);
    for text in ["1", "2"] {
        scratch.write("a", text);
        assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "a is {text}");
    }
}

/// Eighteen engines with one store run the unit at once, so none has what another run asked. The first to end asked `a`, all
/// others only `b`. The unit rests on what its last twenty runs asked, which is more than a collection leaves of a unit else:
/// without the first record it would be kept when `a` changes.
#[test]
fn collecting_leaves_as_many_runs_as_a_unit_rests_on() {
    let scratch = Scratch::new();
    ["a", "b"].iter().for_each(|name| scratch.write(name, "1"));
    let asks = Cell::new(&["a"][..]);
    let mut plugin = plugin(20, &asks);
    // A run of another project may have said a smaller number before.
    scratch.store().rests_on_runs(3).unwrap();
    let stores: Vec<Store> = (0..18).map(|_| scratch.store()).collect();
    for store in stores {
        force(&scratch, store, &mut plugin);
        asks.set(&["b"]);
    }
    assert!(shown(&scratch).iter().all(|record| carried(record).is_empty()), "each has what its own run asked");
    scratch.store().collect(Duration::from_secs(30 * 24 * 60 * 60), 16).unwrap();
    scratch.write("a", "2");
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(ends["u"], End::Ran(..)), "a changed, which one of its last runs asked: {ends:?}");
}

/// The first record of `u` is in one file with that of `v`, and it was stated anew after that, so only the later statement
/// counts. When all of `u` goes, the first one must not count again: the last run asked `b`, which it does not have.
#[test]
fn collecting_takes_a_record_also_from_where_it_was_stated_first() {
    let scratch = Scratch::new();
    ["a", "b", "c"].iter().for_each(|name| scratch.write(name, "1"));
    let (all, asks) = (Cell::new("x"), Cell::new(&["a"][..]));
    let gives = own("who gives", "C");
    let answer = |asker: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => {
            let view = own("view", "A");
            value(json!([{"unit": "u", "asker": "A", "standpoint": view, "older": 2}, {"unit": "v", "older": 2}]))
        }
        Question::Own(kind, _) if kind == "view" => steady("x"),
        Question::Own(..) if asker.is_none() => {
            let (answer, rests_on) = (Some(Answer::Found(all.get().to_owned())), vec![Question::Made(())]);
            Given::Full(Full { answer, by_asker: true, rests_on, complete: Complete::Yes, ..full() })
        }
        Question::Own(..) => steady("x"),
        _ => yes(asked),
    };
    let run = |name: &str| match name {
        "u" => {
            let files = asks.get().iter().map(|path| Asked::Alone(file(path)));
            done(name, files.chain([got(gives.clone(), "x")]).collect())
        }
        _ => done(name, vec![Asked::Alone(file("c"))]),
    };
    let mut plugin = Closures::new(Vec::new(), answer, run);
    scratch.drive(&mut plugin);
    all.set("x y");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    asks.set(&["b"]);
    force(&scratch, scratch.store(), &mut plugin);
    let records = scratch.store_dir().join("records");
    let old: Vec<PathBuf> = names(&records).iter().map(|name| records.join(name)).collect();
    assert_eq!(old.len(), 3, "the first of both, the second statement, and the last run");
    long_ago(&old.iter().collect::<Vec<_>>());
    scratch.write("c", "2");
    assert!(ran_for(&scratch.drive(&mut plugin)["v"], &file("c")));
    long_ago(&old.iter().collect::<Vec<_>>());
    scratch.store().collect(Duration::from_secs(30 * 24 * 60 * 60), 16).unwrap();
    assert_eq!(scratch.store().records("v").len(), 2);
    scratch.write("b", "2");
    assert_eq!(scratch.drive(&mut plugin)["u"], End::Ran(Why::NoRecord, None));
}

/// One collection at a time takes records out, and it goes by what is there then. Else one could write a record of a unit anew
/// while another one, which does not know that file, removes all others of that unit.
#[test]
fn collecting_waits_for_another_collection_and_reads_what_that_left() {
    let scratch = Scratch::new();
    let asks = Cell::new(&["a"][..]);
    let mut plugin = plugin(2, &asks);
    scratch.write("a", "1");
    scratch.drive(&mut plugin);
    let records = scratch.store_dir().join("records");
    let [first] = files(&scratch).try_into().unwrap();
    let mut store = scratch.store();
    let other = fs::File::open(&records).unwrap();
    other.lock().unwrap();
    std::thread::scope(|scope| {
        let dir = scratch.store_dir();
        let collects = scope.spawn(move || {
            let mut collect = Command::new(env!("CARGO_BIN_EXE_incremental-engine"));
            collect.args(["collect", "--days", "0", "--store"]).arg(dir).output().unwrap().status.success()
        });
        std::thread::sleep(Duration::from_millis(300));
        assert!(first.exists(), "it did not wait");
        other.unlock().unwrap();
        assert!(collects.join().unwrap());
    });
    assert!(!first.exists());
    // This store was opened before that.
    assert_eq!(store.collect(Duration::from_secs(1000), 16).unwrap(), incremental::store::Collected::default());
    assert!(store.records("u").is_empty());
}
