//! A file that somebody can write to while it is read: it gets its time as the write begins, or as a page of a map is written
//! to for the first time, and the bytes come later. So its time says nothing about what was read.
#![cfg(target_os = "linux")]
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::message::{Answer, Asked, Complete, Question, Seen, Used};
use incremental::world::{World, files_read};
use std::fs::{self, File};
use std::os::fd::AsRawFd;
use std::os::unix::fs::{FileExt, MetadataExt};
use std::path::Path;
use std::thread::{sleep, spawn};
use std::time::{Duration, Instant};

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
    // Nobody can write to it any more, and it holds what it held: that is no reason to run. From then on it is as any other file.
    drop(map);
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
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
    assert!(ran_without(&ends["u"], "incomplete/output_open", "its output text"), "{:?}", ends["u"]);
    assert!(ran_without(&ends["u"], "incomplete/output_open", "open for writing"), "{:?}", ends["u"]);
}

/// A unit sees a file in part that somebody has open for writing when the store takes a copy of it. That says nothing of what
/// another unit makes after that.
#[test]
fn a_file_seen_in_part_that_is_open_for_writing_says_nothing_of_the_output_of_another_unit() {
    let scratch = Scratch::new();
    scratch.write("in", "a");
    later();
    let mut writer = None;
    let run = |name: &str| {
        if name == "sees" {
            writer = Some(File::options().write(true).open(scratch.path("in")).unwrap());
            let mut ran = done(name, Vec::new());
            ran.used = Some(Used::default());
            return ran;
        }
        scratch.write("out", "made");
        with_path(done(name, Vec::new()), "text", "out")
    };
    let mut sees = unit("sees");
    sees.sees = Some(vec![Seen::Asked(file("in"))]);
    let mut plugin = Closures::new(vec![sees, needs("makes", &["sees"])], |_, asked| yes(asked), run);
    let ends = scratch.drive(&mut plugin);
    assert!(ends.values().all(ran), "{ends:?}");
    drop(plugin);
    assert!(writer.is_some());
    let made = scratch.store().records("makes")[0].complete.clone();
    assert_eq!(made, Complete::Yes);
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
                let began = Instant::now();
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
            assert!(matches!(world.answer(&file("block")), Some(Answer::Found(_))));
            meanwhile += usize::from(world.held_open() == [path.clone()]);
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
        assert_eq!(now, want);
        answers[usize::from(now == want)] += 1;
    }
    writer.join().unwrap();
    assert!(answers.iter().sum::<usize>() > 0, "{answers:?}");
    assert_eq!(World::new(scratch.path("")).answer(&file("in")), want);
}

/// The unit of the tests below: it reads the first letter of `in` and writes it to `out`.
fn reads_the_first_letter(scratch: &Scratch) -> Closures<'_> {
    let (input, out) = (scratch.path("in"), scratch.path("out"));
    let run = move |_: &str| {
        fs::write(&out, first(&input)).unwrap();
        with_path(done("u", vec![Asked::Alone(file("in"))]), "text", "out")
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) => value(serde_json::json!({"asks": [file("in")]})),
        _ => yes(asked),
    };
    Closures::new(vec![unit("u")], answer, run)
}

/// Another program holds the input open for writing and writes nothing: a notebook with an open database, a logger, a viewer.
/// The unit is kept: the holder may cost a read in a run, never a run. What the holder then writes runs it.
#[test]
fn an_input_that_somebody_holds_open_and_does_not_change_keeps_its_unit() {
    let scratch = Scratch::new();
    scratch.write("in", "a");
    let holder = File::options().write(true).open(scratch.path("in")).unwrap();
    later();
    let mut plugin = reads_the_first_letter(&scratch);
    assert!(ran(&scratch.drive(&mut plugin)["u"]));
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "held open for writing, and nothing changed");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    holder.write_all_at(b"b", 0).unwrap();
    let end = &scratch.drive(&mut plugin)["u"];
    assert_eq!(scratch.read("out"), "b", "the holder wrote, and the result of the old bytes was kept: {end:?}");
    drop(holder);
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "nobody holds it now, and nothing changed");
}

/// The holder writes while the unit runs, after the unit read the file. What the file holds at the unit's end is not what the
/// unit read, so the record cannot take it for the answer: the next run runs the unit.
#[test]
fn a_write_of_the_holder_while_the_unit_runs_makes_the_next_run_run_it() {
    let scratch = Scratch::new();
    scratch.write("in", "a");
    let holder = File::options().write(true).open(scratch.path("in")).unwrap();
    later();
    let (input, out) = (scratch.path("in"), scratch.path("out"));
    let letters = std::cell::Cell::new(b'b');
    let run = |_: &str| {
        fs::write(&out, first(&input)).unwrap();
        holder.write_all_at(&[letters.get()], 0).unwrap();
        letters.set(letters.get() + 1);
        with_path(done("u", vec![Asked::Alone(file("in"))]), "text", "out")
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) => value(serde_json::json!({"asks": [file("in")]})),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    assert!(ran(&scratch.drive(&mut plugin)["u"]));
    assert_eq!(scratch.read("out"), "a");
    let end = &scratch.drive(&mut plugin)["u"];
    assert_eq!(scratch.read("out"), "b", "the unit read a, the file then held b, and a's result was kept: {end:?}");
}

