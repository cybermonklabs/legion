//! Things that change, go or break while the engine works. Each test names the fault that it would show.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::Result;
use incremental::away::Expect;
use incremental::clock::{TICK, settle};
use incremental::drive::{End, Now, drive, rerun, status};
use incremental::engine::Engine;
use incremental::message::{
    Answer, Asked, Asks, Complete, Do, Ended, Full, Given, Handed, Kept, Part, Question, Unit, Verdict, Why,
};
use incremental::plugin::{Event, Plugin, Program, ReadInRun};
use incremental::store::{LOOKED_AT, Maker, Record, Store, Withdrawal};
use incremental::world::{Known, Moment, ReadOnce, Since, Stamp, Stamps, World, digest};
use serde_json::{Value, json};
use std::cell::Cell;
use std::collections::{BTreeMap, BTreeSet, HashMap, VecDeque};
use std::ffi::OsString;
use std::fs;
use std::os::unix::ffi::OsStringExt;
use std::os::unix::fs::{MetadataExt, symlink};
use std::path::{Path, PathBuf};
use std::process::Stdio;
use std::sync::mpsc::channel;
use std::sync::{Arc, Mutex};
use std::thread::{sleep, spawn};
use std::time::{Duration, Instant, SystemTime};

/// What a run from nothing would find: the text of a file, or that it is not there.
fn sees(scratch: &Scratch, path: &str) -> String {
    fs::read_to_string(scratch.path(path)).unwrap_or_else(|_| "nothing".to_owned())
}

/// Long enough that what was written before has an older time than what comes now.
fn later() {
    sleep(Duration::from_millis(60));
}

fn asks(questions: &[Question]) -> Given {
    value(json!(Asks { asks: questions.to_vec(), complete: Complete::Yes }))
}

#[test]
fn a_file_that_was_deleted_after_the_unit_had_read_it() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let run = |name: &str| {
        scratch.write("out", &sees(&scratch, "in"));
        let _ = fs::remove_file(scratch.path("in"));
        with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    let ends = scratch.drive(&mut plugin);
    assert_eq!(scratch.read("out"), "nothing", "a run from nothing finds no file: {ends:?}");
}

