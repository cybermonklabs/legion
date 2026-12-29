//! A file that somebody can write to while it is read: it gets its time as the write begins, or as a page of a map is written
//! to for the first time, and the bytes come later. So its time says nothing about what was read.
#![cfg(target_os = "linux")]
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::{Answer, Asked, Question};
use incremental::world::World;
use std::fs::{self, File};
use std::os::fd::AsRawFd;
use std::os::unix::fs::{FileExt, MetadataExt};
use std::path::Path;
use std::thread::{sleep, spawn};
use std::time::Duration;

/// Longer than a tick of the clock of a file system.
fn later() {
    sleep(Duration::from_millis(60));
}

/// The first bytes of a file, mapped for reading and writing. The file itself is closed.
struct Map(*mut u8);

const PAGE: usize = 4096;

impl Map {
    fn new(path: &Path) -> Self {
        let file = File::options().read(true).write(true).open(path).unwrap();
        let rights = libc::PROT_READ | libc::PROT_WRITE;
        let at = unsafe { libc::mmap(std::ptr::null_mut(), PAGE, rights, libc::MAP_SHARED, file.as_raw_fd(), 0) };
        assert_ne!(at, libc::MAP_FAILED);
        Self(at.cast())
    }

    fn put(&self, letter: u8) {
        unsafe { self.0.write_volatile(letter) };
    }
}

impl Drop for Map {
    fn drop(&mut self) {
        unsafe { libc::munmap(self.0.cast(), PAGE) };
    }
}

fn time(path: &Path) -> (i64, i64) {
    let there = fs::metadata(path).unwrap();
    (there.ctime(), there.ctime_nsec())
}

fn first(path: &Path) -> String {
    char::from(fs::read(path).unwrap()[0]).to_string()
}

fn ran(end: &End) -> bool {
    matches!(end, End::Ran(..))
}

/// Somebody has the input mapped and writes to it between two runs. Its time stays the same, so a digest that the first run
/// took for it would hold in the second one.
#[test]
fn an_input_that_is_written_to_through_a_map_makes_its_unit_run() {
    let scratch = Scratch::new();
    scratch.write("in", &"a".repeat(PAGE));
    let (input, out) = (scratch.path("in"), scratch.path("out"));
    let run = |_: &str| {
        fs::write(&out, first(&input)).unwrap();
        with_path(done("u", vec![Asked::Alone(file("in"))]), "text", "out")
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) => value(serde_json::json!({"asks": [file("in")]})),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    let map = Map::new(&input);
    map.put(b'b');
    later();
    assert!(ran(&scratch.drive(&mut plugin)["u"]));
    assert_eq!(scratch.read("out"), "b");
    let before = time(&input);
    map.put(b'c');
    assert_eq!(time(&input), before, "the write moved the time, so this shows nothing");
    let end = &scratch.drive(&mut plugin)["u"];
    assert_eq!(scratch.read("out"), "c", "a result of the old bytes was kept: {end:?}");
    // Once nobody can write to it any more, it is as any other file.
    drop(map);
    assert!(ran(&scratch.drive(&mut plugin)["u"]));
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
}

/// The unit leaves its output mapped, and what it left behind writes to it after the store took a copy. The time of the
/// output stays the same, so nothing would show that the output is not what the store has.
#[test]
fn an_output_that_is_written_to_through_a_map_after_its_unit_ended_is_not_kept() {
    let scratch = Scratch::new();
    scratch.write("in", "a");
    scratch.write("out", &"a".repeat(PAGE));
    let out = scratch.path("out");
    let map = Map::new(&out);
    let run = |_: &str| {
        map.put(b'b');
        with_path(done("u", vec![Asked::Alone(file("in"))]), "text", "out")
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) => value(serde_json::json!({"asks": [file("in")]})),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    later();
    assert!(ran(&scratch.drive(&mut plugin)["u"]));
    let before = time(&out);
    map.put(b'c');
    assert_eq!(time(&out), before, "the write moved the time, so this shows nothing");
    let ends = scratch.drive(&mut plugin);
    assert_eq!(first(&out), "b", "the output is not what the unit made: {:?}", ends["u"]);
    assert!(ran_without(&ends["u"], "its output text"), "{:?}", ends["u"]);
    assert!(ran_without(&ends["u"], "open for writing"), "{:?}", ends["u"]);
}

