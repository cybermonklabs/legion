//! A run in which nothing changed reads the newest records of a unit that a decision looks at, and not all that the store has.
//! An older one is read where those do not hold.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::{Asked, Question, Ran};
use incremental::store::read_later;
use std::cell::Cell;

/// A unit `u` that reads `in` and writes `out`. Gives how it ended, how many runs started, and how many records were read
/// after their files were taken in.
fn drive(scratch: &Scratch, starts: &Cell<usize>) -> (End, usize, u64) {
    std::thread::sleep(std::time::Duration::from_millis(30));
    let (before, read) = (starts.get(), read_later());
    let run = |name: &str| -> Ran {
        let run = starts.replace(starts.get() + 1);
        scratch.write("out", &format!("made by run {run}"));
        with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "out")
    };
    let answer = |_: Option<&str>, asked: &Question| yes(asked);
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    let end = scratch.drive(&mut plugin).remove("u").unwrap();
    (end, starts.get() - before, read_later() - read)
}

#[test]
fn a_run_in_which_nothing_changed_reads_the_newest_records_alone() {
    let (scratch, starts) = (Scratch::new(), Cell::new(0));
    for content in 0..40 {
        scratch.write("in", &format!("content {content}"));
        assert!(matches!(drive(&scratch, &starts).0, End::Ran(..)), "content {content}");
    }
    // A decision looks at 16 first, and at 4 older ones beside them.
    let (end, started, read) = drive(&scratch, &starts);
    assert_eq!((end, started), (KEPT, 0));
    assert!(read > 0 && read <= 16 + 4 + 2, "{read} of 40 were read");
    // Where none of those holds, the older one that does is read.
    scratch.write("in", "content 1");
    let (end, started, read) = drive(&scratch, &starts);
    assert_eq!((end, started, scratch.read("out")), (RESTORED, 0, "made by run 1".to_owned()));
    assert!(read > 0 && read <= 40, "{read} of 40 were read");
}