#[test]
fn a_known_file_that_was_away_while_the_unit_ran_and_came_back() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let away = Cell::new(true);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) => asks(&[file("in")]),
        _ => yes(asked),
    };
    let run = |name: &str| {
        if away.get() {
            fs::remove_file(scratch.path("in")).unwrap();
        }
        scratch.write("out", &sees(&scratch, "in"));
        with_path(done(name, Vec::new()), "text", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    scratch.drive(&mut plugin);
    scratch.write("in", "1");
    away.set(false);
    let ends = scratch.drive(&mut plugin);
    assert_eq!(scratch.read("out"), "1", "{ends:?}");
}

#[test]
fn a_link_on_the_way_to_a_file_that_was_turned_while_the_unit_ran() {
    let scratch = Scratch::new();
    scratch.write("v1/in", "1");
    scratch.write("v2/in", "2");
    symlink("v1", scratch.path("current")).unwrap();
    later();
    let run = |name: &str| {
        scratch.write("out", &sees(&scratch, "current/in"));
        symlink("v2", scratch.path("next")).unwrap();
        fs::rename(scratch.path("next"), scratch.path("current")).unwrap();
        with_path(done(name, vec![Asked::Alone(file("current/in"))]), "text", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    let ends = scratch.drive(&mut plugin);
    assert_eq!(scratch.read("out"), "2", "{ends:?}");
}

/// A link on the way to a file: the one before it, one in the middle of the path, the first or the second of two that lead to each
/// other. With where it leads, and where it leads for a while.
const ON_THE_WAY: [(&str, &str, [&str; 2]); 4] = [
    ("l/in", "l", ["v1", "v2"]),
    ("d/l/s/in", "d/l", ["../v1", "../v2"]),
    ("ll/in", "ll", ["l", "v2"]),
    ("ll/in", "l", ["v1", "v2"]),
];

fn with_links(scratch: &Scratch) {
    for (dir, text) in [("v1", "1"), ("v2", "2")] {
        scratch.write(&format!("{dir}/in"), text);
        scratch.write(&format!("{dir}/s/in"), text);
    }
    fs::create_dir(scratch.path("d")).unwrap();
    for (to, at) in [("v1", "l"), ("l", "ll"), ("../v1", "d/l")] {
        symlink(to, scratch.path(at)).unwrap();
    }
    later();
}

/// Puts another link into the place of this one, in one step.
fn turn(scratch: &Scratch, link: &str, to: &str) {
    symlink(to, scratch.path("next")).unwrap();
    fs::rename(scratch.path("next"), scratch.path(link)).unwrap();
}

/// At the end of the unit the path leads where it led at the start, to the same file. In between it led elsewhere, and the unit read
/// that. Only the link says so: it is a newer one.
#[test]
fn a_link_on_the_way_to_a_file_that_was_turned_and_turned_back_while_the_unit_ran() {
    for (path, link, [there, elsewhere]) in ON_THE_WAY {
        let scratch = Scratch::new();
        with_links(&scratch);
        let is_turned = Cell::new(true);
        let run = |name: &str| {
            if is_turned.get() {
                turn(&scratch, link, elsewhere);
            }
            scratch.write("out", &sees(&scratch, path));
            if is_turned.get() {
                turn(&scratch, link, there);
            }
            with_path(done(name, vec![Asked::Alone(file(path))]), "text", "out")
        };
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        scratch.drive(&mut plugin);
        assert_eq!(scratch.read("out"), "2", "{path} by {link}: it was not turned, so this shows nothing");
        is_turned.set(false);
        let ends = scratch.drive(&mut plugin);
        assert_eq!(scratch.read("out"), "1", "{path} by {link}: {ends:?}");
        let ends = scratch.drive(&mut plugin);
        assert!(!matches!(ends["u"], End::Ran(..)), "{path} by {link}: nothing changed: {ends:?}");
    }
}

/// Turned between two runs, it makes the unit run. Turned and turned back, it does not: the unit would read what it read.
#[test]
fn a_link_on_the_way_to_a_file_that_was_turned_or_turned_back_between_two_runs() {
    for (path, link, [there, elsewhere]) in ON_THE_WAY {
        let scratch = Scratch::new();
        with_links(&scratch);
        let run = |name: &str| {
            scratch.write("out", &sees(&scratch, path));
            with_path(done(name, vec![Asked::Alone(file(path))]), "text", "out")
        };
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        let mut ran = || matches!(scratch.drive(&mut plugin)["u"], End::Ran(..));
        assert!(ran());
        turn(&scratch, link, elsewhere);
        turn(&scratch, link, there);
        assert!(!ran(), "{path} by {link}: turned back");
        turn(&scratch, link, elsewhere);
        assert!(ran(), "{path} by {link}: turned");
        assert_eq!(scratch.read("out"), "2", "{path} by {link}");
    }
}

/// The two files hold the same, so only the answer about the link says that it is another one. It is kept for the stamp of the link, and
/// each run looks at that. What the links say has the same length.
#[test]
fn a_unit_that_asks_where_a_link_leads_runs_only_where_it_leads_elsewhere() {
    for (at, link, there, elsewhere) in [("a/now/in", "a/now", "v1", "v2"), ("one/in", "one", "two1", "two2")] {
        let scratch = Scratch::new();
        scratch.write("a/v1/in", "the same");
        scratch.write("a/v2/in", "the same");
        for (to, link) in [("v1", "a/now"), ("two1", "one"), ("a/v1", "two1"), ("a/v2", "two2")] {
            symlink(to, scratch.path(link)).unwrap();
        }
        later();
        let runs = Cell::new(0);
        let run = |name: &str| {
            runs.set(runs.get() + 1);
            scratch.write("out", fs::canonicalize(scratch.path(at)).unwrap().to_str().unwrap());
            let asked = [Question::Link(link.to_owned()), file(at)].map(Asked::Alone);
            with_path(done(name, asked.into()), "text", "out")
        };
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        let mut leads = |to: &str, has_run: usize| {
            let ends = scratch.drive(&mut plugin);
            assert!(scratch.read("out").ends_with(to), "{at}: {} {ends:?}", scratch.read("out"));
            assert_eq!(runs.get(), has_run, "{at}: {ends:?}");
        };
        leads("a/v1/in", 1);
        leads("a/v1/in", 1);
        turn(&scratch, link, elsewhere);
        turn(&scratch, link, there);
        leads("a/v1/in", 1);
        turn(&scratch, link, elsewhere);
        leads("a/v2/in", 2);
    }
}

#[test]
fn a_directory_above_a_file_that_was_renamed_while_the_unit_ran() {
    let scratch = Scratch::new();
    scratch.write("now/in", "1");
    scratch.write("next/in", "2");
    later();
    let run = |name: &str| {
        scratch.write("out", &sees(&scratch, "now/in"));
        if scratch.path("next").exists() {
            fs::rename(scratch.path("now"), scratch.path("old")).unwrap();
            fs::rename(scratch.path("next"), scratch.path("now")).unwrap();
        }
        with_path(done(name, vec![Asked::Alone(file("now/in"))]), "text", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    let ends = scratch.drive(&mut plugin);
    assert_eq!(scratch.read("out"), "2", "{ends:?}");
}

#[test]
fn a_file_that_came_into_a_directory_without_the_unit_s_own_names_while_it_ran() {
    let scratch = Scratch::new();
    scratch.write("d/a", "");
    let question = Question::DirWithout("d".to_owned(), vec!["out".to_owned()]);
    let list = || names(&scratch.path("d")).into_iter().filter(|name| name != "out").collect::<Vec<_>>().join(" ");
    let run = |name: &str| {
        scratch.write("d/out", &list());
        scratch.write("d/b", "");
        with_path(done(name, vec![Asked::Alone(question.clone())]), "text", "d/out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    let ends = scratch.drive(&mut plugin);
    assert_eq!(scratch.read("d/out"), "a b", "{ends:?}");
}

#[test]
fn a_program_that_was_replaced_while_the_unit_ran() {
    use std::os::unix::fs::PermissionsExt;
    let scratch = Scratch::new();
    let install = |text: &str| {
        scratch.write("bin/tool", text);
        fs::set_permissions(scratch.path("bin/tool"), fs::Permissions::from_mode(0o755)).unwrap();
    };
    install("1");
    let question = Question::Program(scratch.path("bin/tool").display().to_string());
    let run = |name: &str| {
        scratch.write("out", &scratch.read("bin/tool"));
        install("2");
        with_path(done(name, vec![Asked::Alone(question.clone())]), "text", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    let ends = scratch.drive(&mut plugin);
    assert_eq!(scratch.read("out"), "2", "{ends:?}");
}

/// Where `PATH` leads is one question, and what is in the file another.
#[test]
fn where_a_program_is_counts_without_its_content() {
    use std::os::unix::fs::PermissionsExt;
    type Kind = (fn(String) -> Question, bool);
    let kinds: [Kind; 2] = [(Question::OnPath, false), (Question::Program, true)];
    for (kind, runs) in kinds {
        let scratch = Scratch::new();
        let can_run = |yes: bool| {
            let mode = fs::Permissions::from_mode(if yes { 0o755 } else { 0o644 });
            fs::set_permissions(scratch.path("bin/tool"), mode).unwrap();
        };
        scratch.write("bin/tool", "1");
        can_run(true);
        let question = kind(scratch.path("bin/tool").display().to_string());
        let run = |name: &str| done(name, vec![Asked::Alone(question.clone())]);
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        let mut ran = || matches!(scratch.drive(&mut plugin)["u"], End::Ran(..));
        assert_eq!([ran(), ran()], [true, false], "{question:?}: nothing changed");
        scratch.write("bin/tool", "another text");
        assert_eq!(ran(), runs, "{question:?}: another content");
        can_run(false);
        assert!(ran(), "{question:?}: it can no longer be run");
    }
}

/// Of the permission bits of a file only its owner's execute bit counts, whatever the group and the others may do.
#[test]
fn only_the_owners_execute_bit_of_a_file_counts() {
    use std::os::unix::fs::PermissionsExt;
    for (before, after, runs) in [
        (0o644, 0o655, false),
        (0o600, 0o644, false),
        (0o755, 0o700, false),
        (0o644, 0o744, true),
        (0o755, 0o644, true),
        (0o755, 0o655, true),
    ] {
        let scratch = Scratch::new();
        scratch.write("a.txt", "text");
        let set = |mode| fs::set_permissions(scratch.path("a.txt"), fs::Permissions::from_mode(mode)).unwrap();
        set(before);
        let question = Question::File("a.txt".to_owned());
        let run = |name: &str| done(name, vec![Asked::Alone(question.clone())]);
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        let mut ran = || matches!(scratch.drive(&mut plugin)["u"], End::Ran(..));
        assert_eq!([ran(), ran()], [true, false], "{before:o}: nothing changed");
        set(after);
        assert_eq!(ran(), runs, "{before:o} to {after:o}");
    }
}

#[test]
fn an_output_that_was_edited_while_a_unit_read_it() {
    let scratch = Scratch::new();
    let edits = Cell::new(true);
    let run = |name: &str| {
        if name == "a" {
            scratch.write("a.out", "made");
            return with_path(done(name, Vec::new()), "text", "a.out");
        }
        if edits.replace(false) {
            scratch.write("a.out", "by hand");
        }
        scratch.write("b.out", &scratch.read("a.out"));
        let output = Question::Output("a".to_owned(), "text".to_owned());
        with_path(done(name, vec![Asked::Alone(output)]), "text", "b.out")
    };
    let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"])], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    let ends = scratch.drive(&mut plugin);
    assert_eq!((scratch.read("a.out"), scratch.read("b.out")), ("made".to_owned(), "made".to_owned()), "{ends:?}");
}

/// The answer for all is asked when the record is written, which is after all 256 records before it or at the end.
#[test]
fn an_answer_for_all_that_changed_between_the_run_and_its_record() {
    let scratch = Scratch::new();
    scratch.write("who", "x");
    let question = own("who gives", "C");
    let answer = |asker: Option<&str>, asked: &Question| match (asked, asker) {
        (Question::Own(kind, _), _) if kind == "view" => steady("the same"),
        (Question::Own(..), None) => {
            Given::Full(Full { answer: Some(Answer::Found(scratch.read("who"))), by_asker: true, ..full() })
        }
        (Question::Own(..), Some(_)) => found(&scratch.read("who")),
        _ => yes(asked),
    };
    let run = |name: &str| {
        if name == "later" {
            // A person edits a source long after `u` ended, while the engine is busy with something else.
            scratch.write("who", "y");
            return done(name, Vec::new());
        }
        scratch.write("out", &scratch.read("who"));
        with_path(done(name, vec![got(question.clone(), &scratch.read("who"))]), "text", "out")
    };
    let units = vec![Unit { standpoint: Some(own("view", "A")), ..asker("u", "A") }, needs("later", &["u"])];
    let mut plugin = Closures::new(units, answer, run);
    scratch.drive(&mut plugin);
    let ends = scratch.drive(&mut plugin);
    assert_eq!(scratch.read("out"), "y", "{ends:?}");
}

/// How a plug-in looks at the project when it answers.
#[derive(Clone, Copy, Debug, PartialEq)]
enum Looks {
    /// Once for each request (contract draft 23).
    Once,
    /// Only at "the units of the project", as Lean's plug-in did.
    AtUnits,
    /// For each answer, but the units are those of the start of the request.
    Live,
}

/// When a person edits the project.
#[derive(Clone, Copy, Debug, PartialEq)]
enum EditAt {
    /// While a unit that needs `u` runs, after `u` ended.
    InLater,
    /// In the request that writes the records, at the answer for all.
    AtForAll,
    /// In that request, at the units.
    AtUnits,
    /// After the drive.
    After,
}

/// What a person edits.
#[derive(Clone, Copy, Debug, PartialEq)]
enum Edit {
    /// `u` comes to need `w`, whose output is part of what `u`'s asker sees then.
    Need,
    /// The same, and the input of `w` changes.
    NeedAndInput,
    /// A source of the answer for all.
    All,
    /// Nothing: the answer for all in the record spares the asker.
    Nothing,
}

/// The answer for all goes into a record with the units, in one request, when the records are written. An edit can come
/// between the two answers, or before or after that request. Gives how often the asker was asked in the last drive, or what
/// `u` gives where that is not what a run from nothing gives at the end.
fn after_an_edit_around_the_answer_for_all(looks: Looks, at: EditAt, edit: Edit) -> std::result::Result<usize, String> {
    let scratch = Scratch::new();
    scratch.write("all", "a");
    scratch.write("need", "no");
    scratch.write("src", "1");
    // What the plug-in saw at its last look: the answer for all, whether `u` needs `w`, and `w`'s output.
    let picture = std::cell::RefCell::new((String::new(), false, String::new()));
    let now = || (scratch.read("all"), scratch.read("need") == "yes", sees(&scratch, "w.out"));
    let look = || *picture.borrow_mut() = now();
    let armed = Cell::new(false);
    let edits = |when: EditAt| {
        if when == at && armed.replace(false) {
            match edit {
                Edit::Need => scratch.write("need", "yes"),
                Edit::NeedAndInput => {
                    scratch.write("need", "yes");
                    scratch.write("src", "2");
                }
                Edit::All => scratch.write("all", "b"),
                Edit::Nothing => {}
            }
        }
    };
    let units = |needs_w: bool| {
        let standpoint = Some(own("view", "A"));
        let u = Unit { standpoint, needs: if needs_w { vec!["w".to_owned()] } else { Vec::new() }, ..asker("u", "A") };
        vec![u, unit("w"), needs("later", &["u"])]
    };
    let seen = |live: bool| if live { now() } else { picture.borrow().clone() };
    let answer = |asker: Option<&str>, asked: &Question| match (asked, asker) {
        (Question::Units(None), _) => {
            edits(EditAt::AtUnits);
            if looks == Looks::AtUnits {
                look();
            }
            value(json!(units(picture.borrow().1)))
        }
        (Question::Own(kind, _), _) if kind == "view" => {
            let (_, needs, _) = seen(looks == Looks::Live);
            layer(if needs { "sees w" } else { "alone" }, &[file("need"), Question::Made(())])
        }
        (Question::Own(..), None) => {
            edits(EditAt::AtForAll);
            let (all, _, made) = seen(looks == Looks::Live);
            let answer = Some(Answer::Found(format!("{all}|{made}")));
            let rests_on = vec![file("all"), Question::Made(())];
            Given::Full(Full { answer, by_asker: true, rests_on, complete: Complete::Yes, ..full() })
        }
        (Question::Own(..), Some(_)) => {
            let (all, needs, made) = seen(looks == Looks::Live);
            found(&format!("{all}|{}", if needs { made } else { String::new() }))
        }
        _ => yes(asked),
    };
    let truth = || {
        let (all, needs, made) = now();
        format!("{all}|{}", if needs { made } else { String::new() })
    };
    let run = |name: &str| match name {
        "w" => {
            scratch.write("w.out", &scratch.read("src"));
            with_path(done(name, vec![Asked::Alone(file("src"))]), "text", "w.out")
        }
        "u" => {
            let seen = truth();
            scratch.write("out", &seen);
            with_path(done(name, vec![got(own("who gives", "C"), &seen)]), "text", "out")
        }
        _ => {
            armed.set(true);
            edits(EditAt::InLater);
            done(name, Vec::new())
        }
    };
    let mut plugin = Closures::new(Vec::new(), answer, run);
    if looks != Looks::AtUnits {
        plugin.begin = Some(Box::new(look));
    }
    let first = scratch.drive(&mut plugin);
    armed.set(true);
    edits(EditAt::After);
    let mut ends = vec![first];
    let mut before = 0;
    for _ in 0..2 {
        before = plugin.asked.borrow().len();
        ends.push(scratch.drive(&mut plugin));
    }
    let by_asker = plugin.asked.borrow()[before..].iter().filter(|(asker, _)| asker.is_some()).count();
    let (out, want) = (scratch.read("out"), truth());
    if out == want {
        Ok(by_asker)
    } else {
        Err(format!("{looks:?} {at:?} {edit:?}: u gives {out:?}, a new run {want:?}: {ends:?}"))
    }
}

/// Contract draft 23: all answers of one request come from one look at the project. The engine asks the answer for all and
/// the units in one request, so they are of one moment, and an edit before, in or after that request keeps nothing that a
/// new run would give otherwise. Nor where a plug-in looks again between the two answers, either way round: what the units
/// say is looked at only for what the ends of units changed, and an answer that rests on a file is looked at since the
/// unit was decided.
#[test]
fn an_edit_around_the_request_that_asks_the_answer_for_all_with_the_units() {
    let mut wrong = Vec::new();
    for looks in [Looks::Once, Looks::AtUnits, Looks::Live] {
        let spared = after_an_edit_around_the_answer_for_all(looks, EditAt::After, Edit::Nothing);
        if looks == Looks::Once {
            assert_eq!(spared, Ok(0), "without an edit, the answer for all in the record spares the asker");
        }
        for at in [EditAt::InLater, EditAt::AtForAll, EditAt::AtUnits, EditAt::After] {
            for edit in [Edit::Need, Edit::NeedAndInput, Edit::All] {
                if let Err(why) = after_an_edit_around_the_answer_for_all(looks, at, edit) {
                    wrong.push(why);
                }
            }
        }
    }
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
}

/// The engine looks at `shared` for `reads` before `writes` runs, and `writes` changes it without naming it as an output.
/// `after` needs `writes`, so it is decided after that run, and it reads `shared` too: what was seen before the run is no
/// word for it. A look must never outlive a write.
#[test]
fn a_look_from_before_a_unit_ran_is_no_word_for_a_unit_decided_after_it() {
    let scratch = Scratch::new();
    scratch.write("shared", "1");
    scratch.write("src", "1");
    let reads = |name: &str, out: &str| {
        scratch.write(out, &scratch.read("shared"));
        with_path(done(name, vec![Asked::Alone(file("shared"))]), "text", out)
    };
    let run = |name: &str| match name {
        "reads" => reads(name, "reads.out"),
        "after" => reads(name, "after.out"),
        _ => {
            scratch.write("shared", &format!("from src {}", scratch.read("src")));
            done(name, vec![Asked::Alone(file("src"))])
        }
    };
    let units = vec![unit("reads"), unit("writes"), needs("after", &["writes"])];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    scratch.write("src", "2");
    let ends = scratch.drive(&mut plugin);
    assert_eq!(scratch.read("after.out"), "from src 2", "{ends:?}");
}

/// Contract draft 29, condition 1: while units run, nothing is remembered. `x` is decided while `w` runs, and looks at
/// `shared`; `w` writes `shared` after that, late in its run; `r` needs `w` and reads `shared`. What was seen while `w`
/// ran is no word for `r`.
#[test]
fn a_look_taken_while_a_unit_ran_is_no_word_for_a_unit_decided_after_it_ended() {
    let scratch = Scratch::new();
    scratch.write("shared", "1");
    scratch.write("src", "1");
    let reads = |name: &str| {
        let out = format!("{name}.out");
        scratch.write(&out, &scratch.read("shared"));
        with_path(done(name, vec![Asked::Alone(file("shared"))]), "text", &out)
    };
    // `w` writes nothing itself: the test writes for it while its run is open.
    let run = |name: &str| if name == "w" { done(name, vec![Asked::Alone(file("src"))]) } else { reads(name) };
    let units = vec![unit("w"), unit("x"), needs("r", &["w"])];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    scratch.write("src", "2");
    let mut engine = scratch.engine(&mut plugin);
    engine.share_looks();
    assert!(matches!(engine.hold(&[unit("w")]).unwrap()[..], [Verdict::Run(_)]));
    engine.start(vec![("w".to_owned(), Why::NoRecord)]).unwrap();
    assert!(matches!(engine.hold(&[unit("x")]).unwrap()[..], [Verdict::Keep { .. }]));
    scratch.write("shared", "from w");
    while engine.event(None).unwrap().is_some() {}
    let r = engine.hold(&[needs("r", &["w"])]).unwrap();
    assert!(matches!(r[..], [Verdict::Run(_)]), "r read 1, and shared is from w now: {r:?}");
}

/// Contract draft 29, condition 1: an output that the engine puts back ends what was looked at before. `p`'s output is
/// gone and is put back; `q` needs `p` and reads that file by its path: it sees the file that was put back, and is kept.
#[test]
fn an_output_that_was_put_back_is_seen_by_a_unit_decided_after_it() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let run = |name: &str| match name {
        "p" => {
            scratch.write("p.out", &scratch.read("in"));
            with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "p.out")
        }
        _ => {
            scratch.write("q.out", &scratch.read("p.out"));
            with_path(done(name, vec![Asked::Alone(file("p.out"))]), "text", "q.out")
        }
    };
    let mut plugin = Closures::new(vec![unit("p"), needs("q", &["p"])], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    fs::remove_file(scratch.path("p.out")).unwrap();
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(ends["p"], End::Restored(_)), "{ends:?}");
    assert!(matches!(ends["q"], End::Kept(_)), "q sees what was put back: {ends:?}");
}

/// Contract draft 29, condition 2: the stamp and the content that are kept come from the same look. `a` and `b` read
/// `in`, and `in` is edited after the engine looked at it for `a` and before `b` is decided. This run may keep `b` on what
/// it saw; the next run must run it. `in` is older than a tick, so the engine keeps its stamp with its content: a stamp of
/// a later look kept with the content of the earlier one would be trusted in the next run.
#[test]
fn a_file_edited_after_its_look_and_before_a_decision_runs_the_unit_in_the_next_run() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    later();
    let edit = Cell::new(false);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(unit) if unit == "b" => asks(&[own("tool", "b"), file("in")]),
        Question::Asks(_) => asks(&[file("in")]),
        Question::Own(..) => {
            if edit.replace(false) {
                scratch.write("in", "2");
            }
            found("same")
        }
        _ => yes(asked),
    };
    let run = |name: &str| {
        let out = format!("{name}.out");
        scratch.write(&out, &scratch.read("in"));
        let mut asked = vec![Asked::Alone(file("in"))];
        if name == "b" {
            asked.push(got(own("tool", "b"), "same"));
        }
        with_path(done(name, asked), "text", &out)
    };
    let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"])], answer, run);
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    edit.set(true);
    let ends = scratch.drive(&mut plugin);
    assert!(!edit.get(), "nothing was edited while `b` was decided: {ends:?}");
    let next = scratch.drive(&mut plugin);
    assert!(matches!(next["b"], End::Ran(..)), "{ends:?}, then {next:?}");
    assert_eq!(scratch.read("b.out"), "2");
}

/// Contract draft 29, condition 2: the time that counts for a look is the look's, not that of a later decision that it
/// serves. `a` reads `in`, so the engine looks at it in the first turn; the plug-in edits `in` while it answers for `m`, in
/// the second; in the third it answers `b`'s own question from the new `in`, and says that the answer rests on `in`, which
/// the engine has from the look of the first. `b` has a record of `in` as 2 from the first run, so nothing runs that would
/// ask that question again. The answer must not be kept on the old `in`: once `in` is 1 again, `b` must give 1.
#[test]
fn an_answer_read_after_an_edit_is_not_kept_on_a_look_from_before_it() {
    let scratch = Scratch::new();
    scratch.write("in", "2");
    let (edit, rests) = (Cell::new(false), Cell::new(false));
    let text = own("text", "in");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(unit) if unit == "a" => asks(&[file("in")]),
        Question::Asks(unit) if unit == "m" => asks(&[own("tool", "m")]),
        Question::Asks(_) => asks(std::slice::from_ref(&text)),
        Question::Own(_, of) if of == "m" => {
            if edit.replace(false) {
                scratch.write("in", "2");
            }
            found("m")
        }
        // Before the third run the answer rests on nothing, so that no layer of it is there yet.
        _ if *asked == text && rests.get() => layer(&scratch.read("in"), &[file("in")]),
        _ if *asked == text => found(&scratch.read("in")),
        _ => yes(asked),
    };
    let run = |name: &str| {
        let out = format!("{name}.out");
        let asked = match name {
            "m" => {
                scratch.write(&out, "m");
                vec![got(own("tool", "m"), "m")]
            }
            "a" => {
                scratch.write(&out, &scratch.read("in"));
                vec![Asked::Alone(file("in"))]
            }
            _ => {
                let seen = scratch.read("in");
                scratch.write(&out, &seen);
                vec![got(text.clone(), &seen)]
            }
        };
        with_path(done(name, asked), "text", &out)
    };
    let units = vec![unit("a"), needs("m", &["a"]), needs("b", &["m"])];
    let mut plugin = Closures::new(units, answer, run);
    scratch.drive(&mut plugin);
    scratch.write("in", "1");
    later();
    scratch.drive(&mut plugin);
    assert_eq!(scratch.read("b.out"), "1");
    edit.set(true);
    rests.set(true);
    let ends = scratch.drive(&mut plugin);
    assert!(!edit.get(), "{ends:?}");
    assert_eq!(scratch.read("b.out"), "2", "{ends:?}");
    later();
    scratch.write("in", "1");
    let next = scratch.drive(&mut plugin);
    assert_eq!(scratch.read("b.out"), "1", "b is kept on an answer of `in` as 2: {ends:?}, then {next:?}");
}

/// Contract draft 29, condition 2: what the store keeps of a file for the next run, its stamp and its content, is of one
/// read. `a` reads `in` as 1; the plug-in edits `in` to 2 while it answers for `m`; then a layer of `b` that rests on `in`
/// makes the engine look at `in` anew. A look taken anew serves no decision and goes into nothing that is kept: the next
/// run, with nothing changed, finds `in` as 2 and runs `a`. Were the new stamp kept beside the content that was read before
/// it, the next run would take `in` for 1 and keep `a`.
#[test]
fn a_look_taken_anew_puts_no_stamp_beside_content_that_was_read_before_it() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    later();
    let (edit, rests) = (Cell::new(false), Cell::new(false));
    let text = own("text", "in");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(unit) if unit == "a" => asks(&[file("in")]),
        Question::Asks(unit) if unit == "m" => asks(&[own("tool", "m")]),
        Question::Asks(_) => asks(std::slice::from_ref(&text)),
        Question::Own(_, of) if of == "m" => {
            if edit.replace(false) {
                scratch.write("in", "2");
            }
            found("m")
        }
        _ if *asked == text && rests.get() => layer(&scratch.read("in"), &[file("in")]),
        _ if *asked == text => found(&scratch.read("in")),
        _ => yes(asked),
    };
    let run = |name: &str| {
        let out = format!("{name}.out");
        let asked = match name {
            "m" => {
                scratch.write(&out, "m");
                vec![got(own("tool", "m"), "m")]
            }
            "a" => {
                scratch.write(&out, &scratch.read("in"));
                vec![Asked::Alone(file("in"))]
            }
            _ => {
                let seen = scratch.read("in");
                scratch.write(&out, &seen);
                vec![got(text.clone(), &seen)]
            }
        };
        with_path(done(name, asked), "text", &out)
    };
    let units = vec![unit("a"), needs("m", &["a"]), needs("b", &["m"])];
    let mut plugin = Closures::new(units, answer, run);
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    edit.set(true);
    rests.set(true);
    let ends = scratch.drive(&mut plugin);
    assert!(!edit.get() && matches!(ends["a"], End::Kept(_)), "{ends:?}");
    let next = scratch.drive(&mut plugin);
    assert_eq!(scratch.read("a.out"), "2", "a is kept on `in` as 1: {ends:?}, then {next:?}");
}

/// Contract draft 29: with nothing changed, each path is looked at once in the whole run, however many units ask it and in
/// however many turns they are decided.
#[test]
fn with_nothing_changed_each_path_is_looked_at_once_in_a_run() {
    let scratch = Scratch::new();
    for name in ["a", "b", "c"] {
        scratch.write(&format!("{name}.py"), name);
    }
    let run = |name: &str| {
        let out = format!("{name}.out");
        scratch.write(&out, name);
        let asked = ["a.py", "b.py", "c.py"].map(|path| Asked::Alone(file(path)));
        with_path(done(name, asked.to_vec()), "text", &out)
    };
    let units = vec![unit("one"), needs("two", &["one"]), needs("three", &["two"]), unit("four")];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    let mut engine = scratch.engine(&mut plugin);
    let ends = drive(&mut engine, &[], 4).unwrap();
    assert!(ends.values().all(|end| matches!(end, End::Kept(_))), "{ends:?}");
    assert_eq!(engine.looked_again(), 0, "a path was looked at again: {ends:?}");
}

/// The same for `status`, which runs nothing and writes nothing: many units that read the same files look at each once.
/// (Pivot's `status` took 4.17 s where a run with nothing to do took 2.23 s: each unit looked at every file again.)
#[test]
fn status_looks_at_each_path_once() {
    let scratch = Scratch::new();
    const FILES: usize = 10;
    for file in 0..FILES {
        scratch.write(&format!("lib/{file}.py"), "same");
    }
    let run = |name: &str| {
        let out = format!("{name}.out");
        scratch.write(&out, name);
        let asked = (0..FILES).map(|n| Asked::Alone(file(&format!("lib/{n}.py"))));
        with_path(done(name, asked.collect()), "text", &out)
    };
    let units = vec![unit("one"), needs("two", &["one"]), unit("three"), unit("four")];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    let mut engine = scratch.engine(&mut plugin);
    let now = status(&mut engine, &[]).unwrap();
    assert!(now.values().all(|one| matches!(one, Now::Holds(_))), "{now:?}");
    assert!(engine.paths_looked_at() >= FILES, "{} paths", engine.paths_looked_at());
    assert_eq!(engine.looked_again(), 0, "a path was looked at again: {now:?}");
}

/// A record holds up to its first note that does not, and nothing after that note decides. `u` ran with its own code as 1, 2
/// and 3, and each run read files of its own after it asked its code; its code is 4 now. The engine looks at no file of a
/// record after the code that changed: it looks only at the files of the newest record, which it keeps to compare after the
/// run. The reason why `u` runs is the same as when it looked at all.
#[test]
fn what_a_record_read_after_its_own_code_that_changed_is_not_looked_at() {
    let scratch = Scratch::new();
    const FILES: usize = 20;
    for code in 1..=3 {
        for file in 0..FILES {
            scratch.write(&format!("read{code}/{file}"), "same");
        }
    }
    let code = Cell::new(1);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        // The run reads more than this, so its asks are not all.
        Question::Asks(_) => value(json!(Asks { asks: vec![own("code", "u")], complete: Complete::Unsaid })),
        Question::Own(..) => found(&code.get().to_string()),
        _ => yes(asked),
    };
    let run = |name: &str| {
        scratch.write("u.out", &code.get().to_string());
        let mut asked = vec![got(own("code", "u"), &code.get().to_string())];
        asked.extend((0..FILES).map(|n| Asked::Alone(file(&format!("read{}/{n}", code.get())))));
        with_path(done(name, asked), "text", "u.out")
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    for each in 1..=3 {
        code.set(each);
        let ends = scratch.drive(&mut plugin);
        assert!(matches!(ends["u"], End::Ran(..)), "{ends:?}");
    }
    code.set(4);
    let mut engine = scratch.engine(&mut plugin);
    engine.share_looks();
    let verdicts = engine.hold(&[unit("u")]).unwrap();
    let why = match &verdicts[..] {
        [Verdict::Run(Why::Changed { question, then, now, .. })] => (question.clone(), then.clone(), now.clone()),
        other => panic!("{other:?}"),
    };
    let text = |text: &str| Answer::Found(text.to_owned());
    assert_eq!(why, (own("code", "u"), text("3"), text("4")), "the reason is that of the newest record");
    let looked = engine.paths_looked_at();
    assert!(looked < 2 * FILES, "{looked} paths were looked at for {FILES} files of the newest record");
}

/// Contract draft 29: a new stamp with the same content is no change. Another environment that hard-links a file from the
/// same cache, again and again while the unit is decided, changes the file's change time and nothing else: the unit is
/// kept. Other bytes put in at the same place make it run, in this run or the next.
#[test]
fn a_hard_link_made_while_a_unit_is_decided_keeps_it_and_other_bytes_run_it() {
    for links in [true, false] {
        let scratch = Scratch::new();
        scratch.write("lib.py", "one");
        let (armed, made) = (Cell::new(false), Cell::new(0));
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Asks(_) => asks(&[own("tool", "x"), file("lib.py")]),
            Question::Own(..) => {
                // The plug-in is asked in each turn of the decision, before the engine looks at the file.
                if armed.get() {
                    made.set(made.get() + 1);
                    if links {
                        let other = scratch.path(&format!("other-{}.py", made.get()));
                        std::fs::hard_link(scratch.path("lib.py"), other).unwrap();
                    } else {
                        scratch.write("lib.py", "two");
                    }
                }
                found("same")
            }
            _ => yes(asked),
        };
        let run = |name: &str| {
            scratch.write("out", &scratch.read("lib.py"));
            let asked = vec![Asked::Alone(file("lib.py")), got(own("tool", "x"), "same")];
            with_path(done(name, asked), "text", "out")
        };
        let mut plugin = Closures::new(vec![unit("u")], answer, run);
        scratch.drive(&mut plugin);
        armed.set(true);
        let ends = scratch.drive(&mut plugin);
        assert!(made.get() > 0, "nothing was done while the unit was decided");
        if links {
            assert!(matches!(ends["u"], End::Kept(_)), "a hard link is no change: {ends:?}");
        } else {
            // This run may keep what it looked at before the edit; the next one runs it (draft 29).
            armed.set(false);
            let next = scratch.drive(&mut plugin);
            assert!(matches!(next["u"], End::Ran(..)), "other bytes are a change: {ends:?}, then {next:?}");
            assert_eq!(scratch.read("out"), "two");
        }
    }
}

#[test]
fn a_known_question_of_the_plugin_whose_answer_was_another_one_while_the_unit_ran() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let question = own("text", "in");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) => asks(std::slice::from_ref(&question)),
        Question::Own(..) => layer(&scratch.read("in"), &[file("in")]),
        _ => yes(asked),
    };
    let edits = Cell::new(true);
    let run = |name: &str| {
        if edits.replace(false) {
            scratch.write("in", "2");
        }
        scratch.write("out", &scratch.read("in"));
        with_path(done(name, Vec::new()), "text", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    scratch.drive(&mut plugin);
    scratch.write("in", "1");
    let ends = scratch.drive(&mut plugin);
    assert_eq!(scratch.read("out"), "1", "the edit was undone: {ends:?}");
}

#[test]
fn an_answer_whose_file_was_deleted_right_after_the_plugin_had_read_it() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let question = own("text", "in");
    let deletes = Cell::new(false);
    let answer = |_: Option<&str>, asked: &Question| {
        if *asked != question {
            return yes(asked);
        }
        let given = layer(&sees(&scratch, "in"), &[file("in")]);
        if deletes.replace(false) {
            fs::remove_file(scratch.path("in")).unwrap();
        }
        given
    };
    let run = |name: &str| done(name, vec![got(question.clone(), &sees(&scratch, "in"))]);
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    scratch.drive(&mut plugin);
    deletes.set(true);
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "it was deleted after the answer");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["u"], &question), "the file is gone for good: {ends:?}");
}

