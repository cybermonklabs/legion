//! What a status says of a unit whose output a run would put back, and of the units behind it: the same as the run does.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, Now, drive, status};
use incremental::message::{Answer, Asked, Question, Why};
use incremental::plugin::WithoutRun;
use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::{PermissionsExt, symlink};

/// What the status says of each unit, as `unit: Now`.
fn now(scratch: &Scratch, plugin: &mut Closures) -> BTreeMap<String, Now> {
    status(&mut scratch.engine(plugin), &[]).unwrap()
}

/// `make` writes a directory `tree` of two files, and `count` needs it and reads it whole.
fn tree_and_reader(scratch: &Scratch) -> Closures<'_> {
    let run = |name: &str| match name {
        "make" => {
            scratch.write("tree/f0.txt", "file 0\n");
            scratch.write("tree/f1.txt", "file 1\n");
            with_path(done(name, Vec::new()), "tree", "tree")
        }
        _ => done(name, vec![Asked::Alone(Question::Tree("tree".to_owned()))]),
    };
    Closures::new(vec![unit("make"), needs("count", &["make"])], |_, asked| yes(asked), run)
}

#[test]
fn a_unit_that_reads_a_directory_that_the_run_puts_back_holds_in_the_status_as_in_the_run() {
    let scratch = Scratch::new();
    let mut plugin = tree_and_reader(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    // One byte of one file, at the same size.
    scratch.write("tree/f1.txt", "File 1\n");
    let said = now(&scratch, &mut plugin);
    assert!(matches!(said["make"], Now::Restores(..)), "{said:?}");
    assert!(matches!(said["count"], Now::Holds(_)), "{said:?}");
    assert_eq!(scratch.read("tree/f1.txt"), "File 1\n", "the status puts nothing back");
    let ends = scratch.drive(&mut plugin);
    assert_eq!((&ends["make"], &ends["count"]), (&RESTORED, &KEPT));
    assert_eq!(scratch.read("tree/f1.txt"), "file 1\n");
}

#[test]
fn a_unit_that_reads_a_file_that_the_run_puts_back_holds_in_the_status_as_in_the_run() {
    let scratch = Scratch::new();
    let run = |name: &str| match name {
        "make" => {
            scratch.write("made.txt", "made");
            with_path(done(name, Vec::new()), "text", "made.txt")
        }
        _ => done(name, vec![Asked::Alone(file("made.txt"))]),
    };
    let mut plugin = Closures::new(vec![unit("make"), needs("use", &["make"])], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    for edit in [Some("Made"), None] {
        match edit {
            Some(text) => scratch.write("made.txt", text),
            None => fs::remove_file(scratch.path("made.txt")).unwrap(),
        }
        let said = now(&scratch, &mut plugin);
        assert!(matches!(said["make"], Now::Restores(..)), "{edit:?}: {said:?}");
        assert!(matches!(said["use"], Now::Holds(_)), "{edit:?}: {said:?}");
        let ends = scratch.drive(&mut plugin);
        assert_eq!((&ends["make"], &ends["use"]), (&RESTORED, &KEPT), "{edit:?}");
    }
}

/// Where the run puts a result back, it takes away what another result of the unit left. The status can't show that, so it says
/// nothing of a unit that may see it.
#[test]
fn a_unit_behind_a_restore_that_takes_a_file_away_waits_in_the_status() {
    let scratch = Scratch::new();
    let run = |name: &str| match name {
        "make" => {
            let _ = fs::remove_dir_all(scratch.path("out"));
            let made = format!("out/{}.txt", scratch.read("in"));
            scratch.write(&made, "made");
            with_path(done(name, vec![Asked::Alone(file("in"))]), "text", &made)
        }
        _ => done(name, vec![Asked::Alone(Question::Dir("out".to_owned()))]),
    };
    let mut plugin = Closures::new(vec![unit("make"), needs("list", &["make"])], |_, asked| yes(asked), run);
    for text in ["a", "b"] {
        scratch.write("in", text);
        scratch.drive(&mut plugin);
        assert_eq!(names(&scratch.path("out")), [format!("{text}.txt")]);
    }
    scratch.write("in", "a");
    let said = now(&scratch, &mut plugin);
    assert!(matches!(said["make"], Now::Restores(..)), "{said:?}");
    assert!(matches!(&said["list"], Now::Waits(need) if need == "make"), "{said:?}");
    let ends = scratch.drive(&mut plugin);
    assert_eq!((&ends["make"], &ends["list"]), (&RESTORED, &KEPT));
    assert_eq!(names(&scratch.path("out")), ["a.txt"]);
}

/// `make` writes the directory `out`, with the link `out/l` to `../src`, and `use` read `out/l/../a.txt`. Where the run puts
/// `out` back, what lies below a link that it puts back can not be told before it is back, also with a `..` after the link:
/// the status says that `use` waits for `make`.
#[test]
fn a_unit_that_reads_up_through_a_link_that_the_run_puts_back_waits_for_its_unit_in_the_status() {
    let scratch = Scratch::new();
    let run = |name: &str| match name {
        "make" => {
            let _ = fs::remove_dir_all(scratch.path("out"));
            scratch.write("out/f.txt", "f");
            symlink("../src", scratch.path("out/l")).unwrap();
            with_path(done(name, Vec::new()), "tree", "out")
        }
        _ => done(name, vec![Asked::Alone(file("out/l/../a.txt"))]),
    };
    let mut plugin = Closures::new(vec![unit("make"), needs("use", &["make"])], |_, asked| yes(asked), run);
    scratch.write("src/s.txt", "s");
    scratch.write("a.txt", "a");
    runs_then_keeps(&scratch, &mut plugin);
    fs::remove_dir_all(scratch.path("out")).unwrap();
    let said = now(&scratch, &mut plugin);
    assert!(matches!(said["make"], Now::Restores(..)), "{said:?}");
    assert!(matches!(&said["use"], Now::Waits(need) if need == "make"), "{said:?}");
    let ends = scratch.drive(&mut plugin);
    assert_eq!((&ends["make"], &ends["use"]), (&RESTORED, &KEPT));
}

/// `make` copies `in` to `made.txt`, and `use` writes what it read of that file, with its code, to `use.txt`.
fn copy_and_reader<'a>(scratch: &'a Scratch, code: &'a std::cell::Cell<&'a str>) -> Closures<'a> {
    let run = move |name: &str| match name {
        "make" => {
            let text = scratch.read("in");
            scratch.write("made.txt", &text);
            with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "made.txt")
        }
        _ => {
            scratch.write("use.txt", &format!("{} of {}", code.get(), scratch.read("made.txt")));
            let asked = vec![Asked::Alone(file("made.txt")), got(own("code", "use"), code.get())];
            with_path(done(name, asked), "text", "use.txt")
        }
    };
    let answer = move |_: Option<&str>, asked: &Question| match asked {
        Question::Own(kind, _) if kind == "code" => found(code.get()),
        _ => yes(asked),
    };
    Closures::new(vec![unit("make"), needs("use", &["make"])], answer, run)
}

