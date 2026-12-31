//! How often the engine looks at the project and works something out, and what a look that is used again must not hide.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::clock::settle;
use incremental::drive::{End, Now, drive, status};
use incremental::message::{Answer, Asked, Complete, Full, Given, Output, Question, Unit, Verdict, Why};
use incremental::plugin::Event;
use incremental::world::{World, files_read};
use serde_json::json;
use std::cell::Cell;
use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::sync::{Mutex, PoisonError};
use std::thread::sleep;
use std::time::{Duration, Instant, SystemTime};

/// Long enough that what was written before has an older time than what comes now.
fn later() {
    sleep(Duration::from_millis(60));
}

/// The files that this process read are one list, and asking empties it: one test at a time.
static READS: Mutex<()> = Mutex::new(());

const FILES: usize = 40;
/// How often a path is followed in the run of [`a_path_is_followed_once_for_each_question_where_nothing_changed`]: one for
/// each of the [`FILES`] questions that are compared, one for the output of each unit where it is kept, and one for the
/// directory of all these outputs in each listing: that of the project, and that of each unit that makes others, as half of the
/// [`UNITS`] do, each one more.
const FOLLOWED: usize = FILES + (UNITS + UNITS / 2) + (1 + UNITS / 2);
const UNITS: usize = 8;

/// Units one behind the other, each of which reads the same files.
fn chain(scratch: &Scratch) -> Vec<Unit> {
    for file in 0..FILES {
        scratch.write(&format!("lib/{file}.py"), "same");
    }
    let name = |place: usize| format!("u{place}");
    let one = |place: usize| match place {
        0 => unit(&name(0)),
        _ => needs(&name(place), &[&name(place - 1)]),
    };
    (0..UNITS).map(one).collect()
}

fn reads_all(scratch: &Scratch, name: &str) -> incremental::message::Ran {
    let out = format!("out/{name}");
    scratch.write(&out, name);
    let asked = (0..FILES).map(|file| Asked::Alone(common::file(&format!("lib/{file}.py"))));
    with_path(done(name, asked.collect()), "text", &out)
}

/// With nothing changed, an answer that the engine found for one turn serves the later ones: what it does again is only to
/// see that the outputs of a unit are in their places. (Pivot's 32 stages asked for the answers about 8,320 paths 245,791
/// times in 15 turns, which took 390 ms.)
#[test]
fn an_answer_about_a_file_is_worked_out_once_however_many_turns_need_it() {
    let scratch = Scratch::new();
    let units = chain(&scratch);
    let mut plugin = Closures::new(units, |_, asked| yes(asked), |name| reads_all(&scratch, name));
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    let mut engine = scratch.engine(&mut plugin);
    let ends = drive(&mut engine, &[], 4).unwrap();
    assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
    assert_eq!(engine.looked_again(), 0, "a path was looked at again");
    let again = engine.answered_again();
    assert!(again <= 2 * UNITS, "{again} answers were asked for again, for {FILES} files and {UNITS} outputs");
}

/// A look that comes in the step of the clock in which a file was written cannot tell that write from a later one, so the
/// engine waits for the next step before it looks. The end of a unit comes with a time that its outputs are older than, so
/// after it there is nothing to wait for. (Of 32 stages one behind the other, each waited 0.9 ms.)
#[test]
fn a_chain_waits_for_the_clock_once() {
    let scratch = Scratch::new();
    let units = chain(&scratch);
    let mut plugin = Closures::new(units, |_, asked| yes(asked), |name| reads_all(&scratch, name));
    let mut engine = scratch.engine(&mut plugin);
    let ends = drive(&mut engine, &[], 4).unwrap();
    assert!(ends.values().all(|end| matches!(end, End::Ran(..))), "{ends:?}");
    assert_eq!(engine.waited(), 1, "for {UNITS} units");
    drop(engine);
    // Each record is complete: what the unit before it made is no change since it was decided.
    let ends = scratch.drive(&mut plugin);
    assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
}

/// It still waits after a unit of which nobody can say that: one that made no file, one whose output is a link, and one whose
/// output has the time of its end or a later one. The first case is the control: there it waits only once, at the start.
#[test]
fn after_an_end_that_tells_no_time_the_engine_waits_for_the_clock() {
    for (what, waits) in
        [("control: a file", 0), ("only a text", 1), ("a file written after its end", 1), ("a link", 1)]
    {
        let scratch = Scratch::new();
        scratch.write("else", "where it leads");
        later();
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), |name| done(name, Vec::new()));
        let mut engine = scratch.engine(&mut plugin);
        engine.share_looks();
        engine.hold(&[unit("u")]).unwrap();
        let mut ran = done("u", Vec::new());
        match what {
            "only a text" => drop(ran.outputs.insert("text".to_owned(), Output::Text("made".to_owned()))),
            "a link" => {
                fs::create_dir(scratch.path("out")).unwrap();
                std::os::unix::fs::symlink("../else", scratch.path("out/u")).unwrap();
                ran = with_path(ran, "text", "out/u");
            }
            _ => {
                scratch.write("out/u", "made");
                ran = with_path(ran, "text", "out/u");
            }
        }
        settle(&engine.clock().paths(&ran.wrote()));
        ran.said_at = Some(engine.clock().take(&ran.wrote()));
        if what == "a file written after its end" {
            scratch.write("out/u", "late");
        }
        let before = engine.waited();
        engine.hear(Event::Ran(ran)).unwrap();
        engine.finish_all().unwrap();
        assert_eq!(engine.waited() - before, waits, "{what}");
    }
}

/// Where the outputs are gone and each result holds, as in another directory of a machine, the engine puts them back one
/// after the other. Only what lies at, above or below an output can be another one then, so all else is looked at once, and
/// once more at the end. (Pivot's 32 stages lie 16 deep, and each level looked at 8,320 paths anew.)
#[test]
fn an_output_that_is_put_back_ends_no_look_elsewhere() {
    let scratch = Scratch::new();
    let units = chain(&scratch);
    let mut plugin = Closures::new(units, |_, asked| yes(asked), |name| reads_all(&scratch, name));
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    std::fs::remove_dir_all(scratch.path("out")).unwrap();
    later();
    plugin.looks.clear();
    let mut engine = scratch.engine(&mut plugin);
    let ends = drive(&mut engine, &[], 4).unwrap();
    let again = engine.looked_again();
    drop(engine);
    assert!(ends.values().all(|end| *end == RESTORED), "{ends:?}");
    // The files at the end, and for each output what is at it and above it. Each unit looked at each file before.
    assert!(again <= FILES + 12 * UNITS, "{again} looks were at a path that was looked at before, of {FILES} files");
    // The plug-in hears of each output where it was put, so that it can keep what it read elsewhere.
    let put: Vec<_> = plugin.looks.iter().skip_while(|(_, put)| put.is_none()).map(|(_, put)| put.clone()).collect();
    let want: Vec<_> = (0..UNITS).map(|place| Some(vec![scratch.path(&format!("out/u{place}"))])).collect();
    assert_eq!(put, want);
    assert_eq!(scratch.read("out/u3"), "u3");
}

/// Another path leads to what `a` makes, and does not say so. `c` needs nothing of `a` by what anybody declares, so both are
/// decided together, with one look at that path. Then the engine puts the output of `a` back, and the path can have another
/// answer: `b`, which is decided after that, must not be kept by the look from before.
fn seen_by_another_path(path: &str, make: impl Fn(&Scratch), after: &str) {
    let scratch = Scratch::new();
    scratch.write("out/a", "none");
    make(&scratch);
    let run = |name: &str| {
        let (from, to) = if name == "a" { ("in", "out/a".to_owned()) } else { (path, format!("{name}.out")) };
        let text = std::fs::read_to_string(scratch.path(from)).unwrap_or_else(|_| "none".to_owned());
        scratch.write(&to, &text);
        with_path(done(name, vec![Asked::Alone(file(from))]), "text", &to)
    };
    let units = vec![unit("a"), needs("b", &["a"]), unit("c")];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    for text in ["1", "2"] {
        scratch.write("in", text);
        // `c` can run before `a` made what it reads, and then it runs again.
        (0..3).for_each(|_| drop(scratch.drive(&mut plugin)));
        assert_eq!([scratch.read("b.out"), scratch.read("c.out")], [text, text], "{path}");
        later();
    }
    scratch.write("in", "1");
    later();
    let ends = scratch.drive(&mut plugin);
    assert_eq!((scratch.read("out/a").as_str(), scratch.read(path).as_str()), ("1", after));
    assert_eq!(scratch.read("b.out"), after, "{path}: `b` was kept with what it made of the old output: {ends:?}");
    assert_eq!(scratch.read("c.out"), after, "{path}: {ends:?}");
    assert!(ends.values().all(|end| !matches!(end, End::Ran(..))), "{path}: each has a result: {ends:?}");
}

#[test]
fn an_output_that_is_put_back_and_seen_through_a_link_to_it_keeps_no_unit_by_the_old_look() {
    seen_by_another_path("link", |scratch| std::os::unix::fs::symlink("out/a", scratch.path("link")).unwrap(), "1");
}