#[test]
fn an_answer_that_rests_on_another_one_that_was_asked_after_an_edit() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let (above, below) = (own("above", "in"), own("below", "in"));
    let edits = Cell::new(false);
    let answer = |_: Option<&str>, asked: &Question| {
        if *asked == above {
            return layer(&scratch.read("in"), std::slice::from_ref(&below));
        }
        if *asked != below {
            return yes(asked);
        }
        if edits.replace(false) {
            scratch.write("in", "2");
        }
        layer(&scratch.read("in"), &[file("in")])
    };
    let run = |name: &str| done(name, vec![got(above.clone(), &scratch.read("in"))]);
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    scratch.drive(&mut plugin);
    edits.set(true);
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &above), "all is looked at again, because the file changed");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "made of 2");
}

#[test]
fn a_unit_that_skipped_itself_though_all_that_can_matter_is_known() {
    let scratch = Scratch::new();
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) => asks(&[]),
        _ => yes(asked),
    };
    let run = |name: &str| {
        let mut ran = done(name, Vec::new());
        ran.complete = Complete::No("it skipped itself".into());
        ran
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    scratch.drive(&mut plugin);
    let ends = scratch.drive(&mut plugin);
    assert!(
        ran_without(&ends["u"], "incomplete/said", "it skipped itself"),
        "it runs each time and is never kept: {ends:?}"
    );
}

#[test]
fn a_file_that_the_unit_itself_says_it_used_as_a_whole_and_in_part() {
    let scratch = Scratch::new();
    scratch.write("module", "a=1\nb=1\n");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(..) => layer(scratch.read("module").lines().next().unwrap(), &[file("module")]),
        _ => yes(asked),
    };
    let run = |name: &str| {
        let asked = vec![got(own("first line", "module"), "a=1")];
        let mut ran = done(name, vec![Asked::Alone(file("module"))]);
        ran.parts = vec![Part {
            files: vec!["module".to_owned()],
            asked,
            start: false,
            after: Vec::new(),
            by: Vec::new(),
            unless: Vec::new(),
        }];
        ran
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("module", "a=1\nb=2\n");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["u"], &file("module")), "it is dropped only from what a recorder saw: {ends:?}");
}

/// A unit without outputs, such as a test, that is done at first and fails when it runs again.
fn fails_when_it_runs_again(then: impl FnOnce(&Scratch, &mut Closures)) {
    let scratch = Scratch::new();
    let fails = Cell::new(false);
    let run = |name: &str| {
        let mut ran = done(name, Vec::new());
        if fails.get() {
            ran.ended = Ended::Failed;
        }
        ran
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    fails.set(true);
    then(&scratch, &mut plugin);
}

#[test]
fn a_unit_without_outputs_that_fails_in_a_check() {
    fails_when_it_runs_again(|scratch, plugin| {
        let (count, differ) = rerun(&mut scratch.engine(plugin), &[], 1, 1).unwrap();
        assert_eq!((count, differ.len()), (1, 1), "it was done, and failed when it ran again");
    });
}

#[test]
fn a_unit_whose_newest_run_failed_with_the_same_answers() {
    fails_when_it_runs_again(|scratch, plugin| {
        rerun(&mut scratch.engine(plugin), &[], 1, 1).unwrap();
        let ends = scratch.drive(plugin);
        assert!(!ends["u"].is_good(), "{ends:?}");
    });
}

/// A question whose value is a file, and a unit that needs one line of it.
fn with_a_value_in_a_file(damage: impl Fn(&Path)) -> (BTreeMapOfEnds, String) {
    let scratch = Scratch::new();
    scratch.write("large", "one\n");
    scratch.write("which", "0");
    let (large, line) = (own("large", ""), own("line", ""));
    let read = Cell::new(String::new());
    let handed = |scratch: &Scratch| {
        let objects = scratch.store_dir().join("objects");
        fs::read_to_string(objects.join(&names(&objects)[0])).unwrap_or_default()
    };
    let gave = Cell::new(false);
    let answer = |_: Option<&str>, asked: &Question| {
        if *asked == large {
            return Given::Full(Full {
                file: Some("large".into()),
                rests_on: vec![file("large")],
                complete: Complete::Yes,
                ..full()
            });
        }
        if *asked != line {
            return yes(asked);
        }
        if !gave.replace(!gave.get()) {
            return Given::First { first: vec![large.clone()] };
        }
        read.set(handed(&scratch));
        found("one")
    };
    let run = |name: &str| done(name, vec![got(line.clone(), "one")]);
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    let objects = scratch.store_dir().join("objects");
    damage(&objects.join(&names(&objects)[0]));
    let mut engine = scratch.engine(&mut plugin);
    let ends = drive(&mut engine, &[], 1).map_err(|error| error.to_string());
    drop(engine);
    let files: Vec<Handed> = plugin.handed.take();
    let last = files.last().and_then(|one| one.file.clone()).map(|path| fs::read_to_string(path).unwrap_or_default());
    (ends, last.unwrap_or_default())
}
type BTreeMapOfEnds = std::result::Result<std::collections::BTreeMap<String, End>, String>;

#[test]
fn a_damaged_file_that_holds_a_value_is_not_handed_out() {
    let (ends, handed) = with_a_value_in_a_file(|object| fs::write(object, "damaged").unwrap());
    assert_ne!(handed, "damaged", "a file in the store is checked when it is read: {ends:?}");
}

#[test]
fn a_file_that_holds_a_value_is_gone() {
    let gone = |object: &Path| fs::remove_file(object).unwrap();
    let scratch = Scratch::new();
    scratch.write("large", "one\n");
    let (large, line) = (own("large", ""), own("line", ""));
    // It is asked for `line` with the value of `large` or without, and says what it needs until it has it.
    struct Asks<'a>(Closures<'a>);
    impl Plugin for Asks<'_> {
        fn ended(&self) -> u64 {
            0
        }
        fn name(&self) -> &str {
            self.0.name()
        }
        fn version(&self) -> &str {
            self.0.version()
        }
        fn takes(&self) -> usize {
            1
        }
        fn answer(&mut self, asker: Option<&str>, asked: Vec<Question>, values: Vec<Handed>) -> Result<Vec<Given>> {
            let has = !values.is_empty();
            let given = self.0.answer(asker, asked, values)?;
            let line = |one: Given| match one {
                Given::First { .. } if has => found("one"),
                one => one,
            };
            Ok(given.into_iter().map(line).collect())
        }
        fn start(&mut self, id: u64, units: Vec<Do>) -> Result<()> {
            self.0.start(id, units)
        }
        fn event(&mut self, until: Option<Instant>) -> Result<Option<Event>> {
            self.0.event(until)
        }
        fn restart(&mut self) -> Result<()> {
            self.0.restart()
        }
    }
    let answer = |_: Option<&str>, asked: &Question| {
        if *asked == large {
            let (file, rests_on) = (Some("large".into()), vec![file("large")]);
            return Given::Full(Full { file, rests_on, complete: Complete::Yes, ..full() });
        }
        if *asked == line { Given::First { first: vec![large.clone()] } } else { yes(asked) }
    };
    let run = |name: &str| done(name, vec![got(line.clone(), "one")]);
    let mut plugin = Asks(Closures::new(vec![unit("u")], answer, run));
    let mut go = || {
        let world = World::new(scratch.path(""));
        let mut engine = Engine::new(world, scratch.store(), Some(&mut plugin), Maker::default()).unwrap();
        drive(&mut engine, &[], 1).map_err(|error| error.to_string())
    };
    go().unwrap();
    assert_eq!(go().unwrap()["u"], KEPT);
    let objects = scratch.store_dir().join("objects");
    names(&objects).iter().for_each(|name| gone(&objects.join(name)));
    let ends = go();
    assert_eq!(ends.map(|ends| ends["u"].clone()), Ok(KEPT), "the plug-in can give the value again");
}

#[test]
fn a_missing_withdrawal_does_not_hide_those_after_it() {
    let scratch = Scratch::new();
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), |name| done(name, Vec::new()));
    scratch.drive(&mut plugin);
    let store = scratch.store();
    store.withdraw(&Withdrawal::On).unwrap();
    let id = store.records("u")[0].id.clone();
    store.withdraw(&Withdrawal::Record { id, why: "a doubt".to_owned() }).unwrap();
    fs::remove_file(scratch.store_dir().join("withdrawals/1")).unwrap();
    let mut engine = scratch.engine(&mut plugin);
    let ends = drive(&mut engine, &[], 1);
    let kept = ends.as_ref().is_ok_and(|ends| ends["u"] == KEPT);
    assert!(!kept, "a record is used that was withdrawn: {ends:?}");
}

#[test]
fn a_record_that_does_not_exist_cannot_be_withdrawn() {
    let scratch = Scratch::new();
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), |name| done(name, Vec::new()));
    scratch.drive(&mut plugin);
    let store = scratch.store_dir();
    let engine =
        engine_program().args(["withdraw", "--store", store.to_str().unwrap(), "--record", "u"]).output().unwrap();
    assert!(!engine.status.success(), "it says nothing, and the next run keeps the result: {engine:?}");
}

#[test]
fn something_in_the_records_that_is_no_file() {
    let scratch = Scratch::new();
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), |name| done(name, Vec::new()));
    scratch.drive(&mut plugin);
    fs::create_dir(scratch.store_dir().join("records/lost+found")).unwrap();
    let store = incremental::store::Store::open(&scratch.store_dir());
    assert!(store.is_ok(), "one entry that is refused leaves the others: {:?}", store.err().map(|e| e.to_string()));
}

/// `collect` beside a run removes a record between the moment it is listed and the moment it is read. A link to nothing
/// is listed and is not there when it is read, too.
#[test]
fn a_record_that_is_gone_when_the_engine_reads_it() {
    let scratch = Scratch::new();
    scratch.store();
    symlink("nothing", scratch.store_dir().join("records/0")).unwrap();
    let store = incremental::store::Store::open(&scratch.store_dir());
    assert!(store.is_ok(), "it is as if it had never been: {:?}", store.err().map(|e| e.to_string()));
}

#[test]
fn a_damaged_object_is_not_handed_out_as_an_earlier_output() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let run = |name: &str| {
        scratch.write("out", "made");
        with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    let objects = scratch.store_dir().join("objects");
    fs::write(objects.join(&names(&objects)[0]), "damaged").unwrap();
    fs::remove_file(scratch.path("out")).unwrap();
    scratch.write("in", "2");
    let mut engine = scratch.engine(&mut plugin);
    assert!(matches!(engine.hold(&[unit("u")]).unwrap()[..], [Verdict::Run(_)]));
    engine.start(vec![("u".to_owned(), Why::NoRecord)]).unwrap();
    drop(engine);
    let started = plugin.started.take();
    let handed = started[1][0].outputs.get("text").map(|before| match before {
        incremental::message::Before::Path(path) => path.clone(),
        incremental::message::Before::Text(_) => panic!("it is a file"),
    });
    let text =
        handed.map(|path| if path.starts_with(&objects) { "damaged".to_owned() } else { path.display().to_string() });
    assert_ne!(text.as_deref(), Some("damaged"), "a file in the store is checked when it is read");
}

#[test]
fn a_file_whose_time_is_in_the_future() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let in_a_day = SystemTime::now() + Duration::from_secs(24 * 60 * 60);
    fs::File::options().write(true).open(scratch.path("in")).unwrap().set_modified(in_a_day).unwrap();
    later();
    let run = |name: &str| done(name, vec![Asked::Alone(file("in"))]);
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
}

#[test]
fn a_tree_that_has_a_link_to_what_changes_outside() {
    let scratch = Scratch::new();
    scratch.write("tree/a", "1");
    scratch.write("elsewhere/log", "1");
    symlink("../elsewhere", scratch.path("tree/link")).unwrap();
    let run = |name: &str| {
        scratch.write("elsewhere/log", "2");
        done(name, vec![Asked::Alone(Question::Tree("tree".to_owned()))])
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
}

#[test]
fn a_tree_with_two_links_to_itself() {
    let scratch = Scratch::new();
    scratch.write("tree/a", "1");
    symlink(".", scratch.path("tree/x")).unwrap();
    symlink(".", scratch.path("tree/y")).unwrap();
    let root = scratch.path("");
    later();
    let (say, said) = channel();
    spawn(move || {
        let world = World::new(root);
        say.send(world.since(&Question::Tree("tree".to_owned()), Moment::now(SystemTime::now()), false))
    });
    assert_eq!(said.recv_timeout(Duration::from_secs(10)), Ok(Since::Same), "it goes through 2 to the 40th paths");
}

#[test]
fn a_unit_beside_no_other_that_has_an_asker() {
    let scratch = Scratch::new();
    // Each request stays open until the engine asks for no more, and `most` is how many were open while `alone` ran.
    struct Counts {
        open: Vec<(u64, Vec<String>)>,
        most: usize,
    }
    impl Plugin for Counts {
        fn name(&self) -> &str {
            "counts"
        }
        fn version(&self) -> &str {
            "1"
        }
        fn takes(&self) -> usize {
            8
        }
        fn ended(&self) -> u64 {
            0
        }
        fn answer(&mut self, _: Option<&str>, questions: Vec<Question>, _: Vec<Handed>) -> Result<Vec<Given>> {
            let alone = Unit { beside: Some(1), ..asker("b alone", "P") };
            let units = json!([unit("0"), asker("a", "P"), alone]);
            let answer = |question| match question {
                Question::Units(_) => value(units.clone()),
                Question::Asks(_) => value(json!({})),
                _ => found("yes"),
            };
            Ok(questions.into_iter().map(answer).collect())
        }
        fn start(&mut self, id: u64, units: Vec<Do>) -> Result<()> {
            self.open.push((id, units.into_iter().map(|unit| unit.unit).collect()));
            if self.open.iter().flat_map(|(_, units)| units).any(|unit| unit == "b alone") {
                self.most = self.most.max(self.open.len());
            }
            Ok(())
        }
        fn event(&mut self, _: Option<Instant>) -> Result<Option<Event>> {
            let (id, units) = self.open.last_mut().expect("something is open");
            Ok(Some(match units.pop() {
                Some(unit) => Event::Ran(done(&unit, Vec::new())),
                None => {
                    let id = *id;
                    self.open.pop();
                    Event::Done(id)
                }
            }))
        }
        fn restart(&mut self) -> Result<()> {
            Ok(())
        }
    }
    let mut plugin = Counts { open: Vec::new(), most: 0 };
    let world = World::new(scratch.path(""));
    let mut engine = Engine::new(world, scratch.store(), Some(&mut plugin), Maker::default()).unwrap();
    drive(&mut engine, &[], 8).unwrap();
    drop(engine);
    assert_eq!(plugin.most, 1);
}

#[test]
fn a_check_of_an_answer_that_had_no_layer_when_it_began() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    later();
    let (above, below) = (own("above", ""), own("below", ""));
    let layered = Cell::new(false);
    let answer = |_: Option<&str>, asked: &Question| {
        if *asked == above {
            let both = [file("in"), below.clone()];
            layer("1", if scratch.path("in").exists() { &both } else { &both[..1] })
        } else if *asked == below {
            if layered.get() { layer("1", &[]) } else { found("1") }
        } else {
            yes(asked)
        }
    };
    let run = |name: &str| done(name, vec![got(above.clone(), "1")]);
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    layered.set(true);
    fs::remove_file(scratch.path("in")).unwrap();
    let (_, differences) = scratch.engine(&mut plugin).check().unwrap();
    assert_eq!(differences, [], "every answer is the same");
}

#[test]
fn an_answer_without_a_layer_that_rests_on_one_whose_layer_is_gone() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    later();
    let (above, below) = (own("above", "in"), own("below", "in"));
    let first = Cell::new(true);
    let answer = |_: Option<&str>, asked: &Question| {
        let text = scratch.read("in");
        if *asked == above {
            if first.get() { found(&text) } else { layer(&text, std::slice::from_ref(&below)) }
        } else if *asked == below {
            if first.get() { layer(&text, &[file("in")]) } else { found(&text) }
        } else {
            yes(asked)
        }
    };
    let run = |name: &str| {
        let text = scratch.read("in");
        done(name, vec![got(above.clone(), &text), got(below.clone(), &text)])
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    first.set(false);
    scratch.write("in", "2");
    // Today the engine panics here: `no entry found for key`, src/today.rs:241.
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &above));
}

/// `check --rerun` starts a unit while a unit that it needs runs again, and the record of that is then the newest.
#[test]
fn a_unit_that_a_check_runs_beside_what_it_needs() {
    struct Slow<'a> {
        scratch: &'a Scratch,
        open: std::collections::VecDeque<(u64, String)>,
        events: std::collections::VecDeque<Event>,
    }
    impl Plugin for Slow<'_> {
        fn ended(&self) -> u64 {
            0
        }
        fn name(&self) -> &str {
            "slow"
        }
        fn version(&self) -> &str {
            "1"
        }
        fn takes(&self) -> usize {
            2
        }
        fn answer(&mut self, _: Option<&str>, questions: Vec<Question>, _: Vec<Handed>) -> Result<Vec<Given>> {
            let answer = |question| match question {
                Question::Units(_) => value(json!([unit("a"), needs("b", &["a"])])),
                Question::Asks(_) => value(json!({})),
                _ => found("yes"),
            };
            Ok(questions.into_iter().map(answer).collect())
        }
        fn start(&mut self, id: u64, units: Vec<Do>) -> Result<()> {
            let name = units[0].unit.clone();
            match name.as_str() {
                "a" => drop(fs::remove_file(self.scratch.path("a.out"))),
                _ => self.scratch.write("b.out", &sees(self.scratch, "a.out")),
            }
            self.open.push_back((id, name));
            Ok(())
        }
        fn event(&mut self, _: Option<Instant>) -> Result<Option<Event>> {
            if let Some(event) = self.events.pop_front() {
                return Ok(Some(event));
            }
            let (id, name) = self.open.pop_front().expect("something is open");
            let mut asked = Vec::new();
            match name.as_str() {
                "a" => self.scratch.write("a.out", "made"),
                _ => asked.push(Asked::Alone(Question::Output("a".to_owned(), "text".to_owned()))),
            }
            self.events.push_back(Event::Done(id));
            settle(&[self.scratch.path(&format!("{name}.out"))]);
            Ok(Some(Event::Ran(with_path(done(&name, asked), "text", &format!("{name}.out")))))
        }
        fn restart(&mut self) -> Result<()> {
            Ok(())
        }
    }
    let scratch = Scratch::new();
    let mut plugin = Slow { scratch: &scratch, open: Default::default(), events: Default::default() };
    let mut go = |checks: bool| {
        let world = World::new(scratch.path(""));
        let mut engine = Engine::new(world, scratch.store(), Some(&mut plugin), Maker::default()).unwrap();
        if checks {
            rerun(&mut engine, &[], 2, 2).unwrap();
        }
        drive(&mut engine, &[], 2).unwrap()
    };
    go(false);
    assert!(go(false).values().all(|end| *end == KEPT));
    let ends = go(true);
    assert_eq!(scratch.read("b.out"), "made", "the next run keeps what the check made: {ends:?}");
}

