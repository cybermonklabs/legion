//! Stores that older versions of this engine left: `stores/<number>` has the records and the objects that the engine whose
//! records had that number wrote, for one unit that copies `in.txt`. That engine kept the unit by them.
//!
//! This engine reads the version before its own, which is 7. `stores/7-host` is what that engine wrote for a host with the units
//! [`UNITS`], and the tests ask this engine for what that one said of them.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::engine::Engine;
use incremental::message::{Question, Unit, Verdict, Why};
use incremental::store::{Maker, Store};
use incremental::world::World;
use serde_json::{Value, json};
use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};

/// Those that this engine does not read.
const OLDER: [&str; 2] = ["5", "6"];

/// Puts what an older version left into the store of this project. Gives the names of its files of records.
fn put(scratch: &Scratch, number: &str) -> Vec<String> {
    let from = Path::new(env!("CARGO_MANIFEST_DIR")).join("tests/stores").join(number);
    drop(scratch.store());
    for part in ["records", "objects", "withdrawals"] {
        for name in if from.join(part).is_dir() { names(&from.join(part)) } else { Vec::new() } {
            fs::copy(from.join(part).join(&name), scratch.store_dir().join(part).join(&name)).unwrap();
        }
    }
    names(&from.join("records"))
}

/// Runs the one unit, and gives what is said of it.
fn run(scratch: &Scratch) -> String {
    let mut engine = engine_program();
    engine.arg("run").arg("--store").arg(scratch.store_dir()).arg("--root").arg(scratch.path(""));
    engine.args(["--watch", "--", env!("CARGO_BIN_EXE_marked-plugin"), "all=copy:in.txt"]);
    let ran = engine.output().unwrap();
    let said = [ran.stdout, ran.stderr].map(|said| String::from_utf8_lossy(&said).into_owned()).concat();
    assert!(ran.status.success(), "{said}");
    said
}

#[test]
fn a_record_of_an_older_version_is_not_read_and_the_next_run_makes_its_own() {
    for number in OLDER {
        let scratch = Scratch::new();
        scratch.write("in.txt", "one");
        let older = put(&scratch, number);
        assert_eq!(older.len(), 1, "{number}");
        let store = scratch.store();
        assert!(store.records("all").is_empty(), "{number}: a record of it is used");
        let refused: Vec<String> = store.refused.iter().map(ToString::to_string).collect();
        assert!(matches!(&refused[..], [one] if one.contains("its first line is not")), "{number}: {refused:?}");
        drop(store);
        let said = run(&scratch);
        assert!(said.contains("all: it has no record"), "{number}: {said}");
        assert_eq!(scratch.read("in.txt.made"), "ONE");
        // The control: what this version wrote beside it is read, and holds.
        assert_eq!(scratch.store().records("all").len(), 1, "{number}");
        let said = run(&scratch);
        assert!(said.contains("kept"), "{number}: {said}");
    }
}

/// Nobody knows what such a file names, so a collection removes nothing before somebody says that it may go.
#[test]
fn a_collection_throws_the_records_of_an_older_version_away_where_it_may() {
    for number in OLDER {
        let scratch = Scratch::new();
        scratch.write("in.txt", "one");
        let older = put(&scratch, number);
        run(&scratch);
        let collect = |more: &[&str]| {
            let mut engine = engine_program();
            engine.arg("collect").arg("--store").arg(scratch.store_dir()).args(more).output().unwrap().status.success()
        };
        let has_older = || names(&scratch.store_dir().join("records")).iter().any(|name| older.contains(name));
        assert!(!collect(&[]) && has_older(), "{number}");
        assert!(collect(&["--drop-refused"]) && !has_older(), "{number}");
        assert!(scratch.store().refused.is_empty(), "{number}");
        assert!(run(&scratch).contains("kept"), "{number}: the record of this version went too");
    }
}

/// The units of `stores/7-host`. The first four have a result that holds. The engine of version 7 said of the others that
/// `moves.txt` changed while `moves` ran, that `fails` failed, and that `gone` was withdrawn.
const UNITS: [&str; 7] = ["name", "right", "content", "carries", "moves", "fails", "gone"];
const GOOD: [&str; 4] = ["name", "right", "content", "carries"];

/// The project as it was when the engine of version 7 looked at it last, with the store that it left.
fn left_by_7() -> Scratch {
    let scratch = Scratch::new();
    for (path, text) in [("tools/a/tool", "a"), ("tools/b/tool", "b"), ("prog", "prog")] {
        scratch.write(path, text);
        mode(&scratch, path, 0o755);
    }
    for (path, text) in [("in.txt", "one"), ("x.txt", "one"), ("y.txt", "two"), ("moves.txt", "two")] {
        scratch.write(path, text);
    }
    assert_eq!(put(&scratch, "7-host").len(), 2);
    scratch
}

fn mode(scratch: &Scratch, path: &str, bits: u32) {
    fs::set_permissions(scratch.path(path), fs::Permissions::from_mode(bits)).unwrap();
}

