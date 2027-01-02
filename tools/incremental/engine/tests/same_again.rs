//! A unit that writes a file that it was given anew with the text that was there, as a formatter or a state file does, comes to
//! rest in its second run. The first run that ends so leaves its record incomplete, so the next run starts the unit, and where that
//! one ends the same way its record is complete ([`incremental::reason::Gap::Changed`]). The same way is: the same files, holding at
//! the end of each run what they held at its start, the same text both times, nothing else missing, no run between, and nobody
//! who says that somebody else changed them.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::{Ended, Question, Ran, Why};
use incremental::world::digest;
use std::cell::Cell;
use std::fs;
use std::path::Path;
use std::sync::{Mutex, PoisonError};
use std::thread::sleep;
use std::time::{Duration, SystemTime};

/// The scenes count lines and wait for times, so they take turns.
static TURNS: Mutex<()> = Mutex::new(());
static TOLD: Mutex<Vec<String>> = Mutex::new(Vec::new());

/// The lines of rest said since the last call.
fn rests_said() -> Vec<String> {
    incremental::aside::tell_by(|text| TOLD.lock().unwrap().push(text.to_owned()));
    let told = std::mem::take(&mut *TOLD.lock().unwrap());
    told.into_iter().filter(|line| line.contains(" ran and hold")).collect()
}

/// Writes the file at this path anew with the bytes that it has: its time of a content change moves.
fn anew(path: &Path) {
    fs::write(path, fs::read(path).unwrap()).unwrap();
}

/// `u` declares these files, and run `n` of it (from 0) does what `does` says. Its output `out` holds what the first file held.
fn declaring<'a>(scratch: &'a Scratch, files: &'a [&'a str], does: &'a dyn Fn(usize) -> Ended) -> Closures<'a> {
    let count = Cell::new(0);
    let answer = move |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) => value(serde_json::json!({"asks": files.iter().map(|one| file(one)).collect::<Vec<_>>()})),
        _ => yes(asked),
    };
    let run = move |name: &str| {
        let number = count.replace(count.get() + 1);
        fs::write(scratch.path("out"), fs::read(scratch.path(files[0])).unwrap()).unwrap();
        let ended = does(number);
        Ran { ended, ..with_path(done(name, Vec::new()), "out", "out") }
    };
    Closures::new(vec![unit("u")], answer, run)
}

/// Each file with this text, a while back.
fn with(scratch: &Scratch, files: &[&str], text: &str) {
    files.iter().for_each(|one| scratch.write(one, text));
    sleep(Duration::from_millis(60));
}

/// One run, and a while after it.
fn drive(scratch: &Scratch, plugin: &mut Closures) -> End {
    let end = scratch.drive(plugin).remove("u").unwrap();
    sleep(Duration::from_millis(60));
    end
}

/// Whether the unit ran because its record says that files held again what they held before.
fn ran_again(end: &End) -> bool {
    ran_without(end, "incomplete/changed", "holds again what it held before")
}

