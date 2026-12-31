//! What the engine does with a unit that ended while its request is still open. Its record is made soon after its line, so a run
//! that is killed keeps it. One whose record needs more than that line waits for it.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::engine::Engine;
use incremental::message::{Asked, Asks, Complete, Full, Given, Own, Part, Question, Ran, Unit, Verdict, Why};
use incremental::plugin::Event;
use incremental::world::World;
use serde_json::json;
use std::cell::Cell;
use std::process::Stdio;
use std::thread::sleep;
use std::time::{Duration, Instant};

/// Each unit may be kept, and nothing is known of it before it runs. The plug-in says that this can't change: without that word
/// the engine asks once more after the run, and every unit waits until its request is done.
fn says(question: &Question) -> Given {
    match question {
        Question::Asks(_) => {
            Given::Full(Full { value: Some(json!(Asks::default())), complete: Complete::Yes, ..full() })
        }
        _ => yes(question),
    }
}

/// Gives these units out in one request, of which each test says the lines itself.
fn begin(engine: &mut Engine, units: &[Unit]) -> u64 {
    engine.hold(units).unwrap();
    engine.start(units.iter().map(|unit| (unit.unit.clone(), Why::NoRecord)).collect()).unwrap()
}

/// Waits until a change has another time than all before it.
fn later() {
    sleep(Duration::from_millis(30));
}

/// Has the engine write what it can write now, once it is time for that.
fn write(engine: &mut Engine) {
    if let Some(by) = engine.write_by() {
        sleep(by.saturating_duration_since(Instant::now()));
    }
    engine.flush().unwrap();
}

/// Whether the last record of a unit may be used. `None` where it has none.
fn record(scratch: &Scratch, unit: &str) -> Option<bool> {
    scratch.store().records(unit).first().map(|record| record.complete == Complete::Yes)
}

/// The plug-in runs `a`, `b` and `stuck` in one request, and the engine is killed while `stuck` still runs.
#[test]
fn a_run_that_is_killed_keeps_what_had_ended_in_a_request_that_was_open() {
    let scratch = Scratch::new();
    let engine = || {
        let mut engine = engine_program();
        engine.arg("run").arg("--store").arg(scratch.store_dir()).arg("--root").arg(scratch.path(""));
        let greeting = r#"{"speaks": 3, "name": "program", "version": "1"}"#;
        engine.args(["--", env!("CARGO_BIN_EXE_test-plugin"), "stuck", greeting]);
        engine
    };
    let mut killed = engine().stdout(Stdio::null()).spawn().unwrap();
    let until = Instant::now() + Duration::from_secs(10);
    while record(&scratch, "b").is_none() && Instant::now() < until {
        sleep(Duration::from_millis(10));
    }
    killed.kill().unwrap();
    killed.wait().unwrap();
    scratch.write("go", "");
    let again = engine().output().unwrap();
    let said = String::from_utf8(again.stdout).unwrap();
    let mut said: Vec<(&str, &str)> = said.lines().filter_map(|line| line.split_once(':')?.0.split_once(' ')).collect();
    said.iter_mut().for_each(|(_, unit)| *unit = unit.trim());
    said.sort_unstable();
    assert_eq!(said, [("kept", "a"), ("kept", "b"), ("ran", "stuck")], "{}", String::from_utf8_lossy(&again.stderr));
}

