//! The store's own names of a file move its time of a change, and nothing else: the store notes each, and only those spare a
//! read. Any other move of that time, also a link that somebody else makes, costs one read and starts nothing. A file that
//! somebody writes in place, with its times and its rights put back, is never kept or handed out for what it was.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::{Asked, PutAnswer, Question};
use incremental::plugin::OwnName;
use incremental::world::{Stamp, digest, files_read};
use std::cell::Cell;
use std::fs;
use std::os::unix::fs::{MetadataExt, PermissionsExt};
use std::path::{Path, PathBuf};
use std::sync::{Mutex, PoisonError};
use std::thread::sleep;
use std::time::Duration;

/// The files that this process read are one list, and asking empties it: one test at a time.
static READS: Mutex<()> = Mutex::new(());

fn set_mode(path: &Path, mode: u32) {
    fs::set_permissions(path, fs::Permissions::from_mode(mode)).unwrap();
}

/// Writes other bytes of the same size into the file at `path` in place, as somebody who gives it the right to write first,
/// and puts its time of a content change and its rights back: only its time of a change moves.
fn write_in_place(path: &Path, bytes: &[u8]) {
    let there = fs::metadata(path).unwrap();
    let (modified, mode) = (there.modified().unwrap(), there.permissions().mode());
    set_mode(path, 0o644);
    let mut file = fs::OpenOptions::new().write(true).truncate(true).open(path).unwrap();
    std::io::Write::write_all(&mut file, bytes).unwrap();
    file.set_modified(modified).unwrap();
    drop(file);
    set_mode(path, mode);
}

/// The stamp of the file at `path` now.
fn stamp_at(path: &Path) -> Stamp {
    let there = fs::symlink_metadata(path).unwrap();
    Stamp {
        file: (there.dev(), there.ino()),
        size: there.size(),
        mode: there.mode(),
        changed: (there.ctime(), there.ctime_nsec()),
        modified: (there.mtime(), there.mtime_nsec()),
    }
}

/// `u` reads `in` and writes what it read to `out`.
fn reader(scratch: &Scratch) -> Closures<'_> {
    let run = move |name: &str| {
        fs::write(scratch.path("out"), fs::read(scratch.path("in")).unwrap()).unwrap();
        with_path(done(name, vec![Asked::Alone(file("in"))]), "out", "out")
    };
    Closures::new(vec![unit("u")], |_, asked| yes(asked), run)
}

/// `in`, which nobody may write, with a second name beside the project where `names`, as a cache's entry is.
fn input(scratch: &Scratch, names: bool) {
    scratch.write("in", "one");
    set_mode(&scratch.path("in"), 0o444);
    if names {
        let cache = scratch.store_dir().with_file_name("cache");
        fs::create_dir_all(&cache).unwrap();
        fs::hard_link(scratch.path("in"), cache.join("in")).unwrap();
    }
    // A read is kept only of a file that changed a while before.
    sleep(Duration::from_millis(60));
}

/// How often the engine read files of the project and of the store in one run.
fn reads(scratch: &Scratch, run: impl FnOnce()) -> usize {
    files_read();
    run();
    let store = scratch.store_dir();
    files_read().into_iter().filter(|path| path.starts_with(scratch.path("")) || path.starts_with(&store)).count()
}

/// An input that nobody may write, with a second name that is a cache's entry, kept once, then written in place with its
/// times put back: the next run runs the unit, and its output has the new bytes. So with one name.
#[test]
fn an_input_written_in_place_with_its_times_put_back_is_no_input_of_what_was_kept() {
    for names in [true, false] {
        let scratch = Scratch::new();
        input(&scratch, names);
        let mut plugin = reader(&scratch);
        runs_then_keeps(&scratch, &mut plugin);
        write_in_place(&scratch.path("in"), b"TWO");
        let ends = scratch.drive(&mut plugin);
        assert!(matches!(ends["u"], End::Ran(..)), "two names {names}: {ends:?}");
        assert_eq!(scratch.read("out"), "TWO", "two names {names}");
    }
}