/// A formatter writes its input anew with the same text; a unit writes its state into a new file and renames that over the old
/// one; a unit sets the write time of its input to now; a formatter writes two inputs anew. Each is kept from its third run on, and
/// the second says one line of it, which no later run says again.
#[test]
fn a_unit_that_writes_what_it_was_given_anew_with_the_same_text_comes_to_rest_in_its_second_run() {
    let _turn = TURNS.lock().unwrap_or_else(PoisonError::into_inner);
    let cases: [(&str, &[&str]); 4] =
        [("formatter", &["in"]), ("state file", &["state"]), ("write time", &["in"]), ("two files", &["a", "b"])];
    for (how, files) in cases {
        let scratch = Scratch::new();
        with(&scratch, files, "1\n");
        let does = |_: usize| {
            for name in files {
                let path = scratch.path(name);
                match how {
                    "state file" => {
                        fs::write(scratch.path("next"), fs::read(&path).unwrap()).unwrap();
                        fs::rename(scratch.path("next"), &path).unwrap();
                    }
                    "write time" => {
                        fs::File::options().write(true).open(&path).unwrap().set_modified(SystemTime::now()).unwrap()
                    }
                    _ => anew(&path),
                }
            }
            Ended::Done
        };
        let mut plugin = declaring(&scratch, files, &does);
        rests_said();
        let ends: Vec<End> = (0..4).map(|_| drive(&scratch, &mut plugin)).collect();
        println!("test note: {how}: {ends:?}");
        assert_eq!(ends[0], End::Ran(Why::NoRecord, None), "{how}");
        assert!(ran_again(&ends[1]), "{how}: the first run that ends so does not count: {ends:?}");
        assert_eq!(ends[2..], [KEPT, KEPT], "{how}: NEEDLESS START: {ends:?}");
        let names = files.join(" and ");
        let holds =
            if files.len() == 1 { "was written while u ran and holds" } else { "were written while u ran and hold" };
        assert_eq!(rests_said(), [format!("{names} {holds} the same again")], "{how}: once, in the second run");
    }
}

/// The formatter writes 2 over the 1 that it read, and somebody puts back 1 before the run ends: the file holds at the end what it
/// held at the start. The next run starts the formatter, which writes its 2 into the file, as a build from nothing does.
#[test]
fn a_formatter_whose_input_somebody_puts_back_while_it_runs_starts_again() {
    let _turn = TURNS.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    with(&scratch, &["in"], "1\n");
    let does = |number: usize| {
        scratch.write("in", "2\n");
        if number == 0 {
            scratch.write("in", "1\n");
        }
        Ended::Done
    };
    let mut plugin = declaring(&scratch, &["in"], &does);
    let first = drive(&scratch, &mut plugin);
    assert_eq!((first, scratch.read("in")), (End::Ran(Why::NoRecord, None), "1\n".to_owned()), "UNKNOWN");
    let second = drive(&scratch, &mut plugin);
    assert!(matches!(second, End::Ran(..)), "WRONG KEEP, kept on what somebody put back: {second:?}");
    assert_eq!(scratch.read("in"), "2\n");
}

/// Somebody writes the same text into `in` anew while `u` reads it, and changes it to other text between the two runs. Each run
/// ends with the text of its start, but not the same text: the second run is no second time, and the third starts the unit too.
#[test]
fn a_file_that_holds_other_text_in_the_second_run_starts_its_unit_again() {
    let _turn = TURNS.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    with(&scratch, &["in"], "1\n");
    let does = |number: usize| {
        if number < 2 {
            anew(&scratch.path("in"));
        }
        Ended::Done
    };
    let mut plugin = declaring(&scratch, &["in"], &does);
    let first = drive(&scratch, &mut plugin);
    with(&scratch, &["in"], "2\n");
    let ends = [first, drive(&scratch, &mut plugin), drive(&scratch, &mut plugin), drive(&scratch, &mut plugin)];
    assert!(matches!(ends[2], End::Ran(..)), "WRONG KEEP: kept where the two runs held other texts: {ends:?}");
    assert_eq!(ends[3], KEPT, "{ends:?}");
}

/// `u` declares `a` and `b`, writes `a` anew in its first run and `b` in the others. The second run is no second time for `b`, so
/// the third starts the unit, and the fourth keeps it.
#[test]
fn a_unit_that_writes_another_file_anew_in_its_second_run_starts_again() {
    let _turn = TURNS.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    with(&scratch, &["a", "b"], "1\n");
    let does = |number: usize| {
        anew(&scratch.path(if number == 0 { "a" } else { "b" }));
        Ended::Done
    };
    let mut plugin = declaring(&scratch, &["a", "b"], &does);
    let ends: Vec<End> = (0..4).map(|_| drive(&scratch, &mut plugin)).collect();
    assert!(ran_again(&ends[1]) && ran_again(&ends[2]), "WRONG KEEP: kept where another file changed: {ends:?}");
    assert_eq!(ends[3], KEPT, "{ends:?}");
}