/// A large block is written while the file is read. What is taken for its content afterwards is what it holds. The first two
/// writes end while the look waits for them, the others go on for longer than that.
#[test]
fn a_large_write_that_goes_on_during_the_look_leaves_no_wrong_digest() {
    const SIZE: usize = 1 << 26;
    let scratch = Scratch::new();
    let path = scratch.path("block");
    let world = World::new(scratch.path(""));
    let store = scratch.store();
    let mut meanwhile = 0;
    for (number, letter) in (b'a'..=b'f').enumerate() {
        fs::write(&path, vec![letter; SIZE]).unwrap();
        later();
        let before = time(&path);
        let writer = spawn({
            let file = File::options().write(true).open(&path).unwrap();
            let (old, new) = (vec![letter; SIZE], vec![letter.to_ascii_uppercase(); SIZE]);
            move || {
                let began = std::time::Instant::now();
                file.write_all_at(&new, 0).unwrap();
                while number > 1 && began.elapsed() < Duration::from_millis(700) {
                    file.write_all_at(&old, 0).unwrap();
                    file.write_all_at(&new, 0).unwrap();
                }
            }
        });
        while time(&path) == before {
            std::thread::yield_now();
        }
        if number % 2 == 0 {
            let looked = world.answer(&file("block"));
            meanwhile += usize::from(looked == Some(Answer::Unknown));
        } else {
            let content = store.put(&path, &mut world.places().search()).unwrap().unwrap();
            let is_told = !store.written_to().is_empty();
            meanwhile += usize::from(is_told);
            writer.join().unwrap();
            let now = World::new(scratch.path("")).answer(&file("block"));
            assert!(is_told || now == Some(Answer::Found(content)), "the store has other bytes and does not say so");
            continue;
        }
        writer.join().unwrap();
        let now = World::new(scratch.path("")).answer(&file("block"));
        assert_eq!(world.answer(&file("block")), now, "a digest from the time of the write is taken for the content");
    }
    assert!(meanwhile > 0, "no look came while the block was written, so this shows nothing");
}

/// Whoever only reads a file changes nothing about it, and a writer that comes at that moment is not disturbed.
#[test]
fn a_file_that_others_read_has_its_digest_and_a_writer_can_come_at_any_moment() {
    let scratch = Scratch::new();
    scratch.write("in", "a");
    later();
    let path = scratch.path("in");
    let _reader = File::open(&path).unwrap();
    let want = Some(Answer::Found(incremental::world::digest(b"a")));
    assert_eq!(World::new(scratch.path("")).answer(&file("in")), want);
    let writer = spawn({
        let path = path.clone();
        move || (0..2000).for_each(|_| drop(File::options().write(true).open(&path).unwrap()))
    });
    let mut answers = [0, 0];
    while !writer.is_finished() {
        let now = World::new(scratch.path("")).answer(&file("in"));
        assert!(now == want || now == Some(Answer::Unknown), "{now:?}");
        answers[usize::from(now == want)] += 1;
    }
    writer.join().unwrap();
    assert!(answers.iter().sum::<usize>() > 0, "{answers:?}");
    assert_eq!(World::new(scratch.path("")).answer(&file("in")), want);
}

/// A program that another thread starts keeps a file open for some milliseconds that was written and closed before: that is no
/// writer. One that stays is one.
#[test]
fn an_output_that_somebody_still_has_open_for_a_moment_is_kept() {
    for stays in [false, true] {
        let scratch = Scratch::new();
        let out = scratch.path("out");
        let (writers, held) = std::sync::mpsc::channel();
        let run = |_: &str| {
            let mut file = File::create(&out).unwrap();
            std::io::Write::write_all(&mut file, b"1").unwrap();
            let (end, ends) = std::sync::mpsc::channel::<()>();
            let writer = spawn(move || {
                if stays {
                    let _ = ends.recv();
                } else {
                    sleep(Duration::from_millis(40));
                }
                drop(file);
            });
            writers.send((end, writer)).unwrap();
            with_path(done("u", Vec::new()), "text", "out")
        };
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        assert!(ran(&scratch.drive(&mut plugin)["u"]));
        let end_all = || {
            for (end, writer) in held.try_iter() {
                drop(end);
                writer.join().unwrap();
            }
        };
        end_all();
        let end = scratch.drive(&mut plugin).remove("u").unwrap();
        end_all();
        assert_eq!(end != KEPT, stays, "stays: {stays}: {end:?}");
    }
}

/// A file that somebody really has open costs the wait once. Where there are many of them, the others wait only a little.
#[test]
fn files_that_somebody_really_has_open_do_not_hold_up_a_run() {
    let scratch = Scratch::new();
    let names: Vec<String> = (0..12).map(|number| format!("in{number}")).collect();
    let open: Vec<File> = names.iter().map(|name| File::create(scratch.path(name)).unwrap()).collect();
    let world = World::new(scratch.path(""));
    let began = std::time::Instant::now();
    for name in names.iter().chain(&names).chain(&names) {
        world.answer(&file(name));
        world.moved();
    }
    let took = began.elapsed();
    drop(open);
    assert!(took > Duration::from_millis(255), "nothing waited: {took:?}");
    assert!(took < Duration::from_secs(3), "{took:?}");
}