/// A plug-in in `sh`, which answers with this project and then does `work` for each request to run units.
fn shell(units: &Value, work: &str) -> Vec<std::ffi::OsString> {
    let script = format!(
        r#"echo '{{"plugin": {{"speaks": 3, "name": "shell", "version": "1"}}}}'
        while read -r line; do case "$line" in
          *'"units":null'*) echo '{{"answers": [{{"value": {units}}}]}}';;
          *'"answer"'*) answers=; for part in $(echo "$line" | grep -oE '"(may_keep|asks)"'); do
              case $part in *asks*) one='{{"value": {{}}}}';; *) one='"yes"';; esac
              answers="$answers${{answers:+, }}$one"; done
            echo "{{\"answers\": [$answers]}}";;
          *'"run"'*) {work};;
        esac; done"#
    );
    vec!["sh".into(), "-c".into(), script.into()]
}

fn drive_program(scratch: &Scratch, command: Vec<std::ffi::OsString>) -> Result<Vec<(String, End)>> {
    let mut plugin = Program::start(command, scratch.path(""))?;
    let mut engine = Engine::new(World::new(scratch.path("")), scratch.store(), Some(&mut plugin), Maker::default())?;
    let ends = drive(&mut engine, &[], 1)?;
    drop(engine);
    plugin.end()?;
    Ok(ends.into_iter().collect())
}

const RAN_A: &str = r#"echo '{"ran": {"unit": "a", "ended": "done", "complete": true, "observed_by": "plug-in"}}'"#;

#[test]
fn a_unit_that_ended_before_its_plugin_died_has_a_record() {
    let scratch = Scratch::new();
    let units = json!([asker("a", "P"), asker("b", "P")]);
    let dies = shell(&units, &format!("{RAN_A}; exit 1"));
    let error = drive_program(&scratch, dies).unwrap_err().to_string();
    assert!(error.contains("it ended before"), "{error}");
    assert_eq!(scratch.store().records("a").len(), 1, "each unit is reported as it ends");
}

#[test]
fn an_answer_that_was_not_known_to_an_asker_that_sees_the_same() {
    let scratch = Scratch::new();
    let question = own("who gives", "C");
    let answer = |asker: Option<&str>, asked: &Question| match (asked, asker) {
        (Question::Own(kind, _), _) if kind == "view" => steady("the same"),
        (Question::Own(..), None) => {
            let (answer, rests_on) = (Some(Answer::Found("x".to_owned())), vec![Question::Made(())]);
            Given::Full(Full { answer, by_asker: true, rests_on, complete: Complete::Yes, ..full() })
        }
        _ => yes(asked),
    };
    let run = |name: &str| done(name, vec![Asked::Got(question.clone(), Answer::Unknown)]);
    let units = vec![Unit { standpoint: Some(own("view", "A")), ..asker("u", "A") }];
    let mut plugin = Closures::new(units, answer, run);
    scratch.drive(&mut plugin);
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["u"], &question), "{ends:?}");
}

#[test]
fn an_output_of_a_unit_that_ran_beside_the_one_that_asked_for_it() {
    let output = Question::Output("p".to_owned(), "text".to_owned());
    for needed in [false, true] {
        let scratch = Scratch::new();
        scratch.write("p.out", "new");
        let mut plugin = Closures::new(Vec::new(), |_, asked| yes(asked), |name| done(name, Vec::new()));
        let mut engine = scratch.engine(&mut plugin);
        engine.hold(&[unit("p")]).unwrap();
        if !needed {
            engine.hold(&[unit("a")]).unwrap();
        }
        engine.hear(Event::Ran(with_path(done("p", Vec::new()), "text", "p.out"))).unwrap();
        if needed {
            engine.hold(&[unit("a")]).unwrap();
        }
        engine.hear(Event::Ran(done("a", vec![Asked::Alone(output.clone())]))).unwrap();
        engine.finish_all().unwrap();
        let complete = scratch.store().records("a")[0].complete.clone();
        let misses = matches!(&complete, Complete::No(one) if kind_of(one) == "no_need" && one.why.contains("its needs do not name p"));
        assert_eq!((misses, complete == Complete::Yes), (!needed, needed), "{complete:?}");
    }
}

#[test]
fn an_output_that_is_not_there_fails_its_unit_and_no_other() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        let ran = done(name, Vec::new());
        if name == "bad" { with_path(ran, "text", "nowhere") } else { ran }
    };
    let units = vec![unit("bad"), needs("behind", &["bad"]), unit("good")];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(&ends["bad"], End::Failed(_, why) if why.contains("nowhere")), "{ends:?}");
    assert!(matches!(ends["behind"], End::CannotRun(_)) && ends["good"].is_good(), "{ends:?}");
    assert_eq!(scratch.drive(&mut plugin)["good"], KEPT);
}

/// Its first result has one file and the second another one beside it. When the first counts again, that one goes, unless
/// somebody wrote something else there.
#[test]
fn a_file_of_a_newer_result_goes_when_an_older_one_comes_back() {
    for edited in [false, true] {
        let scratch = Scratch::new();
        scratch.write("in", "1");
        let run = |name: &str| {
            let text = scratch.read("in");
            scratch.write("out/a", &text);
            let ran = with_path(done(name, vec![Asked::Alone(file("in"))]), "a", "out/a");
            if text == "1" {
                return ran;
            }
            scratch.write("out/more", &text);
            with_path(ran, "more", "out/more")
        };
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        scratch.drive(&mut plugin);
        scratch.write("in", "2");
        scratch.drive(&mut plugin);
        assert_eq!(names(&scratch.path("out")), ["a", "more"]);
        if edited {
            scratch.write("out/more", "somebody's");
        }
        scratch.write("in", "1");
        assert_eq!(scratch.drive(&mut plugin)["u"], RESTORED);
        assert_eq!(scratch.read("out/a"), "1");
        assert_eq!(names(&scratch.path("out")), if edited { vec!["a", "more"] } else { vec!["a"] });
    }
}

/// A language that says so gets rid of the files of a unit that the project does not have any more: not of one that somebody
/// changed, nor of one that another unit has as an output too.
#[test]
fn the_files_of_a_unit_that_is_gone() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        let mut ran = done(name, Vec::new());
        for at in ["own", "edited", "common"] {
            let path = if at == "common" { "out/common".to_owned() } else { format!("out/{name}.{at}") };
            scratch.write(&path, at);
            ran = with_path(ran, at, &path);
        }
        ran
    };
    for name in ["stays", "gone"] {
        scratch.drive(&mut Closures::new(vec![unit(name)], |_, asked| yes(asked), run));
    }
    scratch.write("out/gone.edited", "somebody's");
    let mut plugin = Closures::new(vec![unit("stays")], |_, asked| yes(asked), run);
    let mut engine = scratch.engine(&mut plugin);
    assert_eq!(
        engine.store().units().cloned().collect::<BTreeSet<_>>(),
        BTreeSet::from(["gone", "stays"].map(str::to_owned))
    );
    assert_eq!(engine.clear_gone(&BTreeSet::new()).unwrap(), 0);
    assert_eq!(engine.clear_gone(&BTreeSet::from(["gone".to_owned()])).unwrap(), 1);
    assert_eq!(names(&scratch.path("out")), ["common", "gone.edited", "stays.edited", "stays.own"]);
}

/// How many units have a record of `version` that is taken in, and how many questions and notes were taken in for all.
fn taken_in(engine: &Engine, version: &str) -> (usize, usize, usize) {
    let store = engine.store();
    let units: BTreeSet<&String> = store.units().collect();
    let of_version = |unit: &&&String| store.records(unit).iter().any(|record| record.maker.version == version);
    (units.iter().filter(of_version).count(), store.facts.questions.len(), store.facts.notes.len())
}

/// The records of another version of the plug-in serve no run. Where each unit has one of this version, none of them is taken
/// in: not with ten runs of the other version in the store, and not one of its questions. The program of the older version still
/// keeps all by its own. Where one unit has a record only of the other version, that says why it runs.
#[test]
fn the_records_of_another_version_wait_until_a_unit_has_no_other() {
    let scratch = Scratch::new();
    let names = ["a", "b", "c"];
    names.iter().for_each(|name| scratch.write(&format!("{name}.in"), "1"));
    let run = |name: &str| {
        scratch.write(&format!("{name}.out"), name);
        with_path(done(name, vec![Asked::Alone(file(&format!("{name}.in")))]), "text", &format!("{name}.out"))
    };
    let mut plugin = Closures::new(names.map(unit).into(), |_, asked| yes(asked), run);
    plugin.version = "2";
    let ends = scratch.drive(&mut plugin);
    assert!(ends.values().all(|end| matches!(end, End::Ran(Why::NoRecord, _))), "{ends:?}");
    let open = |plugin: &mut Closures, wanted: &[&str]| {
        let store = Store::open_to_run(&scratch.store_dir()).unwrap();
        let mut engine = Engine::new(World::new(scratch.path("")), store, Some(plugin), Maker::default()).unwrap();
        let wanted: Vec<String> = wanted.iter().map(|name| (*name).to_owned()).collect();
        let ends = drive(&mut engine, &wanted, 1).unwrap();
        (ends, [taken_in(&engine, "1"), taken_in(&engine, "2")])
    };
    let is_kept = |ends: &BTreeMap<String, End>| ends.values().all(|end| *end == KEPT);
    let (ends, before) = open(&mut plugin, &[]);
    assert!(is_kept(&ends));
    // Ten runs of the older version, of which each asks something that no run of this one asks.
    plugin.version = "1";
    for time in 0..10 {
        names.iter().for_each(|name| scratch.write(&format!("{name}.in"), &format!("{time}")));
        scratch.drive(&mut plugin);
    }
    names.iter().for_each(|name| scratch.write(&format!("{name}.in"), "1"));
    plugin.version = "2";
    let (ends, now) = open(&mut plugin, &[]);
    assert!(is_kept(&ends), "{ends:?}");
    assert_eq!(now[0].0, 0, "a record of the other version is taken in");
    assert_eq!(now, before, "as much is taken in as before that version ran");
    // The control: whoever opens the store to look at all of it has them.
    let all = scratch.store();
    assert!(names.iter().all(|name| all.records(name).iter().any(|record| record.maker.version == "1")));
    assert!(all.facts.notes.len() > now[1].2);
    plugin.version = "1";
    assert!(is_kept(&open(&mut plugin, &[]).0), "the older version has its own");
    // A unit that only the older version made.
    scratch.write("d.in", "1");
    plugin.units.push(unit("d"));
    scratch.drive(&mut plugin);
    plugin.version = "2";
    let (ends, now) = open(&mut plugin, &["a"]);
    assert!(is_kept(&ends) && now[0].0 == 0, "nobody asked for it: {now:?}");
    let (ends, _) = open(&mut plugin, &[]);
    assert!(ran_without(&ends["d"], "version", "closures 1 made it, and this is closures 2"), "{ends:?}");
    assert_eq!(names.map(|name| ends[name].clone()), names.map(|_| KEPT));
}

/// What a unit left that the project does not have any more, where only the other version of the plug-in made it. It goes, and
/// not what a unit of the project has as an output by a record of whichever version. The same where a result comes back at whose
/// places the other version left something else.
#[test]
fn what_another_version_left_is_known_though_its_records_wait() {
    let scratch = Scratch::new();
    let version = Cell::new("1");
    let run = |name: &str| {
        let mut ran = done(name, Vec::new());
        let mut makes = |at: &str, path: &str| {
            scratch.write(path, at);
            ran = with_path(ran.clone(), at, path);
        };
        makes("own", &format!("out/{name}.own"));
        // The old version writes one file more.
        if version.get() == "1" {
            makes("more", &format!("out/{name}.more"));
        }
        if name != "stays" {
            makes("common", "out/common");
        }
        ran
    };
    let plugin =
        |units: &[&str]| Closures::new(units.iter().map(|one| unit(one)).collect(), |_, asked| yes(asked), run);
    for name in ["stays", "theirs", "gone"] {
        assert!(matches!(scratch.drive(&mut plugin(&[name]))[name], End::Ran(..)));
    }
    version.set("2");
    let mut new = plugin(&["stays"]);
    new.version = "2";
    fs::remove_file(scratch.path("out/stays.more")).unwrap();
    assert!(matches!(scratch.drive(&mut new)["stays"], End::Ran(..)));
    version.set("1");
    assert_eq!(scratch.drive(&mut plugin(&["stays"]))["stays"], RESTORED, "the old version puts its own back");
    assert_eq!(
        names(&scratch.path("out")),
        ["common", "gone.more", "gone.own", "stays.more", "stays.own", "theirs.more", "theirs.own"]
    );
    fs::remove_file(scratch.path("out/stays.own")).unwrap();
    let store = Store::open_to_run(&scratch.store_dir()).unwrap();
    let mut engine = Engine::new(World::new(scratch.path("")), store, Some(&mut new), Maker::default()).unwrap();
    let units: BTreeSet<String> = engine.store().units().cloned().collect();
    assert_eq!(units, BTreeSet::from(["gone", "stays", "theirs"].map(str::to_owned)));
    assert_eq!(engine.clear_gone(&BTreeSet::from(["gone".to_owned()])).unwrap(), 2);
    let now = ["common", "stays.more", "theirs.more", "theirs.own"];
    assert_eq!(names(&scratch.path("out")), now, "`theirs` has its files by a record of the other version alone");
    assert_eq!(drive(&mut engine, &[], 1).unwrap()["stays"], RESTORED);
    assert_eq!(names(&scratch.path("out")), ["common", "stays.own", "theirs.more", "theirs.own"]);
    assert_eq!(taken_in(&engine, "1").0, 0, "all that by what waits");
}

/// An output that the engine can not put back, here because a file lies where its directory was: its unit fails without a
/// run, and says the output, the path and the reason; a unit that needs it does not run, and all others go on.
#[test]
fn an_output_that_can_not_be_put_back_fails_its_unit_and_no_other() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write(&format!("out/{name}/made.txt"), name);
        with_path(done(name, Vec::new()), "text", &format!("out/{name}/made.txt"))
    };
    let units = vec![unit("bad"), needs("behind", &["bad"]), unit("good")];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    assert!(scratch.drive(&mut plugin).values().all(End::is_good));
    fs::remove_dir_all(scratch.path("out/bad")).unwrap();
    scratch.write("out/bad", "a file where the directory was");
    let ends = scratch.drive(&mut plugin);
    let Some(End::Unplaced(unplaced)) = ends.get("bad") else { panic!("{ends:?}") };
    assert_eq!((unplaced.output.as_str(), unplaced.errno), ("text", Some(libc::ENOTDIR)), "{ends:?}");
    assert!(unplaced.path.ends_with("out/bad"), "the file where the directory was: {ends:?}");
    assert!(unplaced.to_string().starts_with("its output text can not be put back: "), "{ends:?}");
    assert!(matches!(ends["behind"], End::CannotRun(_)) && ends["good"] == KEPT, "{ends:?}");
    assert_eq!(scratch.read("out/bad"), "a file where the directory was");
}

/// The same through the command line, where `ci` and scripts read only what it printed and its exit code: it says which unit
/// failed and why, and ends with 1, as where a unit failed.
#[test]
fn a_run_in_which_an_output_can_not_be_put_back_says_so_and_ends_with_1() {
    // With its load the plug-in's answers hold in the second run, so the engine puts the output back.
    let scratch = Scratch::new();
    scratch.write("pipeline.txt", "a=one\n");
    scratch.write("in/a.txt", " two");
    let run = || {
        let mut engine = engine_program();
        engine.arg("run").arg("--store").arg(scratch.store_dir()).arg("--root").arg(scratch.path(""));
        engine.args(["--", env!("CARGO_BIN_EXE_loader-plugin"), "--load"]);
        engine.output().unwrap()
    };
    let first = run();
    assert_eq!(first.status.code(), Some(0), "{}", String::from_utf8_lossy(&first.stderr));
    fs::remove_dir_all(scratch.path("out")).unwrap();
    scratch.write("out", "a file where the directory was");
    let done = run();
    let (said, errors) = (String::from_utf8_lossy(&done.stdout), String::from_utf8_lossy(&done.stderr));
    assert_eq!(done.status.code(), Some(1), "{said}{errors}");
    let line = said.lines().find(|line| line.starts_with("failed    a: its output out can not be put back: "));
    assert!(line.is_some_and(|line| line.ends_with("/out: Not a directory")), "{said}");
    assert_eq!(scratch.read("out"), "a file where the directory was");
}

#[test]
fn a_run_does_not_get_the_outputs_of_a_record_that_was_withdrawn() {
    for withdrawn in [false, true] {
        let scratch = Scratch::new();
        scratch.write("in", "1");
        let run = |name: &str| {
            scratch.write("out", &scratch.read("in"));
            with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "out")
        };
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        scratch.drive(&mut plugin);
        if withdrawn {
            let store = scratch.store();
            let id = store.records("u")[0].id.clone();
            store.withdraw(&Withdrawal::Record { id, why: "a doubt".to_owned() }).unwrap();
        }
        scratch.write("in", "2");
        scratch.drive(&mut plugin);
        assert_eq!(plugin.started.borrow()[1][0].outputs.is_empty(), withdrawn);
    }
}

