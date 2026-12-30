//! What goes of a store at the end of a run whose host gives limits, and that this only ever leads to one more run of a unit.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::engine::Engine;
use incremental::message::{Answer, Asked, Complete, Full, Given, Question, Ran, Unit, Verdict, Why};
use incremental::store::{Cleaned, LOOKED_AT, Limits, Maker, Store};
use incremental::world::{World, digest};
use serde_json::{Value, json};
use std::cell::{Cell, RefCell};
use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::path::{Path, PathBuf};
use std::time::{Duration, SystemTime};

const HOUR: u64 = 60 * 60;
const DAY: u64 = 24 * HOUR;
const LIMITS: Limits = Limits { newest: 4, days: 30 };
const SECOND: Duration = Duration::from_secs(1);

/// Settles all units of the project in this directory as a host does that gives limits.
fn drive_within(root: &Path, store: &Path, plugin: &mut Closures, limits: Limits) -> BTreeMap<String, End> {
    plugin.root = Some(root.to_owned());
    let store = Store::open(store).unwrap();
    let mut engine = Engine::new(World::new(root), store, Some(plugin), Maker::default()).unwrap();
    engine.keep_within(limits);
    drive(&mut engine, &[], 4).unwrap()
}

/// Says that these files were written or used last so many seconds ago, all at the same time.
fn all_of_them_ago<'f>(files: impl IntoIterator<Item = &'f PathBuf>, seconds: u64) {
    let then = SystemTime::now() - Duration::from_secs(seconds);
    for file in files {
        fs::File::options().append(true).open(file).unwrap().set_modified(then).unwrap();
    }
}

fn ago(file: &PathBuf, seconds: u64) {
    all_of_them_ago([file], seconds);
}

fn files(scratch: &Scratch, part: &str) -> Vec<PathBuf> {
    let dir = scratch.store_dir().join(part);
    names(&dir).iter().map(|name| dir.join(name)).collect()
}

fn all_ago(scratch: &Scratch, part: &str, seconds: u64) {
    all_of_them_ago(&files(scratch, part), seconds);
}

/// The file of each record of a unit, the newest first.
fn files_of(scratch: &Scratch, unit: &str) -> Vec<PathBuf> {
    let store = scratch.store();
    let all = store.records(unit).iter().chain(store.older(unit));
    let name = |id: &str| id.split(':').next().unwrap().to_owned();
    all.map(|record| scratch.store_dir().join("records").join(name(&record.id))).collect()
}

fn count(scratch: &Scratch, unit: &str) -> usize {
    files_of(scratch, unit).len()
}

/// A plug-in with these units, each of which reads the file with its name.
fn readers<'a>(units: &[&str]) -> Closures<'a> {
    let run = |name: &str| done(name, vec![Asked::Alone(file(name))]);
    Closures::new(units.iter().map(|name| unit(name)).collect(), |_, asked| yes(asked), run)
}

/// Five checkouts share a store, and each has another text of `m`. `tick` changes all the time, so each run writes a record.
#[test]
fn what_other_checkouts_use_today_stays() {
    let (scratch, limits) = (Scratch::new(), Limits { newest: 1, days: 30 });
    let mut plugin = readers(&["m", "tick"]);
    for round in 0..5 {
        for checkout in 0..5 {
            scratch.write(&format!("{checkout}/m"), &checkout.to_string());
            scratch.write(&format!("{checkout}/tick"), &format!("{round} {checkout}"));
            let root = scratch.path(&checkout.to_string());
            let ends = drive_within(&root, &scratch.store_dir(), &mut plugin, limits);
            assert_eq!(ends["m"] == KEPT, round > 0, "round {round} of {checkout}: {ends:?}");
        }
    }
    assert_eq!((count(&scratch, "m"), count(&scratch, "tick")), (5, LOOKED_AT));
}

/// Two branches back and forth in one checkout, a day apart. Each finds its result, for as long as there are not more texts than
/// may stay.
#[test]
fn two_branches_back_and_forth_run_once_each() {
    let scratch = Scratch::new();
    let mut plugin = readers(&["m", "tick"]);
    for round in 0..5 {
        for branch in ["one", "two"] {
            scratch.write("m", branch);
            scratch.write("tick", &format!("{round} {branch}"));
            let limits = Limits { newest: 2, days: 30 };
            let ends = drive_within(&scratch.path(""), &scratch.store_dir(), &mut plugin, limits);
            assert_eq!(ends["m"] == KEPT, round > 0, "round {round} of {branch}: {ends:?}");
            all_ago(&scratch, "records", 3 * DAY);
        }
    }
    assert_eq!((count(&scratch, "m"), count(&scratch, "tick")), (2, 2));
}

