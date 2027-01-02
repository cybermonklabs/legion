//! A right compared by its answer: where the times of a file moved since a moment, the engine looks at the right once more and
//! counts it as the same where that look gives the answer of the look before, and the file's two times are equal, as a write
//! leaves them. Between the two looks somebody gives the right and takes it again, and writes to the file after that, through
//! a file that was open before. The plug-in looks at the right in that moment.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::{Answer, Asked, Complete, Full, Given, Question};
use std::cell::Cell;
use std::fs;
use std::io::Write as _;
use std::os::unix::fs::{MetadataExt, PermissionsExt};

/// `u` asks the plug-in whether it may write `log`, and the plug-in says that its answer rests on that right
/// (May("log", "write")), and looks at it itself, as Pivot's does. A first run of `u`, then a run that keeps it, and with that
/// the plug-in's answer rests on the right. Then nobody may write `log`. In the decision of the next run, while the plug-in is
/// asked, somebody gives the right back for that moment, takes it again, and writes to `log` through a file that was open
/// before: the engine's looks before and after that see no right, and the times of `log` say only that it was written. Gives
/// how the next two runs ended, and whether the scene was made as it says.
fn a_right_there_only_while_the_plug_in_looked() -> (End, End, bool) {
    let scratch = Scratch::new();
    scratch.write("log", "");
    let at = scratch.path("log");
    let mode = |bits: u32| fs::set_permissions(&at, fs::Permissions::from_mode(bits)).unwrap();
    mode(0o644);
    let open = fs::OpenOptions::new().append(true).open(&at).unwrap();
    let question = own("may_write", "log");
    let armed = Cell::new(false);
    let made = Cell::new(false);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(kind, _) if kind == "may_write" => {
            let is_armed = armed.replace(false);
            if is_armed {
                mode(0o644);
            }
            let may = fs::OpenOptions::new().append(true).open(&at).is_ok();
            if is_armed {
                mode(0o444);
                writeln!(&mut &open, "another").unwrap();
                let there = fs::metadata(&at).unwrap();
                let is_equal = (there.ctime(), there.ctime_nsec()) == (there.mtime(), there.mtime_nsec());
                made.set(may && is_equal && there.mode() & 0o777 == 0o444);
            }
            let rests_on = vec![Question::May("log".to_owned(), "write".to_owned())];
            let answer = Some(Answer::Found(if may { "yes" } else { "refused" }.to_owned()));
            Given::Full(Full { answer, rests_on, complete: Complete::Yes, ..full() })
        }
        _ => yes(asked),
    };
    let run = |name: &str| done(name, vec![Asked::Got(question.clone(), Answer::Found("yes".to_owned()))]);
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    before_a_load();
    assert!(matches!(scratch.drive(&mut plugin)["u"], End::Ran(..)), "the first run");
    before_a_load();
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "a run with nothing changed");
    mode(0o444);
    before_a_load();
    armed.set(true);
    let ends = scratch.drive(&mut plugin);
    before_a_load();
    let next = scratch.drive(&mut plugin);
    if unsafe { libc::geteuid() } == 0 {
        println!("not judged: root may write what nobody may");
        made.set(false);
    }
    (ends["u"].clone(), next["u"].clone(), made.get())
}

#[test]
#[ignore = "a known gap: a right that is given and taken back within the milliseconds of one look of the plug-in keeps the unit; three rules for it each had a hole or a needless start in ordinary use"]
fn one_look_world_a_right_that_was_there_only_while_the_plug_in_looked_keeps_no_unit() {
    let (ends, next, made) = a_right_there_only_while_the_plug_in_looked();
    assert!(made, "UNKNOWN: the scene was not made as it says: {ends:?}, then {next:?}");
    assert!(
        next != KEPT,
        "WRONG KEEP: nobody may write `log`, and the run after the one in whose decision the right was there for a moment \
         kept `u` by the plug-in's answer `yes`: {ends:?}, then {next:?}"
    );
}