/// A name that somebody else makes of an input between two runs moves its time of a change alone: the input is read once,
/// the unit is kept, and the run after reads it no more.
#[test]
fn a_name_made_elsewhere_costs_one_read_and_no_start() {
    let _alone = READS.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    input(&scratch, true);
    let mut plugin = reader(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    let elsewhere = scratch.store_dir().with_file_name("elsewhere");
    fs::hard_link(scratch.path("in"), &elsewhere).unwrap();
    sleep(Duration::from_millis(60));
    let mut ends = None;
    let first = reads(&scratch, || ends = Some(scratch.drive(&mut plugin)));
    assert_eq!(ends.unwrap()["u"], KEPT);
    assert_eq!(first, 1, "the input is read once");
    let mut ends = None;
    let second = reads(&scratch, || ends = Some(scratch.drive(&mut plugin)));
    assert_eq!(ends.unwrap()["u"], KEPT);
    assert_eq!(second, 0, "and then no more");
}

/// `in` as [`input`] makes it, with two names, and then with these rights. Nothing reads it for a while after.
fn input_with(scratch: &Scratch, mode: u32) {
    input(scratch, true);
    set_mode(&scratch.path("in"), mode);
    sleep(Duration::from_millis(60));
}

/// `u` reads `in`, which it declares where `declared`, so that the engine finds its answer before each run. Then its output
/// becomes one more name of `in`, as where the output has the input's bytes and the host links a cache entry of them in its
/// place, and the rights of `in` are set to `mode` again: its time of a change moves after its read, by nobody but the host.
/// An output of a run before is removed first, as a host does that puts the new one in its place. Where `says`, the run says
/// by digest what it read of `in`. Where `edit` is set, somebody first writes other bytes of the same size into `in`, with
/// its times and its rights put back.
fn linker<'a>(scratch: &'a Scratch, declared: bool, says: bool, mode: u32, edit: &'a Cell<bool>) -> Closures<'a> {
    let answer = move |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) if declared => value(serde_json::json!({"asks": [file("in")]})),
        _ => yes(asked),
    };
    let run = move |name: &str| {
        if edit.replace(false) {
            write_in_place(&scratch.path("in"), b"TWO");
        }
        let read = fs::read(scratch.path("in")).unwrap();
        fs::remove_file(scratch.path("out")).ok();
        fs::hard_link(scratch.path("in"), scratch.path("out")).unwrap();
        set_mode(&scratch.path("in"), mode);
        let asked = match (says, declared) {
            (true, _) => vec![got(file("in"), &digest(&read))],
            (false, true) => Vec::new(),
            (false, false) => vec![Asked::Alone(file("in"))],
        };
        with_path(done(name, asked), "out", "out")
    };
    Closures::new(vec![unit("u")], answer, run)
}

/// The files of the project and of the store that the engine read in one run, by their names in the project.
fn read_in(scratch: &Scratch, run: impl FnOnce()) -> Vec<PathBuf> {
    files_read();
    run();
    let store = scratch.store_dir();
    let is_ours = |path: &PathBuf| path.starts_with(scratch.path("")) || path.starts_with(&store);
    let read = files_read().into_iter().filter(is_ours);
    read.map(|path| path.strip_prefix(scratch.path("")).map(Path::to_owned).unwrap_or(path)).collect()
}

/// How often a run read `in`.
fn of_in(read: &[PathBuf]) -> usize {
    read.iter().filter(|path| *path == Path::new("in")).count()
}

/// While `u` runs, its output becomes one more name of the input that it declares ([`linker`]), which nobody may write or
/// everybody may: its device, inode, size, rights and time of a content change stay, and it has one name more than before.
/// The end of the run reads the input against the digest that it had before, and the record is complete, whether the run
/// says what it read or not. The next run reads the input at most once more, where the end came too soon after the link to
/// keep what it read, and keeps the unit, and the one after reads nothing.
#[test]
fn an_output_that_its_run_links_to_its_own_input_costs_a_read_and_no_start() {
    let _alone = READS.lock().unwrap_or_else(PoisonError::into_inner);
    for (mode, says) in [(0o444, false), (0o644, false), (0o444, true), (0o644, true)] {
        let scratch = Scratch::new();
        input_with(&scratch, mode);
        let edit = Cell::new(false);
        let mut plugin = linker(&scratch, true, says, mode, &edit);
        let first = scratch.drive(&mut plugin);
        assert!(matches!(first["u"], End::Ran(..)), "rights {mode:o}, says {says}: {first:?}");
        sleep(Duration::from_millis(60));
        let mut ends = None;
        let second = read_in(&scratch, || ends = Some(scratch.drive(&mut plugin)));
        assert_eq!(ends.unwrap()["u"], KEPT, "rights {mode:o}, says {says}: the run after the link");
        assert!(of_in(&second) <= 1, "rights {mode:o}, says {says}: the input at most once: {second:?}");
        let mut ends = None;
        let third = read_in(&scratch, || ends = Some(scratch.drive(&mut plugin)));
        assert_eq!(ends.unwrap()["u"], KEPT, "rights {mode:o}, says {says}: the run after that");
        assert_eq!(third, Vec::<PathBuf>::new(), "rights {mode:o}, says {says}: and then no more");
    }
}