#[test]
fn a_unit_is_decided_by_what_the_run_puts_back_and_not_by_what_lies_there() {
    let scratch = Scratch::new();
    let code = std::cell::Cell::new("v1");
    let mut plugin = copy_and_reader(&scratch, &code);
    scratch.write("in", "1");
    scratch.drive(&mut plugin);
    scratch.write("in", "2");
    scratch.drive(&mut plugin);
    // `make` has a record for 1 and `use` has one that read 1. The input is set back, and made.txt still holds 2, which
    // the newest record of `use` read: by what lies there that one holds, but the run puts back 1 first.
    scratch.write("in", "1");
    let said = now(&scratch, &mut plugin);
    assert!(matches!(said["make"], Now::Restores(..)), "{said:?}");
    assert!(matches!(said["use"], Now::Restores(..)), "its older record holds, and use.txt is put back: {said:?}");
    let ends = scratch.drive(&mut plugin);
    assert_eq!((&ends["make"], &ends["use"]), (&RESTORED, &RESTORED));
    assert_eq!(scratch.read("use.txt"), "v1 of 1");
}

#[test]
fn a_unit_that_never_saw_what_the_run_puts_back_runs_in_the_status_as_in_the_run() {
    let scratch = Scratch::new();
    let code = std::cell::Cell::new("v1");
    let mut plugin = copy_and_reader(&scratch, &code);
    scratch.write("in", "1");
    scratch.drive(&mut plugin);
    scratch.write("in", "2");
    scratch.drive(&mut plugin);
    // Only the old code of `use` read 1.
    code.set("v2");
    scratch.drive(&mut plugin);
    scratch.write("in", "1");
    fs::remove_file(scratch.path("made.txt")).unwrap();
    let said = now(&scratch, &mut plugin);
    assert!(matches!(said["make"], Now::Restores(..)), "{said:?}");
    let Now::Runs(Why::Changed { question, .. }) = &said["use"] else { panic!("{said:?}") };
    assert_eq!(*question, file("made.txt"));
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends["make"], RESTORED);
    assert!(ran_for(&ends["use"], &file("made.txt")), "{ends:?}");
}

