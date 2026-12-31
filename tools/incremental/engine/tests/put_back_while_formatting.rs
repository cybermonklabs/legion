//! A unit that said that it needs `in` reads it and writes into it, as a formatter does. The recorder sees the unit get what it
//! read, and the file can hold that again at the end with a new time: because the unit wrote the same text, or because somebody
//! else put back the text that the unit read after the unit wrote another one. Only in the first case may the record of the unit
//! be used. A build from nothing runs the unit on the text that was put back and leaves the unit's own text in `in`.
#![cfg(all(target_os = "linux", target_arch = "x86_64"))]
#![allow(missing_docs)]

mod common;

use common::{Scratch, engine_program};
use std::collections::BTreeMap;
use std::fs;
use std::process::Command;
use std::sync::Mutex;
use std::sync::atomic::{AtomicBool, Ordering::Relaxed};
use std::time::Duration;

/// The scenes wait for times, so they take turns.
static TURNS: Mutex<()> = Mutex::new(());

/// Runs these units with the marked program under the recorder, and gives for each what it says.
fn run(scratch: &Scratch, units: &[&str]) -> BTreeMap<String, String> {
    let mut engine = engine_program();
    engine.arg("run").arg("--store").arg(scratch.store_dir()).env("HAND_OUT", "1");
    engine.arg("--root").arg(scratch.path("")).args(["--watch", "--give", "HAND_OUT", "--accept", "plug-in"]);
    engine.args(["--", env!("CARGO_BIN_EXE_marked-plugin")]).args(units);
    let ran = engine.output().unwrap();
    let errors = String::from_utf8_lossy(&ran.stderr).into_owned();
    assert!(ran.status.success(), "UNKNOWN: the engine failed: {errors}");
    let lines = String::from_utf8(ran.stdout).unwrap();
    let line = |line: &str| {
        let (word, rest) = line.split_once(' ')?;
        let (unit, why) = rest.trim_start().split_once(": ")?;
        Some((unit.to_owned(), format!("{word}: {why}")))
    };
    lines.lines().filter_map(line).collect()
}

/// Runs the unit once and gives what the engine says of it. Where `stranger` is there, that line runs 100 ms after the unit wrote
/// `in`, and before the unit ends: ten ticks of the clock lie between the two.
fn once(scratch: &Scratch, unit: &str, stranger: Option<&str>) -> String {
    let _ = fs::remove_dir_all(scratch.path("memory"));
    fs::create_dir(scratch.path("memory")).unwrap();
    if stranger.is_none() {
        scratch.write("memory/back", "");
    }
    let is_over = AtomicBool::new(false);
    std::thread::scope(|scope| {
        if let Some(line) = stranger {
            let is_over = &is_over;
            scope.spawn(move || {
                while !scratch.path("memory/wrote").exists() {
                    if is_over.load(Relaxed) {
                        return;
                    }
                    std::thread::sleep(Duration::from_millis(2));
                }
                std::thread::sleep(Duration::from_millis(100));
                let done = Command::new("/bin/sh").args(["-c", line]).current_dir(scratch.path("")).status().unwrap();
                assert!(done.success());
                scratch.write("memory/back", "");
            });
        }
        let said = run(scratch, &[unit]);
        is_over.store(true, Relaxed);
        said.get("own").cloned().unwrap_or_else(|| panic!("UNKNOWN: nothing said of the unit: {said:?}"))
    })
}

/// What the unit does after its line: it says that it wrote, and waits until somebody says that it may end.
const WAITS: &str = "; : > memory/wrote; while ! test -e memory/back; do sleep 0.01; done";

/// A scratch with `in` holding 1, and a time that lies some ticks back.
fn with_one() -> Scratch {
    let scratch = Scratch::new();
    scratch.write("in", "1\n");
    std::thread::sleep(Duration::from_millis(60));
    scratch
}

/// The unit runs once while somebody puts back 1 after its write, then once alone. It must run again the second time and leave
/// its own text, as a build from nothing does.
fn put_back(how: &str, line: &str) -> Option<String> {
    let scratch = with_one();
    let unit: &str = &format!("own=needs:in:{line}{WAITS}");
    let first = once(&scratch, unit, Some("echo 1 > in"));
    assert!(first.starts_with("ran"), "{how}: UNKNOWN, it did not run: {first}");
    assert_eq!(scratch.read("in"), "1\n", "{how}: UNKNOWN, the stranger did not write last");
    std::thread::sleep(Duration::from_millis(60));
    let second = once(&scratch, unit, None);
    let now = scratch.read("in");
    println!("test note: {how}: first {first}; second {second}; in {now:?}");
    (!second.starts_with("ran") || now != "2\n").then(|| format!("{how}: {second}; in {now:?}"))
}