/// The output of an earlier build is a name of the input already when the first run starts, and the run removes it before it
/// links the new one, as a host does that puts the new output in its place: the input ends with as many names as it had.
/// Where the run says by digest that it read what the input held before and holds again, the next run keeps the unit and
/// the one after reads nothing. Where it says nothing, the times and the names of the input do not tell this apart from
/// other bytes that stood at its path for a while, so the next run starts the unit. That one ends so too, with the same
/// text: the second time in a row counts as the unit's own write (`same_again.rs`), and the run after keeps it. An input
/// that nobody may write and that was seen with more names has a rule of its own, which these runs do not decide: of it
/// the run prints what the engine does.
#[test]
fn an_output_linked_again_in_place_of_the_old_one_rests_where_its_run_says_what_it_read() {
    let _alone = READS.lock().unwrap_or_else(PoisonError::into_inner);
    for (mode, says) in [(0o444, true), (0o644, true), (0o644, false), (0o444, false)] {
        let scratch = Scratch::new();
        input_with(&scratch, mode);
        fs::hard_link(scratch.path("in"), scratch.path("out")).unwrap();
        sleep(Duration::from_millis(60));
        let edit = Cell::new(false);
        let mut plugin = linker(&scratch, true, says, mode, &edit);
        let first = scratch.drive(&mut plugin);
        assert!(matches!(first["u"], End::Ran(..)), "rights {mode:o}, says {says}: {first:?}");
        assert_eq!(fs::metadata(scratch.path("in")).unwrap().nlink(), 3, "rights {mode:o}, says {says}: UNKNOWN");
        sleep(Duration::from_millis(60));
        let second = scratch.drive(&mut plugin);
        sleep(Duration::from_millis(60));
        let mut ends = None;
        let third = read_in(&scratch, || ends = Some(scratch.drive(&mut plugin)));
        let ends = ends.unwrap();
        if mode == 0o444 && !says {
            println!("test note: nobody may write it, says nothing: {second:?}, then {ends:?}");
        } else if says {
            assert_eq!(second["u"], KEPT, "rights {mode:o}: the run after the link");
            assert_eq!(ends["u"], KEPT, "rights {mode:o}: the run after that");
            assert_eq!(third, Vec::<PathBuf>::new(), "rights {mode:o}: and then no more");
        } else {
            let why = "as many names as before, and nothing says what the run read";
            assert!(ran_without(&second["u"], "incomplete/changed", "in"), "rights {mode:o}: {why}: {second:?}");
            assert_eq!(ends["u"], KEPT, "rights {mode:o}: the second such run in a row: {ends:?}");
        }
    }
}