/// A unit that went back to an older result, as its input was set back, runs for what changed since that result, and not for
/// what its newest record differs in: here for its code alone, and not for what it read.
#[test]
fn a_unit_that_went_back_to_an_older_result_runs_for_what_changed_since_that_one() {
    let scratch = Scratch::new();
    let code = std::cell::Cell::new("v1");
    let mut plugin = copy_and_reader(&scratch, &code);
    let mut ends = BTreeMap::new();
    for input in ["1", "2", "1"] {
        scratch.write("in", input);
        ends = scratch.drive(&mut plugin);
    }
    assert_eq!((&ends["make"], &ends["use"]), (&RESTORED, &RESTORED), "the first result of each was put back");
    assert_eq!(scratch.read("use.txt"), "v1 of 1");
    code.set("v2");
    let said = now(&scratch, &mut plugin);
    let Now::Runs(Why::Changed { question, then, now: today, .. }) = &said["use"] else { panic!("{said:?}") };
    let text = |text: &str| Answer::Found(text.to_owned());
    assert_eq!((question, then, today), (&own("code", "use"), &text("v1"), &text("v2")), "only its code changed since");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["use"], &own("code", "use")), "{ends:?}");
    assert_eq!(scratch.read("use.txt"), "v2 of 1");
}

#[test]
fn a_directory_that_can_not_be_put_back_fails_in_the_status_as_in_the_run() {
    if unsafe { libc::geteuid() } == 0 {
        return; // root writes into any directory
    }
    let scratch = Scratch::new();
    let run = |name: &str| match name {
        "tree" => {
            scratch.write("out/tree/a.txt", "a");
            with_path(done(name, Vec::new()), "tree", "out/tree")
        }
        _ => done(name, vec![Asked::Alone(Question::Tree("out/tree".to_owned()))]),
    };
    let mut plugin = Closures::new(vec![unit("tree"), needs("reader", &["tree"])], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("out/tree/a.txt", "edited");
    let parent = scratch.path("out");
    fs::set_permissions(&parent, fs::Permissions::from_mode(0o555)).unwrap();
    let said = now(&scratch, &mut plugin);
    let ends = scratch.drive(&mut plugin);
    fs::set_permissions(&parent, fs::Permissions::from_mode(0o755)).unwrap();
    let Now::Unplaced(unplaced) = &said["tree"] else { panic!("{said:?}") };
    let at = (unplaced.output.as_str(), unplaced.path.as_str(), unplaced.errno);
    assert_eq!(at, ("tree", &*parent.to_string_lossy(), Some(libc::EACCES)), "{said:?}");
    assert!(matches!(said["reader"], Now::Waits(_)), "{said:?}");
    assert_eq!(ends["tree"], End::Unplaced(unplaced.clone()), "the run fails as the status says");
    assert_eq!(scratch.read("out/tree/a.txt"), "edited", "nothing was written");
    assert_eq!(names(&parent), ["tree"], "nothing is left beside it");
}

/// The files below `dir` that hold `bytes`.
fn holding(dir: &std::path::Path, bytes: &[u8]) -> Vec<std::path::PathBuf> {
    let mut found = Vec::new();
    for entry in fs::read_dir(dir).unwrap() {
        let path = entry.unwrap().path();
        let kind = fs::symlink_metadata(&path).unwrap().file_type();
        if kind.is_dir() {
            found.extend(holding(&path, bytes));
        } else if kind.is_file() && fs::read(&path).is_ok_and(|read| read == bytes) {
            found.push(path);
        }
    }
    found
}

/// This user can not read the store's object of `bytes`, which the run puts back as the output `output` of `unit`, after
/// `edited` was edited by hand. The run fails there, and the status says so before: both name that object, and not the
/// output's directory, which this user can write; the unit behind waits.
fn an_unreadable_object_is_named(
    scratch: &Scratch,
    plugin: &mut Closures,
    bytes: &[u8],
    (unit, output, behind, edited): Four,
) {
    runs_then_keeps(scratch, plugin);
    scratch.write(edited, "edited");
    let objects = holding(&scratch.store_dir(), bytes);
    assert!(!objects.is_empty(), "the store holds {bytes:?}");
    let mode =
        |bits| objects.iter().for_each(|object| fs::set_permissions(object, fs::Permissions::from_mode(bits)).unwrap());
    mode(0o000);
    let said = status(&mut scratch.engine(plugin), &[]);
    let ends = scratch.drive(plugin);
    mode(0o444);
    let said = said.expect("the status says what the run does, and does not end with the error");
    let Now::Unplaced(unplaced) = &said[unit] else { panic!("{said:?}") };
    assert!(
        objects.iter().any(|object| object.to_string_lossy() == unplaced.path),
        "{unplaced:?} names one of {objects:?}"
    );
    assert_eq!((unplaced.output.as_str(), unplaced.errno), (output, Some(libc::EACCES)), "{said:?}");
    assert!(matches!(said[behind], Now::Waits(_)), "{said:?}");
    assert_eq!(ends[unit], End::Unplaced(unplaced.clone()), "the run fails as the status says");
    assert_eq!(scratch.read(edited), "edited", "nothing was written");
}

/// The unit, its output, the unit behind it, and the file edited by hand.
type Four<'a> = (&'a str, &'a str, &'a str, &'a str);

#[test]
fn an_object_that_can_not_be_read_fails_in_the_status_as_in_the_run_and_both_name_it() {
    if unsafe { libc::geteuid() } == 0 {
        return; // root reads any file
    }
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write(&format!("out/{name}.txt"), &format!("the result of {name}\n"));
        with_path(done(name, Vec::new()), "text", &format!("out/{name}.txt"))
    };
    let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"])], |_, asked| yes(asked), run);
    an_unreadable_object_is_named(&scratch, &mut plugin, b"the result of a\n", ("a", "text", "b", "out/a.txt"));
}

