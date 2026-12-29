//! What a status says of a unit that reads where another unit writes, which nothing orders before it: it waits, since the
//! run decides it before that one writes there, or after.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{Now, drive, status};
use incremental::message::{Asked, Question};
use std::collections::BTreeMap;
use std::fs;

/// `make` copies `in` to `made.txt`. `use` needs `first` alone, and its param is what `made.txt` holds, empty where it is
/// not there: the plug-in reads it and says that its answer rests on that file, and the run of `use` asks nothing about it
/// itself.
fn reader_by_its_param(scratch: &Scratch) -> Closures<'_> {
    let param = || own("param", "use");
    let made = || fs::read_to_string(scratch.path("made.txt")).unwrap_or_default();
    let run = move |name: &str| match name {
        "make" => {
            scratch.write("made.txt", &scratch.read("in"));
            with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "made.txt")
        }
        "use" => {
            let text = made();
            scratch.write("use.txt", &format!("used {text}"));
            with_path(done(name, vec![got(param(), &text)]), "text", "use.txt")
        }
        _ => done(name, Vec::new()),
    };
    let answer = move |_: Option<&str>, asked: &Question| match asked {
        _ if *asked == param() => layer(&made(), &[file("made.txt")]),
        _ => yes(asked),
    };
    Closures::new(vec![unit("make"), unit("first"), needs("use", &["first"])], answer, run)
}

#[test]
fn a_unit_that_read_a_path_that_is_not_there_waits_for_a_unit_that_never_ran() {
    let scratch = Scratch::new();
    let mut plugin = reader_by_its_param(&scratch);
    scratch.write("in", "1");
    // `use` and what it needs run alone: `make` has no result, and nobody knows where it writes.
    let ends = drive(&mut scratch.engine(&mut plugin), &["use".to_owned()], 4).unwrap();
    assert!(!ends.contains_key("make"), "{ends:?}");
    let said: BTreeMap<String, Now> = status(&mut scratch.engine(&mut plugin), &[]).unwrap();
    assert!(matches!(said["make"], Now::Runs(_)), "{said:?}");
    assert_eq!(said["use"], Now::Waits("make".to_owned()), "{said:?}");
    // Where `made.txt` is there, a unit that never ran can still write it, but nobody can say so: it holds.
    scratch.write("made.txt", "");
    let said: BTreeMap<String, Now> = status(&mut scratch.engine(&mut plugin), &[]).unwrap();
    assert!(matches!(said["use"], Now::Holds(_)), "{said:?}");
}

#[test]
fn a_unit_that_reads_where_a_unit_that_runs_writes_waits_for_it() {
    let scratch = Scratch::new();
    let mut plugin = reader_by_its_param(&scratch);
    scratch.write("in", "1");
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("in", "2");
    let said: BTreeMap<String, Now> = status(&mut scratch.engine(&mut plugin), &[]).unwrap();
    assert!(matches!(said["make"], Now::Runs(_)), "{said:?}");
    assert!(matches!(said["first"], Now::Holds(_)), "{said:?}");
    assert_eq!(said["use"], Now::Waits("make".to_owned()), "{said:?}");
    // Here the run decides `use` before `make` writes `made.txt`, and keeps it on what it read before; the next run runs
    // it. A run that decides it after `make` wrote runs it at once, as one does where the load of the project read
    // `made.txt` and the units are decided again: what it does turns on the order, and so the status can't say.
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends["use"], KEPT, "{ends:?}");
    let next = scratch.drive(&mut plugin);
    assert!(ran_for(&next["use"], &own("param", "use")), "{next:?}");
    assert_eq!(scratch.read("use.txt"), "used 2");
}

#[test]
fn where_nothing_runs_a_reader_holds() {
    let scratch = Scratch::new();
    let mut plugin = reader_by_its_param(&scratch);
    scratch.write("in", "1");
    runs_then_keeps(&scratch, &mut plugin);
    let said: BTreeMap<String, Now> = status(&mut scratch.engine(&mut plugin), &[]).unwrap();
    assert!(said.values().all(|is| matches!(is, Now::Holds(_))), "{said:?}");
    let ends = scratch.drive(&mut plugin);
    assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
}