#[test]
fn an_output_that_is_put_back_and_seen_through_a_link_to_its_directory_keeps_no_unit_by_the_old_look() {
    seen_by_another_path("link/a", |scratch| std::os::unix::fs::symlink("out", scratch.path("link")).unwrap(), "1");
}

/// The same for a program that a name leads to: neither where it is nor what it holds is a question that says its path. `a`
/// makes a file that can be run or can not, and the others say which of the two it is.
#[test]
fn an_output_that_is_put_back_and_is_a_program_keeps_no_unit_by_the_old_look() {
    for kind in [Question::Program as fn(String) -> Question, Question::OnPath] {
        let scratch = Scratch::new();
        let question = kind(scratch.path("out/a").display().to_string());
        let run = |name: &str| {
            let at = scratch.path("out/a");
            if name == "a" {
                scratch.write("out/a", "text");
                let mode = if scratch.read("in") == "1" { 0o755 } else { 0o644 };
                fs::set_permissions(&at, fs::Permissions::from_mode(mode)).unwrap();
                return with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "out/a");
            }
            let runs = fs::metadata(&at).is_ok_and(|there| there.permissions().mode() & 0o100 != 0);
            let to = format!("{name}.out");
            scratch.write(&to, if runs { "1" } else { "2" });
            with_path(done(name, vec![Asked::Alone(question.clone())]), "text", &to)
        };
        let units = vec![unit("a"), needs("b", &["a"]), unit("c")];
        let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
        for text in ["1", "2"] {
            scratch.write("in", text);
            (0..3).for_each(|_| drop(scratch.drive(&mut plugin)));
            assert_eq!([scratch.read("b.out"), scratch.read("c.out")], [text, text], "{question:?}");
            later();
        }
        scratch.write("in", "1");
        later();
        let ends = scratch.drive(&mut plugin);
        assert_eq!([scratch.read("b.out"), scratch.read("c.out")], ["1", "1"], "{question:?}: {ends:?}");
        assert!(ends.values().all(|end| !matches!(end, End::Ran(..))), "{question:?}: each has a result: {ends:?}");
    }
}

/// The same for a file that the engine takes away, because an older result of the unit made it and the one that is put back did
/// not. `c` says whether it is there, by a link to it or as a program. A program is in no path that the engine follows, so `c`
/// is decided together with `a` then, by a look from before.
#[test]
fn a_file_that_is_taken_away_keeps_no_unit_by_the_old_look() {
    let more = |scratch: &Scratch| scratch.path("out/more").display().to_string();
    let kinds: [&dyn Fn(&Scratch) -> Question; 3] =
        [&|_| file("link"), &|scratch| Question::Program(more(scratch)), &|scratch| Question::OnPath(more(scratch))];
    for kind in kinds {
        let scratch = Scratch::new();
        scratch.write("out/a", "none");
        std::os::unix::fs::symlink("out/more", scratch.path("link")).unwrap();
        let question = kind(&scratch);
        let is_there = || if scratch.path("link").exists() { "there" } else { "nothing" };
        let run = |name: &str| {
            if name == "c" {
                scratch.write("c.out", is_there());
                return with_path(done(name, vec![Asked::Alone(question.clone())]), "text", "c.out");
            }
            scratch.write("out/a", &scratch.read("in"));
            let made = with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "out/a");
            if scratch.read("in") == "2" {
                fs::remove_file(scratch.path("out/more")).unwrap();
                return made;
            }
            scratch.write("out/more", "more");
            fs::set_permissions(scratch.path("out/more"), fs::Permissions::from_mode(0o755)).unwrap();
            with_path(made, "more", "out/more")
        };
        let mut plugin = Closures::new(vec![unit("a"), unit("c")], |_, asked| yes(asked), run);
        for (text, is) in [("1", "there"), ("2", "nothing"), ("1", "there")] {
            scratch.write("in", text);
            (0..3).for_each(|_| drop(scratch.drive(&mut plugin)));
            assert_eq!((is_there(), scratch.read("c.out").as_str()), (is, is), "{question:?}: in is {text}");
            later();
        }
        scratch.write("in", "2");
        later();
        let ends = scratch.drive(&mut plugin);
        assert_eq!((is_there(), scratch.read("c.out").as_str()), ("nothing", "nothing"), "{question:?}: {ends:?}");
        assert!(ends.values().all(|end| !matches!(end, End::Ran(..))), "{question:?}: each has a result: {ends:?}");
    }
}

/// A unit writes into the file, which has two names, and the engine puts another file in its place. So the other name keeps
/// what the unit wrote, and the look at it stays right.
#[test]
fn an_output_that_is_put_back_and_has_another_name_keeps_each_unit_by_what_that_name_has() {
    seen_by_another_path(
        "name",
        |scratch| std::fs::hard_link(scratch.path("out/a"), scratch.path("name")).unwrap(),
        "2",
    );
}

/// `b` has to run after the output of `a` was put back. While it runs nothing changes, so its record is a good one: what was
/// put back before it started is no change since then.
#[test]
fn a_unit_that_runs_after_an_output_was_put_back_has_a_record_that_holds() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        let asked: &[&str] = if name == "a" { &["in"] } else { &["out/a", "more"] };
        let text: String = asked.iter().map(|path| scratch.read(path)).collect();
        scratch.write(&format!("out/{name}"), &text);
        let asked = asked.iter().map(|path| Asked::Alone(file(path)));
        with_path(done(name, asked.collect()), "text", &format!("out/{name}"))
    };
    let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"])], |_, asked| yes(asked), run);
    scratch.write("in", "1");
    scratch.write("more", "1");
    runs_then_keeps(&scratch, &mut plugin);
    std::fs::remove_file(scratch.path("out/a")).unwrap();
    scratch.write("more", "2");
    later();
    let ends = scratch.drive(&mut plugin);
    assert!(ends["a"] == RESTORED && ran_for(&ends["b"], &file("more")), "{ends:?}");
    assert_eq!(scratch.read("out/b"), "12");
    let ends = scratch.drive(&mut plugin);
    assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
}

/// The store lost what `b` made, and that shows only when the engine wants to put it back, after the output of `a`, which `b`
/// reads. So `b` runs, and its record is a good one, as `a` was settled before. The same where both are decided together and
/// nobody said that `b` reads what `a` makes: then `b` read what was put back after it was decided.
#[test]
fn a_unit_whose_result_is_lost_runs_once_after_an_output_was_put_back() {
    // `b` reads the output, or a link to it, or asks the plug-in for what is in it.
    for (from, is_known, asks) in [("out/a", true, false), ("link", false, false), ("out/a", true, true)] {
        let scratch = Scratch::new();
        std::os::unix::fs::symlink("out/a", scratch.path("link")).unwrap();
        // Each run of `b` makes other bytes, as one that writes the time does. With the same ones its older record would hold
        // again and hide a second run.
        let runs = Cell::new(0);
        let run = |name: &str| {
            let (from, asks) = if name == "a" { ("in", false) } else { (from, asks) };
            let text = std::fs::read_to_string(scratch.path(from)).unwrap_or_else(|_| "none".to_owned());
            runs.set(runs.get() + usize::from(name == "b"));
            let made = if name == "b" { format!("b of {text}, run {}", runs.get()) } else { format!("a of {text}") };
            scratch.write(&format!("out/{name}"), &made);
            let asked = if asks { got(own("text", from), &text) } else { Asked::Alone(file(from)) };
            with_path(done(name, vec![asked]), "text", &format!("out/{name}"))
        };
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Own(..) => layer(&std::fs::read_to_string(scratch.path(from)).unwrap_or_default(), &[file(from)]),
            _ => yes(asked),
        };
        let b = if is_known { needs("b", &["a"]) } else { unit("b") };
        let mut plugin = Closures::new(vec![unit("a"), b], answer, run);
        scratch.write("in", "1");
        (0..3).for_each(|_| drop(scratch.drive(&mut plugin)));
        let (made, before) = (scratch.read("out/b"), runs.get());
        assert_eq!(made, format!("b of a of 1, run {before}"));
        std::fs::remove_dir_all(scratch.path("out")).unwrap();
        let objects = scratch.store_dir().join("objects");
        let is_lost = |name: &&String| std::fs::read(objects.join(name)).unwrap() == made.as_bytes();
        let lost: Vec<String> = names(&objects).iter().filter(is_lost).cloned().collect();
        assert_eq!(lost.len(), 1);
        std::fs::remove_file(objects.join(&lost[0])).unwrap();
        later();
        let ends = scratch.drive(&mut plugin);
        assert_eq!(ends["a"], RESTORED, "{from}: {ends:?}");
        assert!(matches!(ends["b"], End::Ran(..)), "{from}: {ends:?}");
        assert_eq!(scratch.read("out/b"), format!("b of a of 1, run {}", before + 1), "{from}: {ends:?}");
        let ends = scratch.drive(&mut plugin);
        assert_eq!(runs.get(), before + 1, "{from}: it ran once more, as its new record does not hold: {ends:?}");
        assert!(ends.values().all(|end| *end == KEPT), "{from}: {ends:?}");
    }
}