#[test]
fn the_records_that_were_used_last_stay_and_none_that_nobody_used_for_long() {
    let scratch = Scratch::new();
    let mut plugin = readers(&["m"]);
    for text in 0..8 {
        scratch.write("m", &text.to_string());
        scratch.drive(&mut plugin);
    }
    let all = files_of(&scratch, "m");
    for (place, days) in [40, 32, 9, 3, 20, 5, 10, 4].into_iter().enumerate() {
        ago(&all[place], days * DAY);
    }
    let mut store = scratch.store();
    // Four are used last: of these none was used for more than 30 days. The newest stays only within those 30 too.
    assert_eq!(store.clean_up(LIMITS, SECOND).unwrap(), Cleaned { gone: 4, anew: 0, left: 0 });
    let left: Vec<PathBuf> = [2, 3, 5, 7].map(|place| all[place].clone()).to_vec();
    assert_eq!(files_of(&scratch, "m"), left);
    let known: Vec<&str> = store.records("m").iter().map(|record| record.id.split(':').next().unwrap()).collect();
    assert_eq!(known, left.iter().map(|file| name_of(file)).collect::<Vec<_>>());
    // Two are in use, so they stay where one may, and so does the last run.
    ago(&all[3], 0);
    ago(&all[5], 47 * HOUR);
    let one = Limits { newest: 1, days: 30 };
    assert_eq!(scratch.store().clean_up(one, SECOND).unwrap(), Cleaned { gone: 1, anew: 0, left: 0 });
    assert_eq!(files_of(&scratch, "m"), [2, 3, 5].map(|place| all[place].clone()));
    // Nobody used them for 31 days, or for a day less.
    ago(&all[3], 31 * DAY - HOUR);
    ago(&all[5], 31 * DAY + HOUR);
    assert_eq!(scratch.store().clean_up(LIMITS, SECOND).unwrap(), Cleaned { gone: 1, anew: 0, left: 0 });
    assert_eq!(files_of(&scratch, "m"), [2, 3].map(|place| all[place].clone()));
}

/// Without limits nothing goes, whatever a run writes: a host whose units take hours keeps all that it has.
#[test]
fn a_host_without_limits_loses_nothing() {
    let scratch = Scratch::new();
    let mut plugin = readers(&["m"]);
    for text in 0..20 {
        scratch.write("m", &text.to_string());
        assert!(matches!(scratch.drive(&mut plugin)["m"], End::Ran(..)));
        all_ago(&scratch, "records", 100 * DAY);
    }
    assert_eq!(count(&scratch, "m"), 20);
}

/// A run that wrote no record looks at nothing.
#[test]
fn a_run_that_changed_nothing_removes_nothing() {
    let scratch = Scratch::new();
    let mut plugin = readers(&["m"]);
    for text in 0..8 {
        scratch.write("m", &text.to_string());
        scratch.drive(&mut plugin);
    }
    all_ago(&scratch, "records", 3 * DAY);
    let mut drive = || drive_within(&scratch.path(""), &scratch.store_dir(), &mut plugin, LIMITS);
    assert_eq!(drive()["m"], KEPT);
    assert_eq!(count(&scratch, "m"), 8);
    scratch.write("m", "another one");
    assert!(ran_for(&drive()["m"], &file("m")));
    assert_eq!(count(&scratch, "m"), 4);
}

/// The name of a unit goes with a branch that does not have it. Others are cleaned up many times before it comes back.
#[test]
fn a_unit_that_is_away_for_a_while_finds_its_records() {
    for (days, is_kept) in [(20, true), (40, false)] {
        let scratch = Scratch::new();
        scratch.write("u", "1");
        let run = |units: &[&str], tick: usize| {
            scratch.write("tick", &tick.to_string());
            drive_within(&scratch.path(""), &scratch.store_dir(), &mut readers(units), LIMITS)
        };
        run(&["tick", "u"], 0);
        for tick in 1..12 {
            all_ago(&scratch, "records", days * DAY);
            assert_eq!(run(&["tick"], tick).len(), 1);
        }
        let ends = run(&["tick", "u"], 12);
        assert_eq!(ends["u"], if is_kept { KEPT } else { End::Ran(Why::NoRecord, None) }, "{days} days");
    }
}