#[test]
fn an_object_below_a_directory_that_can_not_be_read_fails_in_the_status_as_in_the_run_and_both_name_it() {
    if unsafe { libc::geteuid() } == 0 {
        return; // root reads any file
    }
    let scratch = Scratch::new();
    let run = |name: &str| match name {
        "tree" => {
            scratch.write("out/tree/a.txt", "the member a\n");
            scratch.write("out/tree/b.txt", "the member b\n");
            with_path(done(name, Vec::new()), "tree", "out/tree")
        }
        _ => done(name, vec![Asked::Alone(Question::Tree("out/tree".to_owned()))]),
    };
    let mut plugin = Closures::new(vec![unit("tree"), needs("reader", &["tree"])], |_, asked| yes(asked), run);
    an_unreadable_object_is_named(
        &scratch,
        &mut plugin,
        b"the member a\n",
        ("tree", "tree", "reader", "out/tree/a.txt"),
    );
}

/// The directory of an output is a link that leads to nothing. The run can not make a directory where the link is, so the
/// status must not say that it puts the output back.
#[test]
fn an_output_below_a_link_to_nothing_fails_in_the_status_as_in_the_run() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write(&format!("out/{name}/made.txt"), name);
        with_path(done(name, Vec::new()), "text", &format!("out/{name}/made.txt"))
    };
    let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"])], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    for link in ["out/a", "out"] {
        let link = scratch.path(link);
        fs::remove_dir_all(&link).unwrap();
        symlink(scratch.path("nowhere"), &link).unwrap();
        let said = now(&scratch, &mut plugin);
        let ends = scratch.drive(&mut plugin);
        let Now::Unplaced(unplaced) = &said["a"] else { panic!("{said:?}") };
        let at = (unplaced.output.as_str(), unplaced.path.as_str(), unplaced.errno);
        assert_eq!(at, ("text", &*link.to_string_lossy(), Some(libc::EEXIST)), "{said:?}");
        assert!(matches!(said["b"], Now::Waits(_)), "{said:?}");
        assert_eq!(ends["a"], End::Unplaced(unplaced.clone()), "the run fails as the status says");
        assert!(matches!(ends["b"], End::CannotRun(_)), "{ends:?}");
        assert!(!scratch.path("nowhere").exists(), "nothing is made where the link leads");
        fs::remove_file(&link).unwrap();
        assert!(scratch.drive(&mut plugin).values().all(End::is_good), "it comes back once the link is gone");
    }
}