/// `c` and `b` both read what `a` makes, and `c` is kept by it before the output of `a` is put back. What the engine worked out
/// for `c` does not serve `b`: neither the answer nor that it is the one that a record has.
#[test]
fn what_was_found_at_an_output_serves_nobody_after_it_was_put_back() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        let text = scratch.read(if name == "a" { "in" } else { "out/a" });
        scratch.write(&format!("out/{name}"), &text);
        let from = if name == "a" { "in" } else { "out/a" };
        with_path(done(name, vec![Asked::Alone(file(from))]), "text", &format!("out/{name}"))
    };
    let units = vec![unit("a"), needs("b", &["a"]), needs("c", &["a"])];
    let mut plugin = Closures::new(units.clone(), |_, asked| yes(asked), run);
    for text in ["1", "2", "2"] {
        scratch.write("in", text);
        scratch.drive(&mut plugin);
        later();
    }
    scratch.write("in", "1");
    later();
    let mut engine = scratch.engine(&mut plugin);
    engine.share_looks();
    // As for each run: to see whose output each unit reads, the engine looks at the paths themselves.
    let names = units.iter().map(|unit| unit.unit.as_str());
    let reads = engine.reads(&units, names).unwrap();
    assert!(["b", "c"].iter().all(|unit| reads[*unit].contains_key("a")), "{reads:?}");
    let verdicts = engine.hold(&units[2..]).unwrap();
    assert!(matches!(verdicts[..], [Verdict::Keep { .. }]), "{verdicts:?}");
    let verdicts = engine.hold(&units[..1]).unwrap();
    assert!(matches!(verdicts[..], [Verdict::Restore { .. }]), "{verdicts:?}");
    engine.give("a").unwrap().unwrap();
    assert_eq!(scratch.read("out/a"), "1");
    let verdicts = engine.hold(&units[1..2]).unwrap();
    assert!(matches!(verdicts[..], [Verdict::Restore { .. }]), "`b` was kept by the old output: {verdicts:?}");
    engine.give("b").unwrap().unwrap();
    assert_eq!(scratch.read("out/b"), "1");
    // No answer that outlived the write is another one now. That `c` came too early is for the driver, which decides it again.
    assert!(engine.confirm_looks());
}

/// The same for a unit that asked only whether it may run the file: an output that is put back brings its own right, or takes
/// the one that the older output had.
#[test]
fn a_right_at_an_output_serves_nobody_after_it_was_put_back() {
    for (now, then) in [("2", "1"), ("1", "2")] {
        let scratch = Scratch::new();
        let may = || Asked::Alone(Question::May("out/a".to_owned(), "run".to_owned()));
        let run = |name: &str| {
            let out = format!("out/{name}");
            if name == "a" {
                scratch.write(&out, "a");
                let mode = if scratch.read("in") == "1" { 0o755 } else { 0o644 };
                fs::set_permissions(scratch.path(&out), fs::Permissions::from_mode(mode)).unwrap();
                return with_path(done(name, vec![Asked::Alone(file("in"))]), "text", &out);
            }
            let mode = fs::metadata(scratch.path("out/a")).unwrap().permissions().mode();
            scratch.write(&out, if mode & 0o100 == 0 { "may not" } else { "may" });
            with_path(done(name, vec![may()]), "text", &out)
        };
        let says = |text: &str| if text == "1" { "may" } else { "may not" };
        let units = vec![unit("a"), needs("b", &["a"]), needs("c", &["a"])];
        let mut plugin = Closures::new(units.clone(), |_, asked| yes(asked), run);
        for text in [then, now, now] {
            scratch.write("in", text);
            scratch.drive(&mut plugin);
            later();
        }
        assert_eq!(scratch.read("out/b"), says(now));
        scratch.write("in", then);
        later();
        let mut engine = scratch.engine(&mut plugin);
        engine.share_looks();
        let verdicts = engine.hold(&units[2..]).unwrap();
        assert!(matches!(verdicts[..], [Verdict::Keep { .. }]), "{verdicts:?}");
        let verdicts = engine.hold(&units[..1]).unwrap();
        assert!(matches!(verdicts[..], [Verdict::Restore { .. }]), "{verdicts:?}");
        engine.give("a").unwrap().unwrap();
        let verdicts = engine.hold(&units[1..2]).unwrap();
        assert!(matches!(verdicts[..], [Verdict::Restore { .. }]), "`b` was kept by the old right: {verdicts:?}");
        engine.give("b").unwrap().unwrap();
        assert_eq!(scratch.read("out/b"), says(then));
    }
}

/// `make` is put back as it was once: its older output goes, or its output comes back without the right to run it. `asks` needs
/// nothing of `make`, was told before that it may read or run the file, and is decided before that. It has in the end what it
/// finds then, as a unit that opens the file.
#[test]
fn whoever_was_told_that_he_may_is_decided_again_where_the_engine_takes_that_away() {
    let path = "out/1";
    let may = |what: &str| Question::May(path.to_owned(), what.to_owned());
    for (question, is_moved) in [(file(path), true), (may("read"), true), (may("run"), false)] {
        let scratch = Scratch::new();
        let looks = || {
            let there = fs::metadata(scratch.path(path));
            if there.is_ok_and(|there| is_moved || there.permissions().mode() & 0o100 != 0) { "yes" } else { "no" }
        };
        let run = |name: &str| {
            if name == "asks" {
                scratch.write("asks.txt", looks());
                return with_path(done(name, vec![Asked::Alone(question.clone())]), "text", "asks.txt");
            }
            let is_first = scratch.read("in") == "1";
            let out = if is_first || !is_moved { path } else { "out/2" };
            let _ = fs::remove_dir_all(scratch.path("out"));
            scratch.write(out, "the same");
            let mode = if is_first || is_moved { 0o755 } else { 0o644 };
            fs::set_permissions(scratch.path(out), fs::Permissions::from_mode(mode)).unwrap();
            with_path(done(name, vec![Asked::Alone(file("in"))]), "text", out)
        };
        let mut plugin = Closures::new(vec![unit("asks"), unit("make")], |_, asked| yes(asked), run);
        for (text, right) in [("2", "no"), ("1", "yes"), ("2", "no"), ("1", "yes")] {
            scratch.write("in", text);
            // The first of them can have what was there before `make` ran, and the next one starts it.
            for _ in 0..2 {
                scratch.drive(&mut plugin);
                later();
            }
            assert_eq!(scratch.read("asks.txt"), right, "{question:?}, {text}");
        }
        for (text, right) in [("2", "no"), ("1", "yes"), ("2", "no")] {
            scratch.write("in", text);
            later();
            let ends = scratch.drive(&mut plugin);
            assert_eq!(ends["make"], RESTORED, "{question:?}: {ends:?}");
            assert_eq!((scratch.read("asks.txt").as_str(), looks()), (right, right), "{question:?}, {text}: {ends:?}");
            later();
        }
    }
}

/// While a unit runs it can write anything. So an output that is put back meanwhile ends all looks, as the end of a unit does.
#[test]
fn an_output_that_is_put_back_while_a_unit_runs_ends_each_look() {
    let scratch = Scratch::new();
    let mut units = chain(&scratch);
    units.push(unit("w"));
    let mut plugin = Closures::new(units.clone(), |_, asked| yes(asked), |name| reads_all(&scratch, name));
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    std::fs::remove_file(scratch.path("out/u0")).unwrap();
    later();
    let mut engine = scratch.engine(&mut plugin);
    engine.share_looks();
    engine.hold(&[unit("w")]).unwrap();
    engine.start(vec![("w".to_owned(), Why::NoRecord)]).unwrap();
    let verdicts = engine.hold(&units[..1]).unwrap();
    assert!(matches!(verdicts[..], [Verdict::Restore { .. }]), "{verdicts:?}");
    engine.give("u0").unwrap().unwrap();
    // `w` writes this while it runs.
    scratch.write("lib/0.py", "other");
    later();
    let verdicts = engine.hold(&units[1..2]).unwrap();
    assert!(matches!(verdicts[..], [Verdict::Run(Why::Changed { .. })]), "{verdicts:?}");
}

/// While a unit runs, the units that need nothing of it are decided in turns too. No unit ends between those turns, so a look
/// of one of them serves the next.
#[test]
fn while_a_unit_runs_a_path_is_looked_at_once_until_a_unit_ends() {
    let scratch = Scratch::new();
    let mut units = chain(&scratch);
    units.push(unit("w"));
    let mut plugin = Closures::new(units.clone(), |_, asked| yes(asked), |name| reads_all(&scratch, name));
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    let mut engine = scratch.engine(&mut plugin);
    engine.share_looks();
    engine.hold(&[unit("w")]).unwrap();
    engine.start(vec![("w".to_owned(), Why::NoRecord)]).unwrap();
    let before = engine.looked_again();
    for one in &units[..UNITS] {
        let verdicts = engine.hold(std::slice::from_ref(one)).unwrap();
        assert!(matches!(verdicts[..], [Verdict::Keep { .. }]), "{verdicts:?}");
        engine.settle(&one.unit);
    }
    // The files once more after `w` started, and not once more for each unit.
    let again = engine.looked_again() - before;
    assert!(again <= FILES, "{again} looks at {FILES} files that were looked at before");
}

