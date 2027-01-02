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
use std::os::unix::fs::FileExt;
use std::path::Path;
use std::thread::{sleep, spawn};
use std::time::{Duration, Instant};

/// Longer than a tick of the clock of a file system.
fn later() {
    sleep(Duration::from_millis(60));
}

/// Whether this is on a layered file system, which does not say that somebody has the file mapped who closed it.
fn is_layered(path: &Path) -> bool {
    let path = std::ffi::CString::new(path.as_os_str().as_encoded_bytes()).unwrap();
    let mut of: libc::statfs = unsafe { std::mem::zeroed() };
    assert_eq!(unsafe { libc::statfs(path.as_ptr(), &raw mut of) }, 0);
    of.f_type == libc::OVERLAYFS_SUPER_MAGIC
}

/// Waits until nobody has the file open for writing, by the word of the system. A program that another test of this process is
/// starting has each open file of the process too, until it is itself. Where the file system does not say it, this ends as well.
fn until_nobody_has_it(path: &Path) {
    let file = File::open(path).unwrap();
    let lease = |kind: libc::c_int| unsafe { libc::fcntl(file.as_raw_fd(), libc::F_SETLEASE, kind) };
    for _ in 0..200 {
        if lease(libc::F_RDLCK) == 0 {
            assert_eq!(lease(libc::F_UNLCK), 0);
            return;
        }
        sleep(Duration::from_millis(10));
    }
}

fn first(path: &Path) -> String {
    char::from(fs::read(path).unwrap()[0]).to_string()
}

fn ran(end: &End) -> bool {
    matches!(end, End::Ran(..))
}

/// Plays a scene until the time of its file stays the same when a page of a map is written to once more. The kernel can write
/// the pages out to the disk at any moment. The first write to a page after that moves the time, and the scene shows nothing.
fn until_the_time_stays(scene: impl Fn() -> bool) {
    let shown = (0..10).any(|_| scene());
    assert!(shown, "the write moved the time in each of ten scenes, so this shows nothing");
}

/// In memory the time stays for good. The other place is on the file system that this machine has its temporary files on.
const PLACES: [fn() -> Scratch; 2] = [Scratch::in_memory, Scratch::new];

/// Somebody has the input mapped and writes to it between two runs. Its time stays the same, so a digest that the first run
/// took for it would hold in the second one.
#[test]
fn an_input_that_is_written_to_through_a_map_makes_its_unit_run() {
    for place in PLACES {
        for map in [Map::new, Map::held] {
            until_the_time_stays(|| an_input_is_written_to_through_a_map(&place(), map));
        }
    }
}

fn an_input_is_written_to_through_a_map(scratch: &Scratch, map: fn(&Path) -> Map) -> bool {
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
    let map = map(&input);
    map.put(b'b');
    later();
    assert!(ran(&scratch.drive(&mut plugin)["u"]));
    assert_eq!(scratch.read("out"), "b");
    let before = time(&input);
    map.put(b'c');
    if time(&input) != before {
        return false;
    }
    let end = &scratch.drive(&mut plugin)["u"];
    assert_eq!(scratch.read("out"), "c", "a result of the old bytes was kept: {end:?}");
    // Nobody can write to it any more, and it holds what it held: that is no reason to run. From then on it is as any other file.
    drop(map);
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    true
}

/// The same where the unit reads the file itself, and the engine sees that: it takes the digest that the recorder worked out.
#[test]
#[cfg(target_arch = "x86_64")]
fn what_a_unit_read_and_somebody_writes_to_through_a_map_makes_it_run() {
    for place in PLACES {
        for map in [Map::new, Map::held] {
            until_the_time_stays(|| what_a_unit_read_is_written_to(&place(), map));
        }
    }
}

#[cfg(target_arch = "x86_64")]
fn what_a_unit_read_is_written_to(scratch: &Scratch, map: fn(&Path) -> Map) -> bool {
    scratch.write("in", &"a".repeat(PAGE));
    let input = scratch.path("in");
    let run = || {
        let mut engine = engine_program();
        engine.args(["run", "--watch", "--store"]).arg(scratch.store_dir()).arg("--root").arg(scratch.path(""));
        let done = engine.args(["--", program_at(env!("CARGO_BIN_EXE_marked-plugin")), "u=read:in"]).output().unwrap();
        let said = String::from_utf8_lossy(&done.stdout).into_owned();
        assert!(done.status.success(), "{said}{}", String::from_utf8_lossy(&done.stderr));
        said
    };
    let map = map(&input);
    map.put(b'b');
    later();
    let said = run();
    assert!(said.starts_with("ran "), "{said}");
    let before = time(&input);
    map.put(b'c');
    if time(&input) != before {
        return false;
    }
    let said = run();
    assert!(said.starts_with("ran "), "a result of the old bytes was kept: {said}");
    // Once nobody can write to it any more, it is as any other file.
    drop(map);
    run();
    let said = run();
    assert!(said.starts_with("kept "), "nothing changed: {said}");
    true
}