#[test]
fn a_file_is_put_back_into_a_directory_that_can_not_be_written_where_it_is_there() {
    if unsafe { libc::geteuid() } == 0 {
        return;
    }
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write(&format!("out/{name}.txt"), name);
        with_path(done(name, Vec::new()), "text", &format!("out/{name}.txt"))
    };
    let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"])], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("out/a.txt", "edited");
    fs::remove_file(scratch.path("out/b.txt")).unwrap();
    let parent = scratch.path("out");
    fs::set_permissions(&parent, fs::Permissions::from_mode(0o555)).unwrap();
    let said = now(&scratch, &mut plugin);
    let ends = scratch.drive(&mut plugin);
    let mode = fs::metadata(&parent).unwrap().permissions().mode();
    fs::set_permissions(&parent, fs::Permissions::from_mode(0o755)).unwrap();
    // `a` is there, so its directory is made writable for it; `b` is not, and after `a` the directory can be written.
    assert!(matches!(said["a"], Now::Restores(..)), "{said:?}");
    assert!(matches!(said["b"], Now::Restores(..)), "{said:?}");
    assert_eq!((&ends["a"], &ends["b"]), (&RESTORED, &RESTORED));
    assert_eq!(mode & 0o200, 0o200, "the directory stays writable, as the host's own restore left it");
    assert_eq!(scratch.read("out/a.txt"), "a");
}