/// A unit's record asks of each file that it read what it holds now and whether that changed since the unit looked. One look
/// at the file serves both, so in each turn that makes records each such file is looked at once. Each unit of this chain ends
/// in a turn of its own. (Pivot's 300 stages that each read the same 300 files looked at them 180,000 times in their first
/// run, twice as often as this: a look that followed links for the answer, and one at the path itself for the walk.)
#[test]
fn for_the_records_of_a_turn_each_file_that_its_units_read_is_looked_at_once() {
    let looks = |files: usize| {
        let scratch = Scratch::new();
        for file in 0..files {
            scratch.write(&format!("lib/{file}.py"), "same");
        }
        later();
        let name = |place: usize| format!("u{place}");
        let one = |place: usize| if place == 0 { unit(&name(0)) } else { needs(&name(place), &[&name(place - 1)]) };
        let run = |name: &str| {
            let out = format!("out/{name}");
            scratch.write(&out, name);
            let asked = (0..files).map(|file| Asked::Alone(common::file(&format!("lib/{file}.py"))));
            with_path(done(name, asked.collect()), "text", &out)
        };
        let mut plugin = Closures::new((0..UNITS).map(one).collect(), |_, asked| yes(asked), run);
        let mut engine = scratch.engine(&mut plugin);
        let ends = drive(&mut engine, &[], 4).unwrap();
        assert!(ends.values().all(|end| matches!(end, End::Ran(..))), "{ends:?}");
        (engine.paths_looked_at(), engine.paths_looked_at() + engine.looked_again())
    };
    let ((paths, all), (more_paths, more_all)) = (looks(FILES), looks(2 * FILES));
    assert_eq!(more_paths - paths, FILES, "paths looked at, for {FILES} more files");
    assert_eq!(more_all - all, FILES * UNITS, "looks, for {FILES} more files that each of {UNITS} units read");
}

fn remove(scratch: &Scratch, path: &str) {
    let at = scratch.path(path);
    match fs::symlink_metadata(&at) {
        Ok(there) if there.is_dir() => fs::remove_dir_all(&at).unwrap(),
        Ok(_) => fs::remove_file(&at).unwrap(),
        Err(_) => {}
    }
}

fn put_file(scratch: &Scratch, path: &str, text: &str) {
    remove(scratch, path);
    scratch.write(path, text);
}

fn put_link(scratch: &Scratch, path: &str, to: &str) {
    remove(scratch, path);
    std::os::unix::fs::symlink(to, scratch.path(path)).unwrap();
}

/// `a` reads `read`, and the turn after its end looks at it. Then `b`, which needs `a`, starts, and somebody makes `change`
/// before `b` reads the path: so what is there changed between the two ends. `b`'s record has to come from a look after its
/// own end, which sees the change, and not from the look of `a`'s turn. Once `first` puts back what was there at the start,
/// a record made with that old look would keep `b` with what it made of the other content.
fn changed_between_two_ends(read: &str, first: impl Fn(&Scratch), change: impl Fn(&Scratch)) {
    let scratch = Scratch::new();
    first(&scratch);
    later();
    let changes = Cell::new(true);
    let run = |name: &str| {
        if name == "b" && changes.replace(false) {
            change(&scratch);
        }
        let to = format!("out/{name}");
        scratch.write(&to, &scratch.read(read));
        with_path(done(name, vec![Asked::Alone(file(read))]), "text", &to)
    };
    let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"])], |_, asked| yes(asked), run);
    let ends = scratch.drive(&mut plugin);
    assert!(ends.values().all(|end| matches!(end, End::Ran(..))), "{read}: {ends:?}");
    assert_eq!([scratch.read("out/a"), scratch.read("out/b")], ["1", "2"], "{read}: the change came between the two");
    first(&scratch);
    later();
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(ends["b"], End::Ran(..)), "{read}: `b` was kept with what it made of the other content: {ends:?}");
    assert_eq!(scratch.read("out/b"), "1", "{read}: {ends:?}");
}

#[test]
fn a_file_that_changed_between_the_end_before_and_the_end_of_its_unit_keeps_no_unit_by_the_old_look() {
    changed_between_two_ends("f", |scratch| put_file(scratch, "f", "1"), |scratch| put_file(scratch, "f", "2"));
}

/// The same where the change makes a link of a file or a file of a link. Where a look at the path itself finds no link it
/// serves one who follows links too, so the scene has both ways round, and both again where the link is one directory higher.
#[test]
fn a_link_that_came_or_went_between_the_end_before_and_the_end_of_its_unit_keeps_no_unit_by_the_old_look() {
    let to_g = |text: &'static str| {
        move |scratch: &Scratch| {
            scratch.write("g", text);
            put_link(scratch, "f", "g");
        }
    };
    let plain = |text: &'static str| move |scratch: &Scratch| put_file(scratch, "f", text);
    changed_between_two_ends("f", plain("1"), to_g("2"));
    changed_between_two_ends("f", to_g("1"), plain("2"));
    let to_e = |text: &'static str| {
        move |scratch: &Scratch| {
            scratch.write("e/f", text);
            put_link(scratch, "d", "e");
        }
    };
    let in_d = |text: &'static str| {
        move |scratch: &Scratch| {
            remove(scratch, "d");
            scratch.write("d/f", text);
        }
    };
    changed_between_two_ends("d/f", in_d("1"), to_e("2"));
    changed_between_two_ends("d/f", to_e("1"), in_d("2"));
}

/// Every file that a result names is looked at before the first decision. A unit that runs after that can write any of them,
/// also one of which it says nothing.
#[test]
fn a_file_that_a_unit_writes_after_all_files_were_looked_at() {
    for written in ["out/b", "shared"] {
        let scratch = Scratch::new();
        scratch.write("in", "1");
        scratch.write("shared", "old");
        let writes = Cell::new(false);
        let run = |name: &str| {
            if name == "b" {
                scratch.write("out/b", "text");
                return with_path(done(name, vec![Asked::Alone(file("shared"))]), "text", "out/b");
            }
            if writes.get() {
                scratch.write(written, "another text");
            }
            done(name, vec![Asked::Alone(file("in"))])
        };
        let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"])], |_, asked| yes(asked), run);
        scratch.drive(&mut plugin);
        later();
        assert!(scratch.drive(&mut plugin).values().all(|end| *end == KEPT));
        writes.set(true);
        scratch.write("in", "2");
        later();
        let ends = scratch.drive(&mut plugin);
        assert!(ran_for(&ends["a"], &file("in")), "{ends:?}");
        match written {
            "shared" => assert!(ran_for(&ends["b"], &file("shared")), "{ends:?}"),
            _ => assert!(matches!(ends["b"], End::Restored(_)), "{ends:?}"),
        }
        assert_eq!(scratch.read("out/b"), "text");
    }
}

/// Which units a unit makes can be a layer over a file. `m` is decided after `in` was looked at for `a`, and `in` is edited
/// between the two. The plug-in then lists the units by the new file. That list must not be kept with the old content: once
/// `in` has its old content again, the units are those of the old one.
#[test]
fn the_units_that_a_unit_makes_are_not_kept_with_a_look_from_before_an_edit() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let (edits, is_layer) = (Cell::new(false), Cell::new(false));
    let made = |text: &str| json!([unit(&format!("x{text}"))]);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::MayKeep(name) if name == "m" && edits.replace(false) => {
            scratch.write("in", "2");
            later();
            yes(asked)
        }
        Question::Units(Some(_)) if is_layer.get() => Given::Full(Full {
            value: Some(made(&scratch.read("in"))),
            rests_on: vec![file("in")],
            complete: Complete::Yes,
            ..full()
        }),
        Question::Units(Some(_)) => value(made(&scratch.read("in"))),
        _ => yes(asked),
    };
    let run = |name: &str| {
        let out = format!("{name}.out");
        scratch.write(&out, name);
        let asked = if name == "a" { vec![Asked::Alone(file("in"))] } else { Vec::new() };
        with_path(done(name, asked), "text", &out)
    };
    let units = vec![unit("a"), Unit { makes: true, ..needs("m", &["a"]) }];
    let mut plugin = Closures::new(units, answer, run);
    // Both `x1` and `x2` have a record, so nothing runs later and the units are not listed a second time.
    for text in ["2", "1", "1"] {
        scratch.write("in", text);
        scratch.drive(&mut plugin);
    }
    later();
    edits.set(true);
    is_layer.set(true);
    let ends = scratch.drive(&mut plugin);
    assert!(!edits.get() && ends.values().all(|end| *end == KEPT), "{ends:?}");
    scratch.write("in", "1");
    let ends = scratch.drive(&mut plugin);
    assert!(ends.contains_key("x1") && !ends.contains_key("x2"), "`in` is 1, and the units are {ends:?}");
}