/// The clock was a day ahead and is right again. What is written now looks as if it was used before all others, and stays.
#[test]
fn what_is_written_after_the_clock_was_set_back_stays() {
    let scratch = Scratch::new();
    let mut plugin = readers(&["m"]);
    for text in 0..20 {
        scratch.write("m", &text.to_string());
        scratch.drive(&mut plugin);
    }
    let ahead = SystemTime::now() + Duration::from_secs(DAY);
    for file in files(&scratch, "records") {
        fs::File::options().append(true).open(file).unwrap().set_modified(ahead).unwrap();
    }
    scratch.write("m", "now");
    let mut drive = || drive_within(&scratch.path(""), &scratch.store_dir(), &mut plugin, LIMITS);
    assert!(ran_for(&drive()["m"], &file("m")));
    assert_eq!(drive()["m"], KEPT);
    // Those that seem to be in use stay, and the one of now.
    assert_eq!(count(&scratch, "m"), LOOKED_AT + 1);
}

/// A file goes as a whole where nothing in it stays, and is written anew where at least half of it goes.
#[test]
fn a_file_is_written_anew_only_where_that_is_worth_it() {
    let scratch = Scratch::new();
    let mut plugin = readers(&["u", "v", "w"]);
    ["u", "v", "w"].iter().for_each(|name| scratch.write(name, "0"));
    scratch.drive(&mut plugin);
    let [shared] = files(&scratch, "records").try_into().unwrap();
    let mut change = |name: &str| {
        for text in 1..=5 {
            scratch.write(name, &text.to_string());
            scratch.drive(&mut plugin);
        }
        all_ago(&scratch, "records", 3 * DAY);
    };
    change("u");
    assert_eq!(scratch.store().clean_up(LIMITS, SECOND).unwrap(), Cleaned { gone: 1, anew: 0, left: 1 });
    assert!(shared.exists());
    change("v");
    assert_eq!(scratch.store().clean_up(LIMITS, SECOND).unwrap(), Cleaned { gone: 1, anew: 1, left: 0 });
    assert!(!shared.exists());
    assert_eq!(["u", "v", "w"].map(|unit| count(&scratch, unit)), [4, 4, 1]);
    assert_eq!(scratch.store().clean_up(LIMITS, SECOND).unwrap(), Cleaned::default());
    assert!(scratch.drive(&mut plugin).values().all(|end| *end == KEPT));
}

#[test]
fn what_does_not_fit_the_time_is_left() {
    let scratch = Scratch::new();
    let mut plugin = readers(&["m"]);
    for text in 0..8 {
        scratch.write("m", &text.to_string());
        scratch.drive(&mut plugin);
    }
    all_ago(&scratch, "records", 3 * DAY);
    assert_eq!(scratch.store().clean_up(LIMITS, Duration::ZERO).unwrap(), Cleaned { gone: 0, anew: 0, left: 4 });
    assert_eq!(count(&scratch, "m"), 8);
}

/// Nobody knows of which later runs a damaged file has the records, so nothing goes, and it says when it was used last.
#[test]
fn nothing_goes_beside_a_damaged_file() {
    let scratch = Scratch::new();
    let mut plugin = readers(&["m"]);
    for text in 0..8 {
        scratch.write("m", &text.to_string());
        scratch.drive(&mut plugin);
    }
    all_ago(&scratch, "records", 3 * DAY);
    let all = files_of(&scratch, "m");
    let bytes = fs::read(&all[6]).unwrap();
    fs::write(&all[6], &bytes[..bytes.len() / 2]).unwrap();
    ago(&all[6], 5 * DAY);
    let used = |file: &PathBuf| (file.clone(), fs::metadata(file).unwrap().modified().unwrap());
    let before: Vec<_> = files(&scratch, "records").iter().map(used).collect();
    assert_eq!(scratch.store().clean_up(LIMITS, SECOND).unwrap(), Cleaned::default());
    assert_eq!(files(&scratch, "records").iter().map(used).collect::<Vec<_>>(), before);
}

