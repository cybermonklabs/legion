//! The store reads each output file whole as it keeps it. Where the file has not changed since its unit's line came, that read
//! is one of the file's stamp, and the run after it reads none of its outputs again.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::world::files_read;
use std::fs;
use std::sync::Mutex;

/// The list of files read is one for the process: the tests of this file take turns.
static ONE_AT_A_TIME: Mutex<()> = Mutex::new(());

#[test]
fn the_run_after_the_one_that_kept_an_output_does_not_read_it() {
    let _turn = ONE_AT_A_TIME.lock().unwrap_or_else(std::sync::PoisonError::into_inner);
    let scratch = Scratch::new();
    let run = |name: &str| {
        let mut bytes = vec![b'x'; 1 << 20];
        bytes[0] = b'y';
        fs::write(scratch.path("out.bin"), bytes).unwrap();
        with_path(done(name, Vec::new()), "out", "out.bin")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    let of_this = || files_read().into_iter().filter(|path| *path == scratch.path("out.bin")).count();
    of_this();
    scratch.drive(&mut plugin);
    assert!(of_this() > 0, "the control: the run that kept it read it");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    assert_eq!(of_this(), 0, "the run after it read the output again");
}

/// The control of the rule: a file that changed after the line is read again, also where its size and time of a modification
/// are as they were, and what the unit made comes back.
#[test]
fn an_output_that_changed_after_its_line_is_read_again() {
    let _turn = ONE_AT_A_TIME.lock().unwrap_or_else(std::sync::PoisonError::into_inner);
    let scratch = Scratch::new();
    let run = |name: &str| {
        fs::write(scratch.path("out.bin"), b"made").unwrap();
        with_path(done(name, Vec::new()), "out", "out.bin")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    let of_this = || files_read().into_iter().filter(|path| *path == scratch.path("out.bin")).count();
    scratch.drive(&mut plugin);
    let was = fs::metadata(scratch.path("out.bin")).unwrap().modified().unwrap();
    fs::write(scratch.path("out.bin"), b"mad3").unwrap();
    fs::File::options().write(true).open(scratch.path("out.bin")).unwrap().set_modified(was).unwrap();
    of_this();
    let end = scratch.drive(&mut plugin)["u"].clone();
    assert!(of_this() > 0, "{end:?}");
    assert_ne!(end, KEPT);
    assert_eq!(scratch.read("out.bin"), "made");
}