/// The answer for all goes into a record when it is written, which can be after another unit was decided. `k` is decided
/// after `u` ran, and the engine looks at `who` for it. `who` is edited after that look and before the plug-in gives the
/// answer for all, which is then of the new `who`, while `u` ran with the old one. The two do not belong together: with
/// both in one record the asker would never be asked again, and `u` would be kept with what it made from the old `who`.
#[test]
fn the_answer_for_all_is_not_kept_with_a_look_from_before_an_edit() {
    let scratch = Scratch::new();
    scratch.write("who", "x");
    scratch.write("src", "1");
    let edits = Cell::new(false);
    let answer = |asker: Option<&str>, asked: &Question| match (asked, asker) {
        (Question::Own(kind, _), _) if kind == "view" => steady("the same"),
        (Question::Own(..), None) => {
            if edits.replace(false) {
                scratch.write("who", "y");
                later();
            }
            let answer = Some(Answer::Found(scratch.read("who")));
            let rests_on = vec![file("who")];
            Given::Full(Full { answer, by_asker: true, rests_on, complete: Complete::Yes, ..full() })
        }
        (Question::Own(..), Some(_)) => found(&scratch.read("who")),
        _ => yes(asked),
    };
    let runs_u = Cell::new(0);
    let run = |name: &str| {
        if name == "k" {
            scratch.write("k.out", "k");
            return with_path(done(name, vec![Asked::Alone(file("who"))]), "text", "k.out");
        }
        runs_u.set(runs_u.get() + 1);
        // The edit comes in the second run of `u`, when the record of `k` holds.
        edits.set(runs_u.get() == 2);
        let (who, src) = (scratch.read("who"), scratch.read("src"));
        scratch.write("u.out", &format!("{who}{src}"));
        // Each run asks something that nobody asked before, so no layer has its answer for all.
        with_path(done(name, vec![got(own("who gives", &src), &who), Asked::Alone(file("src"))]), "text", "u.out")
    };
    let u = Unit { standpoint: Some(own("view", "A")), ..asker("u", "A") };
    let mut plugin = Closures::new(vec![u, needs("k", &["u"])], answer, run);
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    later();
    scratch.write("src", "2");
    later();
    let ends = scratch.drive(&mut plugin);
    assert!(!edits.get() && matches!(ends["u"], End::Ran(..)) && ends["k"] == KEPT, "{ends:?}");
    let ends = scratch.drive(&mut plugin);
    assert_eq!(scratch.read("u.out"), "y2", "{ends:?}");
}

/// Whose output a unit turned out to read is worked out once for each question, and not once more for each unit that makes
/// others or for a second listing.
#[test]
fn whose_output_a_question_falls_on_is_worked_out_once() {
    let scratch = Scratch::new();
    let mut units = chain(&scratch);
    for (place, unit) in units.iter_mut().enumerate() {
        unit.makes = place % 2 == 0;
    }
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(Some(of)) => value(json!([unit(&format!("of {of}"))])),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(units, answer, |name| reads_all(&scratch, name));
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    let mut engine = scratch.engine(&mut plugin);
    let ends = drive(&mut engine, &[], 4).unwrap();
    assert!(ends.len() == UNITS + UNITS / 2 && ends.values().all(|end| *end == KEPT), "{ends:?}");
    assert_eq!(engine.compared(), FILES);
}

/// What the following of links costs where nothing changed: each question that is compared with the outputs has its path
/// followed once, and a directory on the way is followed once for all of them, not once for each.
#[test]
fn a_path_is_followed_once_for_each_question_where_nothing_changed() {
    let scratch = Scratch::new();
    let mut units = chain(&scratch);
    for (place, unit) in units.iter_mut().enumerate() {
        unit.makes = place % 2 == 0;
    }
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(Some(of)) => value(json!([unit(&format!("of {of}"))])),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(units, answer, |name| reads_all(&scratch, name));
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    let mut engine = scratch.engine(&mut plugin);
    let ends = drive(&mut engine, &[], 4).unwrap();
    assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
    assert_eq!((engine.compared(), engine.followed()), (FILES, FOLLOWED), "{FILES} files");
}

/// After a run of one unit the engine asks whether the others were still decided in the right order. It follows for that only
/// the paths of what ran, and not each path of the project once more.
#[test]
fn after_a_run_of_one_unit_only_its_own_paths_are_followed_again() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let mut units = vec![unit("changed")];
    for no in 0..100 {
        scratch.write(&format!("lib/{no}"), "same");
        units.push(unit(&no.to_string()));
    }
    let run = |name: &str| {
        let of = if name == "changed" { "in".to_owned() } else { format!("lib/{name}") };
        let to = format!("out/{name}");
        scratch.write(&to, &scratch.read(&of));
        with_path(done(name, vec![Asked::Alone(file(&of))]), "out", &to)
    };
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    let mut followed = || {
        let mut engine = scratch.engine(&mut plugin);
        let ran = drive(&mut engine, &[], 4).unwrap().values().filter(|end| matches!(end, End::Ran(..))).count();
        (ran, engine.followed())
    };
    let (ran, before) = followed();
    assert_eq!(ran, 0);
    scratch.write("in", "2");
    let (ran, after) = followed();
    assert_eq!(ran, 1);
    assert!(before >= 200 && after <= before + 10, "{before} paths with nothing changed, and {after} with one run");
}

/// An answer of the plug-in often rests on others of its answers, as a package does on those that it imports, and each unit asks
/// for all of them. To see which units read what another one makes, the engine goes through all of these once, not once for each
/// unit and question. (With 190 Go tests it did that for four minutes after the last one had ended.)
#[test]
fn what_the_answers_rest_on_is_gone_through_once_for_all_units() {
    const UNITS: usize = 20;
    const PACKAGES: usize = 40;
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let packages: Vec<String> = (0..PACKAGES).map(|no| no.to_string()).collect();
    packages.iter().for_each(|no| scratch.write(&format!("lib/{no}"), "same"));
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(_, of) => {
            let above = of.parse::<usize>().unwrap().checked_sub(1).map(|no| own("package", &no.to_string()));
            let rests_on = above.into_iter().chain([file(&format!("lib/{of}"))]).collect();
            let answer = Some(Answer::Found("same".to_owned()));
            Given::Full(Full { answer, rests_on, complete: Complete::Yes, ..full() })
        }
        _ => yes(asked),
    };
    let run = |name: &str| {
        if name == "changed" {
            scratch.write("out", &scratch.read("in"));
            return with_path(done(name, vec![Asked::Alone(file("in"))]), "out", "out");
        }
        // The one that rests on all others comes first: what was found on the way to it has to serve them all.
        done(name, packages.iter().rev().map(|no| got(own("package", no), "same")).collect())
    };
    let units = (0..UNITS).map(|no| asker(&no.to_string(), "A")).chain([unit("changed")]).collect();
    let mut plugin = Closures::new(units, answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    let mut walked = || {
        let mut engine = scratch.engine(&mut plugin);
        let ran = drive(&mut engine, &[], 4).unwrap().values().filter(|end| matches!(end, End::Ran(..))).count();
        (ran, engine.walked())
    };
    // Each package and its file, and what each unit asks beside them.
    let each = 2 * PACKAGES + 3 * (UNITS + 1);
    let (ran, before) = walked();
    assert!(ran == 0 && (2 * PACKAGES..=each).contains(&before), "{ran} ran, {before} steps, and {each} are enough");
    scratch.write("in", "2");
    let (ran, after) = walked();
    assert!(ran == 1 && after <= 2 * each, "{ran} ran, {after} steps, and twice {each} are enough");
}

/// To see whose output a question asks about, its path is looked at as itself. Where that finds no link, the answer needs no
/// look of its own. So with nothing changed each file costs one look, and so does each directory on the way, which can have
/// become a link since. (In a Lean build of 99 modules 101 of 831 looks were at a file that was looked at already.)
#[test]
fn a_file_that_is_no_link_is_looked_at_once_where_nothing_changed() {
    let scratch = Scratch::new();
    let units = chain(&scratch);
    let mut plugin = Closures::new(units, |_, asked| yes(asked), |name| reads_all(&scratch, name));
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    let mut engine = scratch.engine(&mut plugin);
    let ends = drive(&mut engine, &[], 4).unwrap();
    assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
    let above = scratch.path("lib").ancestors().filter(|dir| dir.parent().is_some()).count();
    let dirs = above + 1; // with `out`
    assert_eq!(engine.paths_looked_at(), FILES + UNITS + dirs, "{FILES} files, {UNITS} outputs, {dirs} directories");
    // Each directory is followed for whose path it is on the way, once for all units and for all who ask.
    assert_eq!(engine.dirs_followed(), dirs + 1, "{dirs} directories and the root of the file system");
}