/// Another process takes records out at this moment: this one leaves all to it, and does not wait.
#[test]
fn one_process_at_a_time_cleans_up() {
    let scratch = Scratch::new();
    let mut plugin = readers(&["m"]);
    for text in 0..8 {
        scratch.write("m", &text.to_string());
        scratch.drive(&mut plugin);
    }
    all_ago(&scratch, "records", 3 * DAY);
    let other = fs::File::open(scratch.store_dir().join("records")).unwrap();
    other.lock().unwrap();
    assert_eq!(scratch.store().clean_up(LIMITS, SECOND).unwrap(), Cleaned::default());
    other.unlock().unwrap();
    assert_eq!(scratch.store().clean_up(LIMITS, SECOND).unwrap(), Cleaned { gone: 4, anew: 0, left: 0 });
}

/// The records of another version of the plug-in serve that version only. All go together when nobody used one for long.
#[test]
fn the_records_of_another_version_go_when_nobody_uses_it_any_more() {
    let scratch = Scratch::new();
    let mut plugin = readers(&["m"]);
    for text in 0..8 {
        scratch.write("m", &text.to_string());
        scratch.drive(&mut plugin);
    }
    all_ago(&scratch, "records", 40 * DAY);
    let of_old = files_of(&scratch, "m");
    all_of_them_ago(&of_old[5..7], 20 * DAY);
    plugin.version = "2";
    let mut run = |text: &str| {
        scratch.write("m", text);
        plugin.root = Some(scratch.path(""));
        let store = Store::open_to_run(&scratch.store_dir()).unwrap();
        let mut engine = Engine::new(World::new(scratch.path("")), store, Some(&mut plugin), Maker::default()).unwrap();
        engine.keep_within(LIMITS);
        assert!(matches!(drive(&mut engine, &[], 1).unwrap()["m"], End::Ran(..)));
        files_of(&scratch, "m")
    };
    // There is no record of this version yet, so those of the other one were taken in, and go like others.
    let left = run("first");
    assert_eq!(left[1..], of_old[5..7]);
    // From now on they are not taken in. One of them is in use.
    ago(&left[0], 40 * DAY);
    ago(&left[1], 40 * DAY);
    let left = run("second");
    assert_eq!(left[1..], of_old[5..7]);
    all_ago(&scratch, "records", 40 * DAY);
    assert_eq!(run("third").len(), 1);
}

/// Who gives `C`: a record is stated anew when the project has another answer to that.
fn answers(units: &Value, all: &str, asker: Option<&str>, asked: &Question) -> Given {
    match asked {
        Question::Units(None) => value(units.clone()),
        Question::Own(kind, _) if kind == "view" => steady("x"),
        Question::Own(..) if asker.is_none() => {
            let (answer, rests_on) = (Some(Answer::Found(all.to_owned())), vec![Question::Made(())]);
            Given::Full(Full { answer, by_asker: true, rests_on, complete: Complete::Yes, ..full() })
        }
        Question::Own(..) => steady("x"),
        _ => yes(asked),
    }
}

/// A record was stated anew in a later file, and only that counts. The first statement would count again if that went alone. So
/// it stays as long as the first file does, which has the records of others too.
#[test]
fn a_later_statement_stays_while_the_first_one_is_there() {
    let scratch = Scratch::new();
    ["u", "v", "w"].iter().for_each(|name| scratch.write(name, "0"));
    let all = Cell::new("x");
    let units = json!([{"unit": "u", "asker": "A", "standpoint": own("view", "A")}, {"unit": "v"}, {"unit": "w"}]);
    let run = |name: &str| {
        let gives = (name == "u").then(|| got(own("who gives", "C"), "x"));
        done(name, [Asked::Alone(file(name))].into_iter().chain(gives).collect())
    };
    let mut plugin = Closures::new(Vec::new(), |asker, asked| answers(&units, all.get(), asker, asked), run);
    scratch.drive(&mut plugin);
    let first = scratch.store().records("u")[0].id.clone();
    all.set("x y");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    let mut change = |name: &str| {
        for text in 1..=4 {
            scratch.write(name, &text.to_string());
            assert!(matches!(scratch.drive(&mut plugin)[name], End::Ran(..)));
        }
        all_ago(&scratch, "records", 3 * DAY);
        let cleaned = scratch.store().clean_up(LIMITS, SECOND).unwrap();
        let store = scratch.store();
        let all: Vec<_> = store.records("u").iter().chain(store.older("u")).cloned().collect();
        (cleaned, all.len(), all.into_iter().find(|record| record.first() == first))
    };
    let (cleaned, count, there) = change("u");
    assert_eq!((cleaned, count), (Cleaned { gone: 0, anew: 0, left: 1 }, 5));
    assert!(there.is_some_and(|record| record.id != first), "the later statement is what counts");
    // Now another record of the first file goes too, so it is written anew, and then both statements are gone.
    let (cleaned, count, there) = change("v");
    assert_eq!((cleaned, count), (Cleaned { gone: 1, anew: 1, left: 0 }, 4));
    assert!(there.is_none());
}