/// The same as the first of these, where `u` does not declare its input. Where its run says by digest what it read, that
/// answer is the record's, and the next run keeps the unit. Where it says nothing, the first run has no look at the input
/// from before it, so its record stays incomplete, and each run after that removes the output that the one before linked:
/// as many names as before, so each starts the unit.
#[test]
fn an_output_that_its_run_links_to_an_input_that_it_does_not_declare_rests_where_its_run_says_what_it_read() {
    let _alone = READS.lock().unwrap_or_else(PoisonError::into_inner);
    for (mode, says) in [(0o444, true), (0o644, true), (0o644, false), (0o444, false)] {
        let scratch = Scratch::new();
        input_with(&scratch, mode);
        let edit = Cell::new(false);
        let mut plugin = linker(&scratch, false, says, mode, &edit);
        let first = scratch.drive(&mut plugin);
        assert!(matches!(first["u"], End::Ran(..)), "rights {mode:o}, says {says}: {first:?}");
        sleep(Duration::from_millis(60));
        let second = scratch.drive(&mut plugin);
        sleep(Duration::from_millis(60));
        let mut ends = None;
        let third = read_in(&scratch, || ends = Some(scratch.drive(&mut plugin)));
        let ends = ends.unwrap();
        if mode == 0o444 && !says {
            println!("test note: undeclared, nobody may write it, says nothing: {second:?}, then {ends:?}");
        } else if says {
            assert_eq!(second["u"], KEPT, "rights {mode:o}: the run after the first link");
            assert_eq!(ends["u"], KEPT, "rights {mode:o}: the run after that");
            assert_eq!(third, Vec::<PathBuf>::new(), "rights {mode:o}: and then no more");
        } else {
            let why = "nobody looked at in before the first run";
            assert!(ran_without(&second["u"], "incomplete/changed", "in"), "rights {mode:o}: {why}: {second:?}");
            let why = "as many names as before, and nothing says what the run read";
            assert!(ran_without(&ends["u"], "incomplete/changed", "in"), "rights {mode:o}: {why}: {ends:?}");
        }
    }
}

/// `u` declares `in`, which everybody may write and which has a second name. While `u` runs, other bytes stand at the path of
/// `in` when `u` reads it, and before `u` ends the first bytes are back, with the times and the rights of `in` and as many
/// names as before: written in place and then put back in place, or another file put at the path and the first one renamed
/// back. Only the time of a change of `in` moved. A build from nothing makes "one", so the next run must run `u`: where its
/// run says by digest what it read, that is another answer than that of before and after; where it says nothing, `in` has
/// no name more.
#[test]
fn other_bytes_that_stood_at_an_input_while_its_unit_read_it_start_it_again() {
    let mut kept = Vec::new();
    for (how, says) in [("in place", false), ("another file", false), ("in place", true), ("another file", true)] {
        let scratch = Scratch::new();
        input_with(&scratch, 0o644);
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Asks(_) => value(serde_json::json!({"asks": [file("in")]})),
            _ => yes(asked),
        };
        let run = |name: &str| {
            let (at, aside) = (scratch.path("in"), scratch.path("aside"));
            if how == "in place" {
                write_in_place(&at, b"TWO");
            } else {
                fs::rename(&at, &aside).unwrap();
                fs::write(&at, "TWO").unwrap();
            }
            let read = fs::read(&at).unwrap();
            fs::write(scratch.path("out"), &read).unwrap();
            if how == "in place" {
                write_in_place(&at, b"one");
            } else {
                fs::rename(&aside, &at).unwrap();
            }
            let asked = if says { vec![got(file("in"), &digest(&read))] } else { Vec::new() };
            with_path(done(name, asked), "out", "out")
        };
        let mut plugin = Closures::new(vec![unit("u")], answer, run);
        let first = scratch.drive(&mut plugin);
        assert!(matches!(first["u"], End::Ran(..)), "{how}, says {says}: {first:?}");
        let (now, links) = (scratch.read("in"), fs::metadata(scratch.path("in")).unwrap().nlink());
        assert_eq!(
            (now.as_str(), scratch.read("out").as_str(), links),
            ("one", "TWO", 2),
            "{how}, says {says}: UNKNOWN"
        );
        sleep(Duration::from_millis(60));
        let second = scratch.drive(&mut plugin);
        println!("test note: {how}, says {says}: {second:?}");
        if !matches!(second["u"], End::Ran(..)) {
            kept.push((how, says));
        }
    }
    assert!(kept.is_empty(), "WRONG KEEP, out holds TWO and in one: {kept:?}");
}

/// The control of the linked outputs of a run that says nothing: while the first run links its output to the input, somebody
/// writes other bytes into the input in place, with its times and its rights put back. Its device, inode, size, rights and
/// time of a content change stay as well, and only its digest tells: the record stays incomplete, and the next run starts
/// the unit for that.
#[test]
fn an_input_written_in_place_while_its_run_links_it_is_changed() {
    let _alone = READS.lock().unwrap_or_else(PoisonError::into_inner);
    for (mode, declared) in [(0o444, true), (0o644, true), (0o444, false), (0o644, false)] {
        let scratch = Scratch::new();
        input_with(&scratch, mode);
        let edit = Cell::new(false);
        let mut plugin = linker(&scratch, declared, false, mode, &edit);
        if !declared {
            // A record of an earlier run, so that the decision of the next one looks at the input before that runs.
            scratch.drive(&mut plugin);
            sleep(Duration::from_millis(60));
        }
        edit.set(true);
        let first = scratch.drive(&mut plugin);
        assert!(matches!(first["u"], End::Ran(..)), "rights {mode:o}, declared {declared}: {first:?}");
        assert_eq!(scratch.read("in"), "TWO");
        sleep(Duration::from_millis(60));
        let second = scratch.drive(&mut plugin);
        let is_changed = ran_without(&second["u"], "incomplete/changed", "in");
        assert!(is_changed, "rights {mode:o}, declared {declared}: in changed while it ran: {second:?}");
    }
}