#[test]
fn a_link_that_became_a_file_while_the_unit_ran() {
    let scratch = Scratch::new();
    scratch.write("other", "1");
    symlink("other", scratch.path("p")).unwrap();
    let run = |name: &str| {
        let is_link = fs::symlink_metadata(scratch.path("p")).unwrap().is_symlink();
        scratch.write("out", if is_link { "a link" } else { "a file" });
        fs::remove_file(scratch.path("p")).unwrap();
        scratch.write("p", "1");
        with_path(done(name, vec![Asked::Alone(Question::Link("p".to_owned()))]), "text", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    assert_eq!(scratch.read("out"), "a link");
    scratch.drive(&mut plugin);
    assert_eq!(scratch.read("out"), "a file");
}

#[test]
fn two_units_that_end_together_and_were_decided_with_two_answers() {
    for order in [["early", "late"], ["late", "early"]] {
        let scratch = Scratch::new();
        let now = Cell::new("1");
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Asks(_) => asks(&[own("k", "v")]),
            Question::Own(..) => steady(now.get()),
            _ => yes(asked),
        };
        let mut plugin = Closures::new(Vec::new(), answer, |name| done(name, Vec::new()));
        let mut engine = scratch.engine(&mut plugin);
        engine.hold(&[unit("early")]).unwrap();
        now.set("2");
        engine.hold(&[unit("late")]).unwrap();
        for name in order {
            engine.hear(Event::Ran(done(name, Vec::new()))).unwrap();
        }
        engine.finish_all().unwrap();
        let store = scratch.store();
        let is_complete = |unit: &str| store.records(unit)[0].complete == Complete::Yes;
        assert_eq!((is_complete("early"), is_complete("late")), (false, true));
    }
}

#[test]
fn a_standpoint_that_changed_while_the_unit_ran() {
    let scratch = Scratch::new();
    let view = Cell::new("1");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(..) => found(view.get()),
        _ => yes(asked),
    };
    let run = |name: &str| {
        view.set("2");
        done(name, Vec::new())
    };
    let units = vec![Unit { standpoint: Some(own("view", "A")), ..asker("u", "A") }];
    let mut plugin = Closures::new(units, answer, run);
    scratch.drive(&mut plugin);
    assert_eq!(scratch.store().records("u")[0].standpoint, None);
}

#[test]
fn a_standpoint_of_a_unit_that_names_no_asker() {
    let scratch = Scratch::new();
    let question = own("who gives", "C");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(kind, _) if kind == "view" => steady("the same"),
        Question::Own(..) => {
            let (answer, rests_on) = (Some(Answer::Found("x".to_owned())), vec![Question::Made(())]);
            Given::Full(Full { answer, by_asker: true, rests_on, complete: Complete::Yes, ..full() })
        }
        _ => yes(asked),
    };
    let run = |name: &str| done(name, vec![got(question.clone(), "x")]);
    let units = vec![Unit { standpoint: Some(own("view", "A")), ..unit("u") }];
    let mut plugin = Closures::new(units, answer, run);
    scratch.drive(&mut plugin);
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["u"], &question), "{ends:?}");
}

#[test]
fn a_file_that_differs_from_what_was_seen_before_the_run() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        // The run finds nothing, and the file comes after it with an old time and in an old place.
        scratch.write("out", &sees(&scratch, "d/in"));
        with_path(done(name, vec![Asked::Alone(file("d/in"))]), "text", "out")
    };
    fs::create_dir(scratch.path("d")).unwrap();
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "a file that is not there is an answer");
    scratch.write("d/in", "1");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["u"], &file("d/in")), "{ends:?}");
}

#[test]
fn what_ended_before_another_unit_took_too_long_is_kept() {
    let scratch = Scratch::new();
    let mut plugin = Closures::new(Vec::new(), |_, asked| yes(asked), |name| done(name, Vec::new()));
    let mut engine = scratch.engine(&mut plugin);
    engine.hold(&[unit("quick"), unit("slow")]).unwrap();
    engine.start(vec![("quick".to_owned(), Why::NoRecord), ("slow".to_owned(), Why::NoRecord)]).unwrap();
    engine.event(None).unwrap();
    assert_eq!(engine.abandon().unwrap(), ["slow"]);
    engine.close().unwrap();
    assert!(matches!(engine.hold(&[unit("quick")]).unwrap()[..], [Verdict::Keep { .. }]));
}

#[test]
fn a_withdrawal_that_is_lost_forbids_all_until_reuse_is_switched_on() {
    let scratch = Scratch::new();
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), |name| done(name, Vec::new()));
    runs_then_keeps(&scratch, &mut plugin);
    scratch.store().withdraw(&Withdrawal::On).unwrap();
    scratch.store().withdraw(&Withdrawal::Record { id: "another".to_owned(), why: String::new() }).unwrap();
    fs::remove_file(scratch.store_dir().join("withdrawals/1")).unwrap();
    assert!(ran_without(&scratch.drive(&mut plugin)["u"], "withdrawn", "the store lost withdrawal 1"));
    scratch.store().withdraw(&Withdrawal::On).unwrap();
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
}

#[test]
fn collecting_leaves_a_record_that_was_used_and_the_values_of_each_asker() {
    let scratch = Scratch::new();
    let question = own("large", "value");
    let answer = |asker: Option<&str>, asked: &Question| {
        if *asked != question {
            return yes(asked);
        }
        let Some(asker) = asker else { return by_asker() };
        scratch.write(asker, asker);
        Given::Full(Full { file: Some(asker.into()), complete: Complete::Yes, ..full() })
    };
    let content = |asker: &str| format!("{} ", incremental::world::digest(asker.as_bytes())).trim().to_owned();
    let run = |name: &str| done(name, vec![got(question.clone(), &content(&name.to_uppercase()))]);
    let mut plugin = Closures::new(vec![asker("a", "A"), asker("b", "B")], answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    let old = SystemTime::now() - Duration::from_secs(40 * 24 * 60 * 60);
    for part in ["records", "objects"] {
        for name in names(&scratch.store_dir().join(part)) {
            let file = fs::File::options().append(true).open(scratch.store_dir().join(part).join(name)).unwrap();
            file.set_modified(old).unwrap();
        }
    }
    assert!(scratch.drive(&mut plugin).values().all(|end| *end == KEPT));
    scratch.store().collect(Duration::from_secs(30 * 24 * 60 * 60), LOOKED_AT).unwrap();
    assert_eq!(names(&scratch.store_dir().join("objects")).len(), 2, "the values of A and of B");
    assert!(scratch.drive(&mut plugin).values().all(|end| *end == KEPT));
}

/// A host can have a cache of its own, with things that the outputs of a run name. What it may remove there is what no run
/// names that can still be given back, not only the newest one.
#[test]
fn a_host_can_ask_for_an_output_of_each_run_that_can_be_given_back() {
    let scratch = Scratch::new();
    let out = scratch.path("out");
    let run = |_: &str| {
        fs::write(&out, scratch.read("in")).unwrap();
        with_path(done("u", vec![Asked::Alone(file("in"))]), "lock", "out")
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) => value(serde_json::json!({"asks": [file("in")]})),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    for content in ["old", "new"] {
        scratch.write("in", content);
        assert!(matches!(scratch.drive(&mut plugin)["u"], End::Ran(..)));
    }
    let named = |name: &str| {
        let found = scratch.store().outputs_named(name).unwrap();
        found.into_iter().map(|(unit, at)| (unit, fs::read_to_string(at).unwrap())).collect::<BTreeSet<_>>()
    };
    let both = ["old", "new"].map(|content| ("u".to_owned(), content.to_owned()));
    assert_eq!(named("lock"), BTreeSet::from(both));
    assert!(named("other").is_empty());
    let records = scratch.store_dir().join("records");
    let one = records.join(&names(&records)[0]);
    let bytes = fs::read(&one).unwrap();
    fs::write(&one, &bytes[..bytes.len() / 2]).unwrap();
    assert!(scratch.store().outputs_named("lock").is_err(), "nobody knows what the broken file names");
}

#[test]
fn a_time_limit_while_what_a_process_shares_is_not_said_yet() {
    let scratch = Scratch::new();
    let mut plugin = Closures::new(Vec::new(), |_, asked| yes(asked), |name| done(name, Vec::new()));
    plugin.shared = vec![Asked::Alone(file("start-up"))];
    let mut engine = scratch.engine(&mut plugin);
    engine.hold(&[unit("quick"), unit("slow")]).unwrap();
    engine.start(vec![("quick".to_owned(), Why::NoRecord), ("slow".to_owned(), Why::NoRecord)]).unwrap();
    engine.event(None).unwrap();
    assert_eq!(engine.abandon().unwrap(), ["slow"]);
    engine.close().unwrap();
    let complete = scratch.store().records("quick")[0].complete.clone();
    assert!(
        matches!(&complete, Complete::No(one) if kind_of(one) == "cut_off" && one.why.contains("before it had said all")),
        "{complete:?}"
    );
}

#[test]
fn a_unit_that_a_host_holds_again_before_its_record_is_made() {
    for ended in [false, true] {
        let scratch = Scratch::new();
        scratch.write("in", "1");
        let mut engine = scratch.engine_of_host();
        let hold = |engine: &mut Engine| {
            engine.found(None, vec![(Question::MayKeep("u".to_owned()), found("yes"))]);
            engine.hold(&[unit("u")]).unwrap();
        };
        hold(&mut engine);
        let ran = || Event::Ran(done("u", vec![Asked::Alone(file("in"))]));
        if ended {
            engine.hear(ran()).unwrap();
        }
        scratch.write("in", "2");
        later();
        hold(&mut engine);
        if !ended {
            engine.hear(ran()).unwrap();
        }
        engine.finish_all().unwrap();
        assert_ne!(scratch.store().records("u")[0].complete, Complete::Yes, "it may have read 1");
    }
}

#[test]
fn a_host_that_writes_the_answer_for_a_file_in_its_own_way() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let mut engine = scratch.engine_of_host();
    let hold = |engine: &mut Engine| {
        let facts = vec![(Question::MayKeep("u".to_owned()), found("yes")), (file("in"), found("my digest"))];
        engine.found(None, facts);
        engine.hold(&[unit("u")]).unwrap().remove(0)
    };
    hold(&mut engine);
    engine.hear(Event::Ran(done("u", vec![got(file("in"), "my digest")]))).unwrap();
    engine.finish_all().unwrap();
    assert!(matches!(hold(&mut engine), Verdict::Keep { .. }));
}

#[test]
fn an_edit_where_the_clock_of_the_store_is_ahead() {
    let scratch = Scratch::new();
    let world = World::new(scratch.path(""));
    scratch.write("in", "1");
    later();
    let ahead = Moment::now(SystemTime::now() + Duration::from_millis(200));
    assert_eq!(world.since(&file("in"), ahead, false), Since::Same);
    later();
    scratch.write("in", "2");
    assert_eq!(world.since(&file("in"), ahead, false), Since::Changed);
}

const MONTH: Duration = Duration::from_secs(30 * 24 * 60 * 60);

/// `check --rerun` leaves a second record with the same answers when all is well, and later withdraws only the newest.
#[test]
fn a_unit_that_fails_in_a_check_after_one_that_it_passed() {
    let scratch = Scratch::new();
    let fails = Cell::new(false);
    let run = |name: &str| {
        let mut ran = done(name, Vec::new());
        if fails.get() {
            ran.ended = Ended::Failed;
        }
        ran
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    assert_eq!(rerun(&mut scratch.engine(&mut plugin), &[], 1, 1).unwrap(), (1, Vec::new()));
    fails.set(true);
    assert_eq!(rerun(&mut scratch.engine(&mut plugin), &[], 1, 1).unwrap().1.len(), 1);
    let ends = scratch.drive(&mut plugin);
    assert!(!ends["u"].is_good(), "it fails with these answers: {ends:?}");
}

/// `collect` reads which records there are, and then removes every file that it did not read.
#[test]
fn a_record_that_was_written_while_another_engine_collects() {
    let scratch = Scratch::new();
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), |name| done(name, Vec::new()));
    let mut collects = scratch.store();
    scratch.drive(&mut plugin);
    collects.collect(MONTH, LOOKED_AT).unwrap();
    assert_eq!(names(&scratch.store_dir().join("records")).len(), 1, "it is new, and nobody replaced it");
}

/// The time of a record is written anew at the end of a run that used it. Until then a collection beside that run goes by the
/// time from before. So it can take a record that nobody used for longer than it allows: that costs one run later.
#[test]
fn a_collection_beside_a_run_that_uses_an_old_record() {
    const DAY: u64 = 24 * 60 * 60;
    for (days, is_taken) in [(10, false), (40, true)] {
        let scratch = Scratch::new();
        let run = |name: &str| {
            scratch.write("out", "made");
            with_path(done(name, Vec::new()), "text", "out")
        };
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        runs_then_keeps(&scratch, &mut plugin);
        let old = SystemTime::now() - Duration::from_secs(days * DAY);
        let records = || names(&scratch.store_dir().join("records"));
        for part in ["records", "objects"] {
            for name in names(&scratch.store_dir().join(part)) {
                let file = fs::File::options().append(true).open(scratch.store_dir().join(part).join(name)).unwrap();
                file.set_modified(old).unwrap();
            }
        }
        let before = records();
        let mut engine = scratch.engine(&mut plugin);
        assert!(matches!(engine.hold(&[unit("u")]).unwrap()[..], [Verdict::Keep { .. }]), "{days} days");
        scratch.store().collect(Duration::from_secs(30 * DAY), LOOKED_AT).unwrap();
        engine.close().unwrap();
        drop(engine);
        assert_eq!(records(), if is_taken { Vec::new() } else { before }, "{days} days");
        let end = scratch.drive(&mut plugin).remove("u").unwrap();
        assert_eq!(end == KEPT, !is_taken, "{days} days: {end:?}");
        assert!(end.is_good());
        assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "{days} days");
    }
}

/// `message.rs` says that an output is a file or a directory below the root. Nothing sees to it.
#[test]
fn an_output_that_is_not_below_the_root() {
    let mut harm = Vec::new();
    for path in [".", "", "d/..", "../beside"] {
        let scratch = Scratch::new();
        scratch.write("d/source", "1");
        scratch.write("../beside", "1");
        let run = |name: &str| with_path(done(name, Vec::new()), "all", path);
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        let _ = drive(&mut scratch.engine(&mut plugin), &[], 1);
        scratch.write("a new source", "a day of work");
        scratch.write("../beside", "2");
        let _ = drive(&mut scratch.engine(&mut plugin), &[], 1);
        let left = (names(&scratch.path("")).join(", "), scratch.read("../beside"));
        if left != ("a new source, d".to_owned(), "2".to_owned()) {
            harm.push(format!("{path:?} leaves {left:?}"));
        }
    }
    assert!(harm.is_empty(), "{harm:?}");
}

/// The name of the half that was put back is new for each engine, so no later one finds it and removes it.
#[test]
fn what_an_engine_left_that_was_killed_while_it_restored() {
    let scratch = Scratch::new();
    scratch.write("lines.txt", &"a line\n".repeat(6_000_000));
    let engine = || {
        let mut engine = engine_program();
        engine.arg("run").arg("--store").arg(scratch.store_dir()).arg("--root").arg(scratch.path(""));
        engine.args(["--", env!("CARGO_BIN_EXE_toy-plugin")]).stdout(Stdio::null());
        engine
    };
    let halves = || names(&scratch.path("")).into_iter().filter(|name| name.contains(".incremental-")).count();
    assert!(engine().status().unwrap().success());
    fs::remove_file(scratch.path("upper.txt")).unwrap();
    let mut killed = engine().spawn().unwrap();
    while halves() == 0 && killed.try_wait().unwrap().is_none() {}
    killed.kill().unwrap();
    killed.wait().unwrap();
    assert!(engine().status().unwrap().success());
    assert_eq!(names(&scratch.path("")), ["lines.txt", "upper.txt"]);
}

#[test]
fn two_units_that_make_the_same_file_or_one_in_the_other() {
    for (first, second) in [("out", "out"), ("out", "out/b"), ("out/b", "out")] {
        let scratch = Scratch::new();
        let run = |name: &str| {
            scratch.write("out/b", name);
            with_path(done(name, Vec::new()), "text", if name == "a" { first } else { second })
        };
        let mut plugin = Closures::new(vec![unit("a"), unit("b")], |_, asked| yes(asked), run);
        for _ in 0..2 {
            let ends = scratch.drive(&mut plugin);
            assert!(ends["a"].is_good(), "{ends:?}");
            assert!(matches!(&ends["b"], End::Failed(_, why) if why.contains("an output of a too")), "{ends:?}");
        }
    }
}

/// The file of them is as large as the project, so a run that read none leaves it alone.
#[test]
fn the_digests_of_files_are_written_where_a_run_read_one() {
    let scratch = Scratch::new();
    let write = |text: &str| {
        scratch.write("in", text);
        // A digest is kept only of a file that did not change just now.
        std::thread::sleep(Duration::from_millis(60));
    };
    write("1");
    let run = |name: &str| done(name, vec![Asked::Alone(file("in"))]);
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    let written = || fs::metadata(scratch.store_dir().join("stamps")).unwrap().ino();
    let before = written();
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    assert_eq!(written(), before);
    write("2");
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &file("in")));
    assert_eq!(scratch.store().stamps().unwrap().files[&scratch.path("in")].content, Some(digest(b"2")));
}

/// The file of stamps has them in no order, so nothing may rest on one.
#[test]
fn many_stamps_come_back_as_they_were_kept() {
    let scratch = Scratch::new();
    let known = |number: u64| Known {
        stamp: Stamp {
            file: (number % 3, u64::MAX - number),
            size: number << 20,
            mode: 0o100644,
            changed: (-1, 999_999_999),
            modified: (i64::MAX, 0),
        },
        content: number.is_multiple_of(2).then(|| digest(&number.to_le_bytes())),
        may: number as u8,
        links: number << 3,
    };
    let path = |number: u64| match number {
        0 => PathBuf::from(OsString::from_vec(b"/a name \xff\n of bytes".to_vec())),
        _ => PathBuf::from(format!("/a/{}/file {number}", number % 7)),
    };
    let once =
        |number: u64| ReadOnce { stamp: known(number).stamp, content: digest(&number.to_le_bytes()), at: number << 40 };
    let stamps = Stamps {
        files: (0..500).map(|number| (path(number), known(number))).collect(),
        whose: "me".to_owned(),
        once: (400..700).map(|number| (path(number), once(number))).collect(),
    };
    scratch.store().keep_stamps(&stamps).unwrap();
    assert_eq!(scratch.store().stamps().unwrap(), stamps);
}

#[test]
fn a_foreign_file_with_a_large_number_among_the_withdrawals() {
    let scratch = Scratch::new();
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), |name| done(name, Vec::new()));
    runs_then_keeps(&scratch, &mut plugin);
    fs::write(scratch.store_dir().join("withdrawals").join(u64::MAX.to_string()), "").unwrap();
    assert!(ran_without(&scratch.drive(&mut plugin)["u"], "withdrawn", "the store lost withdrawal"));
}

#[test]
fn a_unit_that_ended_between_two_answers_that_rest_on_each_other() {
    for ends in [false, true] {
        let scratch = Scratch::new();
        let (graph, sees) = (own("graph", "m"), own("sees", "m"));
        let ended = Cell::new(0);
        let answer = |_: Option<&str>, asked: &Question| {
            if *asked == graph {
                ended.set(u64::from(ends));
                return layer("1", &[Question::Made(())]);
            }
            if *asked == sees { layer("1", std::slice::from_ref(&graph)) } else { yes(asked) }
        };
        let units = vec![Unit { standpoint: Some(sees.clone()), ..asker("m", "M") }];
        let mut plugin = Watched { inner: Closures::new(units, answer, |name| done(name, Vec::new())), ended: &ended };
        let layers = |plugin: &mut Watched| {
            let world = World::new(scratch.path(""));
            let mut engine = Engine::new(world, scratch.store(), Some(plugin), Maker::default()).unwrap();
            engine.hold(&[Unit { standpoint: Some(sees.clone()), ..asker("m", "M") }]).unwrap();
            engine.check().unwrap().0
        };
        assert_eq!(layers(&mut plugin), usize::from(!ends));
    }
}