/// An object is written again by each run that has it as an output. So it is new, and stays, also where the collection has not
/// read the record that names it.
#[test]
fn an_old_object_that_a_new_record_names_stays() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write("out", scratch.read("in").split(' ').next().unwrap());
        with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    for text in ["one a", "two a"] {
        scratch.write("in", text);
        scratch.drive(&mut plugin);
    }
    ["records", "objects"].iter().for_each(|part| all_ago(&scratch, part, 40 * DAY));
    scratch.write("in", "one b");
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &file("in")));
    let new = files_of(&scratch, "u").remove(0);
    let aside = scratch.path("aside");
    fs::rename(&new, &aside).unwrap();
    assert_eq!(scratch.store().collect(Duration::from_secs(30 * DAY), LOOKED_AT).unwrap().records, 2);
    fs::rename(&aside, &new).unwrap();
    fs::remove_file(scratch.path("out")).unwrap();
    assert_eq!(scratch.drive(&mut plugin)["u"], RESTORED);
    assert_eq!(scratch.read("out"), "one");
}

/// Two runs at once: the later one does not know that the other asked `b`. The unit rests on the last two, and so on `b`. The
/// first of the two was used least, and has to stay nevertheless: without it the last one would hold when `b` changes.
#[test]
fn the_last_runs_that_a_unit_rests_on_stay() {
    let scratch = Scratch::new();
    ["a", "b", "c"].iter().for_each(|name| scratch.write(name, "1"));
    let asks = Cell::new("a");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => value(json!([{"unit": "u", "older": 2}])),
        _ => yes(asked),
    };
    let run = |name: &str| done(name, vec![Asked::Alone(file(asks.get()))]);
    let mut plugin = Closures::new(Vec::new(), answer, run);
    // It looks before another engine says that its units rest on more runs.
    let mut early = scratch.store();
    early.rests_on_runs(1).unwrap();
    scratch.drive(&mut plugin);
    for (path, store) in ["b", "c"].into_iter().zip([scratch.store(), scratch.store()]) {
        asks.set(path);
        plugin.root = Some(scratch.path(""));
        let mut engine = Engine::new(World::new(scratch.path("")), store, Some(&mut plugin), Maker::default()).unwrap();
        engine.force(vec!["u".to_owned()]);
        drive(&mut engine, &[], 1).unwrap();
    }
    let all = files_of(&scratch, "u");
    assert_eq!(all.len(), 3);
    ago(&all[1], 40 * DAY);
    ago(&all[2], 3 * DAY);
    let cleaned = early.clean_up(Limits { newest: 1, days: 30 }, SECOND).unwrap();
    assert_eq!((cleaned, count(&scratch, "u")), (Cleaned { gone: 1, anew: 0, left: 0 }, 2));
    scratch.write("b", "2");
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(ends["u"], End::Ran(..)), "one of its last two runs asked b: {ends:?}");
}

/// Another version was taken in, because this one has no record. Then a third run of the other one is written, on which its unit
/// rests too, and nobody used that for long. It does not go alone: without it the unit would be kept when `c` changes.
#[test]
fn of_a_version_all_is_known_or_nothing() {
    let scratch = Scratch::new();
    ["a", "b", "c"].iter().for_each(|name| scratch.write(name, "1"));
    let asks = Cell::new("a");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => value(json!([{"unit": "u", "older": 2}])),
        _ => yes(asked),
    };
    let run = |name: &str| done(name, vec![Asked::Alone(file(asks.get()))]);
    let mut plugin = Closures::new(Vec::new(), answer, run);
    scratch.drive(&mut plugin);
    for (path, store) in ["b", "c"].into_iter().zip([scratch.store(), scratch.store()]) {
        asks.set(path);
        plugin.root = Some(scratch.path(""));
        let mut engine = Engine::new(World::new(scratch.path("")), store, Some(&mut plugin), Maker::default()).unwrap();
        engine.force(vec!["u".to_owned()]);
        drive(&mut engine, &[], 1).unwrap();
    }
    let last = files_of(&scratch, "u").remove(0);
    let aside = scratch.path("aside");
    fs::rename(&last, &aside).unwrap();
    let mut store = Store::open_to_run(&scratch.store_dir()).unwrap();
    store.serve(&Maker { plugin: "closures".into(), version: "2".into(), ..Maker::default() });
    assert_eq!(store.records("u").len() + store.older("u").len(), 2);
    ago(&aside, 40 * DAY);
    fs::rename(&aside, &last).unwrap();
    store.clean_up(LIMITS, SECOND).unwrap();
    scratch.write("c", "2");
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(ends["u"], End::Ran(..)), "its last run asked c: {ends:?}");
}