/// What the engine says of each of [`UNITS`], which then gives these out. It is asked in a process of its own: as in the run that the
/// store is from, `PATH` names both directories from the root.
fn hold(scratch: &Scratch, give: &[&str]) -> BTreeMap<String, Value> {
    let mut asks = program(std::env::current_exe().unwrap());
    asks.args(["--exact", "what_an_engine_says_in_a_process_of_its_own", "--nocapture"]).current_dir(scratch.path(""));
    asks.env("PATH", "tools/a:tools/b").env("ASKS", json!([scratch.store_dir(), give]).to_string());
    let asked = asks.output().unwrap();
    let said = [asked.stdout, asked.stderr].map(|said| String::from_utf8_lossy(&said).into_owned()).concat();
    let told = said.lines().find_map(|line| line.split_once("TOLD ")).unwrap_or_else(|| panic!("{said}"));
    serde_json::from_str(told.1).unwrap()
}

/// The process that [`hold`] starts.
#[test]
fn what_an_engine_says_in_a_process_of_its_own() {
    let Ok(asks) = std::env::var("ASKS") else { return };
    let (store, give): (PathBuf, Vec<String>) = serde_json::from_str(&asks).unwrap();
    let world = World::new(std::env::current_dir().unwrap());
    let maker = Maker { plugin: "older-host".to_owned(), version: "1".to_owned(), ..Maker::default() };
    let mut engine = Engine::new(world, Store::open_to_run(&store).unwrap(), None, maker).unwrap();
    let known = |unit: &str| {
        [(Question::MayKeep(unit.to_owned()), found("yes")), (Question::Asks(unit.to_owned()), value(json!({})))]
    };
    engine.found(None, UNITS.iter().flat_map(|unit| known(unit)).collect());
    let units = UNITS.map(|name| Unit { carry_runs: usize::from(name == "carries"), ..unit(name) });
    let mut told: BTreeMap<String, Verdict> =
        UNITS.map(str::to_owned).into_iter().zip(engine.hold(&units).unwrap()).collect();
    for unit in &give {
        told.insert(unit.clone(), engine.give(unit).unwrap().unwrap());
    }
    if !give.is_empty() {
        assert!(engine.finish_all().unwrap().is_empty());
    }
    engine.close().unwrap();
    println!("TOLD {}", serde_json::to_string(&told).unwrap());
}

fn is_kept(verdict: &Value) -> bool {
    verdict.get("keep").or_else(|| verdict.get("restore")).is_some()
}

fn records(scratch: &Scratch) -> Vec<String> {
    names(&scratch.store_dir().join("records"))
}

/// Takes the files away that the engine of version 7 wrote.
fn without_7(scratch: &Scratch) {
    let from = Path::new(env!("CARGO_MANIFEST_DIR")).join("tests/stores/7-host/records");
    names(&from).iter().for_each(|name| fs::remove_file(scratch.store_dir().join("records").join(name)).unwrap());
}

#[test]
fn a_record_of_the_version_before_says_what_it_said_there() {
    let scratch = left_by_7();
    let before = records(&scratch);
    let told = hold(&scratch, &[]);
    for unit in GOOD {
        assert!(is_kept(&told[unit]), "{unit}: {}", told[unit]);
    }
    // A record of version 7 has only the words of what it may miss.
    let words = r#"its record may miss something: {"file":"moves.txt"} changed while it ran"#;
    for (unit, why) in [
        ("moves", json!({"kind": "incomplete", "gap": "other", "why": words})),
        ("fails", json!({"kind": "failed", "why": "it failed"})),
        ("gone", json!({"kind": "withdrawn", "why": "it was withdrawn: a test"})),
    ] {
        assert_eq!(told[unit], json!({"run": {"excluded": why}}), "{unit}");
    }
    assert!(scratch.store().refused.is_empty());
    assert_eq!(records(&scratch), before, "who only asks writes nothing");
}

/// Each question of version 7 is asked today with the meaning that it had there, also once the record is written anew. The
/// numbers of the first two are those of other questions in this version.
#[test]
fn a_question_of_the_version_before_is_asked_with_its_own_meaning() {
    type Edit = fn(&Scratch);
    let edits: [(&str, Value, Edit); 4] = [
        ("name", json!({"on_path": "tool"}), |scratch| mode(scratch, "tools/a/tool", 0o644)),
        ("right", json!({"may": ["prog", "run"]}), |scratch| mode(scratch, "prog", 0o644)),
        ("content", json!({"file": "in.txt"}), |scratch| scratch.write("in.txt", "two")),
        ("carries", json!({"file": "x.txt"}), |scratch| scratch.write("x.txt", "two")),
    ];
    for is_anew in [false, true] {
        for (changed, question, edit) in &edits {
            let scratch = left_by_7();
            if is_anew {
                hold(&scratch, &GOOD);
                without_7(&scratch);
            }
            edit(&scratch);
            let told = hold(&scratch, &[]);
            assert_eq!(told[*changed]["run"]["changed"]["question"], *question, "{is_anew} {changed}: {told:?}");
            for unit in GOOD.iter().filter(|unit| *unit != changed) {
                assert!(is_kept(&told[*unit]), "{is_anew} {changed}: {unit}: {}", told[*unit]);
            }
        }
    }
}