/// A plug-in that says itself how many units ended.
struct Watched<'a> {
    inner: Closures<'a>,
    ended: &'a Cell<u64>,
}

impl Plugin for Watched<'_> {
    fn name(&self) -> &str {
        self.inner.name()
    }
    fn version(&self) -> &str {
        self.inner.version()
    }
    fn takes(&self) -> usize {
        1
    }
    fn ended(&self) -> u64 {
        self.ended.get()
    }
    fn answer(&mut self, asker: Option<&str>, asked: Vec<Question>, values: Vec<Handed>) -> Result<Vec<Given>> {
        self.inner.answer(asker, asked, values)
    }
    fn start(&mut self, id: u64, units: Vec<Do>) -> Result<()> {
        self.inner.start(id, units)
    }
    fn event(&mut self, until: Option<Instant>) -> Result<Option<Event>> {
        self.inner.event(until)
    }
    fn restart(&mut self) -> Result<()> {
        self.inner.restart()
    }
}

/// A plug-in whose units' recorders read one file, which it says as it starts them ([`Event::Stamps`]). It takes the digests
/// that recorders read in the run where it asks.
struct Reads<'a> {
    inner: Closures<'a>,
    asks: bool,
    read: Stamps,
    /// Each list that the engine handed it, also to be read while an engine holds the plug-in.
    handed: Arc<Mutex<Vec<ReadInRun>>>,
    events: VecDeque<Event>,
}

impl Plugin for Reads<'_> {
    fn name(&self) -> &str {
        self.inner.name()
    }
    fn version(&self) -> &str {
        self.inner.version()
    }
    fn takes(&self) -> usize {
        1
    }
    fn ended(&self) -> u64 {
        self.inner.ended()
    }
    fn answer(&mut self, asker: Option<&str>, asked: Vec<Question>, values: Vec<Handed>) -> Result<Vec<Given>> {
        self.inner.answer(asker, asked, values)
    }
    fn start(&mut self, id: u64, units: Vec<Do>) -> Result<()> {
        self.events.push_back(Event::Stamps(self.read.clone()));
        self.inner.start(id, units)
    }
    fn event(&mut self, until: Option<Instant>) -> Result<Option<Event>> {
        match self.events.pop_front() {
            Some(event) => Ok(Some(event)),
            None => self.inner.event(until),
        }
    }
    fn restart(&mut self) -> Result<()> {
        self.inner.restart()
    }
    fn asks_read_in_run(&self) -> bool {
        self.asks
    }
    fn read_in_run(&mut self, read: ReadInRun) {
        self.handed.lock().unwrap().push(read);
    }
}

/// The digests that recorders read in a run go to a plug-in that asks for them, and only those of this run: none comes from
/// the store. For one that does not ask, the engine keeps no such list and makes no such call.
#[test]
fn the_digests_of_a_run_go_only_to_a_plug_in_that_asks() {
    let stamp = Stamp { file: (1, 2), size: 1, mode: 0o100_644, changed: (3, 4), modified: (5, 6) };
    for asks in [false, true] {
        let scratch = Scratch::new();
        let read = HashMap::from([(
            scratch.path("elsewhere"),
            Known { stamp, content: Some(digest(b"1")), may: 0, links: 0 },
        )]);
        let inner = Closures::new(vec![unit("u")], |_, asked| yes(asked), |name| done(name, Vec::new()));
        let read = Stamps { files: read, ..Stamps::default() };
        let mut plugin = Reads { inner, asks, read, handed: Arc::default(), events: VecDeque::new() };
        let mut run = || {
            let engine =
                Engine::new(World::new(scratch.path("")), scratch.store(), Some(&mut plugin), Maker::default());
            drive(&mut engine.unwrap(), &[], 1).unwrap().remove("u").unwrap()
        };
        assert_eq!(run(), End::Ran(Why::NoRecord, None));
        // The second run runs nothing, so no recorder reads anything in it: the store has the digest, and the list of
        // this run is empty.
        assert_eq!(run(), KEPT);
        let counts: Vec<usize> =
            plugin.handed.lock().unwrap().iter().map(|read| read.lock().unwrap().files.len()).collect();
        println!("asks: {asks}; the digests in each list that the plug-in was handed: {counts:?}");
        assert_eq!(counts, if asks { vec![1, 0] } else { Vec::new() }, "asks: {asks}");
        assert!(scratch.store().stamps().unwrap().files.contains_key(&scratch.path("elsewhere")));
    }
}

/// One engine that runs twice hands the plug-in one list, and empties it as its next run begins: a digest that a recorder
/// read in the first run is not in the list of the second, in which nothing runs.
#[test]
fn the_list_of_digests_is_empty_again_as_the_next_run_of_the_same_engine_begins() {
    let stamp = Stamp { file: (1, 2), size: 1, mode: 0o100_644, changed: (3, 4), modified: (5, 6) };
    let scratch = Scratch::new();
    let read =
        HashMap::from([(scratch.path("elsewhere"), Known { stamp, content: Some(digest(b"1")), may: 0, links: 0 })]);
    let inner = Closures::new(vec![unit("u")], |_, asked| yes(asked), |name| done(name, Vec::new()));
    let read = Stamps { files: read, ..Stamps::default() };
    let handed: Arc<Mutex<Vec<ReadInRun>>> = Arc::default();
    let mut plugin = Reads { inner, asks: true, read, handed: handed.clone(), events: VecDeque::new() };
    let world = World::new(scratch.path(""));
    let mut engine = Engine::new(world, scratch.store(), Some(&mut plugin), Maker::default()).unwrap();
    let count = || handed.lock().unwrap().iter().map(|read| read.lock().unwrap().files.len()).collect::<Vec<_>>();
    assert_eq!(drive(&mut engine, &[], 1).unwrap()["u"], End::Ran(Why::NoRecord, None));
    let first = count();
    assert_eq!(drive(&mut engine, &[], 1).unwrap()["u"], KEPT);
    let second = count();
    println!("the digests in the one list after the first run: {first:?}, after the second: {second:?}");
    assert_eq!((first, second), (vec![1], vec![0]), "one list, emptied as the second run begins");
}

#[test]
fn an_output_that_is_named_by_its_absolute_path_is_put_into_another_checkout() {
    let (first, second) = (Scratch::new(), Scratch::new());
    let at = Cell::new(&first);
    let run = |name: &str| {
        at.get().write("out", "made");
        let path = at.get().path("out").canonicalize().unwrap();
        with_path(done(name, Vec::new()), "text", path.to_str().unwrap())
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    for (scratch, end) in [(&first, End::Ran(Why::NoRecord, None)), (&second, RESTORED)] {
        at.set(scratch);
        let world = World::new(scratch.path("").canonicalize().unwrap());
        let mut engine = Engine::new(world, first.store(), Some(&mut plugin), Maker::default()).unwrap();
        assert_eq!(drive(&mut engine, &[], 1).unwrap()["u"], end);
        assert_eq!(scratch.read("out"), "made");
    }
}

#[test]
fn what_ended_counts_only_where_the_plug_in_vouches_for_it() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write(name, "made");
        with_path(done(name, Vec::new()), "text", name)
    };
    let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"])], |_, asked| yes(asked), run);
    let ran = End::Ran(Why::NoRecord, None);
    assert_eq!(drive(&mut scratch.engine(&mut plugin), &["a".to_owned()], 1).unwrap()["a"], ran);
    plugin.refuses = Some("somebody wrote to the compiler");
    let ends = scratch.drive(&mut plugin);
    assert_eq!((&ends["a"], &ends["b"], scratch.read("b").as_str()), (&KEPT, &ran, "made"));
    plugin.refuses = None;
    let ends = scratch.drive(&mut plugin);
    assert!(
        ends["a"] == KEPT && ran_without(&ends["b"], "incomplete/said", "somebody wrote to the compiler"),
        "{ends:?}"
    );
    assert_eq!(scratch.drive(&mut plugin)["b"], KEPT);
}

#[test]
fn a_run_that_gives_a_unit_another_name() {
    let scratch = Scratch::new();
    let renamed = Cell::new(false);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => value(json!([unit(if renamed.get() { "new" } else { "old" })])),
        _ => yes(asked),
    };
    let run = |name: &str| {
        renamed.set(true);
        scratch.write("out", "made");
        with_path(done(name, Vec::new()), "text", "out")
    };
    let mut plugin = Closures::new(Vec::new(), answer, run);
    let ends = scratch.drive(&mut plugin);
    assert!(ends.len() == 1 && ends["new"].is_good(), "{ends:?}");
}

#[test]
fn a_check_withdraws_nothing_of_a_unit_that_could_not_run() {
    let scratch = Scratch::new();
    let fails = Cell::new(false);
    let run = |name: &str| {
        let mut ran = done(name, Vec::new());
        if fails.get() && name == "p" {
            ran.ended = Ended::Failed;
        }
        ran
    };
    let mut plugin = Closures::new(vec![unit("p"), needs("d", &["p"])], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    fails.set(true);
    let (_, differ) = rerun(&mut scratch.engine(&mut plugin), &[], 2, 1).unwrap();
    assert_eq!(differ.iter().map(|one| one.unit.as_str()).collect::<Vec<_>>(), ["p"]);
    fails.set(false);
    assert_eq!(scratch.drive(&mut plugin)["d"], KEPT);
}

#[test]
fn a_directory_that_became_another_one() {
    let scratch = Scratch::new();
    let world = World::new(scratch.path(""));
    for dir in ["d", "e"] {
        scratch.write(&format!("{dir}/in"), dir);
    }
    later();
    let began = Moment::now(SystemTime::now());
    later();
    fs::rename(scratch.path("d"), scratch.path("x")).unwrap();
    fs::rename(scratch.path("e"), scratch.path("d")).unwrap();
    assert_eq!(world.since(&file("d/in"), began, true), Since::Changed, "its name is new, and no entry in it");
    scratch.write("d/more", "");
    assert_eq!(world.since(&file("d/in"), began, false), Since::CannotTell, "the new entry hides the new name");
}

#[test]
fn a_withdrawal_that_cannot_be_read_forbids_all() {
    let scratch = Scratch::new();
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), |name| done(name, Vec::new()));
    runs_then_keeps(&scratch, &mut plugin);
    fs::write(scratch.store_dir().join("withdrawals/1"), "{").unwrap();
    assert!(ran_without(&scratch.drive(&mut plugin)["u"], "withdrawn", "the store lost withdrawal 1"));
}

#[test]
fn two_versions_of_a_plugin_that_share_a_store() {
    let scratch = Scratch::new();
    let question = own("text", "in");
    let answer = |_: Option<&str>, asked: &Question| {
        if *asked == question { layer("1", &[]) } else { yes(asked) }
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, |name| done(name, vec![got(question.clone(), "1")]));
    for version in ["1", "1", "2", "2"] {
        plugin.version = version;
        scratch.drive(&mut plugin);
    }
    let asked = plugin.times(&question);
    for version in ["1", "2"] {
        plugin.version = version;
        scratch.drive(&mut plugin);
    }
    assert_eq!(plugin.times(&question), asked, "each has its layers");
}

#[test]
fn a_known_question_under_which_another_unit_wrote_the_same() {
    let scratch = Scratch::new();
    scratch.write("p.out", "1");
    let question = own("text", "p.out");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(unit) if unit == "u" => asks(std::slice::from_ref(&question)),
        Question::Own(..) => layer(&scratch.read("p.out"), &[file("p.out")]),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(Vec::new(), answer, |name| done(name, Vec::new()));
    let mut engine = scratch.engine(&mut plugin);
    engine.hold(&[unit("p"), unit("u")]).unwrap();
    later();
    scratch.write("p.out", "1");
    engine.hear(Event::Ran(with_path(done("p", Vec::new()), "text", "p.out"))).unwrap();
    engine.hear(Event::Ran(done("u", Vec::new()))).unwrap();
    engine.finish_all().unwrap();
    let complete = scratch.store().records("u")[0].complete.clone();
    assert!(
        matches!(&complete, Complete::No(one) if kind_of(one) == "changed" && one.why.contains("changed while it ran")),
        "{complete:?}"
    );
}

#[test]
fn a_file_without_times_that_changed_while_the_unit_ran() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        later();
        done(name, vec![Asked::Alone(file("/proc/uptime"))])
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    let complete = scratch.store().records("u")[0].complete.clone();
    let changed = matches!(&complete, Complete::No(one) if kind_of(one) == "changed" && one.why.ends_with("changed while it ran"));
    assert!(changed, "the second run has what was there before it: {complete:?}");
}

#[test]
fn a_record_with_an_output_that_no_engine_can_put_back() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write("out", "made");
        with_path(done(name, Vec::new()), "text", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    let mut store = scratch.store();
    let old = store.records("u")[0].clone();
    let Kept::Path(_, content) = old.outputs["text"].clone() else { panic!("no path") };
    let outputs = BTreeMap::from([("text".to_owned(), Kept::Path("../elsewhere".into(), content))]);
    store.write(&old.maker, vec![Record { outputs, of: None, ..(*old).clone() }]).unwrap();
    assert_eq!(scratch.drive(&mut plugin)["u"], End::Ran(Why::OutputLost("text".to_owned()), None));
    assert!(!scratch.path("../elsewhere").exists());
}

/// A run reads something that was not there before it and is not there after it. What the engine finds then is what it found
/// at first, so only the run can say what it got.
#[test]
fn what_came_and_went_while_the_unit_ran() {
    use std::os::unix::fs::PermissionsExt;
    type Kind = fn(String, (String, Vec<String>)) -> Question;
    let mine = || ("d".to_owned(), vec!["mine".to_owned()]);
    let path = |scratch: &Scratch| scratch.path("d/new").display().to_string();
    let kinds: [Kind; 7] = [
        |path, _| Question::File(path),
        |path, _| Question::Link(path),
        |path, _| Question::Program(path),
        |_, (dir, _)| Question::Dir(dir),
        |_, (dir, mine)| Question::DirWithout(dir, mine),
        |_, (dir, mine)| Question::OthersIn(dir, mine),
        |path, _| Question::OnPath(path),
    ];
    for (place, kind) in kinds.into_iter().enumerate() {
        for says in ["the question alone", "nothing, since it was known", "what it got"] {
            let scratch = Scratch::new();
            scratch.write("d/old", "#!/bin/sh\n");
            fs::set_permissions(scratch.path("d/old"), fs::Permissions::from_mode(0o755)).unwrap();
            let question = kind(path(&scratch), mine());
            // A link for one half of the kinds, and a file for the other.
            let comes = |scratch: &Scratch| match place % 2 {
                0 => drop(fs::copy(scratch.path("d/old"), scratch.path("d/new")).unwrap()),
                _ => symlink("old", scratch.path("d/new")).unwrap(),
            };
            let is_there = Cell::new(false);
            let now = || World::new(scratch.path("")).answer(&question).unwrap();
            let answer = |_: Option<&str>, asked: &Question| match asked {
                Question::Asks(_) if says.starts_with("nothing") => asks(std::slice::from_ref(&question)),
                _ => yes(asked),
            };
            let run = |name: &str| {
                if is_there.get() {
                    comes(&scratch);
                }
                let got = now();
                scratch.write("out", &format!("{got:?}"));
                let _ = fs::remove_file(scratch.path("d/new"));
                let asked = match says {
                    "what it got" => vec![Asked::Got(question.clone(), got)],
                    "the question alone" => vec![Asked::Alone(question.clone())],
                    _ => Vec::new(),
                };
                with_path(done(name, asked), "text", "out")
            };
            let mut plugin = Closures::new(vec![unit("u")], answer, run);
            scratch.drive(&mut plugin);
            is_there.set(true);
            let mut engine = scratch.engine(&mut plugin);
            engine.force(["u".to_owned()]);
            drive(&mut engine, &[], 1).unwrap();
            drop(engine);
            assert_ne!(scratch.read("out"), format!("{:?}", now()), "{question:?}: it saw what came");
            is_there.set(false);
            let ends = scratch.drive(&mut plugin);
            assert_eq!(scratch.read("out"), format!("{:?}", now()), "{question:?}, it says {says}: {ends:?}");
        }
    }
}

/// The same for a known question of the plug-in, which does not say what its answer rests on.
#[test]
fn a_known_question_of_the_plugin_whose_answer_came_and_went_while_the_unit_ran() {
    for (says, rests, is_kept) in [(false, false, false), (true, false, true), (false, true, true)] {
        let scratch = Scratch::new();
        let (question, now) = (own("k", "v"), Cell::new("1"));
        let (comes, is_there) = (Cell::new(false), Cell::new(false));
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Asks(_) => value(json!({"asks": [question]})),
            Question::Own(..) => {
                if rests {
                    steady(now.get())
                } else {
                    found(now.get())
                }
            }
            _ => yes(asked),
        };
        let run = |name: &str| {
            now.set(if comes.get() { "2" } else { "1" });
            is_there.set(comes.get());
            let asked = if says { vec![got(question.clone(), now.get())] } else { Vec::new() };
            now.set("1");
            done(name, asked)
        };
        let mut plugin = Closures::new(vec![unit("u")], answer, run);
        scratch.drive(&mut plugin);
        let ends = scratch.drive(&mut plugin);
        assert_eq!(ends["u"] == KEPT, is_kept, "it says {says}, and what it rests on {rests}: {ends:?}");
        comes.set(true);
        let mut engine = scratch.engine(&mut plugin);
        engine.force(["u".to_owned()]);
        drive(&mut engine, &[], 1).unwrap();
        assert!(is_there.get());
        let records = scratch.store();
        let newest = &records.records("u")[0];
        let holds = newest.complete == Complete::Yes
            && newest.notes[0].iter().all(|note| {
                *records.facts.question(*note) != question || {
                    records.facts.notes.get(*note).answer == Answer::Found("1".to_owned())
                }
            });
        // What only the ends of units change cannot come and go while this one runs: that is the word of the plug-in.
        assert_eq!(holds, rests, "it saw `2`, says {says}, and what it rests on {rests}");
    }
}

/// Another file comes into the directory on each run. A run that says what it got is kept all the same.
#[test]
fn a_run_that_says_what_it_got_is_kept_whatever_else_came_into_the_directory() {
    let (none, mine) = (file("d/none"), Question::DirWithout("d".to_owned(), vec!["mine".to_owned()]));
    for (says, is_known) in [(true, false), (true, true), (false, false), (false, true)] {
        let scratch = Scratch::new();
        scratch.write("d/old", "");
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Asks(_) if is_known => value(json!({"asks": [none, mine]})),
            _ => yes(asked),
        };
        let run = |name: &str| {
            scratch.write("d/mine", "");
            let now = |question: &Question| World::new(scratch.path("")).answer(question).unwrap();
            let asked = |question: &Question| match says {
                true => Asked::Got(question.clone(), now(question)),
                false => Asked::Alone(question.clone()),
            };
            done(name, [&none, &mine].map(asked).into())
        };
        let mut plugin = Closures::new(vec![unit("u")], answer, run);
        for _ in 0..3 {
            scratch.drive(&mut plugin);
            let _ = fs::remove_file(scratch.path("d/mine"));
        }
        let end = &scratch.drive(&mut plugin)["u"];
        assert!(
            if says { *end == KEPT } else { ran_without(end, "incomplete/unsure", "the answer that the run got") },
            "{says}: {end:?}"
        );
    }
}