/// The store lost a file of the second result, which is inside a directory. The first and the third can be given back.
#[test]
fn a_record_of_which_an_output_is_gone_goes_alone() {
    let scratch = Scratch::new();
    ["u", "w"].iter().for_each(|name| scratch.write(name, "0"));
    let run = |name: &str| {
        let text = scratch.read(name);
        scratch.write(&format!("{name}.dir/part"), &format!("a part of {text}"));
        scratch.write(&format!("{name}.dir/same"), "same");
        let link = scratch.path(&format!("{name}.link"));
        let _ = fs::remove_file(&link);
        std::os::unix::fs::symlink("nowhere", &link).unwrap();
        let ran = with_path(done(name, vec![Asked::Alone(file(name))]), "dir", &format!("{name}.dir"));
        with_path(ran, "link", &format!("{name}.link"))
    };
    let mut plugin = Closures::new(vec![unit("u"), unit("w")], |_, asked| yes(asked), run);
    for text in ["0", "1", "2"] {
        scratch.write("u", text);
        scratch.drive(&mut plugin);
    }
    assert_eq!(scratch.store().drop_lost(&mut |_, _| false).unwrap(), 0);
    assert_eq!((count(&scratch, "u"), count(&scratch, "w")), (3, 1));
    let object = |text: &str| scratch.store_dir().join("objects").join(digest(text.as_bytes()));
    fs::remove_file(object("a part of 1")).unwrap();
    assert_eq!(scratch.store().drop_lost(&mut |_, _| false).unwrap(), 1);
    assert_eq!((count(&scratch, "u"), count(&scratch, "w")), (2, 1));
    for (text, is_there) in [("0", true), ("1", false), ("2", true)] {
        scratch.write("u", text);
        let ends = scratch.drive(&mut plugin);
        assert_eq!((ends["u"] == RESTORED, ends["w"] == KEPT), (is_there, true), "{text}: {ends:?}");
        assert_eq!(scratch.read("u.dir/part"), format!("a part of {text}"));
    }
    // The first result shares its file of records with that of `w`, which stays.
    fs::remove_file(object("a part of 0")).unwrap();
    scratch.store().drop_lost(&mut |_, _| false).unwrap();
    assert_eq!((count(&scratch, "u"), count(&scratch, "w")), (2, 1));
}

/// A unit rests on its last two runs. Where one of them goes, the earlier one could hold without it, so all go. An older one goes
/// alone.
#[test]
fn a_unit_does_not_lose_a_part_of_what_it_rests_on() {
    for (lost, left) in [(0, 0), (1, 0), (2, 2)] {
        let scratch = Scratch::new();
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Units(None) => value(json!([{"unit": "u", "older": 2}, {"unit": "w"}])),
            _ => yes(asked),
        };
        let run = |name: &str| done(name, vec![Asked::Alone(file(name))]);
        let mut plugin = Closures::new(Vec::new(), answer, run);
        for text in ["0", "1", "2"] {
            ["u", "w"].iter().for_each(|name| scratch.write(name, text));
            scratch.drive(&mut plugin);
        }
        let mut store = scratch.store();
        let all = store.records("u").iter().chain(store.older("u"));
        let name = all.map(|record| record.first().to_owned()).nth(lost).unwrap();
        store.drop_lost(&mut |_, record| record.first() == name).unwrap();
        assert_eq!((count(&scratch, "u"), count(&scratch, "w")), (left, 3), "without the record at {lost}");
    }
}