/// What the plug-in says during the run comes before the record that rests on it, also where it says it after the unit's line.
#[test]
fn a_unit_waits_for_the_lines_that_its_own_line_names() {
    let shares = |mut ran: Ran| {
        ran.shared.push("process".to_owned());
        ran
    };
    let in_part = |mut ran: Ran| {
        let (files, asked) = (vec!["lib".to_owned()], vec![Asked::Fact(0)]);
        ran.parts.push(Part { files, asked, start: false, after: Vec::new(), by: Vec::new(), unless: Vec::new() });
        ran
    };
    for (what, ran, is_shared) in [
        ("a shared list", shares(done("a", Vec::new())), true),
        ("a fact", done("a", vec![Asked::Fact(0)]), false),
        ("a fact for a part", in_part(done("a", Vec::new())), false),
    ] {
        let scratch = Scratch::new();
        scratch.write("in", "1");
        let mut plugin = Closures::new(Vec::new(), |_, asked| says(asked), |unit| done(unit, Vec::new()));
        {
            let mut engine = scratch.engine(&mut plugin);
            let id = begin(&mut engine, &[unit("a"), unit("b"), unit("c")]);
            engine.hear(Event::Ran(ran)).unwrap();
            engine.hear(Event::Ran(done("b", Vec::new()))).unwrap();
            write(&mut engine);
            assert_eq!((record(&scratch, "a"), record(&scratch, "b")), (None, Some(true)), "{what} is not there yet");
            let answer = World::new(scratch.path("")).answer(&file("in")).unwrap();
            let said = vec![Asked::Got(file("in"), answer)];
            let line = if is_shared { Event::Shared("process".to_owned(), said) } else { Event::Facts(said) };
            engine.hear(line).unwrap();
            write(&mut engine);
            assert_eq!(record(&scratch, "a"), Some(true), "{what} is there");
            engine.hear(Event::Ran(done("c", Vec::new()))).unwrap();
            engine.hear(Event::Done(id)).unwrap();
            engine.close().unwrap();
            assert_eq!(scratch.store().records("a").len(), 1, "{what}: it has one record");
        }
        later();
        scratch.write("in", "2");
        let verdict = scratch.engine(&mut plugin).hold(&[unit("a")]).unwrap();
        let is_changed =
            matches!(&verdict[..], [Verdict::Run(Why::Changed { question, .. })] if *question == file("in"));
        assert!(is_changed, "its record has {what}: {verdict:?}");
    }
}

/// The plug-in is asked nothing while a request is open. What it said of `a` before the run is found again by the answer that
/// the engine keeps, or by asking once the request is done, and then the answer can be another one.
#[test]
fn a_unit_of_which_only_the_plug_in_knows_more_waits_until_its_request_is_done() {
    for (what, is_kept, is_changed) in [
        ("the engine keeps the answers", true, false),
        ("only the plug-in has them", false, false),
        ("only the plug-in has them, and one is another now", false, true),
    ] {
        let scratch = Scratch::new();
        scratch.write("in", "1");
        let (now, asked) = (Cell::new("1"), Cell::new(0));
        let rests_on = || if is_kept { vec![file("in")] } else { Vec::new() };
        let complete = || if is_kept { Complete::Yes } else { Complete::Unsaid };
        let answer = |_: Option<&str>, question: &Question| {
            asked.set(asked.get() + 1);
            let one = |full: Full| Given::Full(Full { rests_on: rests_on(), complete: complete(), ..full });
            match question {
                Question::Asks(_) => {
                    let asks = Asks { asks: vec![own("k", "v")], complete: Complete::Unsaid };
                    one(Full { value: Some(json!(asks)), ..full() })
                }
                Question::Own(..) if is_kept => layer(now.get(), &rests_on()),
                Question::Own(..) => found(now.get()),
                _ => yes(question),
            }
        };
        let mut plugin = Closures::new(Vec::new(), answer, |unit| done(unit, Vec::new()));
        let mut engine = scratch.engine(&mut plugin);
        let id = begin(&mut engine, &[unit("a"), unit("b")]);
        let before = asked.get();
        engine.hear(Event::Ran(done("a", vec![got(own("k", "v"), "1")]))).unwrap();
        write(&mut engine);
        assert_eq!(asked.get(), before, "{what}: nothing is asked while the request is open");
        assert_eq!(record(&scratch, "a"), is_kept.then_some(true), "{what}");
        if is_changed {
            now.set("2");
        }
        engine.hear(Event::Ran(done("b", vec![got(own("k", "v"), "1")]))).unwrap();
        engine.hear(Event::Done(id)).unwrap();
        engine.close().unwrap();
        assert_eq!(asked.get() > before, !is_kept, "{what}");
        assert_eq!(record(&scratch, "a"), Some(!is_changed), "{what}");
    }
}