/// A run that names the moment at which it looked. It wrote in the directory before that, and what changed before counts for
/// nothing. What changed after it does, and so does a moment that is not past.
#[test]
fn a_run_that_names_the_moment_of_its_look() {
    let questions = [
        Question::DirWithout("d".to_owned(), vec!["mine".to_owned()]),
        Question::Dir("d".to_owned()),
        file("d/none"),
        file("d/other"),
        Question::Link("d/none".to_owned()),
    ];
    let system = |at: SystemTime| u64::try_from(at.duration_since(SystemTime::UNIX_EPOCH).unwrap().as_nanos()).unwrap();
    for question in questions {
        for (after, named, holds) in
            [(false, true, true), (true, true, false), (false, false, false), (true, false, false)]
        {
            let scratch = Scratch::new();
            scratch.write("d/other", "1");
            let run = |name: &str| {
                let write = |text: &str| {
                    scratch.write("d/other", text);
                    scratch.write("d/for a moment", "");
                    fs::remove_file(scratch.path("d/for a moment")).unwrap();
                };
                later();
                write("2");
                sleep(2 * TICK);
                let as_of = if named { system(SystemTime::now()) } else { u64::MAX };
                sleep(2 * TICK);
                if after {
                    write("3");
                }
                done(name, vec![Asked::AsOf { question: question.clone(), as_of, wrote_there: false }])
            };
            let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
            for turn in 0..2 {
                let mut engine = scratch.engine(&mut plugin);
                engine.force(["u".to_owned()]);
                drive(&mut engine, &[], 1).unwrap();
                drop(engine);
                let complete = scratch.store().records("u")[0].complete.clone();
                assert_eq!(complete == Complete::Yes, holds, "{question:?}, {after}, {named}, {turn}: {complete:?}");
            }
        }
    }
}

/// What the kernel makes up has no time that tells of a change. A process read such a file before the unit was decided, and the
/// engine looked at it for that decision only after it had another content: nobody knows what the process saw. The looks of the
/// engine began before both, for another unit.
#[test]
fn a_file_without_times_that_was_read_before_its_unit_was_decided() {
    let scratch = Scratch::new();
    let name = "/proc/self/comm";
    let was = fs::read_to_string(name).unwrap();
    let nanos = || SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap().as_nanos();
    let mut found = Vec::new();
    for is_early in [false, true] {
        let mut plugin = Closures::new(vec![unit("w"), unit("u")], |_, asked| yes(asked), |unit| done(unit, vec![]));
        fs::write(name, "first").unwrap();
        for turn in 0..2 {
            let mut engine = scratch.engine(&mut plugin);
            engine.share_looks();
            engine.force(["u".to_owned()]);
            engine.hold(&[unit("w")]).unwrap();
            later();
            let early = nanos();
            later();
            if turn == 1 {
                fs::write(name, "second").unwrap();
            }
            engine.hold(&[unit("u")]).unwrap();
            later();
            let as_of = u64::try_from(if is_early { early } else { nanos() }).unwrap();
            let asked = vec![Asked::AsOf { question: file(name), as_of, wrote_there: false }];
            engine.hear(Event::Ran(done("u", asked))).unwrap();
            engine.finish_all().unwrap();
        }
        found.push(scratch.store().records("u")[0].complete.clone());
    }
    fs::write(name, was.trim_end()).unwrap();
    assert_eq!(found[0], Complete::Yes);
    assert_ne!(found[1], Complete::Yes);
}

/// A run that puts its file into a directory under another name first, on each run, and doesn't know what it saw there. Its
/// own names come and go each time, so the times of the directory never settle, and the answer from before the run counts.
#[test]
fn a_run_that_wrote_where_it_looked() {
    let kinds = [
        Question::DirWithout("d".to_owned(), vec!["mine".to_owned()]),
        file("d/none"),
        Question::Link("d/none".to_owned()),
    ];
    for question in kinds {
        for (wrote_there, another) in [(true, false), (true, true), (false, false)] {
            let scratch = Scratch::new();
            scratch.write("d/old", "");
            let comes = Cell::new(false);
            let run = |name: &str| {
                let as_of = SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap().as_nanos();
                sleep(2 * TICK);
                scratch.write("d/for a moment", "");
                fs::rename(scratch.path("d/for a moment"), scratch.path("d/mine")).unwrap();
                if comes.get() {
                    scratch.write("d/none", "");
                }
                let as_of = u64::try_from(as_of).unwrap();
                done(name, vec![Asked::AsOf { question: question.clone(), as_of, wrote_there }])
            };
            let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
            for (turn, holds) in [(0, false), (1, wrote_there && !another)] {
                comes.set(another && turn == 1);
                scratch.drive(&mut plugin);
                let complete = scratch.store().records("u")[0].complete.clone();
                let what = format!("{question:?}, {wrote_there}, {another}, {turn}: {complete:?}");
                assert_eq!(complete == Complete::Yes, holds, "{what}");
            }
            let end = &scratch.drive(&mut plugin)["u"];
            assert_eq!(*end == KEPT, wrote_there && !another, "{question:?}, {wrote_there}, {another}: {end:?}");
        }
    }
}

/// Both units are in one request. The first has read the file when the second writes it, and both end after that. So nobody
/// knows which of the two files the first has read. It is an output of the second, so the first starts once more in that run.
#[test]
fn a_unit_that_read_what_another_one_wrote_after_it() {
    let scratch = Scratch::new();
    scratch.write("made", "1");
    let run = |name: &str| {
        if name == "makes" {
            scratch.write("made", "2");
            return with_path(done(name, Vec::new()), "text", "made");
        }
        scratch.write("copy", &scratch.read("made"));
        with_path(done(name, vec![Asked::Alone(file("made"))]), "text", "copy")
    };
    let mut plugin = Closures::new(vec![asker("reads", "P"), asker("makes", "P")], |_, asked| yes(asked), run);
    let (ends, later) = drive_and_later(&scratch, &mut plugin);
    assert_eq!(plugin.started.borrow()[0].len(), 2, "they are in one request");
    assert_eq!(plugin.started.borrow().len(), 2, "{ends:?}");
    assert_eq!(plugin.started.borrow()[1].iter().map(|unit| &unit.unit).collect::<Vec<_>>(), ["reads"], "{ends:?}");
    assert_eq!(later, BTreeMap::new(), "{ends:?}");
    assert_eq!(scratch.read("copy"), "2");
    runs_nothing(&scratch, &mut plugin);
}

/// `reads` takes what is in `made`, and then `makes` writes there in the same run. Whichever of the two ends first, `reads`
/// starts a second time in that run, which so ends with parts that fit each other. It asks for the file, or for an answer of the
/// plug-in that rests on it. Where `makes` writes the same as was there after `reads` has ended, nothing starts twice. While
/// `reads` runs nobody can tell what it found there, so that counts as another content.
#[test]
fn a_unit_that_read_before_another_one_wrote_starts_again_in_that_run_whichever_ends_first() {
    for (ends_first, text, asks, starts) in [
        ("reads", "2", file("made"), 2),
        ("reads", "2", own("of", "made"), 2),
        ("reads", "1", file("made"), 1),
        ("makes", "2", file("made"), 2),
        ("makes", "2", own("of", "made"), 2),
        ("makes", "1", file("made"), 2),
    ] {
        let scratch = Scratch::new();
        scratch.write("made", "1");
        later();
        let run = |name: &str| match name {
            "reads" => {
                scratch.write("copy", &scratch.read("made"));
                with_path(done(name, Vec::new()), "text", "copy")
            }
            "makes" => {
                scratch.write("made", text);
                with_path(done(name, Vec::new()), "text", "made")
            }
            _ => done(name, Vec::new()),
        };
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Asks(unit) if unit == "reads" => value(json!({"asks": [asks]})),
            Question::Own(..) => layer(&scratch.read("made"), &[file("made")]),
            _ => yes(asked),
        };
        // Where `makes` comes after another unit, it starts once `reads` has ended. Else both start together.
        let makes = if ends_first == "reads" { needs("makes", &["first"]) } else { unit("makes") };
        let mut plugin = Closures::new(vec![unit("first"), unit("reads"), makes], answer, run);
        (plugin.takes, plugin.slowest) = (3, (ends_first == "makes").then(|| "reads".to_owned()));
        let (ends, later) = drive_and_later(&scratch, &mut plugin);
        let what = format!("{ends_first} ends first, {text}, {asks:?}: {ends:?}, {later:?}");
        let started = plugin.started.borrow().iter().flatten().filter(|unit| unit.unit == "reads").count();
        assert_eq!((started, scratch.read("copy")), (starts, text.to_owned()), "{what}");
        assert_eq!(later, BTreeMap::new(), "{what}");
        runs_nothing(&scratch, &mut plugin);
    }
}

/// `reads` fails on what it finds in `made`, and while it runs `makes` writes there what it needs. So it starts once more in
/// that run and is done. Where it fails again, it stays failed, and nothing starts a third time.
#[test]
fn a_unit_that_failed_on_what_another_one_wrote_anew_meanwhile_starts_again_in_that_run() {
    for (text, fails) in [("2", false), ("1", true)] {
        let scratch = Scratch::new();
        scratch.write("made", "1");
        later();
        let run = |name: &str| {
            let made = scratch.read("made");
            if name == "makes" {
                scratch.write("made", text);
                return with_path(done(name, Vec::new()), "text", "made");
            }
            let mut ran = done(name, vec![Asked::Alone(file("made"))]);
            if made == "1" {
                ran.ended = Ended::Failed;
            }
            ran
        };
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Asks(unit) if unit == "reads" => value(json!({"asks": [file("made")]})),
            _ => yes(asked),
        };
        let mut plugin = Closures::new(vec![unit("reads"), unit("makes")], answer, run);
        (plugin.takes, plugin.slowest) = (2, Some("reads".to_owned()));
        let (ends, later) = drive_and_later(&scratch, &mut plugin);
        let started = plugin.started.borrow().iter().flatten().filter(|unit| unit.unit == "reads").count();
        let has_failed = matches!(ends["reads"], End::Failed(..));
        assert_eq!((started, has_failed), (2, fails), "{text}: {ends:?}, {later:?}");
    }
}

/// Somebody edits a file while a unit that read it runs. The next run starts it again, and not this one, also where this one
/// decides about the unit once more, since it read what another one made after it: a person who saves a file each second would
/// keep the run at that unit.
#[test]
fn a_unit_that_read_what_nobody_of_the_run_wrote_meanwhile_starts_again_in_the_next_run() {
    let scratch = Scratch::new();
    scratch.write("edited", "1");
    scratch.write("made", "1");
    later();
    let starts = Cell::new(0);
    let run = |name: &str| match name {
        "reads" => {
            starts.set(starts.get() + 1);
            scratch.write("copy", &(scratch.read("edited") + &scratch.read("made")));
            if starts.get() == 1 {
                scratch.write("edited", "2");
            }
            with_path(done(name, Vec::new()), "text", "copy")
        }
        "makes" => {
            scratch.write("made", "1");
            with_path(done(name, Vec::new()), "text", "made")
        }
        _ => done(name, Vec::new()),
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(unit) if unit == "reads" => value(json!({"asks": [file("edited"), file("made")]})),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(vec![unit("first"), unit("reads"), needs("makes", &["first"])], answer, run);
    plugin.takes = 3;
    scratch.drive(&mut plugin);
    assert_eq!((starts.get(), scratch.read("copy")), (1, "11".to_owned()));
    let ends = scratch.drive(&mut plugin);
    assert!(ran_without(&ends["reads"], "incomplete/changed", "changed while it ran"), "{ends:?}");
    assert_eq!((starts.get(), scratch.read("copy")), (2, "21".to_owned()));
    runs_nothing(&scratch, &mut plugin);
}

/// While the unit runs, `d` trades names with `e` and back, so that the run reads `e/in`, and then `d` gets an entry. `d/in`
/// is a known question, and the run does not give the answer that it got. The new entry gives `d` two equal times again, so
/// the rename shows only in that its parent changed too.
#[test]
fn a_directory_that_was_another_one_while_the_unit_ran_and_then_got_an_entry() {
    for (swaps, entry) in [(true, true), (true, false), (false, true)] {
        let scratch = Scratch::new();
        scratch.write("d/in", "right");
        scratch.write("e/in", "wrong");
        later();
        let first = Cell::new(true);
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Asks(_) => value(json!({"asks": [file("d/in")]})),
            _ => yes(asked),
        };
        let run = |name: &str| {
            let swaps = first.take() && swaps;
            let swap = || {
                for (from, to) in [("d", "x"), ("e", "d"), ("x", "e")] {
                    fs::rename(scratch.path(from), scratch.path(to)).unwrap();
                }
            };
            later();
            if swaps {
                swap();
            }
            scratch.write("seen", &scratch.read("d/in"));
            if swaps {
                swap();
            }
            if entry {
                scratch.write("d/entry", "");
            }
            with_path(done(name, Vec::new()), "text", "seen")
        };
        let mut plugin = Closures::new(vec![unit("u")], answer, run);
        scratch.drive(&mut plugin);
        later();
        let ends = scratch.drive(&mut plugin);
        assert_eq!(scratch.read("seen"), "right", "swaps {swaps}, entry {entry}: {ends:?}");
        assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "swaps {swaps}, entry {entry}");
    }
}

/// A process that starts once reads `conf` and does the units of two requests, `a` and then `b`. `conf` changes between the
/// two. Its shared list has the question, alone or with the answer that it got; `b` writes what the process read.
#[test]
fn a_warm_process_that_shares_what_it_read_at_its_start_without_the_answer() {
    for (what, says) in [("the question alone", false), ("control: with the answer that it got", true)] {
        let scratch = Scratch::new();
        scratch.write("conf", "old");
        let conf = file("conf");
        let mut plugin =
            Closures::new(vec![unit("a"), unit("b")], |_, asked| yes(asked), |name| done(name, Vec::new()));
        {
            let mut engine = scratch.engine(&mut plugin);
            engine.hold(&[unit("a")]).unwrap();
            let warm = scratch.read("conf");
            let answer = World::new(scratch.path("")).answer(&conf).unwrap();
            let asked = if says { Asked::Got(conf.clone(), answer) } else { Asked::Alone(conf.clone()) };
            engine.hear(Event::Shared("process 1".to_owned(), vec![asked])).unwrap();
            let shares = |name: &str| {
                let mut ran = done(name, Vec::new());
                ran.shared.push("process 1".to_owned());
                scratch.write(&format!("{name}.out"), &warm);
                settle(&[scratch.path(&format!("{name}.out"))]);
                with_path(ran, "text", &format!("{name}.out"))
            };
            engine.hear(Event::Ran(shares("a"))).unwrap();
            later();
            scratch.write("conf", "new");
            later();
            engine.hold(&[unit("b")]).unwrap();
            engine.hear(Event::Ran(shares("b"))).unwrap();
            engine.finish_all().unwrap();
        }
        later();
        let mut engine = scratch.engine(&mut plugin);
        let verdict = engine.hold(&[unit("b")]).unwrap();
        assert!(matches!(verdict[..], [Verdict::Run(_)]), "{what}: b has {:?}: {verdict:?}", scratch.read("b.out"));
        if !says {
            let records = scratch.store().records("b").to_vec();
            let Complete::No(one) = &records[0].complete else { panic!("{what}: {:?}", records[0].complete) };
            assert_eq!(kind_of(one), "no_answer", "{what}: {one}");
            assert!(one.why.contains(r#"{"file":"conf"} is shared without the answer"#), "{what}: {one}");
        }
    }
}

/// The unit wrote its output and its `ran` line, which got its time when it came. Before the engine takes that line, somebody
/// edits the output. The control edits it after the engine took the line.
#[test]
fn an_output_that_changed_after_its_unit_ended_and_before_the_engine_took_the_line() {
    for (what, early) in [("edited before the engine takes the line", true), ("control: edited after it", false)] {
        let scratch = Scratch::new();
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), |name| done(name, Vec::new()));
        {
            let mut engine = scratch.engine(&mut plugin);
            engine.hold(&[unit("u")]).unwrap();
            scratch.write("out", "made");
            let mut ran = with_path(done("u", Vec::new()), "text", "out");
            settle(&[scratch.path("out")]);
            ran.said_at = Some(engine.clock().take(ran.outputs.values()));
            later();
            if early {
                scratch.write("out", "edited");
            }
            engine.hear(Event::Ran(ran)).unwrap();
            if !early {
                scratch.write("out", "edited");
            }
            engine.finish_all().unwrap();
        }
        later();
        let ends = scratch.drive(&mut plugin);
        let (end, out) = (&ends["u"], scratch.read("out"));
        if early {
            assert!(matches!(end, End::Ran(..)), "{what}: {end:?}, out is {out:?}");
        } else {
            assert_eq!((end, out.as_str()), (&RESTORED, "made"), "{what}");
        }
    }
}

/// Somebody writes to an output while the store takes it. Whatever the store then has under a digest has that digest: the
/// digest is that of the bytes that it wrote, not of a reading before or after them. With another order the store holds other
/// bytes under the digest of the first ones, each later run keeps them, another project that uses the store gets them, and
/// nothing ever puts it right. (Pivot read an output for its hash and copied it into its cache afterwards.)
#[test]
fn what_the_store_has_under_a_digest_has_it_also_where_the_output_is_written_meanwhile() {
    use std::sync::atomic::{AtomicBool, Ordering};
    const SIZE: usize = 1 << 18;
    let scratch = Scratch::new();
    scratch.write("tree/out", &"a".repeat(SIZE));
    let (store, world) = (scratch.store(), World::new(scratch.path("")));
    let (path, ends) = (scratch.path("tree/out"), std::sync::Arc::new(AtomicBool::new(false)));
    let writer = spawn({
        let ends = ends.clone();
        move || {
            let mut file = fs::File::options().write(true).open(path).unwrap();
            let mut count = 0;
            while !ends.load(Ordering::Relaxed) {
                for letter in b'a'..=b'z' {
                    std::os::unix::fs::FileExt::write_all_at(&file, &vec![letter; SIZE], 0).unwrap();
                    count += 1;
                }
            }
            std::io::Write::flush(&mut file).unwrap();
            count
        }
    });
    let mut contents = std::collections::BTreeSet::new();
    for _ in 0..30 {
        // As a file, and as part of a directory.
        for what in ["tree/out", "tree"] {
            contents.extend(store.put(&scratch.path(what), &mut world.places().search()).unwrap());
        }
    }
    ends.store(true, Ordering::Relaxed);
    let written = writer.join().unwrap();
    assert!(
        written > 26 && contents.len() > 10,
        "{written} writes gave {} contents, so none came meanwhile",
        contents.len()
    );
    let objects = names(&scratch.store_dir().join("objects"));
    assert!(!objects.is_empty());
    for name in objects {
        let bytes = fs::read(scratch.store_dir().join("objects").join(&name)).unwrap();
        assert_eq!(incremental::world::digest(&bytes), name, "the store has other bytes under this digest");
    }
    // And each of them comes back whole.
    for content in contents {
        assert!(
            store.restore(&content, &scratch.path("back"), true, false, &Expect::default()).unwrap().unwrap().is_some(),
            "{content} does not come back"
        );
    }
}