/// Nobody knows what a damaged file names, so nothing goes, and who asked for it hears why.
#[test]
fn nothing_that_is_lost_goes_beside_a_damaged_file() {
    let scratch = Scratch::new();
    let mut plugin = readers(&["m"]);
    for text in 0..3 {
        scratch.write("m", &text.to_string());
        scratch.drive(&mut plugin);
    }
    let all = files_of(&scratch, "m");
    let bytes = fs::read(&all[1]).unwrap();
    fs::write(&all[1], &bytes[..bytes.len() / 2]).unwrap();
    let error = scratch.store().drop_lost(&mut |_, _| true).unwrap_err().to_string();
    assert!(error.contains("nothing is removed"), "{error}");
    assert_eq!(files(&scratch, "records").len(), 3);
}

/// A small generator of numbers that is the same in each run.
struct Dice(u64);

impl Dice {
    fn roll(&mut self, sides: usize) -> usize {
        self.0 = self.0.wrapping_mul(6_364_136_223_846_793_005).wrapping_add(1_442_695_040_888_963_407);
        usize::try_from((self.0 >> 33) % u64::try_from(sides).unwrap()).unwrap()
    }
}

const FILES: [&str; 4] = ["a", "b", "c", "d"];

/// What happened in all the histories of [`at_random`].
#[derive(Debug, Default)]
struct Seen {
    kept: usize,
    removed: usize,
    anew: usize,
    states: usize,
    /// So many units were kept by the whole store and not by what was left.
    lost: usize,
}