/// What the check costs: the end of a run whose input's time of a change moved reads the input once more than before, and the
/// end of one whose input's time stayed reads it not at all, as before. Of the first run, which reads the input before the
/// run, after it as before, and once more where its time of a change moved.
#[test]
fn the_check_of_an_input_whose_time_of_a_change_alone_moved_costs_one_read() {
    let _alone = READS.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    input_with(&scratch, 0o644);
    let edit = Cell::new(false);
    let mut plugin = linker(&scratch, true, false, 0o644, &edit);
    let mut ends = None;
    let linked = read_in(&scratch, || ends = Some(scratch.drive(&mut plugin)));
    let ends = ends.unwrap();
    let other = Scratch::new();
    input_with(&other, 0o644);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) => value(serde_json::json!({"asks": [file("in")]})),
        _ => yes(asked),
    };
    let run = |name: &str| {
        fs::write(other.path("out"), fs::read(other.path("in")).unwrap()).unwrap();
        with_path(done(name, Vec::new()), "out", "out")
    };
    let mut copier = Closures::new(vec![unit("u")], answer, run);
    let copied = read_in(&other, || {
        other.drive(&mut copier);
    });
    let counts = (of_in(&linked), of_in(&copied));
    assert_eq!(counts, (3, 1), "linked {linked:?}, copied {copied:?}: {ends:?}");
    sleep(Duration::from_millis(60));
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
}

/// `u` makes `a`, `b` and `c`, and the plug-in has each put back as a name of the store's object.
fn three_by_link(scratch: &Scratch) -> Closures<'_> {
    let run = move |name: &str| {
        let mut ran = done(name, Vec::new());
        for one in ["a", "b", "c"] {
            fs::write(scratch.path(one), one.repeat(1024)).unwrap();
            ran = with_path(ran, one, one);
        }
        ran
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    plugin.before_put = Some(Box::new(|_, puts| vec![PutAnswer::Link; puts.len()]));
    plugin
}

/// Takes the right to write from each object of the store, as a host's copy that the store keeps as its object is: only
/// such an object is put back as one more name of it.
fn objects_read_only(scratch: &Scratch) {
    for entry in fs::read_dir(scratch.store_dir().join("objects")).unwrap() {
        set_mode(&entry.unwrap().path(), 0o444);
    }
}

/// Over four commands: the run; the outputs removed and put back by names of the objects, which the store wrote itself;
/// the outputs removed again, which moves the time of a change of each object, so each is read once before its new name;
/// and a command after it, which reads no object at all.
#[test]
fn a_removal_of_outputs_costs_one_read_of_each_object_and_the_next_command_none() {
    let _alone = READS.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    let mut plugin = three_by_link(&scratch);
    let objects =
        |read: &[PathBuf]| read.iter().filter(|path| path.starts_with(scratch.store_dir().join("objects"))).count();
    let command = |plugin: &mut Closures, remove: bool| {
        if remove {
            ["a", "b", "c"].iter().for_each(|one| fs::remove_file(scratch.path(one)).unwrap());
        }
        files_read();
        let ends = scratch.drive(plugin);
        (ends, files_read())
    };
    let (ends, _) = command(&mut plugin, false);
    objects_read_only(&scratch);
    assert!(matches!(ends["u"], End::Ran(..)), "{ends:?}");
    sleep(Duration::from_millis(60));
    let (ends, second) = command(&mut plugin, true);
    assert!(matches!(ends["u"], End::Restored(_)), "{ends:?}");
    let object = scratch.store_dir().join("objects").join(digest("a".repeat(1024).as_bytes()));
    let inode = |path: &Path| fs::metadata(path).unwrap().ino();
    assert_eq!(inode(&scratch.path("a")), inode(&object), "put back as a name of the object");
    assert!(objects(&second) <= 3, "at most one read of each object: {second:?}");
    sleep(Duration::from_millis(60));
    let (ends, third) = command(&mut plugin, true);
    assert!(matches!(ends["u"], End::Restored(_)), "{ends:?}");
    assert_eq!(objects(&third), 3, "the removal moved each object's time of a change: one read of each: {third:?}");
    let (ends, fourth) = command(&mut plugin, false);
    assert_eq!(ends["u"], KEPT);
    assert_eq!(objects(&fourth), 0, "nothing touched them since: {fourth:?}");
}