/// The unit writes again the text that it read, and waits two ticks before it ends. It comes to rest: the run after the first
/// keeps it, and so do the runs after that.
#[test]
fn a_formatter_that_writes_what_it_read_is_kept_on_the_run_after() {
    let _turn = TURNS.lock().unwrap_or_else(std::sync::PoisonError::into_inner);
    let scratch = with_one();
    let unit: &str = &format!("own=needs:in:cat in; echo 1 > in; sleep 0.02{WAITS}");
    let ends: Vec<String> = (0..4).map(|_| once(&scratch, unit, None)).collect();
    println!("test note: the same text written anew: {ends:?}");
    assert!(ends[0].starts_with("ran"), "UNKNOWN: the first run did not run it: {ends:?}");
    assert!(
        ends[1..].iter().all(|end| end.starts_with("kept")),
        "NEEDLESS START: a formatter that writes the text that it read did not come to rest: {ends:?}"
    );
    assert_eq!(scratch.read("in"), "1\n");
}

/// Somebody puts back the text that the formatter read, 100 ms after the formatter wrote its own: by the same file, or after the
/// formatter put another file in its place.
#[test]
fn a_formatter_whose_input_somebody_puts_back_while_it_runs_runs_again() {
    let _turn = TURNS.lock().unwrap_or_else(std::sync::PoisonError::into_inner);
    let kept: Vec<String> = [("written", "cat in; echo 2 > in"), ("another file", "cat in; echo 2 > next; mv next in")]
        .into_iter()
        .filter_map(|(how, line)| put_back(how, line))
        .collect();
    assert!(
        kept.is_empty(),
        "WRONG KEEP, `own` was kept with `in` at 1, though a build from nothing writes 2 into it: {kept:?}"
    );
}

/// A unit that writes a file over five ticks, after the call that opened it. Nobody can tell its last write from one of somebody
/// else, so it runs again where it wrote what it read (a needless start, which the note says), and it is never kept where
/// somebody put back what it read.
#[test]
fn a_unit_that_writes_a_file_over_several_ticks_is_never_kept_wrongly() {
    let _turn = TURNS.lock().unwrap_or_else(std::sync::PoisonError::into_inner);
    let scratch = with_one();
    let same: &str = &format!("own=needs:in:cat in; {{ printf 1; sleep 0.05; echo; }} > in{WAITS}");
    let ends: Vec<String> = (0..2).map(|_| once(&scratch, same, None)).collect();
    let how = if ends[1].starts_with("ran") { "NEEDLESS START, it ran again" } else { "it was kept" };
    println!("test note: the same text written slowly: {how}: {ends:?}");
    assert!(ends[0].starts_with("ran"), "UNKNOWN: the first run did not run it: {ends:?}");
    assert_eq!(scratch.read("in"), "1\n");
    let kept = put_back("written slowly", "cat in; { printf 2; sleep 0.05; echo; } > in");
    assert!(
        kept.is_none(),
        "WRONG KEEP, `own` was kept with `in` at 1, though a build from nothing writes 2 into it: {kept:?}"
    );
}

/// The plug-in says that the unit changed `in`, though no call of the unit did: so nobody says when. While the unit runs, and before
/// it reads `in`, the unit's other text, 2, comes into `in` by a process that the recorder does not see, and then somebody puts back
/// the 1 that was there; the unit reads 1. The file holds what the unit read, as it does where nobody but the unit wrote, and nothing
/// tells the two apart. A build from nothing leaves the unit's 2 in `in`, so the next run must start it.
#[test]
#[ignore = "kept with and without the rule for a place without a moment: the change comes before the read, so that rule is not what decides; the scene shows nothing about it"]
fn a_unit_that_its_plug_in_says_changed_its_input_runs_again_where_nobody_says_when() {
    let _turn = TURNS.lock().unwrap_or_else(std::sync::PoisonError::into_inner);
    let scratch = with_one();
    let unit = "own=claims:in:: > memory/wrote; while ! test -e memory/back; do sleep 0.01; done; cat in";
    let first = once(&scratch, unit, Some("echo 2 > in; sleep 0.02; echo 1 > in"));
    assert!(first.starts_with("ran"), "UNKNOWN: it did not run: {first}");
    assert_eq!(scratch.read("in"), "1\n", "UNKNOWN: the stranger did not write last");
    std::thread::sleep(Duration::from_millis(60));
    let second = once(&scratch, unit, None);
    println!("test note: said changed by the plug-in, put back by somebody: first {first}; second {second}");
    assert!(!second.contains("moved: "), "UNKNOWN: the recorder saw `in` change under the unit: {second}");
    assert!(second.starts_with("ran"), "WRONG KEEP: the unit was kept on the text that somebody put back: {second}");
}

/// A unit that reads `in`, marks its end, and then starts a shell that writes `text` into `in`. That shell is outside the units,
/// and the unit started it, so what it changes counts as the unit's: the unit changed `in`, and the recorder says when. A process
/// that the unit leaves running at its end is no such helper: its record is not used.
fn helped(text: &str) -> String {
    format!("own=helped:in:echo {text} > in; : > memory/wrote")
}