/// The scenes of this file about a map on a layered file system, with the layer that takes the writes on a disk and in memory. There the
/// kernel says that nobody has a file open for writing where somebody closed it and has it mapped.
#[test]
#[ignore = "it mounts a file system, which few machines allow"]
fn a_map_of_a_file_counts_on_a_layered_file_system_too() {
    let scenes = [
        "an_input_that_is_written_to_through_a_map_makes_its_unit_run",
        "an_output_that_is_written_to_through_a_map_after_its_unit_ended_is_not_kept",
        "what_a_unit_read_and_somebody_writes_to_through_a_map_makes_it_run",
    ];
    for below in [std::env::temp_dir(), "/dev/shm".into()] {
        let at = below.join(format!("incremental-layers-{}", std::process::id()));
        ["lower", "upper", "work", "all"].iter().for_each(|dir| fs::create_dir_all(at.join(dir)).unwrap());
        let mount = r#"at=$0; mount -t overlay overlay -o "lowerdir=$at/lower,upperdir=$at/upper,workdir=$at/work" "$at/all" &&
            TMPDIR=$at/all exec "$@""#;
        let mut again = std::process::Command::new("/usr/bin/unshare");
        again.args(["--user", "--map-root-user", "--mount", "/bin/sh", "-c", mount]).arg(&at);
        let done =
            again.arg(std::env::current_exe().unwrap()).arg("--exact").args(scenes.map(test_named)).output().unwrap();
        // The kernel leaves a directory there that nobody may open.
        fs::set_permissions(at.join("work/work"), std::os::unix::fs::PermissionsExt::from_mode(0o700)).unwrap();
        fs::remove_dir_all(&at).unwrap();
        let said = String::from_utf8_lossy(&done.stdout).into_owned() + &String::from_utf8_lossy(&done.stderr);
        assert!(done.status.success() && said.contains("3 passed"), "above {}: {said}", below.display());
    }
}

/// The unit leaves its output mapped, and what it left behind writes to it after the store took a copy. The time of the
/// output stays the same, so nothing would show that the output is not what the store has.
#[test]
fn an_output_that_is_written_to_through_a_map_after_its_unit_ended_is_not_kept() {
    for place in PLACES {
        until_the_time_stays(|| an_output_is_written_to_through_a_map_after_its_unit_ended(&place()));
    }
}

fn an_output_is_written_to_through_a_map_after_its_unit_ended(scratch: &Scratch) -> bool {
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
    if time(&out) != before {
        return false;
    }
    let ends = scratch.drive(&mut plugin);
    assert_eq!(first(&out), "b", "the output is not what the unit made: {:?}", ends["u"]);
    if is_layered(&out) {
        // Nobody says that somebody has it mapped, so only what it holds tells, and the store has what the unit made.
        assert!(matches!(ends["u"], End::Restored(..)), "{:?}", ends["u"]);
        return true;
    }
    assert!(ran_without(&ends["u"], "incomplete/output_open", "its output text"), "{:?}", ends["u"]);
    assert!(ran_without(&ends["u"], "incomplete/output_open", "open for writing"), "{:?}", ends["u"]);
    true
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
    let scratch = Scratch::in_memory();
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
    let scratch = Scratch::in_memory();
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
    let scratch = Scratch::in_memory();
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
/// run after it was closed reads it too, and no later one. On a layered file system "nobody has it open" is not enough for a file
/// that was written a moment ago, so there the later ones read it until it is older.
#[test]
fn a_file_that_somebody_holds_open_is_read_once_in_each_run_until_nobody_does() {
    for place in PLACES {
        a_file_that_somebody_holds_open_is_read_once_in_each_run(&place());
    }
}

fn a_file_that_somebody_holds_open_is_read_once_in_each_run(scratch: &Scratch) {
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
    until_nobody_has_it(&scratch.path("in"));
    assert_eq!(reads(), (true, 1), "nobody has it open, and what was read before that is not enough");
    let again = usize::from(is_layered(&scratch.path("in")));
    assert_eq!(reads(), (true, again), "nobody has it open");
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
    until_nobody_has_it(&scratch.path("in"));
    // A unit ended.
    world.moved();
    assert_eq!(world.answer_after(&file("in")), content);
    assert_eq!(world.held_open(), Vec::<std::path::PathBuf>::new());
}