/// Between the two runs that write `in` anew with the same text is one that wrote it so too and then failed, or one that was ended
/// after it wrote `in` and left no record, of which only that write is left. The run after it is no second time.
#[test]
fn a_run_that_failed_or_was_ended_between_the_two_is_no_first_time() {
    let _turn = TURNS.lock().unwrap_or_else(PoisonError::into_inner);
    for between in ["failed", "ended"] {
        let scratch = Scratch::new();
        with(&scratch, &["in"], "1\n");
        let does = |number: usize| {
            anew(&scratch.path("in"));
            if between == "failed" && number == 1 { Ended::Failed } else { Ended::Done }
        };
        let mut plugin = declaring(&scratch, &["in"], &does);
        rests_said();
        let mut ends = vec![drive(&scratch, &mut plugin)];
        if between == "failed" {
            ends.push(drive(&scratch, &mut plugin));
            assert!(matches!(ends[1], End::Failed(..)), "UNKNOWN: {ends:?}");
        } else {
            anew(&scratch.path("in"));
            sleep(Duration::from_millis(60));
        }
        let first = drive(&scratch, &mut plugin);
        let none = rests_said();
        let after = [first, drive(&scratch, &mut plugin), drive(&scratch, &mut plugin)];
        println!("test note: {between}: {ends:?}, then {after:?}");
        assert_eq!(none, Vec::<String>::new(), "{between}: no run before the last two rests");
        assert!(matches!(after[0], End::Ran(..)), "{between}: {after:?}");
        assert!(ran_again(&after[1]), "{between}: WRONG KEEP: the run after it counted as the second: {after:?}");
        assert_eq!(after[2], KEPT, "{between}: {after:?}");
    }
}

/// While `u` runs, somebody writes `B` into `in`, `u` reads that, and somebody puts back `A` before the end, in both runs. Where the
/// run says by its digest what it got, its record holds `B` for `in`, which holds `A`, so the unit starts again. Where it says
/// nothing, nobody can tell this from a unit that writes `A` anew itself: the unit is kept with what it made of `B`. That wrong
/// keep is left, and the README names it; a host that compares the end alone has it too.
#[test]
fn a_unit_that_read_other_text_in_between_is_kept_only_where_its_run_does_not_say_what_it_got() {
    let _turn = TURNS.lock().unwrap_or_else(PoisonError::into_inner);
    for says in [true, false] {
        let scratch = Scratch::new();
        with(&scratch, &["in"], "A");
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Asks(_) => value(serde_json::json!({"asks": [file("in")]})),
            _ => yes(asked),
        };
        let run = |name: &str| {
            let read = if scratch.read("in") == "A" {
                scratch.write("in", "B");
                let read = scratch.read("in");
                scratch.write("in", "A");
                read
            } else {
                scratch.read("in")
            };
            scratch.write("out", &read);
            let said = if says { vec![got(file("in"), &digest(read.as_bytes()))] } else { Vec::new() };
            with_path(done(name, said), "out", "out")
        };
        let mut plugin = Closures::new(vec![unit("u")], answer, run);
        let ends = [drive(&scratch, &mut plugin), drive(&scratch, &mut plugin), drive(&scratch, &mut plugin)];
        println!("test note: says {says}: {ends:?}");
        assert_eq!((scratch.read("in"), scratch.read("out")), ("A".to_owned(), "B".to_owned()), "UNKNOWN");
        if says {
            assert!(matches!(ends[2], End::Ran(..)), "WRONG KEEP: the run said that it got B: {ends:?}");
        } else {
            assert_eq!(
                ends[2], KEPT,
                "the wrong keep that is left: out holds B, and a build from nothing makes A: {ends:?}"
            );
        }
    }
}