/// What [`incremental::reads::Reads`] keeps from one listing to the next gives what a comparison of each path with each
/// output gives, also where a later listing brings outputs at other paths.
#[test]
fn what_was_worked_out_of_whose_output_is_read_is_as_if_each_path_were_compared_anew() {
    let scratch = Scratch::new();
    let outputs = [("a", "out/a"), ("b", "out/dir/b"), ("c", "c"), ("d", "out/dir"), ("e", "x/y/z/e"), ("f", "outer")];
    let dir = |path: &str| Question::Dir(path.to_owned());
    let asked = vec![
        file("out/a"),
        file("out/a/in/it"),
        file("out/dir/b"),
        file("out/dir/other"),
        file("./c"),
        file("out/../c"),
        file("outer/part"),
        file("ou"),
        Question::Link("x/y".to_owned()),
        dir("out"),
        dir("out/dir"),
        dir("x"),
        dir(""),
        dir("nothing"),
        Question::Tree("x/y".to_owned()),
        Question::DirWithout("out".to_owned(), vec!["a".to_owned()]),
        Question::OthersIn("out/dir".to_owned(), vec!["b".to_owned()]),
        Question::May("out/a".to_owned(), "write".to_owned()),
        Question::May("out".to_owned(), "write".to_owned()),
        file(&scratch.path("out/a").display().to_string()),
        own("kind", "of"),
    ];
    let mut plugin = Closures::new(
        outputs.iter().map(|(name, _)| unit(name)).chain((0..asked.len()).map(|n| unit(&format!("r{n}")))).collect(),
        |_, asked| yes(asked),
        |name| match name.strip_prefix('r') {
            Some(number) => {
                let question = asked[number.parse::<usize>().unwrap()].clone();
                let asked =
                    if matches!(question, Question::Own(..)) { got(question, "") } else { Asked::Alone(question) };
                done(name, vec![asked])
            }
            None => {
                let out = outputs.iter().find(|(one, _)| *one == name).unwrap().1;
                if name == "d" {
                    std::fs::create_dir_all(scratch.path(out)).unwrap()
                } else {
                    scratch.write(out, name)
                }
                with_path(done(name, Vec::new()), "text", out)
            }
        },
    );
    // Two units that make the same path cannot both have a result in one run, and here `d` is above `b`.
    for wanted in outputs.iter().map(|(name, _)| (*name).to_owned()).chain((0..asked.len()).map(|n| format!("r{n}"))) {
        drive(&mut scratch.engine(&mut plugin), &[wanted], 1).unwrap();
    }
    let readers: Vec<Unit> = (0..asked.len()).map(|n| unit(&format!("r{n}"))).collect();
    let want = |makers: &[(&str, &str)]| {
        let mut want = BTreeMap::new();
        for (number, question) in asked.iter().enumerate() {
            let (path, below) = match question {
                Question::File(path) | Question::Link(path) | Question::May(path, _) => (path, false),
                Question::Dir(path)
                | Question::DirWithout(path, _)
                | Question::OthersIn(path, _)
                | Question::Tree(path) => (path, true),
                _ => continue,
            };
            // Nothing here is a link, so `..` leads to the directory above by the text.
            let path = scratch.path(if path == "out/../c" { "c" } else { path });
            let falls = |out: &std::path::Path| path.starts_with(out) || below && out.starts_with(&path);
            // No result here is one that the plug-in said ([`Unit::writes`]).
            let of =
                makers.iter().filter(|(_, out)| falls(&scratch.path(out))).map(|(name, _)| ((*name).to_owned(), false));
            let of: BTreeMap<String, bool> = of.collect();
            if !of.is_empty() {
                want.insert(format!("r{number}"), of);
            }
        }
        want
    };
    let mut engine = scratch.engine(&mut plugin);
    for count in [2, 3, 6, 6] {
        let makers = outputs[..count].iter().map(|(name, _)| *name);
        assert_eq!(engine.reads(&readers, makers).unwrap(), want(&outputs[..count]), "with {count} outputs");
    }
    assert!(want(&outputs).len() > 10, "{:?}", want(&outputs));
}

/// `by path` asks about the path of an output, and the answers of `by answer` and `beside` rest on it. Before `late` ran, nobody
/// made something there. A listing after its end says that all three read from it, though the one before had worked out for each
/// of these questions that it falls on nothing: the record that `late` wrote between the two counts.
#[test]
fn a_unit_that_ended_between_two_listings_is_in_the_second() {
    let scratch = Scratch::new();
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(..) => layer("the same", &[file("out/late")]),
        _ => yes(asked),
    };
    let run = |name: &str| {
        let asked = match name {
            "by path" => vec![Asked::Alone(file("out/late"))],
            "by answer" | "beside" => vec![got(own("param", ""), "the same")],
            _ => Vec::new(),
        };
        let out = format!("out/{name}");
        scratch.write(&out, name);
        with_path(done(name, asked), "text", &out)
    };
    let readers = ["by path", "by answer", "beside"];
    let units = [readers.as_slice(), &["late"]].concat().into_iter().map(unit).collect::<Vec<_>>();
    let mut plugin = Closures::new(units.clone(), answer, run);
    // Twice, so that the plug-in has said on what the answer rests.
    for _ in 0..2 {
        drive(&mut scratch.engine(&mut plugin), &readers.map(str::to_owned), 1).unwrap();
    }
    let mut engine = scratch.engine(&mut plugin);
    let listed = |engine: &mut incremental::engine::Engine| {
        engine.reads(&units, units.iter().map(|unit| unit.unit.as_str())).unwrap()
    };
    assert_eq!(listed(&mut engine), BTreeMap::new(), "`late` made nothing yet");
    let ends = drive(&mut engine, &["late".to_owned()], 1).unwrap();
    assert!(matches!(ends["late"], End::Ran(..)), "{ends:?}");
    let want = readers.map(|reader| (reader.to_owned(), BTreeMap::from([("late".to_owned(), false)])));
    assert_eq!(listed(&mut engine), BTreeMap::from(want));
}

/// While an engine is open, a collection takes all records of units that nobody used for long, and another run of `m` writes its
/// result to another path. So `m` has one record as before, and it names a path that this engine did not know: `r`, which asks
/// about that one, reads from it.
#[test]
fn a_record_that_came_for_one_that_was_collected_says_what_its_unit_makes() {
    let scratch = Scratch::new();
    scratch.write("in", "old");
    let run = |name: &str| {
        let (asked, out) = match name {
            "m" => (file("in"), format!("out/{}", scratch.read("in"))),
            _ => (file("out/new"), "r.out".to_owned()),
        };
        scratch.write(&out, name);
        with_path(done(name, vec![Asked::Alone(asked)]), "text", &out)
    };
    let units = [unit("m"), unit("r")];
    let plugin = || Closures::new(units.to_vec(), |_: Option<&str>, asked: &Question| yes(asked), run);
    let run_both = || {
        for name in ["m", "r"] {
            drive(&mut scratch.engine(&mut plugin()), &[name.to_owned()], 1).unwrap();
        }
    };
    run_both();
    let mut open_plugin = plugin();
    let mut open = scratch.engine(&mut open_plugin);
    let mut listed = || {
        assert!(open.look_again(&["m", "r"]).unwrap());
        open.reads(&units, ["m", "r"].into_iter()).unwrap()
    };
    assert_eq!(listed(), BTreeMap::new(), "`m` makes `out/old`");
    let count = || ["m", "r"].map(|name| scratch.store().records(name).len());
    assert_eq!(count(), [1, 1]);
    scratch.store().collect(Duration::ZERO, 1).unwrap();
    assert_eq!(count(), [0, 0]);
    scratch.write("in", "new");
    run_both();
    assert_eq!(count(), [1, 1]);
    let want = BTreeMap::from([("r".to_owned(), BTreeMap::from([("m".to_owned(), false)]))]);
    assert_eq!(listed(), want, "`m` makes `out/new`");
}

/// The answer of `r` rests on the output of `a`, and in the next run of the same engine on that of `b`, since a file changed that
/// says which. What was worked out for a question serves all units of one listing, and none of a later one. `a` still counts then,
/// since a result that rests on the older answer can come back.
#[test]
fn an_answer_that_came_to_rest_on_another_output_since_the_last_listing_is_worked_out_again() {
    let scratch = Scratch::new();
    scratch.write("which", "a");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(..) => layer("the same", &[file("which"), file(&format!("out/{}", scratch.read("which")))]),
        _ => yes(asked),
    };
    let run = |name: &str| {
        scratch.write(&format!("out/{name}"), name);
        let asked = if name == "r" { vec![got(own("param", ""), "the same")] } else { Vec::new() };
        with_path(done(name, asked), "text", &format!("out/{name}"))
    };
    let units = ["a", "b", "r"].map(unit);
    let mut plugin = Closures::new(units.to_vec(), answer, run);
    drop(scratch.drive(&mut plugin));
    let mut engine = scratch.engine(&mut plugin);
    engine.reads(&units, ["a", "b", "r"].into_iter()).unwrap();
    for makers in [&["a"][..], &["a", "b"]] {
        scratch.write("which", makers.last().unwrap());
        drive(&mut engine, &[], 1).unwrap();
        let since = engine.reads_since(&units[2..], &[]).unwrap().expect("no output is at a new place");
        assert_eq!(since, [("r".to_owned(), makers.iter().map(|maker| (*maker).to_owned()).collect())]);
    }
}