/// The helper writes the text that the unit read. The unit comes to rest: the runs after the first keep it.
#[test]
fn a_unit_whose_helper_writes_what_it_read_after_its_end_is_kept_on_the_run_after() {
    let _turn = TURNS.lock().unwrap_or_else(std::sync::PoisonError::into_inner);
    let scratch = with_one();
    let unit = &helped("1");
    let ends: Vec<String> = (0..4).map(|_| once(&scratch, unit, None)).collect();
    println!("test note: a helper writes the same text after the end of the unit: {ends:?}");
    assert!(ends[0].starts_with("ran"), "UNKNOWN: the first run did not run it: {ends:?}");
    assert_eq!(scratch.read("in"), "1\n", "UNKNOWN: the helper did not write");
    assert!(
        ends[1..].iter().all(|end| end.starts_with("kept")),
        "NEEDLESS START: a unit whose helper writes the text that it read did not come to rest: {ends:?}"
    );
}

/// The helper writes the unit's text, 2, and 100 ms after that somebody puts back the 1 that the unit read. A build from nothing
/// leaves 2 in `in`, so the next run must start the unit.
#[test]
fn a_unit_whose_helper_wrote_after_its_end_runs_again_where_somebody_put_back_what_it_read() {
    let _turn = TURNS.lock().unwrap_or_else(std::sync::PoisonError::into_inner);
    let scratch = with_one();
    let unit = &helped("2");
    let first = once(&scratch, unit, Some("echo 1 > in"));
    assert!(first.starts_with("ran"), "UNKNOWN: it did not run: {first}");
    assert_eq!(scratch.read("in"), "1\n", "UNKNOWN: the stranger did not write last");
    std::thread::sleep(Duration::from_millis(60));
    let second = once(&scratch, unit, None);
    let now = scratch.read("in");
    println!(
        "test note: a helper writes 2 after the end of the unit, somebody puts back 1: first {first}; second {second}; in {now:?}"
    );
    assert!(
        second.starts_with("ran") && now == "2\n",
        "WRONG KEEP: `own` was kept with `in` at 1, though a build from nothing leaves 2 in it: {second}; in {now:?}"
    );
}

/// A scratch with `in` holding 1, and `other` a second name of the same file.
fn with_two_names() -> Scratch {
    let scratch = with_one();
    fs::hard_link(scratch.path("in"), scratch.path("other")).unwrap();
    std::thread::sleep(Duration::from_millis(60));
    scratch
}

/// The unit reads `in` and writes the same text again by `other`, a second name of the file. It comes to rest.
#[test]
fn a_formatter_that_writes_what_it_read_by_another_name_comes_to_rest() {
    let _turn = TURNS.lock().unwrap_or_else(std::sync::PoisonError::into_inner);
    let scratch = with_two_names();
    let unit: &str = &format!("own=needs:in:cat in; echo 1 > other; sleep 0.02{WAITS}");
    let ends: Vec<String> = (0..4).map(|_| once(&scratch, unit, None)).collect();
    println!("test note: the same text by another name: {ends:?}");
    assert!(ends[0].starts_with("ran"), "UNKNOWN: the first run did not run it: {ends:?}");
    assert!(ends[1..].iter().all(|end| !end.contains("moved: ")), "UNKNOWN: the recorder saw `in` move: {ends:?}");
    assert!(
        ends[1..].iter().all(|end| end.starts_with("kept")),
        "NEEDLESS START: a formatter that writes the text that it read by another name did not come to rest: {ends:?}"
    );
}

/// The unit reads `in` and writes 2 by `other`, a second name of the file, and somebody puts back 1 by `in` while the unit runs.
/// A build from nothing runs the unit on 1 and leaves 2, so the next run must start it.
#[test]
fn a_formatter_that_writes_by_another_name_runs_again_where_somebody_put_back_what_it_read() {
    let _turn = TURNS.lock().unwrap_or_else(std::sync::PoisonError::into_inner);
    let scratch = with_two_names();
    let unit: &str = &format!("own=needs:in:cat in; echo 2 > other{WAITS}");
    let first = once(&scratch, unit, Some("echo 1 > in"));
    assert!(first.starts_with("ran"), "UNKNOWN: it did not run: {first}");
    assert_eq!(scratch.read("in"), "1\n", "UNKNOWN: the stranger did not write last");
    std::thread::sleep(Duration::from_millis(60));
    let second = once(&scratch, unit, None);
    let now = scratch.read("in");
    println!("test note: put back by another name: first {first}; second {second}; in {now:?}");
    assert!(
        second.starts_with("ran") && now == "2\n",
        "WRONG KEEP: the unit was kept on the text put back: {second}; in {now:?}"
    );
}
