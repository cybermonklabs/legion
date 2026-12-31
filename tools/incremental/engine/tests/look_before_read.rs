//! One file, two questions about it in one turn (a tree and a file in it, or a file by its path and by a link to its
//! directory), and one write: before the first look, or after the check of the first question and before the answer of the
//! second. The check of a question (`World::since` from the moment its unit began) must not say that nothing changed where its
//! answer is the content after the write: a record would keep a unit with content that it never read.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::message::Question;
use incremental::world::{Moment, Since, World};
use std::fs;
use std::os::unix::fs::MetadataExt;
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

fn tree() -> Question {
    Question::Tree("d".to_owned())
}

fn put_link(scratch: &Scratch) {
    scratch.write("one/in", "1");
    std::os::unix::fs::symlink("one", scratch.path("link")).unwrap();
}

#[test]
fn folder_first_written_before_the_first_look() {
    pair(&tree(), &file("d/f"), "d/f", |_| {}, When::BeforeTheFirstLook);
}

#[test]
fn file_first_written_before_the_first_look() {
    pair(&file("d/f"), &tree(), "d/f", |_| {}, When::BeforeTheFirstLook);
}

#[test]
fn folder_first_written_after_the_first_check() {
    pair(&tree(), &file("d/f"), "d/f", |_| {}, When::AfterTheFirstCheck);
}

#[test]
fn file_first_written_after_the_first_check() {
    pair(&file("d/f"), &tree(), "d/f", |_| {}, When::AfterTheFirstCheck);
}

#[test]
fn path_first_written_before_the_first_look() {
    pair(&file("one/in"), &file("link/in"), "one/in", put_link, When::BeforeTheFirstLook);
}

#[test]
fn link_first_written_before_the_first_look() {
    pair(&file("link/in"), &file("one/in"), "one/in", put_link, When::BeforeTheFirstLook);
}

#[test]
fn path_first_written_after_the_first_check() {
    pair(&file("one/in"), &file("link/in"), "one/in", put_link, When::AfterTheFirstCheck);
}

#[test]
fn link_first_written_after_the_first_check() {
    pair(&file("link/in"), &file("one/in"), "one/in", put_link, When::AfterTheFirstCheck);
}