/// Two units ask the same question, and its answer rests on the output of `a` for the asker of the one, and on that of `b` for
/// the asker of the other. Each reads from the maker of what its own answer rests on, whichever of the two is listed first.
#[test]
fn whose_output_an_answer_rests_on_is_for_its_asker_alone() {
    let scratch = Scratch::new();
    let answer = |asker: Option<&str>, asked: &Question| match (asked, asker) {
        (Question::Own(..), None) => by_asker(),
        (Question::Own(..), Some(asker)) => layer("the same", &[file(&format!("out/{asker}"))]),
        _ => yes(asked),
    };
    let run = |name: &str| {
        let asked = if name.starts_with("of") { vec![got(own("param", ""), "the same")] } else { Vec::new() };
        scratch.write(&format!("out/{name}"), name);
        with_path(done(name, asked), "text", &format!("out/{name}"))
    };
    let readers = [asker("of a", "a"), asker("of b", "b")];
    let mut plugin = Closures::new([unit("a"), unit("b")].into_iter().chain(readers.clone()).collect(), answer, run);
    (0..2).for_each(|_| drop(scratch.drive(&mut plugin)));
    let mut engine = scratch.engine(&mut plugin);
    drive(&mut engine, &[], 1).unwrap();
    let from = |maker: &str| BTreeMap::from([(maker.to_owned(), false)]);
    let want = BTreeMap::from([("of a".to_owned(), from("a")), ("of b".to_owned(), from("b"))]);
    for readers in [readers.clone(), readers.clone().into_iter().rev().collect::<Vec<_>>().try_into().unwrap()] {
        assert_eq!(engine.reads(&readers, ["a", "b"].into_iter()).unwrap(), want);
    }
}

/// The first listing knows of no unit that made something, only of a place where the plug-in says that one writes, and compares
/// the question of `r` with that. The outputs of `m` come with the second listing, and count for the same question.
#[test]
fn the_first_outputs_count_for_a_question_that_was_compared_before_them() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write(&format!("out/{name}"), name);
        let asked = if name == "r" { vec![Asked::Alone(file("out/m"))] } else { Vec::new() };
        with_path(done(name, asked), "text", &format!("out/{name}"))
    };
    let mut plugin = Closures::new(vec![unit("m"), unit("r")], |_, asked| yes(asked), run);
    (0..2).for_each(|_| drop(scratch.drive(&mut plugin)));
    let mut engine = scratch.engine(&mut plugin);
    let says = Unit { writes: vec!["elsewhere".into()], ..unit("says") };
    assert_eq!(engine.reads(&[unit("r"), says], std::iter::empty()).unwrap(), BTreeMap::new());
    let want = BTreeMap::from([("r".to_owned(), BTreeMap::from([("m".to_owned(), false)]))]);
    assert_eq!(engine.reads(&[unit("r")], ["m"].into_iter()).unwrap(), want);
}

/// A plug-in in the process of its host loaded the project before the run: `u` is made from what the load read of `given`,
/// and `m` makes `given`. Where `m` makes it anew, `u` may have the old one, and the run does not end well. Where `m` makes
/// the same again, or where somebody else edits what no unit makes, it does.
#[test]
fn a_run_ends_with_an_error_where_a_unit_made_anew_what_the_load_of_the_host_had_read() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let run_with = |edit: &dyn Fn()| {
        before_a_load();
        let since = (Instant::now(), SystemTime::now());
        let read = |path: &str| std::fs::read_to_string(scratch.path(path)).unwrap_or_default();
        let (given, other) = (read("given"), read("other"));
        edit();
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Asks(name) if name == "u" => value(json!({"asks": [{"own": ["given", ""]}]})),
            Question::Asks(_) => value(json!({"asks": [file("in")]})),
            Question::Own(..) => found(&format!("{given} {other}")),
            _ => yes(asked),
        };
        let run = |name: &str| {
            if name == "m" {
                scratch.write("given", &scratch.read("in"));
                return with_path(done("m", vec![Asked::Alone(file("in"))]), "text", "given");
            }
            scratch.write("u.out", &given);
            let own =
                Asked::Got(Question::Own("given".to_owned(), String::new()), Answer::Found(format!("{given} {other}")));
            with_path(done("u", vec![own]), "text", "u.out")
        };
        let mut plugin = Closures::new(vec![unit("m"), unit("u")], answer, run);
        plugin.loaded = Some((since.0, since.1, vec![file("given"), file("other")]));
        drive(&mut scratch.engine(&mut plugin), &[], 1)
    };
    let nothing = || {};
    let error = run_with(&nothing).expect_err("`u` has no value of `given`, and the run ended well");
    let early = |error: &incremental::Error| {
        let early = error.early().unwrap_or_else(|| panic!("{error}"));
        (early.unit.clone(), early.read.clone(), early.restored.clone())
    };
    assert_eq!(early(&error), (Some("m".to_owned()), "given".to_owned(), Vec::new()));
    assert!(!scratch.path("u.out").exists(), "`u` started after `m` had made what it is given");
    let ran = |ends: Result<BTreeMap<String, End>, incremental::Error>| {
        let ends = ends.unwrap_or_else(|error| panic!("{error}"));
        ends.into_iter().filter(|(_, end)| matches!(end, End::Ran(..))).map(|(unit, _)| unit).collect::<Vec<_>>()
    };
    assert_eq!(ran(run_with(&nothing)), ["u"], "the next run has what `m` made");
    assert_eq!(scratch.read("u.out"), "1");
    assert!(ran(run_with(&nothing)).is_empty());
    // `m` runs again and makes the same.
    scratch.write("given", "0");
    let error = run_with(&nothing).expect_err("`given` came back from the store after the load had read another one");
    assert_eq!(early(&error).2, ["m"], "a run that goes on from this one has to know what was put back");
    // Somebody else edits what no unit makes, after the load read it: that counts in the next run.
    assert!(ran(run_with(&nothing)).iter().all(|unit| unit == "u"));
    assert!(ran(run_with(&|| scratch.write("other", "edited"))).is_empty());
    assert_eq!(ran(run_with(&nothing)), ["u"]);
    // The same for an edit of what `m` makes, between the load and the run: the engine puts it back, and `u` never had it.
    assert!(run_with(&|| scratch.write("given", "7")).is_err());
}

/// The load of the host only asked whether something is there: the file that `m` makes, or the directory that comes with it.
#[test]
fn what_the_load_of_the_host_did_not_find_and_a_unit_then_made_ends_the_run_with_an_error() {
    for (asked, is_early) in [("made/given", true), ("made", true), ("other", false)] {
        let scratch = Scratch::new();
        scratch.write("in", "1");
        let run_again = || {
            before_a_load();
            let since = (Instant::now(), SystemTime::now());
            let answer = |_: Option<&str>, asked: &Question| match asked {
                Question::Asks(_) => value(json!({"asks": [file("in")]})),
                _ => yes(asked),
            };
            let run = |_: &str| {
                scratch.write("made/given", &scratch.read("in"));
                with_path(done("m", vec![Asked::Alone(file("in"))]), "text", "made/given")
            };
            let mut plugin = Closures::new(vec![unit("m")], answer, run);
            plugin.loaded = Some((since.0, since.1, vec![Question::Link(asked.to_owned())]));
            let mut engine = scratch.engine(&mut plugin);
            let ends = drive(&mut engine, &[], 1);
            (ends.map(|_| ()).map_err(|error| error.early().is_some()), engine.looked_again())
        };
        assert_eq!(run_again().0, if is_early { Err(true) } else { Ok(()) }, "{asked}");
        assert_eq!(run_again(), (Ok(()), 0), "{asked}: nothing ran, so nothing is looked at a second time");
    }
}

#[test]
fn a_host_can_ask_which_files_were_read() {
    let _alone = READS.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let run = |name: &str| done(name, vec![Asked::Alone(file("in"))]);
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    // Another test of this process can read files too.
    let of_this = || files_read().into_iter().filter(|path| *path == scratch.path("in")).count();
    of_this();
    scratch.drive(&mut plugin);
    assert!(of_this() > 0);
    // A file whose last change is younger than a tick is read again.
    sleep(Duration::from_millis(100));
    scratch.drive(&mut plugin);
    of_this();
    scratch.drive(&mut plugin);
    assert_eq!(of_this(), 0, "its times are the same");
    scratch.write("in", "2");
    scratch.drive(&mut plugin);
    assert!(of_this() > 0);
}

/// A program gets another error for the two, and can do another thing (contract, test 43).
#[test]
fn a_file_where_the_directory_of_a_missing_file_would_be_is_another_answer() {
    let scratch = Scratch::new();
    let asked = || vec![Asked::Alone(file("d/in")), Asked::Alone(Question::Link("d/link".to_owned()))];
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), |name| done(name, asked()));
    scratch.drive(&mut plugin);
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "nothing is there, as before");
    scratch.write("d", "a file");
    let end = scratch.drive(&mut plugin).remove("u").unwrap();
    assert!(matches!(end, End::Ran(..)), "{end:?}");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "the file is there, as before");
    fs::remove_file(scratch.path("d")).unwrap();
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "as in the first run");
}