/// The run makes the directory of an output, or makes it writable, before the unit behind it is decided.
#[test]
fn a_unit_that_may_write_beside_what_the_run_puts_back_holds_in_the_status_as_in_the_run() {
    if unsafe { libc::geteuid() } == 0 {
        return;
    }
    let scratch = Scratch::new();
    let may = |path: &str, what: &str| Asked::Alone(Question::May(path.to_owned(), what.to_owned()));
    let run = |name: &str| match name {
        "make" => {
            scratch.write("out/made.txt", "made");
            with_path(done(name, Vec::new()), "text", "out/made.txt")
        }
        _ => done(name, vec![may("out", "write"), may("out", "run"), may("out/made.txt", "run")]),
    };
    let mut plugin = Closures::new(vec![unit("make"), needs("use", &["make"])], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    let out = scratch.path("out");
    let shut = || {
        scratch.write("out/made.txt", "Made");
        fs::set_permissions(&out, fs::Permissions::from_mode(0o555)).unwrap();
    };
    let gone = || fs::remove_dir_all(&out).unwrap();
    for (what, edit) in [("shut", &shut as &dyn Fn()), ("gone", &gone)] {
        edit();
        let said = now(&scratch, &mut plugin);
        let ends = scratch.drive(&mut plugin);
        fs::set_permissions(&out, fs::Permissions::from_mode(0o755)).unwrap();
        assert!(matches!(said["make"], Now::Restores(..)), "{what}: {said:?}");
        assert!(matches!(said["use"], Now::Holds(_)), "{what}: {said:?}");
        assert_eq!((&ends["make"], &ends["use"]), (&RESTORED, &KEPT), "{what}");
    }
}

#[test]
fn a_run_names_the_outputs_that_it_put_back_as_the_status_named_them() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write("made.txt", "made");
        scratch.write("note.txt", "note");
        with_path(with_path(done(name, Vec::new()), "made", "made.txt"), "note", "note.txt")
    };
    let mut plugin = Closures::new(vec![unit("make")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    for changed in [&["note"][..], &["made", "note"], &["made"]] {
        for name in changed {
            scratch.write(&format!("{name}.txt"), "other");
        }
        let said = now(&scratch, &mut plugin);
        assert!(
            matches!(&said["make"], Now::Restores(_, names, elsewhere) if elsewhere.is_empty() && names == changed),
            "{said:?}"
        );
        let mut engine = scratch.engine(&mut plugin);
        assert_eq!(drive(&mut engine, &[], 1).unwrap()["make"], RESTORED);
        assert_eq!(engine.restored("make"), changed);
        drop(engine);
        assert_eq!((scratch.read("made.txt"), scratch.read("note.txt")), ("made".into(), "note".into()));
    }
    let mut engine = scratch.engine(&mut plugin);
    assert_eq!(drive(&mut engine, &[], 1).unwrap()["make"], KEPT);
    assert!(engine.restored("make").is_empty(), "nothing had to come back");
}

#[test]
fn the_plug_in_hears_of_each_unit_that_ends_without_a_run_before_the_next_one_starts() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let run = |name: &str| match name {
        "back" => {
            scratch.write("back.txt", "back");
            with_path(done(name, Vec::new()), "text", "back.txt")
        }
        "runs" => done(name, vec![Asked::Alone(file("in"))]),
        _ => done(name, Vec::new()),
    };
    let units = vec![unit("back"), unit("kept"), needs("runs", &["back", "kept"]), needs("last", &["runs"])];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    plugin.without_run.take();
    plugin.started.take();

    scratch.write("in", "2");
    fs::remove_file(scratch.path("back.txt")).unwrap();
    let ends = scratch.drive(&mut plugin);

    type Heard = (usize, String, End, Vec<String>, Option<Vec<String>>);
    let mut heard: Vec<Heard> = plugin
        .without_run
        .take()
        .into_iter()
        .map(|(started, WithoutRun { unit, end, restored, record, .. })| {
            // What the result that it has names as its outputs.
            let outputs = record.map(|record| record.outputs.keys().cloned().collect());
            (started, unit, end, restored, outputs)
        })
        .collect();
    heard.sort_by(|one, other| one.1.cmp(&other.1));
    let ended = |started: usize, unit: &str, restored: &[&str], outputs: &[&str]| {
        let names = |names: &[&str]| names.iter().map(|name| (*name).to_owned()).collect::<Vec<_>>();
        (started, unit.to_owned(), ends[unit].clone(), names(restored), Some(names(outputs)))
    };
    assert_eq!((&ends["back"], &ends["kept"], &ends["last"]), (&RESTORED, &KEPT, &KEPT));
    assert_eq!(heard, [ended(0, "back", &["text"], &["text"]), ended(0, "kept", &[], &[]), ended(1, "last", &[], &[])]);
}
