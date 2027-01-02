//! The scenes of `look_before_read.rs` for a program on PATH and the same file by its path. Its own binary, whose tests take turns, since
//! each sets PATH for the whole process. One file, two questions about it in one turn, and one write: before the first look, or after the check of the first question and before the answer of the
//! second. The check of a question (`World::since` from the moment its unit began) must not say that nothing changed where its
//! answer is the content after the write: a record would keep a unit with content that it never read.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::message::{Answer, Question};
use incremental::world::{Moment, Since, World};
use std::fs;
use std::os::unix::fs::{MetadataExt, PermissionsExt};
use std::path::PathBuf;
use std::process::Command;
use std::sync::Mutex;
use std::thread::sleep;
use std::time::{Duration, SystemTime};

/// Long enough that what was written before has an older time than what comes now.
fn later() {
    sleep(Duration::from_millis(60));
}

/// The time that the file system of the scene gives now: that of a file written now, once its clock moved on from the time
/// before, as the engine takes the moment of its looks.
fn files_now(scratch: &Scratch) -> SystemTime {
    let time = || {
        scratch.write("clock", "");
        fs::metadata(scratch.path("clock")).unwrap().modified().unwrap()
    };
    let before = time();
    loop {
        sleep(Duration::from_millis(1));
        let now = time();
        if now > before {
            return now;
        }
    }
}

#[derive(Clone, Copy, Debug)]
enum When {
    /// After the unit began, before the turn's first look at the file.
    BeforeTheFirstLook,
    /// After the first question was answered and checked, before the second was answered.
    AfterTheFirstCheck,
}

/// The scene; panics with WRONG KEEP where a check says `Same` for an answer that is the content after the write.
fn pair(first: &Question, second: &Question, write: &str, put: impl Fn(&Scratch), when: When) {
    let scratch = Scratch::new();
    put(&scratch);
    scratch.write(write, "1");
    let root = scratch.path("");
    later();
    let old = [World::new(&root).answer(first), World::new(&root).answer(second)];
    // The unit begins, and reads `1`.
    let began = Moment::now(files_now(&scratch));
    later();
    let ctime = || fs::metadata(scratch.path(write)).map(|there| (there.ctime(), there.ctime_nsec())).unwrap();
    let before = ctime();
    let world = World::new(&root);
    world.share_looks();
    // As the engine does (`Store::tick`): the time that the file system gives now, after its clock moved on.
    world.begin_looks(Moment::now(files_now(&scratch)));
    let write_now = || {
        scratch.write(write, "two");
        assert_ne!(ctime(), before, "UNKNOWN: the write did not move the time of {write}");
    };
    if matches!(when, When::BeforeTheFirstLook) {
        write_now();
    }
    let answers = [world.answer(first)];
    let checks = [world.since(first, began, false)];
    if matches!(when, When::AfterTheFirstCheck) {
        write_now();
    }
    let answers = [answers[0].clone(), world.answer(second)];
    let checks = [checks[0], world.since(second, began, false)];
    let new = [World::new(&root).answer(first), World::new(&root).answer(second)];
    assert_ne!(old, new, "UNKNOWN: the write changed no answer");
    for (n, question) in [first, second].into_iter().enumerate() {
        let is_new = answers[n] == new[n] && answers[n] != old[n];
        assert!(
            !(is_new && checks[n] == Since::Same),
            "WRONG KEEP ({when:?}): {question:?} answered the content after the write and its check says {:?}; answers \
             {answers:?}, checks {checks:?}, old {old:?}, new {new:?}",
            checks[n]
        );
    }
}

fn put_program(scratch: &Scratch) {
    scratch.write("bin/tool", "1");
    fs::set_permissions(scratch.path("bin/tool"), fs::Permissions::from_mode(0o755)).unwrap();
    set_path(&[scratch.path("bin")]);
}

static TURN: Mutex<()> = Mutex::new(());

fn set_path(dirs: &[PathBuf]) {
    // SAFETY: the tests of this binary take turns, and none of them has a thread of its own then.
    unsafe { std::env::set_var("PATH", std::env::join_paths(dirs).unwrap()) };
}

/// A file with a right to run for others alone is none for its owner, and the search of the kernel's callers goes on behind it. Who takes
/// it for the program rests on a file that nobody runs, and sees no change of the one that is run.
#[test]
fn a_file_that_this_user_may_not_run_is_passed_by() {
    let _turn = TURN.lock();
    let scratch = Scratch::new();
    for (dir, mode) in [("first", 0o654), ("second", 0o755)] {
        scratch.write(&format!("{dir}/tool"), &format!("#!/bin/sh\necho {dir}\n"));
        fs::set_permissions(scratch.path(&format!("{dir}/tool")), fs::Permissions::from_mode(mode)).unwrap();
    }
    set_path(&[scratch.path("first"), scratch.path("second")]);
    let ran = || String::from_utf8(Command::new("tool").output().unwrap().stdout).unwrap();
    let runs = ran();
    let world = || World::new(scratch.path(""));
    let found = world().answer(&Question::OnPath("tool".to_owned()));
    assert_eq!(found, Some(Answer::Found(format!("{}/tool", runs.trim()))), "which one is run");
    if runs != "second\n" {
        return println!("NOT CHECKED: this user may run what its owner may not");
    }
    later();
    let (program, before, moment) = (Question::Program("tool".to_owned()), world(), Moment::now(files_now(&scratch)));
    let was = before.answer(&program);
    later();
    scratch.write("second/tool", "#!/bin/sh\necho changed\n");
    assert_eq!(ran(), "changed\n");
    assert_ne!(world().answer(&program), was, "WRONG KEEP: another program is run, and the answer is the same");
    assert_ne!(world().since(&program, moment, false), Since::Same, "WRONG KEEP: nothing is said to have changed");
}

#[test]
fn a_program_and_its_file_written_before_the_first_look_and_after_the_first_check() {
    let _turn = TURN.lock();
    let program = Question::Program("tool".to_owned());
    for when in [When::BeforeTheFirstLook, When::AfterTheFirstCheck] {
        pair(&program, &file("bin/tool"), "bin/tool", put_program, when);
        pair(&file("bin/tool"), &program, "bin/tool", put_program, when);
    }
}