/// A copy of a project has the same content under other times, and nobody has to run anything there.
#[test]
fn a_look_without_a_run_keeps_the_digests_that_it_worked_out() {
    let _alone = READS.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let mut plugin =
        Closures::new(vec![unit("u")], |_, asked| yes(asked), |name| done(name, vec![Asked::Alone(file("in"))]));
    scratch.drive(&mut plugin);
    let mut reads = |scratch: &Scratch| {
        files_read();
        let mut engine = scratch.engine(&mut plugin);
        assert!(matches!(status(&mut engine, &[]).unwrap()["u"], Now::Holds(_)));
        engine.keep_digests();
        files_read().into_iter().filter(|path| *path == scratch.path("in")).count()
    };
    let touch = || {
        let old = SystemTime::now() - Duration::from_secs(60);
        fs::File::options().append(true).open(scratch.path("in")).unwrap().set_modified(old).unwrap();
        sleep(Duration::from_millis(100));
    };
    touch();
    assert_eq!((reads(&scratch), reads(&scratch)), (1, 0));
    // Where it can not write there, it says the same as before.
    touch();
    let drafts = scratch.store_dir().join("scratch");
    fs::create_dir_all(&drafts).unwrap();
    let allow = |mode: u32| fs::set_permissions(&drafts, fs::Permissions::from_mode(mode)).unwrap();
    allow(0o555);
    let is_shut = fs::write(drafts.join("probe"), "").is_err(); // not for the owner of everything
    let found = (reads(&scratch), reads(&scratch));
    allow(0o755);
    assert_eq!(found, if is_shut { (1, 1) } else { (1, 0) });
}

/// The load of the host listed the root, and then wrote into it, as Python does with what it compiled. So nobody can tell how
/// the root was when it was listed. An output that is put back in `made/` does not make the root anew where `made` was there,
/// and so the run goes on. It does where `made` was not there, and an output that the load read itself counts as made anew
/// where it can have been another one.
#[test]
fn a_directory_that_the_load_changed_itself_is_made_anew_only_by_a_unit_that_changes_it() {
    let root = || Question::Dir(String::new());
    let cases = [("made/other", root(), false), ("made/other", file("made/u.out"), true), ("more", root(), true)];
    for (there, asked, is_early) in cases {
        let scratch = Scratch::new();
        scratch.write("in", "1");
        let run = |name: &str| {
            scratch.write("made/u.out", &scratch.read("in"));
            with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "made/u.out")
        };
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        runs_then_keeps(&scratch, &mut plugin);
        std::fs::remove_dir_all(scratch.path("made")).unwrap();
        scratch.write(there, "");
        before_a_load();
        let since = (Instant::now(), SystemTime::now());
        // What the load reads, it reads here. Then it writes.
        later();
        scratch.write("__pycache__/pipeline.pyc", "");
        if is_early && there == "made/other" {
            scratch.write("made/u.out", "of somebody else");
        }
        plugin.loaded = Some((since.0, since.1, vec![asked.clone()]));
        let mut engine = scratch.engine(&mut plugin);
        let ends = drive(&mut engine, &[], 1);
        drop(engine);
        assert_eq!(scratch.read("made/u.out"), "1");
        match ends {
            Ok(ends) => assert!(!is_early && ends["u"] == RESTORED, "{there}, {asked:?}: {ends:?}"),
            Err(error) => assert!(is_early && error.early().is_some(), "{there}, {asked:?}: {error}"),
        }
        // The next load finds all in its place, and the run ends well.
        before_a_load();
        plugin.loaded = Some((Instant::now(), SystemTime::now(), vec![asked]));
        let ends = scratch.drive(&mut plugin);
        assert_eq!(ends["u"], KEPT);
    }
}

/// The same for a unit that makes a directory: in a copy each of its files has other times, and the second look reads none of
/// them. A file of the directory that somebody edits between two looks is read, and the unit no longer holds.
#[test]
fn a_look_without_a_run_keeps_the_digests_of_the_files_of_a_directory() {
    const MEMBERS: usize = 12;
    let _alone = READS.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    let member = |place: usize| format!("out/d{}/f{place}.txt", place % 3);
    let run = |name: &str| {
        for place in 0..MEMBERS {
            scratch.write(&member(place), &place.to_string());
        }
        with_path(done(name, Vec::new()), "tree", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    let mut look = |scratch: &Scratch| {
        files_read();
        let mut engine = scratch.engine(&mut plugin);
        let holds = matches!(status(&mut engine, &[]).unwrap()["u"], Now::Holds(_));
        engine.keep_digests();
        (holds, files_read().into_iter().filter(|path| path.starts_with(scratch.path("out"))).count())
    };
    let old = SystemTime::now() - Duration::from_secs(60);
    for place in 0..MEMBERS {
        fs::File::options().append(true).open(scratch.path(&member(place))).unwrap().set_modified(old).unwrap();
    }
    sleep(Duration::from_millis(100));
    assert_eq!((look(&scratch), look(&scratch)), ((true, MEMBERS), (true, 0)));
    scratch.write(&member(5), "edited");
    assert_eq!(look(&scratch), (false, 1), "the edited file alone is read");
}

/// What a look at a directory keeps of a file of it is what a look at that file alone gives: a program stays a program.
#[test]
fn a_file_that_a_look_at_its_directory_kept_is_for_a_look_at_it_alone_what_it_is() {
    let scratch = Scratch::new();
    scratch.write("out/run.sh", "#!/bin/sh\n");
    scratch.write("out/plain.txt", "plain");
    fs::set_permissions(scratch.path("out/run.sh"), fs::Permissions::from_mode(0o755)).unwrap();
    // No program: only its group and others may run it.
    scratch.write("out/odd.txt", "odd");
    fs::set_permissions(scratch.path("out/odd.txt"), fs::Permissions::from_mode(0o655)).unwrap();
    let old = SystemTime::now() - Duration::from_secs(60);
    for name in ["out/run.sh", "out/plain.txt", "out/odd.txt"] {
        fs::File::options().append(true).open(scratch.path(name)).unwrap().set_modified(old).unwrap();
    }
    sleep(Duration::from_millis(100));
    let file = |name: &str| Question::File(name.to_owned());
    let alone = |name: &str| World::new(scratch.path("")).answer(&file(name));
    let expected = (alone("out/run.sh"), alone("out/plain.txt"), alone("out/odd.txt"));
    let world = World::new(scratch.path(""));
    let tree = world.answer(&Question::Tree("out".to_owned()));
    assert_eq!(world.seen().files.len(), 3, "the look at the directory kept each file");
    assert_eq!(tree, World::new(scratch.path("")).answer(&Question::Tree("out".to_owned())));
    let of_the_tree = |name: &str| world.answer(&file(name));
    assert_eq!((of_the_tree("out/run.sh"), of_the_tree("out/plain.txt"), of_the_tree("out/odd.txt")), expected);
}

/// What the kernel makes up has another content and no other time, so it is read each time, also where a link of the project
/// leads there.
#[test]
fn a_file_that_the_kernel_makes_up_is_read_each_time() {
    let _alone = READS.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    let name = "/proc/uptime";
    std::os::unix::fs::symlink(name, scratch.path("kernel")).unwrap();
    scratch.write("plain", "a");
    let world = World::new(scratch.path(""));
    let time = || fs::metadata(name).unwrap().modified().unwrap();
    let answers = || [file("kernel"), file(name), file("plain")].map(|question| world.answer(&question).unwrap());
    // The kernel can forget the file between two looks, and gives it a new time then.
    let has_kept_its_time = (0..50).any(|_| {
        let before = time();
        later();
        let first = answers();
        later();
        let second = answers();
        let is_same: Vec<_> = first.iter().zip(&second).map(|(first, second)| first == second).collect();
        assert_eq!(is_same, [false, false, true], "{first:?} {second:?}");
        time() == before
    });
    assert!(has_kept_its_time);
}

/// The newest record of this unit is complete.
fn is_complete(scratch: &Scratch, unit: &str) -> bool {
    scratch.store().records(unit)[0].complete == Complete::Yes
}

/// Without a wait, what was written right before has the time of the moment from which on a change counts. The record of a
/// unit that read it would then say that it changed while the unit ran, and the unit would run once more.
#[test]
fn what_was_written_right_before_a_run_is_no_change() {
    let scratch = Scratch::new();
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), |name| done(name, Vec::new()));
    for turn in 0..20 {
        let mut engine = scratch.engine(&mut plugin);
        engine.share_looks();
        scratch.write("in", &turn.to_string());
        engine.hold(&[unit("u")]).unwrap();
        engine.hear(Event::Ran(done("u", vec![Asked::Alone(file("in"))]))).unwrap();
        engine.finish_all().unwrap();
        drop(engine);
        assert!(is_complete(&scratch, "u"), "turn {turn}");
    }
}

/// The same for what the engine itself puts back in its place, for a unit that reads it next.
#[test]
fn what_the_engine_put_back_is_no_change_for_the_next_unit() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        if name == "p" {
            scratch.write("p.out", "made");
            return with_path(done(name, Vec::new()), "text", "p.out");
        }
        done(name, vec![Asked::Alone(file("in")), Asked::Alone(file("p.out"))])
    };
    let mut plugin = Closures::new(vec![unit("p"), needs("r", &["p"])], |_, asked| yes(asked), run);
    scratch.write("in", "first");
    scratch.drive(&mut plugin);
    for turn in 0..20 {
        fs::remove_file(scratch.path("p.out")).unwrap();
        scratch.write("in", &turn.to_string());
        let ends = scratch.drive(&mut plugin);
        assert!(matches!((&ends["p"], &ends["r"]), (End::Restored(_), End::Ran(..))), "{ends:?}");
        assert!(is_complete(&scratch, "r"), "turn {turn}");
    }
}