/// The file `sound` of the store says which objects were found to have their bytes. Where it is gone, cut in the middle, as by a
/// process that was killed while it wrote, or has another byte, the outputs still come back with their own bytes: each object is
/// read once more, and the command after that reads none. Where nothing happened to it, no object is read.
#[test]
fn what_is_noted_of_the_objects_costs_only_reads_where_it_is_damaged() {
    let _alone = READS.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    let noted = scratch.store_dir().join("sound");
    let run = |name: &str| {
        let mut ran = done(name, Vec::new());
        for one in ["a", "b", "c"] {
            fs::write(scratch.path(one), one.repeat(1024)).unwrap();
            ran = with_path(ran, one, one);
        }
        ran
    };
    // Put back as copies, so that nothing moves the objects' own stamps.
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    assert!(matches!(scratch.drive(&mut plugin)["u"], End::Ran(..)));
    let mut back = || {
        sleep(Duration::from_millis(60));
        ["a", "b", "c"].iter().for_each(|one| fs::remove_file(scratch.path(one)).unwrap());
        let mut ends = None;
        let read = read_in(&scratch, || ends = Some(scratch.drive(&mut plugin)));
        assert!(matches!(ends.as_ref().unwrap()["u"], End::Restored(_)), "{ends:?}");
        ["a", "b", "c"].iter().for_each(|one| assert_eq!(scratch.read(one), one.repeat(1024)));
        read.iter().filter(|path| path.starts_with(scratch.store_dir().join("objects"))).count()
    };
    assert_eq!(back(), 0, "the run that made them noted them");
    let whole = fs::read(&noted).unwrap();
    let damage: [(&str, &dyn Fn()); 4] = [
        ("gone", &|| fs::remove_file(&noted).unwrap()),
        ("cut", &|| fs::write(&noted, &whole[..whole.len() - 7]).unwrap()),
        ("another byte", &|| {
            let mut other = whole.clone();
            *other.last_mut().unwrap() ^= 1;
            fs::write(&noted, other).unwrap();
        }),
        ("no such file", &|| fs::write(&noted, "something else").unwrap()),
    ];
    for (what, does) in damage {
        does();
        assert_eq!(back(), 3, "{what}: one read of each object");
        assert_eq!(back(), 0, "{what}: noted again");
    }
}

/// A run adds to `sound` what it made itself, and reads and writes nothing of what is there.
#[test]
fn a_run_adds_to_what_is_noted_of_the_objects_and_a_collection_leaves_out_those_that_went() {
    let scratch = Scratch::new();
    let noted = || fs::read(scratch.store_dir().join("sound")).unwrap_or_default();
    let run = |name: &str| {
        scratch.write(name, &name.repeat(1024));
        with_path(done(name, Vec::new()), name, name)
    };
    let mut first = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    assert!(matches!(scratch.drive(&mut first)["u"], End::Ran(..)));
    let one = noted();
    let mut both = Closures::new(vec![unit("u"), unit("v")], |_, asked| yes(asked), run);
    assert!(matches!(scratch.drive(&mut both)["v"], End::Ran(..)));
    let two = noted();
    assert!(two.len() > one.len() && two.starts_with(&one), "{} and then {}", one.len(), two.len());
    assert_eq!(scratch.drive(&mut both)["v"], KEPT);
    assert_eq!(noted(), two, "nothing was made");
    let objects = ["u", "v"].map(|name| digest(name.repeat(1024).as_bytes()));
    let old = std::time::SystemTime::now() - Duration::from_secs(3 * 24 * 60 * 60);
    for object in &objects {
        let file = fs::File::options().write(true).open(scratch.store_dir().join("objects").join(object)).unwrap();
        file.set_modified(old).unwrap();
    }
    let mut store = scratch.store();
    let went = store.collect(Duration::ZERO, 0).unwrap();
    assert_eq!(went.objects, 2, "both objects went");
    let store = scratch.store();
    assert_eq!(objects.each_ref().map(|object| store.noted(object)), [None, None]);
    assert!(noted().len() < one.len(), "no row is left");
}