/// The holder wrote through its map into a page that was dirty already, so the time of the file stayed, and then let the file
/// go. The time still says nothing of that write: the next run compares the content.
#[test]
fn a_write_through_a_map_before_the_holder_let_go_runs_the_unit() {
    let scratch = Scratch::new();
    scratch.write("in", &"a".repeat(PAGE));
    let map = Map::new(&scratch.path("in"));
    map.put(b'b');
    later();
    let mut plugin = reads_the_first_letter(&scratch);
    assert!(ran(&scratch.drive(&mut plugin)["u"]));
    assert_eq!(scratch.read("out"), "b");
    let before = time(&scratch.path("in"));
    map.put(b'c');
    drop(map);
    assert_eq!(time(&scratch.path("in")), before, "the write moved the time, so this shows nothing");
    let end = &scratch.drive(&mut plugin)["u"];
    assert_eq!(scratch.read("out"), "c", "a result of the old bytes was kept: {end:?}");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
}

/// A host drives one engine for many runs. What a run read of such a file says nothing in the next one.
#[test]
fn a_write_through_a_map_between_two_runs_of_one_engine_runs_the_unit() {
    let scratch = Scratch::new();
    scratch.write("in", &"a".repeat(PAGE));
    let map = Map::new(&scratch.path("in"));
    map.put(b'b');
    later();
    let mut plugin = reads_the_first_letter(&scratch);
    let mut engine = scratch.engine(&mut plugin);
    assert!(ran(&drive(&mut engine, &[], 1).unwrap()["u"]));
    assert_eq!(drive(&mut engine, &[], 1).unwrap()["u"], KEPT);
    let before = time(&scratch.path("in"));
    map.put(b'c');
    assert_eq!(time(&scratch.path("in")), before, "the write moved the time, so this shows nothing");
    let end = &drive(&mut engine, &[], 1).unwrap()["u"];
    assert_eq!(scratch.read("out"), "c", "a result of the old bytes was kept: {end:?}");
}

/// The holder writes through its map while the unit runs, the unit reads that, and before the next run the holder puts back what
/// was there. The time of the file is the same all along. What it held when the unit was decided is not what it held after
/// the unit, so the record is not used, though the file is again as it was at the start.
#[test]
fn a_write_through_a_map_while_the_unit_runs_is_seen_at_its_end() {
    let scratch = Scratch::new();
    scratch.write("in", &"a".repeat(PAGE));
    let (input, out) = (scratch.path("in"), scratch.path("out"));
    let map = Map::new(&input);
    map.put(b'b');
    later();
    let before = time(&input);
    let is_first = std::cell::Cell::new(true);
    let run = |_: &str| {
        if is_first.replace(false) {
            map.put(b'c');
        }
        fs::write(&out, first(&input)).unwrap();
        with_path(done("u", vec![Asked::Alone(file("in"))]), "text", "out")
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) => value(serde_json::json!({"asks": [file("in")]})),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    assert!(ran(&scratch.drive(&mut plugin)["u"]));
    assert_eq!(scratch.read("out"), "c");
    map.put(b'b');
    assert_eq!(time(&input), before, "a write moved the time, so this shows nothing");
    let end = &scratch.drive(&mut plugin)["u"];
    assert_eq!(scratch.read("out"), "b", "a result of other bytes was kept: {end:?}");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
}

/// A run reads such a file once for all units that it keeps, however many ask, and once more after a unit that reads it ended. The
/// run after it was closed reads it too, and no later one.
#[test]
fn a_file_that_somebody_holds_open_is_read_once_in_each_run_until_nobody_does() {
    let scratch = Scratch::new();
    scratch.write("in", "a");
    scratch.write("own", "1");
    let holder = File::options().write(true).open(scratch.path("in")).unwrap();
    later();
    let names = ["one", "two", "three"];
    let mut two = needs("two", &["one"]);
    two.needs.push("three".to_owned());
    let run = |name: &str| {
        fs::write(scratch.path(name), first(&scratch.path("in"))).unwrap();
        with_path(done(name, vec![Asked::Alone(file("in"))]), "text", name)
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(unit) if unit == "one" => value(serde_json::json!({"asks": [file("in"), file("own")]})),
        Question::Asks(_) => value(serde_json::json!({"asks": [file("in")]})),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(vec![unit("one"), two, unit("three")], answer, run);
    let mut reads = || {
        files_read();
        let ends = scratch.drive(&mut plugin);
        let is_kept = names.iter().all(|name| ends[*name] == KEPT);
        (is_kept, files_read().iter().filter(|path| **path == scratch.path("in")).count())
    };
    assert!(!reads().0);
    assert_eq!(reads(), (true, 1), "somebody has it open");
    assert_eq!(reads(), (true, 1), "somebody has it open");
    scratch.write("own", "2");
    assert_eq!(reads(), (false, 2), "once for the units, and once after `one` ended");
    drop(holder);
    assert_eq!(reads(), (true, 1), "nobody has it open, and what was read before that is not enough");
    assert_eq!(reads(), (true, 0), "nobody has it open");
}

/// Who asks which files are open for writing hears of those alone that somebody had open when they were read last.
#[test]
fn a_file_is_told_as_open_until_it_was_read_while_nobody_had_it() {
    let scratch = Scratch::new();
    scratch.write("in", "a");
    let holder = File::options().write(true).open(scratch.path("in")).unwrap();
    later();
    let world = World::new(scratch.path(""));
    world.share_looks();
    let content = world.answer(&file("in"));
    assert_eq!(world.held_open(), [scratch.path("in")]);
    drop(holder);
    // A unit ended.
    world.moved();
    assert_eq!(world.answer_after(&file("in")), content);
    assert_eq!(world.held_open(), Vec::<std::path::PathBuf>::new());
}