/// Units that ask something else in each run, some of which rest on their last runs, some runs of which are at once or say not
/// all, and whose records are stated anew. After some steps records are taken out, by a clean-up or by a collection. At each
/// moment of that, in some worlds, nothing may be kept that the whole store would not keep.
fn at_random(seed: u64, seen: &mut Seen) -> Option<String> {
    let dice = RefCell::new(Dice(seed));
    let roll = |sides: usize| dice.borrow_mut().roll(sides);
    // The first numbers of near seeds are alike.
    (0..5).for_each(|_| assert!(roll(2) < 2));
    let scratch = Scratch::new();
    let set = |world: [usize; 4]| {
        FILES.iter().zip(world).for_each(|(name, text)| scratch.write(name, &text.to_string()));
    };
    let mut world = [0; 4];
    set(world);
    let gives = own("who gives", "C");
    let units: Value = (0..3)
        .map(|unit| json!({"unit": format!("u{unit}"), "asker": "A", "standpoint": own("view", "A"), "older": unit}))
        .collect();
    let all = Cell::new("x");
    let answer = |asker: Option<&str>, asked: &Question| answers(&units, all.get(), asker, asked);
    let run = |name: &str| {
        let first = roll(4);
        let files = FILES.iter().enumerate().filter(|(place, _)| *place == first || roll(4) == 0);
        let files: Vec<Asked> = files.map(|(_, path)| Asked::Alone(file(path))).collect();
        let ran = done(name, files.into_iter().chain([got(gives.clone(), "x")]).collect());
        if roll(6) == 0 { Ran { complete: Complete::No("it skipped a part".into()), ..ran } } else { ran }
    };
    let mut plugin = Closures::new(Vec::new(), answer, run);
    let given: Vec<Unit> = serde_json::from_value(units.clone()).unwrap();
    // The units that this store has a result of that holds.
    let holds = |store: &Path, version: &'static str| -> BTreeSet<String> {
        let mut plugin = Closures::new(Vec::new(), answer, |name| done(name, Vec::new()));
        plugin.version = version;
        plugin.root = Some(scratch.path(""));
        let store = Store::open(store).unwrap();
        let mut engine = Engine::new(World::new(scratch.path("")), store, Some(&mut plugin), Maker::default()).unwrap();
        let verdicts = engine.hold(&given).unwrap();
        let kept = given.iter().zip(verdicts).filter(|(_, verdict)| matches!(verdict, Verdict::Keep { .. }));
        kept.map(|(unit, _)| unit.unit.clone()).collect()
    };
    for step in 0..12 {
        world[roll(4)] = roll(3);
        set(world);
        all.set(["x", "x y", "x z"][roll(3)]);
        plugin.version = ["1", "1", "1", "2"][roll(4)];
        if roll(3) == 0 {
            // Two engines at once: neither knows what the other one's run asked.
            let unit = format!("u{}", roll(3));
            for store in [scratch.store(), scratch.store()] {
                plugin.root = Some(scratch.path(""));
                let world = World::new(scratch.path(""));
                let mut engine = Engine::new(world, store, Some(&mut plugin), Maker::default()).unwrap();
                engine.force(vec![unit.clone()]);
                drive(&mut engine, &[], 1).unwrap();
            }
        } else {
            scratch.drive(&mut plugin);
        }
        for file in files(&scratch, "records") {
            ago(&file, [0, 30 * HOUR, 60 * HOUR, 10 * DAY, 40 * DAY][roll(5)]);
        }
        if roll(2) == 0 {
            continue;
        }
        let (before, state) = (scratch.path("before"), scratch.path("state"));
        copy_dir(&scratch.store_dir(), &before);
        copy_dir(&scratch.store_dir(), &state);
        let (newest, by_hand) = (1 + roll(3), roll(2) == 0);
        // Another process writes this file after the store was opened.
        let later = files(&scratch, "records").into_iter().nth(roll(12));
        let aside = scratch.path("aside");
        later.iter().for_each(|file| fs::rename(file, &aside).unwrap());
        let mut store = Store::open_to_run(&scratch.store_dir()).unwrap();
        store.serve(&Maker { plugin: "closures".into(), version: plugin.version.into(), ..Maker::default() });
        if roll(2) == 0 {
            store.meet(given.iter().map(|unit| unit.unit.as_str()));
        }
        later.iter().for_each(|file| fs::rename(&aside, file).unwrap());
        let steps = steps(&scratch, || {
            if by_hand {
                store.collect(Duration::from_secs(30 * DAY), newest).unwrap();
            } else {
                store.clean_up(Limits { newest, days: 30 }, SECOND).unwrap();
            }
        });
        let worlds = [world, [roll(3), roll(3), roll(3), roll(3)], [roll(3), world[1], roll(3), world[3]]];
        let worlds: Vec<_> = worlds.into_iter().flat_map(|world| [(world, "1"), (world, "2")]).collect();
        let mut whole = Vec::new();
        for (world, version) in &worlds {
            set(*world);
            whole.push(holds(&before, version));
        }
        for (count, (comes, name)) in steps.iter().enumerate() {
            let place = state.join("records").join(name);
            if *comes {
                fs::copy(scratch.store_dir().join("records").join(name), place).unwrap();
                seen.anew += 1;
            } else {
                fs::remove_file(place).unwrap();
                seen.removed += 1;
            }
            seen.states += 1;
            for ((world, version), whole) in worlds.iter().zip(&whole) {
                set(*world);
                let kept = holds(&state, version);
                if let Some(wrong) = kept.difference(whole).next() {
                    let how = if by_hand { "a collection" } else { "a clean-up" };
                    return Some(format!(
                        "seed {seed}, step {step}: {wrong} after {count} steps of {how} with {newest}"
                    ));
                }
                seen.kept += kept.len();
                seen.lost += whole.len() - kept.len();
            }
        }
        set(world);
        if roll(2) == 0 {
            fs::remove_dir_all(scratch.store_dir()).unwrap();
            fs::rename(&before, scratch.store_dir()).unwrap();
        } else {
            fs::remove_dir_all(before).unwrap();
        }
        fs::remove_dir_all(state).unwrap();
    }
    None
}

#[test]
fn whatever_goes_nothing_is_kept_that_was_not_before() {
    let one = |lane: u64| {
        let mut seen = Seen::default();
        let wrong: Vec<String> = (0..12).filter_map(|turn| at_random(lane + 8 * turn, &mut seen)).collect();
        (seen, wrong)
    };
    let all: Vec<(Seen, Vec<String>)> = std::thread::scope(|scope| {
        let lanes: Vec<_> = (0..8).map(|lane| scope.spawn(move || one(lane))).collect();
        lanes.into_iter().map(|lane| lane.join().unwrap()).collect()
    });
    let wrong: Vec<&String> = all.iter().flat_map(|(_, wrong)| wrong).collect();
    assert!(wrong.is_empty(), "{wrong:#?}");
    let sum = |of: fn(&Seen) -> usize| all.iter().map(|(seen, _)| of(seen)).sum::<usize>();
    let seen =
        [sum(|one| one.kept), sum(|one| one.removed), sum(|one| one.anew), sum(|one| one.states), sum(|one| one.lost)];
    assert!(
        seen.iter().zip([1000, 300, 50, 400, 50]).all(|(count, least)| *count >= least),
        "this shows little: {seen:?}"
    );
}