/// The records of units with a standpoint are written with an answer for all, which only the plug-in has.
#[test]
fn a_unit_with_a_standpoint_waits_until_its_request_is_done() {
    let scratch = Scratch::new();
    let asked = Cell::new(0);
    let answer = |_: Option<&str>, question: &Question| {
        asked.set(asked.get() + 1);
        if matches!(question, Question::Own(..)) { layer("the same", &[Question::Made(())]) } else { says(question) }
    };
    let mut plugin = Closures::new(Vec::new(), answer, |unit| done(unit, Vec::new()));
    let mut engine = scratch.engine(&mut plugin);
    let sees = |unit: &str| Unit { standpoint: Some(own("view", "A")), ..asker(unit, "A") };
    let id = begin(&mut engine, &[sees("a"), sees("b")]);
    let before = asked.get();
    engine.hear(Event::Ran(done("a", Vec::new()))).unwrap();
    assert!(engine.write_by().is_none(), "nothing can be done for it");
    write(&mut engine);
    assert_eq!((asked.get(), record(&scratch, "a")), (before, None));
    engine.hear(Event::Ran(done("b", Vec::new()))).unwrap();
    engine.hear(Event::Done(id)).unwrap();
    assert!(
        engine.write_by().unwrap() > Instant::now() + Duration::from_secs(30),
        "the plug-in is asked once a minute"
    );
    engine.close().unwrap();
    assert_eq!(record(&scratch, "a"), Some(true));
}

/// `a` changed `x` and looked at it again. That `b` changed it too meanwhile shows only when `b` ends, and a run that is
/// killed before that never hears it. `c` changed `x` too and did not look, so nothing that `b` does matters to it.
#[test]
fn a_unit_that_looked_again_at_what_it_had_changed_waits_until_its_request_is_done() {
    let scratch = Scratch::new();
    let mut plugin = Closures::new(Vec::new(), |_, asked| says(asked), |unit| done(unit, Vec::new()));
    let mut engine = scratch.engine(&mut plugin);
    let id = begin(&mut engine, &[unit("a"), unit("b"), unit("c")]);
    let changes = |unit: &str, seen: &[&str]| {
        let seen = seen.iter().map(|path| (*path).to_owned()).collect();
        let own = Own { changed: vec!["x".to_owned()], seen, ..Own::default() };
        Event::Ran(Ran { own: Some(Box::new(own)), ..done(unit, Vec::new()) })
    };
    engine.hear(changes("a", &["x"])).unwrap();
    engine.hear(changes("c", &[])).unwrap();
    write(&mut engine);
    assert_eq!((record(&scratch, "a"), record(&scratch, "c")), (None, Some(true)));
    engine.hear(changes("b", &[])).unwrap();
    engine.hear(Event::Done(id)).unwrap();
    engine.close().unwrap();
    assert_eq!((record(&scratch, "a"), record(&scratch, "c")), (Some(false), Some(true)));
}

/// `kept` has a record by which it holds. Its input is edited after the record of `a` is made and before the request is done.
/// What is decided then counts the edit, though no other unit ended since the engine looked for the record of `a`.
#[test]
fn an_edit_after_an_early_record_counts_once_the_request_is_done() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let run = |unit: &str| done(unit, vec![Asked::Alone(file("in"))]);
    let mut plugin = Closures::new(vec![unit("kept")], |_, asked| says(asked), run);
    scratch.drive(&mut plugin);
    later();
    let mut engine = scratch.engine(&mut plugin);
    engine.share_looks();
    let id = begin(&mut engine, &[unit("a")]);
    engine.hear(Event::Ran(run("a"))).unwrap();
    write(&mut engine);
    assert_eq!(record(&scratch, "a"), Some(true));
    scratch.write("in", "2");
    engine.hear(Event::Done(id)).unwrap();
    let verdict = engine.hold(&[unit("kept")]).unwrap();
    assert!(matches!(verdict[..], [Verdict::Run(Why::Changed { .. })]), "{verdict:?}");
}

/// The second line of a unit is an error also where its record is made already, and a time limit takes no record back.
#[test]
fn a_unit_with_an_early_record_ended_once_and_for_all() {
    let scratch = Scratch::new();
    let mut plugin = Closures::new(Vec::new(), |_, asked| says(asked), |unit| done(unit, Vec::new()));
    let mut engine = scratch.engine(&mut plugin);
    begin(&mut engine, &[unit("a"), unit("b")]);
    let ended = || Event::Ran(done("a", Vec::new()));
    engine.hear(ended()).unwrap();
    write(&mut engine);
    assert!(engine.hear(ended()).is_err());
    assert_eq!(engine.abandon().unwrap(), ["b"]);
    engine.close().unwrap();
    assert_eq!(record(&scratch, "a"), Some(true));
}