#[test]
fn a_unit_that_is_kept_by_the_version_before_has_a_record_of_this_one_from_then_on() {
    let scratch = left_by_7();
    let of_7 = records(&scratch);
    let first = |scratch: &Scratch, unit: &str| scratch.store().records(unit)[0].first().to_owned();
    let named = GOOD.map(|unit| first(&scratch, unit));
    hold(&scratch, &GOOD);
    assert_eq!(scratch.read("in.txt.made"), "ONE", "its output came back");
    let all = records(&scratch);
    assert_eq!(all.len(), of_7.len() + 1, "one file for all of them: {all:?}");
    // Once is enough.
    hold(&scratch, &GOOD);
    assert_eq!(records(&scratch), all);
    // What is written has all of it: the next version reads this one, and no longer that before.
    without_7(&scratch);
    let told = hold(&scratch, &[]);
    for unit in UNITS {
        assert_eq!(is_kept(&told[unit]), GOOD.contains(&unit), "{unit}: {}", told[unit]);
    }
    // It has the name of the record of the run, under which somebody can have withdrawn it.
    assert_eq!(GOOD.map(|unit| first(&scratch, unit)), named);
    let mut engine = engine_program();
    engine.args(["withdraw", "--record", &named[2], "--why", "a test", "--store"]).arg(scratch.store_dir());
    assert!(engine.status().unwrap().success());
    let told = hold(&scratch, &[]);
    assert_eq!(told["content"]["run"]["excluded"]["why"], "it was withdrawn: a test");
}

/// The store of another machine is only read. What is withdrawn there later would not reach a copy.
#[test]
fn a_record_of_the_version_before_in_another_store_serves_and_is_not_written_here() {
    let (other, scratch) = (left_by_7(), Scratch::new());
    scratch.write("in.txt", "one");
    scratch.write("in.txt.made", "ONE");
    let mut store = scratch.store();
    store.also_from(&other.store_dir()).unwrap();
    let maker = Maker { plugin: "older-host".to_owned(), version: "1".to_owned(), ..Maker::default() };
    let mut engine = Engine::new(World::new(scratch.path("")), store, None, maker).unwrap();
    let known = [
        (Question::MayKeep("content".to_owned()), found("yes")),
        (Question::Asks("content".to_owned()), value(json!({}))),
    ];
    engine.found(None, known.into());
    let told = engine.hold(&[unit("content")]).unwrap();
    assert!(matches!(told[..], [Verdict::Keep { .. }]), "{told:?}");
    assert!(engine.give("content").unwrap().is_ok());
    engine.finish_all().unwrap();
    engine.close().unwrap();
    assert!(records(&scratch).is_empty());
}

/// Both at once: the version before wrote it, and for another version of the plug-in. What it made is known, nothing else of it
/// is taken in, and it says why a unit runs.
#[test]
fn a_record_of_the_version_before_for_another_version_of_the_plug_in() {
    let scratch = left_by_7();
    let maker =
        |version: &str| Maker { plugin: "older-host".to_owned(), version: version.to_owned(), ..Maker::default() };
    let open = |version: &str| {
        let mut store = Store::open_to_run(&scratch.store_dir()).unwrap();
        store.serve(&maker(version));
        store
    };
    let (all, own, other) = (scratch.store(), open("1"), open("2"));
    assert!(other.facts.notes.is_empty());
    for unit in UNITS {
        let outputs: Vec<_> = all.records(unit).iter().map(|record| record.outputs.clone()).collect();
        assert!(!outputs.is_empty() && other.records(unit).is_empty(), "{unit}");
        let waiting = other.waiting(unit);
        assert!(
            waiting.len() == outputs.len() && outputs.iter().all(|one| waiting.contains(one)),
            "{unit}: {waiting:?}"
        );
        assert_eq!((own.records(unit), own.waiting(unit).len()), (all.records(unit), 0), "{unit}");
    }
    let mut engine = Engine::new(World::new(scratch.path("")), other, None, maker("2")).unwrap();
    let known = [
        (Question::MayKeep("content".to_owned()), found("yes")),
        (Question::Asks("content".to_owned()), value(json!({}))),
    ];
    engine.found(None, known.into());
    let told = engine.hold(&[unit("content")]).unwrap();
    let why = "older-host 1 made it, and this is older-host 2";
    assert!(
        matches!(&told[..], [Verdict::Run(Why::Excluded(said))] if kind_of(said) == "version" && said.why == why),
        "{told:?}"
    );
}

/// What an engine that saw the run itself wrote. It names files of the machine, so here the unit may run, and not for want of
/// a record.
#[test]
fn a_record_of_the_version_before_is_read_where_the_engine_saw_the_run() {
    let scratch = Scratch::new();
    scratch.write("in.txt", "one");
    put(&scratch, "7");
    let store = scratch.store();
    assert_eq!((store.records("all").len(), store.refused.len()), (1, 0));
    drop(store);
    let said = run(&scratch);
    assert!(!said.contains("it has no record"), "{said}");
    assert_eq!(scratch.read("in.txt.made"), "ONE");
}