/// An output that was put back as a name of the store's object is written in place, with its times and its rights put back:
/// that writes the object too. Nothing is put back from it again: it goes to `damaged/` with what was written, the unit
/// runs, and its output has its own bytes again. The store hands out no file with those bytes.
#[test]
fn an_object_written_through_the_output_it_became_is_never_given_out() {
    let scratch = Scratch::new();
    let mut plugin = three_by_link(&scratch);
    scratch.drive(&mut plugin);
    objects_read_only(&scratch);
    sleep(Duration::from_millis(60));
    fs::remove_file(scratch.path("a")).unwrap();
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(ends["u"], End::Restored(_)), "{ends:?}");
    let a = "a".repeat(1024);
    let object = scratch.store_dir().join("objects").join(digest(a.as_bytes()));
    write_in_place(&scratch.path("a"), "A".repeat(1024).as_bytes());
    fs::remove_file(scratch.path("a")).unwrap();
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(ends["u"], End::Ran(..)), "{ends:?}");
    assert_eq!(scratch.read("a"), a);
    let damaged: Vec<PathBuf> =
        fs::read_dir(scratch.store_dir().join("damaged")).unwrap().map(|entry| entry.unwrap().path()).collect();
    assert_eq!(damaged.len(), 1, "{damaged:?}");
    assert_eq!(fs::read(&damaged[0]).unwrap(), "A".repeat(1024).as_bytes());
    assert_eq!(fs::read(&object).unwrap(), a.as_bytes(), "the run made a good object again");
    let (noted, there) = (scratch.store().noted(&digest(a.as_bytes())), fs::metadata(&object).unwrap());
    let is_of_it = |stamp: Stamp| (stamp.file.1, stamp.changed) == (there.ino(), (there.ctime(), there.ctime_nsec()));
    assert!(noted.is_some_and(is_of_it), "what was noted is of that one: {noted:?}");
}

/// The plug-in hears each name that the store made itself of an output as it puts it back: the path, and the stamps right
/// before the step and right after it, which differ in the time of a change alone. The last one of each output is its stamp
/// now, so whatever the plug-in found out about the file before holds with it.
#[test]
fn the_plug_in_hears_each_name_that_the_store_made_itself() {
    let scratch = Scratch::new();
    let mut plugin = three_by_link(&scratch);
    scratch.drive(&mut plugin);
    objects_read_only(&scratch);
    sleep(Duration::from_millis(60));
    plugin.named.borrow_mut().clear();
    ["a", "b", "c"].iter().for_each(|one| fs::remove_file(scratch.path(one)).unwrap());
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(ends["u"], End::Restored(_)), "{ends:?}");
    let heard: Vec<OwnName> = plugin.named.take().into_iter().flatten().collect();
    for named in &heard {
        assert_eq!(Stamp { changed: named.before.changed, ..named.after }, named.before, "{named:?}");
    }
    for one in ["a", "b", "c"] {
        let last = heard.iter().rev().find(|named| named.path == scratch.path(one));
        assert_eq!(last.map(|named| named.after), Some(stamp_at(&scratch.path(one))), "{one}: {heard:?}");
    }
}

/// The plug-in hears of each file that the store put back with the stamp that the engine's last look found, before it lets the
/// unit go: both stamps are the same. So what it finds there with another stamp later is of somebody else.
#[test]
fn the_plug_in_hears_how_each_file_that_came_back_was_found() {
    for by_link in [true, false] {
        let scratch = Scratch::new();
        let mut plugin = three_by_link(&scratch);
        if !by_link {
            plugin.before_put = None;
        }
        scratch.drive(&mut plugin);
        sleep(Duration::from_millis(60));
        plugin.named.borrow_mut().clear();
        ["a", "b"].iter().for_each(|one| fs::remove_file(scratch.path(one)).unwrap());
        let ends = scratch.drive(&mut plugin);
        assert!(matches!(ends["u"], End::Restored(_)), "{ends:?}");
        let heard: Vec<OwnName> = plugin.named.take().into_iter().flatten().collect();
        for one in ["a", "b"] {
            let now = stamp_at(&scratch.path(one));
            let last = heard.iter().rev().find(|named| named.path == scratch.path(one));
            assert!(
                last.is_some_and(|named| named.before == now && named.after == now),
                "{one}, by link {by_link}: {heard:?}"
            );
        }
    }
}