/// A unit that needs one which no unit makes is refused before anything runs, as it was before.
#[test]
fn a_need_that_no_unit_makes_is_refused_before_anything_runs() {
    let scratch = Scratch::new();
    let ran = Cell::new(false);
    let run = |name: &str| {
        ran.set(true);
        scratch.write(name, name);
        with_path(done(name, Vec::new()), "text", name)
    };
    let units = vec![unit("w"), needs("a", &["nobody_makes_it"])];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    let error = drive(&mut scratch.engine(&mut plugin), &[], 4).unwrap_err();
    assert!(error.to_string().contains("there is no unit nobody_makes_it"), "{error}");
    assert!(!ran.get(), "a unit ran, though one of them needs what nobody makes");
}

/// A unit kept while another ran is decided again at that one's end, by its NEW record: `a` writes a file that it never
/// wrote before into the directory that `b` lists, and `b` was kept meanwhile. Without the second decision `b` would be
/// kept on a list from before `a` wrote.
#[test]
fn a_unit_kept_while_another_ran_is_decided_again_by_what_that_one_then_made() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    scratch.write("d/one", "one");
    let is_late = Cell::new(false);
    let run = |name: &str| {
        if name == "b" {
            return done(name, vec![Asked::Alone(Question::Dir("d".to_owned()))]);
        }
        scratch.write("other/a.out", &scratch.read("in"));
        let mut ran = with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "other/a.out");
        if is_late.get() {
            // A file that no record of `a` named before.
            scratch.write("d/new", "new");
            ran.outputs.insert("more".to_owned(), incremental::message::Output::Path("d/new".into()));
        }
        ran
    };
    let mut plugin = Closures::new(vec![unit("a"), unit("b")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("in", "2");
    is_late.set(true);
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(ends["a"], End::Ran(..)), "{ends:?}");
    assert!(ran_for(&ends["b"], &Question::Dir("d".to_owned())), "b was kept on the list from before: {ends:?}");
}

/// The same, with the one difference that counts: the file is no output of `a`, as compile-time code of a language writes
/// one that the plug-in names in no record. `a` says it in `touched`, and `b` has to be decided again at `a`'s end all the
/// same: it was kept on a listing that the run itself made wrong, and the build would end with other files than a build
/// from nothing leaves.
#[test]
fn a_unit_kept_while_another_wrote_in_the_directory_that_it_lists_without_an_output() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    scratch.write("d/one", "one");
    let is_late = Cell::new(false);
    let run = |name: &str| {
        if name == "b" {
            return done(name, vec![Asked::Alone(Question::Dir("d".to_owned()))]);
        }
        scratch.write("other/a.out", &scratch.read("in"));
        let mut ran = with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "other/a.out");
        if is_late.get() {
            // A file that no output of `a` stands for, in any run.
            scratch.write("d/new", "new");
            ran.touched.push(incremental::place::Below { place: String::new(), path: "d/new".to_owned() });
        }
        ran
    };
    let mut plugin = Closures::new(vec![unit("a"), unit("b")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("in", "2");
    is_late.set(true);
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(ends["a"], End::Ran(..)), "{ends:?}");
    assert!(ran_for(&ends["b"], &Question::Dir("d".to_owned())), "b was kept on the list from before: {ends:?}");
    // And a run after it keeps both: nothing changed, and what `a` wrote is no output that anybody puts back.
    assert!(scratch.drive(&mut plugin).values().all(|end| *end == KEPT), "the run after it did not keep all");
}

/// A circle of needs is refused before anything runs: `w` is ready at once, and a build that cannot end is no reason to
/// compile anything.
#[test]
fn a_circle_of_needs_is_refused_before_anything_runs() {
    let scratch = Scratch::new();
    let ran = Cell::new(false);
    let run = |name: &str| {
        ran.set(true);
        scratch.write(name, name);
        with_path(done(name, Vec::new()), "text", name)
    };
    let units = vec![unit("w"), needs("a", &["b"]), needs("b", &["a"])];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    let error = drive(&mut scratch.engine(&mut plugin), &[], 4).unwrap_err();
    assert!(error.to_string().contains("need each other"), "{error}");
    assert!(!ran.get(), "a unit ran, though the build can never end");
}

/// Where a unit can start, the engine starts it before it decides about those that are ready later, and it goes on with these
/// while that one runs. If it waited for the end first, all that it did not do before the start would come after it.
#[test]
fn the_others_are_decided_while_a_unit_runs() {
    for jobs in [1, 4] {
        let scratch = Scratch::new();
        scratch.write("in", "1");
        let mut units = vec![unit("changed"), unit("first"), needs("second", &["first"])];
        units.extend((0..1000).map(|no| needs(&format!("other{no:04}"), &["second"])));
        let run = |name: &str| done(name, vec![Asked::Alone(file(if name == "changed" { "in" } else { "same" }))]);
        let mut plugin = Closures::new(units, |_, question| yes(question), run);
        // It has room for more than one request, and the end of `changed` comes only when nothing else is left to do.
        (plugin.takes, plugin.slowest) = (4, Some("changed".to_owned()));
        runs_then_keeps(&scratch, &mut plugin);
        scratch.write("in", "2");
        plugin.asked.borrow_mut().clear();
        plugin.started.borrow_mut().clear();
        plugin.without_run.borrow_mut().clear();
        plugin.asked_by_slowest = None;
        let ends = drive(&mut scratch.engine(&mut plugin), &[], jobs).unwrap();
        assert!(matches!(ends["changed"], End::Ran(..)), "{:?}", ends["changed"]);
        assert_eq!(plugin.started.borrow().len(), 1, "only `changed` runs");
        // Each unit that is kept is told with the number of starts before it.
        let kept_later = plugin.without_run.borrow().iter().filter(|(started, _)| *started == 1).count();
        assert!(kept_later >= 1001, "{jobs} at a time: only {kept_later} were decided after the start");
        let (while_it_ran, all) = (plugin.asked_by_slowest.unwrap(), plugin.asked.borrow().len());
        assert!(while_it_ran > 1000, "{jobs} at a time: only {while_it_ran} of {all} questions came before its end");
    }
}

/// A unit reads the output of another one for the first time, and that one writes it while the first runs and ends after it.
/// Nothing is at a new path, and the one that read is decided again all the same: it starts once more in that run.
#[test]
fn a_unit_that_read_from_one_that_ended_later_is_decided_again() {
    let scratch = Scratch::new();
    scratch.write("reads", "own");
    scratch.write("own", "1");
    scratch.write("in", "1");
    let run = |name: &str| {
        if name == "makes" {
            scratch.write("made", &scratch.read("in"));
            return with_path(done(name, vec![Asked::Alone(file("in"))]), "out", "made");
        }
        let from = scratch.read("reads");
        scratch.write("read", &scratch.read(&from));
        with_path(done(name, vec![Asked::Alone(file("reads")), Asked::Alone(file(&from))]), "out", "read")
    };
    let mut plugin = Closures::new(vec![unit("reader"), unit("makes")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("reads", "made");
    scratch.write("in", "2");
    (plugin.takes, plugin.slowest) = (4, Some("makes".to_owned()));
    let (ends, later) = drive_and_later(&scratch, &mut plugin);
    assert_eq!((later, scratch.read("read")), (BTreeMap::new(), "2".to_owned()), "{ends:?}");
    runs_nothing(&scratch, &mut plugin);
}

/// What the compile of a changed unit waits for is decided before it starts, and the hundreds that no compile waits for
/// are decided after it. Each of those has a unit above it, so being waited for is not what puts a unit first.
#[test]
fn what_the_changed_unit_waits_for_is_decided_before_it_starts() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    scratch.write("steady", "1");
    let decided = std::cell::RefCell::new(std::collections::BTreeSet::new());
    let at_first_start = Cell::new(None);
    let answer = |_: Option<&str>, question: &Question| {
        if let Question::MayKeep(unit) = question {
            decided.borrow_mut().insert(unit.clone());
        }
        yes(question)
    };
    let run = |name: &str| {
        if at_first_start.get().is_none() {
            at_first_start.set(Some(decided.borrow().len()));
        }
        let asked = if name == "changed" { file("in") } else { file("steady") };
        done(name, vec![Asked::Alone(asked)])
    };
    // `changed` lies two levels deep. The others stand at its depth and at that of what it needs, and some lie deeper.
    let mut units = vec![needs("changed", &["middle"]), needs("middle", &["low"]), unit("low")];
    for no in 0..250 {
        let names = ["bottom", "other", "above", "top"].map(|name| format!("{name}{no:03}"));
        units.push(unit(&names[0]));
        units.extend(names.windows(2).map(|two| needs(&two[1], &[&two[0]])));
    }
    let mut plugin = Closures::new(units, answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("in", "2");
    at_first_start.set(None);
    decided.borrow_mut().clear();
    let ends = scratch.drive(&mut plugin);
    let ran: Vec<&String> = ends.iter().filter(|(_, end)| **end != KEPT).map(|(unit, _)| unit).collect();
    assert_eq!(ran, ["changed"], "one source changed, and only its unit runs");
    // Every unit is decided in this pass, so a count of three before the first start is not a count of nothing.
    assert_eq!(decided.borrow().len(), 1003, "the units that were decided were not counted");
    let before = at_first_start.get().expect("no unit ran in the second pass");
    assert_eq!(before, 3, "`low`, `middle` and `changed` are all that is decided before the first unit starts");
}

/// Where a thousand units changed, the first one starts once a few of them are decided, and not once all are.
#[test]
fn where_all_changed_the_first_starts_once_a_few_are_decided() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let decided = std::cell::RefCell::new(std::collections::BTreeSet::new());
    let at_first_start = Cell::new(None);
    let answer = |_: Option<&str>, question: &Question| {
        if let Question::MayKeep(unit) = question {
            decided.borrow_mut().insert(unit.clone());
        }
        yes(question)
    };
    let run = |name: &str| {
        if at_first_start.get().is_none() {
            at_first_start.set(Some(decided.borrow().len()));
        }
        done(name, vec![Asked::Alone(file("in"))])
    };
    let units = (0..1000).map(|no| unit(&format!("unit{no:04}"))).collect();
    let mut plugin = Closures::new(units, answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("in", "2");
    at_first_start.set(None);
    decided.borrow_mut().clear();
    let ends = scratch.drive(&mut plugin);
    // First the state that the count rests on: each unit was decided, and each ran.
    assert_eq!(decided.borrow().len(), 1000, "the units that were decided were not counted");
    assert_eq!(ends.values().filter(|end| **end != KEPT).count(), 1000, "all of them changed, so all run");
    let before = at_first_start.get().expect("no unit ran in the second pass");
    assert!((1..=2).contains(&before), "{before} of 1,000 units were decided before the first one started");
}

/// Where a thousand units changed and none of them has to run, since what each read is as it was for an older result, they
/// are decided in a few portions: each is much larger than the one before it.
#[test]
fn where_all_changed_and_none_runs_they_are_decided_in_a_few_portions() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let units = (0..1000).map(|no| unit(&format!("unit{no:04}"))).collect();
    // The engine asks for all units of a portion in one request whether each can be kept.
    let (request, decided) = (Cell::new(0), std::cell::RefCell::new(BTreeMap::new()));
    let answer = |_: Option<&str>, asked: &Question| {
        if let Question::MayKeep(unit) = asked {
            decided.borrow_mut().insert(unit.clone(), request.get());
        }
        yes(asked)
    };
    let mut plugin = Closures::new(units, answer, |name| done(name, vec![Asked::Alone(file("in"))]));
    plugin.begin = Some(Box::new(|| request.set(request.get() + 1)));
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("in", "2");
    let ends = scratch.drive(&mut plugin);
    assert!(ends.values().all(|end| *end != KEPT), "each has a second result now");
    scratch.write("in", "1");
    decided.borrow_mut().clear();
    let ends = scratch.drive(&mut plugin);
    assert_eq!(
        ends.values().filter(|end| **end == KEPT).count(),
        1000,
        "an older result of each holds: {:?}",
        ends.values().next()
    );
    let mut sizes = BTreeMap::new();
    decided.borrow().values().for_each(|request| *sizes.entry(*request).or_insert(0) += 1);
    assert_eq!(sizes.values().sum::<usize>(), 1000, "the units that were decided were not counted");
    assert!((2..=5).contains(&sizes.len()), "1,000 units were decided in portions of {:?}", sizes.values());
}

/// What waits for a unit that has just run comes before what nobody waits for, and so does what it waits for besides.
#[test]
fn what_waits_for_a_unit_that_ran_is_decided_before_the_rest() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    scratch.write("steady", "1");
    let decided = std::cell::RefCell::new(std::collections::BTreeSet::new());
    let at_start = std::cell::RefCell::new(BTreeMap::new());
    let answer = |_: Option<&str>, question: &Question| {
        if let Question::MayKeep(unit) = question {
            decided.borrow_mut().insert(unit.clone());
        }
        yes(question)
    };
    let run = |name: &str| {
        at_start.borrow_mut().insert(name.to_owned(), decided.borrow().len());
        scratch.write(&format!("{name}.out"), &scratch.read("in"));
        let asked = match name {
            "a" => file("in"),
            "b" => file("a.out"),
            _ => file("steady"),
        };
        with_path(done(name, vec![Asked::Alone(asked)]), "text", &format!("{name}.out"))
    };
    // `b` waits for `beside` too, which nothing puts first before `a` ran. It stands behind the thousand others, so in the
    // order of the list it would be decided after them, and `b` after it.
    let mut units = vec![unit("a"), needs("b", &["a", "beside"])];
    units.extend((0..1000).map(|no| unit(&format!("other{no:04}"))));
    units.push(unit("beside"));
    let mut plugin = Closures::new(units, answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("in", "2");
    at_start.borrow_mut().clear();
    decided.borrow_mut().clear();
    let ends = scratch.drive(&mut plugin);
    // First the state that the count rests on: `a` ran first, and `b` after it, for what `a` made.
    assert_eq!(at_start.borrow().keys().collect::<Vec<_>>(), ["a", "b"]);
    assert_eq!(at_start.borrow()["a"], 1, "`a` was not decided first and started first");
    assert!(ran_for(&ends["b"], &file("a.out")), "{:?}", ends["b"]);
    assert_eq!(decided.borrow().len(), 1003, "the units that were decided were not counted");
    let before = at_start.borrow()["b"];
    assert!(before <= 3, "{before} of 1,003 units were decided before `b` started");
}

/// A host in the same process that answers the text of `u` from `words` as it read it, resting on `words`, with `loaded`
/// and the moment before that read as its `loaded_since` ([`Plugin::loaded`]): how `u` ended, and how often the host was
/// asked its text.
fn host_drive(scratch: &Scratch, since: (Instant, SystemTime), words: &str, loaded: &[Question]) -> (End, usize) {
    let question = own("text", "u");
    let answer = |_: Option<&str>, asked: &Question| {
        if *asked == question { layer(words, &[file("words")]) } else { yes(asked) }
    };
    let run = |name: &str| done(name, vec![got(question.clone(), words)]);
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    plugin.loaded = Some((since.0, since.1, loaded.to_vec()));
    let end = scratch.drive(&mut plugin).remove("u").unwrap();
    let asked = plugin.times(&question);
    (end, asked)
}

/// A host that loads its project for each call: the moment before its load, and what it read of `words`.
fn host_load(scratch: &Scratch) -> ((Instant, SystemTime), String) {
    let since = (Instant::now(), SystemTime::now());
    (since, scratch.read("words"))
}

/// Three calls of a host that loads anew for each, in the last of which `u` is kept on its layer: the host is not asked.
fn host_settles(scratch: &Scratch, loaded: &[Question]) {
    for call in 0..3 {
        let (since, words) = host_load(scratch);
        later();
        let ends = host_drive(scratch, since, &words, loaded);
        assert!(call < 2 || ends == (KEPT, 0), "nothing changed: {ends:?}");
        later();
    }
}

/// The host read `words` at its load, and then somebody edits it, before the engine begins: the host answers from its load,
/// and no layer may pair that answer with the engine's look at the new `words`. So the next call, whose load reads the new
/// one, runs `u` ([`Plugin::reads_from`]).
#[test]
fn a_layer_does_not_pair_what_a_host_loaded_with_a_look_after_an_edit() {
    let scratch = Scratch::new();
    scratch.write("words", "1");
    later();
    let loaded = [file("words")];
    host_settles(&scratch, &loaded);
    let (since, words) = host_load(&scratch);
    later();
    scratch.write("words", "2");
    later();
    let (end, _) = host_drive(&scratch, since, &words, &loaded);
    assert_eq!(end, KEPT, "the host answered from its load, as the record says");
    later();
    let (since, words) = host_load(&scratch);
    later();
    let (end, asked) = host_drive(&scratch, since, &words, &loaded);
    assert!(
        ran_for(&end, &own("text", "u")) && asked == 1,
        "a layer held the load of 1 with a look at 2: {end:?}, {asked}"
    );
}

/// The same edit before the host loads costs one run and no more: the call after the one on the new `words` keeps `u` on
/// its layer without asking the host.
#[test]
fn an_edit_before_a_host_loads_costs_one_run() {
    let scratch = Scratch::new();
    scratch.write("words", "1");
    later();
    let loaded = [file("words")];
    host_settles(&scratch, &loaded);
    scratch.write("words", "2");
    later();
    let (since, words) = host_load(&scratch);
    later();
    let (end, _) = host_drive(&scratch, since, &words, &loaded);
    assert!(ran_for(&end, &own("text", "u")), "{end:?}");
    later();
    let (since, words) = host_load(&scratch);
    later();
    assert_eq!(host_drive(&scratch, since, &words, &loaded), (KEPT, 0), "an edit before the load asked the host again");
}

/// A host that loaded its project once, long before, and reads `words` anew at each question, gives the same
/// `loaded_since` in each call. After the call that runs `u` on an edit of `words`, the host is asked again in each call,
/// since `words` changed after that moment, but nothing runs again: that is what the window of a layer costs such a host
/// until its next load ([`Plugin::reads_from`]).
#[test]
fn a_host_that_loaded_long_before_is_asked_again_after_an_edit_and_runs_nothing() {
    let scratch = Scratch::new();
    scratch.write("pipeline", "p");
    scratch.write("words", "1");
    later();
    let since = (Instant::now(), SystemTime::now());
    let loaded = [file("pipeline")];
    later();
    for call in 0..3 {
        let ends = host_drive(&scratch, since, &scratch.read("words"), &loaded);
        assert!(call < 2 || ends == (KEPT, 0), "nothing changed: {ends:?}");
        later();
    }
    scratch.write("words", "2");
    later();
    let (end, _) = host_drive(&scratch, since, &scratch.read("words"), &loaded);
    assert!(ran_for(&end, &own("text", "u")), "{end:?}");
    later();
    let mut after = Vec::new();
    for _ in 0..2 {
        after.push(host_drive(&scratch, since, &scratch.read("words"), &loaded));
        later();
    }
    assert_eq!(
        after,
        [(KEPT, 1), (KEPT, 1)],
        "the two calls after the one on the edit: how u ended, and how often the host was asked"
    );
}