/// `w` makes `a` and `v` makes `b`, both with the same bytes, so the store keeps one object of them, and the plug-in has each
/// output put back as a name of that object. `u` reads `a`, which it declares, and writes other bytes to `out`; where `says`,
/// its run says by digest what it read.
fn beside_one_object(scratch: &Scratch, says: bool) -> Closures<'_> {
    let bytes = "x".repeat(1024);
    let answer = |asker: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) if asker == Some("u") => value(serde_json::json!({"asks": [file("a")]})),
        _ => yes(asked),
    };
    let run = move |name: &str| match name {
        "u" => {
            let read = fs::read(scratch.path("a")).unwrap();
            fs::write(scratch.path("out"), [read.as_slice(), b"!".as_slice()].concat()).unwrap();
            let asked = if says { vec![got(file("a"), &digest(&read))] } else { Vec::new() };
            with_path(done(name, asked), "out", "out")
        }
        _ => {
            let to = if name == "w" { "a" } else { "b" };
            fs::write(scratch.path(to), &bytes).unwrap();
            with_path(done(name, Vec::new()), to, to)
        }
    };
    let mut plugin = Closures::new(vec![unit("w"), needs("u", &["w"]), unit("v")], answer, run);
    plugin.before_put = Some(Box::new(|_, puts| vec![PutAnswer::Link; puts.len()]));
    plugin
}

/// The input `a` of `u` is a name of the store's object, put back so. While `u` does not run, the output `b` of another unit,
/// with the same bytes, is put back as one more name of that object: the count of names of `a` goes up and its time of a
/// change moves, and nothing else of it. `u` is kept in that command and in the two after it, whether its run said what it
/// read or not, and the last command reads `a` no more.
#[test]
fn an_input_that_gets_a_name_by_the_put_back_of_another_unit_s_output_keeps_its_unit() {
    let _alone = READS.lock().unwrap_or_else(PoisonError::into_inner);
    for says in [false, true] {
        let scratch = Scratch::new();
        let mut plugin = beside_one_object(&scratch, says);
        let first = scratch.drive(&mut plugin);
        assert!(first.values().all(|end| matches!(end, End::Ran(..))), "says {says}: {first:?}");
        objects_read_only(&scratch);
        sleep(Duration::from_millis(60));
        fs::remove_file(scratch.path("a")).unwrap();
        let second = scratch.drive(&mut plugin);
        assert!(matches!(second["w"], End::Restored(_)), "says {says}: {second:?}");
        let names = |path: &str| fs::metadata(scratch.path(path)).unwrap().nlink();
        let before = names("a");
        sleep(Duration::from_millis(60));
        fs::remove_file(scratch.path("b")).unwrap();
        let mut ends = Vec::new();
        let mut read = Vec::new();
        for _ in 0..3 {
            let mut one = None;
            read.push(of_in_a(&read_in(&scratch, || one = Some(scratch.drive(&mut plugin)))));
            ends.push(one.unwrap());
            sleep(Duration::from_millis(60));
        }
        let what = format!("says {says}: {second:?}, then {ends:?}, reads of a {read:?}");
        assert!(matches!(ends[0]["v"], End::Restored(_)), "{what}");
        let inode = |path: &str| fs::metadata(scratch.path(path)).unwrap().ino();
        assert_eq!((names("a"), inode("b")), (before + 1, inode("a")), "b is one more name of a: {what}");
        assert!(ends.iter().all(|one| one["u"] == KEPT), "{what}");
        assert_eq!(read[2], 0, "{what}");
        assert_eq!(scratch.read("out"), format!("{}!", "x".repeat(1024)), "{what}");
    }
}

/// How often a run read `a`.
fn of_in_a(read: &[PathBuf]) -> usize {
    read.iter().filter(|path| *path == Path::new("a")).count()
}
