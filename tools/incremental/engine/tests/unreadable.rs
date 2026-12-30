//! An output whose content can't be read, for another reason than that it is not there: a unit that would be kept or put
//! back fails, naming the part that can't be read, in the status as in the run. Nothing is put over it and nothing runs
//! over it. A unit that runs for another reason runs as before. A plug-in can say that its runs replace such an output: then
//! the unit runs, and it has a result only where the output can be read after that.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, Now, status};
use incremental::message::{Asked, Ended, Ran, Step, Why};
use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::path::Path;

fn now(scratch: &Scratch, plugin: &mut Closures) -> BTreeMap<String, Now> {
    status(&mut scratch.engine(plugin), &[]).unwrap()
}

fn chmod(path: &Path, mode: u32) {
    fs::set_permissions(path, fs::Permissions::from_mode(mode)).unwrap();
}

/// How many times each unit was started.
fn starts(plugin: &Closures, unit: &str) -> usize {
    plugin.started.borrow().iter().flatten().filter(|one| one.unit == unit).count()
}

#[test]
fn a_link_inside_an_output_that_can_not_be_read_fails_the_unit_in_the_status_as_in_the_run() {
    if unsafe { libc::geteuid() } == 0 {
        return; // root reads any directory
    }
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write("out/tree/a.txt", "a");
        fs::create_dir_all(scratch.path("out/tree/sub")).unwrap();
        std::os::unix::fs::symlink("../a.txt", scratch.path("out/tree/sub/link")).unwrap();
        with_path(done(name, Vec::new()), "tree", "out/tree")
    };
    let mut plugin = Closures::new(vec![unit("tree")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    let sub = scratch.path("out/tree/sub");
    chmod(&sub, 0o000);
    let said = now(&scratch, &mut plugin);
    let ends = scratch.drive(&mut plugin);
    chmod(&sub, 0o755);
    let Now::Unplaced(unplaced) = &said["tree"] else { panic!("{said:?}") };
    let at = (unplaced.output.as_str(), unplaced.path.as_str(), unplaced.errno, unplaced.step);
    assert_eq!(at, ("tree", &*sub.to_string_lossy(), Some(libc::EACCES), Step::Read), "{said:?}");
    assert_eq!(ends["tree"], End::Unplaced(unplaced.clone()), "the run fails as the status says");
    assert_eq!(fs::read_link(sub.join("link")).unwrap(), Path::new("../a.txt"), "nothing was put over it");
    assert_eq!(names(&sub), ["link"]);
    assert_eq!(starts(&plugin, "tree"), 1, "nothing ran over it");
}

#[test]
fn a_file_output_that_can_not_be_read_fails_the_unit_in_the_status_as_in_the_run() {
    if unsafe { libc::geteuid() } == 0 {
        return; // root reads any file
    }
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
    let made = scratch.path("made.txt");
    chmod(&made, 0o000);
    let said = now(&scratch, &mut plugin);
    let ends = scratch.drive(&mut plugin);
    chmod(&made, 0o644);
    let Now::Unplaced(unplaced) = &said["make"] else { panic!("{said:?}") };
    let at = (unplaced.output.as_str(), unplaced.path.as_str(), unplaced.errno, unplaced.step);
    assert_eq!(at, ("text", &*made.to_string_lossy(), Some(libc::EACCES), Step::Read), "{said:?}");
    assert!(matches!(said["use"], Now::Waits(_)), "{said:?}");
    assert_eq!(ends["make"], End::Unplaced(unplaced.clone()), "the run fails as the status says");
    assert_eq!(scratch.read("made.txt"), "made", "nothing was put over it");
    assert_eq!(starts(&plugin, "make"), 1, "nothing ran over it");
}

#[test]
fn an_output_that_is_not_there_is_still_put_back() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write("out/tree/sub/a.txt", "a");
        with_path(done(name, Vec::new()), "tree", "out/tree")
    };
    let mut plugin = Closures::new(vec![unit("tree")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    fs::remove_dir_all(scratch.path("out/tree")).unwrap();
    let said = now(&scratch, &mut plugin);
    assert!(matches!(said["tree"], Now::Restores(..)), "{said:?}");
    assert_eq!(scratch.drive(&mut plugin)["tree"], RESTORED);
    assert_eq!(scratch.read("out/tree/sub/a.txt"), "a");
    assert_eq!(starts(&plugin, "tree"), 1);
}

#[test]
fn a_unit_whose_output_can_not_be_read_runs_as_before_where_it_runs_for_another_reason() {
    if unsafe { libc::geteuid() } == 0 {
        return;
    }
    let scratch = Scratch::new();
    let run = |name: &str| {
        let text = scratch.read("in");
        // As a host's run does: the old output goes, whatever its mode, and the new one is written.
        let _ = fs::remove_file(scratch.path("made.txt"));
        scratch.write("made.txt", &text);
        with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "made.txt")
    };
    let mut plugin = Closures::new(vec![unit("make")], |_, asked| yes(asked), run);
    scratch.write("in", "1");
    runs_then_keeps(&scratch, &mut plugin);
    chmod(&scratch.path("made.txt"), 0o000);
    scratch.write("in", "2");
    let said = now(&scratch, &mut plugin);
    let Now::Runs(Why::Changed { question, .. }) = &said["make"] else { panic!("{said:?}") };
    assert_eq!(*question, file("in"));
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["make"], &file("in")), "{ends:?}");
    assert_eq!(scratch.read("made.txt"), "2");
}

/// A plug-in whose one unit makes `out/made.txt`, and whose runs replace an output that can't be read. `run` is a run.
fn that_replaces<'a>(run: impl FnMut() -> std::io::Result<()> + 'a) -> Closures<'a> {
    let mut run = run;
    let run = move |name: &str| {
        let ran = with_path(done(name, Vec::new()), "text", "out/made.txt");
        match run() {
            Ok(()) => ran,
            Err(error) => Ran { ended: Ended::Failed, word: Some(format!("no output: {error}")), ..ran },
        }
    };
    let mut plugin = Closures::new(vec![unit("make")], |_, asked| yes(asked), run);
    plugin.replaces_unread = true;
    plugin
}

/// Whether the status says that the unit runs because its output can't be read.
fn runs_as_unread(now: &Now) -> bool {
    matches!(now, Now::Runs(Why::Excluded(why)) if why.why.contains("its output text can not be read"))
}

#[test]
fn a_unit_whose_runs_replace_an_output_that_can_not_be_read_runs_in_the_status_as_in_the_run() {
    if unsafe { libc::geteuid() } == 0 {
        return;
    }
    let scratch = Scratch::new();
    let made = scratch.path("out/made.txt");
    let mut plugin = that_replaces(|| {
        let _ = fs::remove_file(&made);
        scratch.write("out/made.txt", "made");
        Ok(())
    });
    runs_then_keeps(&scratch, &mut plugin);
    chmod(&made, 0o000);
    let said = now(&scratch, &mut plugin);
    assert!(runs_as_unread(&said["make"]), "{said:?}");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_without(&ends["make"], "output/output_unread", "its output text can not be read"), "{ends:?}");
    assert_eq!(scratch.read("out/made.txt"), "made");
    assert_eq!(scratch.drive(&mut plugin)["make"], KEPT, "it can be read again");
    assert_eq!(starts(&plugin, "make"), 2);
}

#[test]
fn a_run_that_can_not_replace_an_output_that_can_not_be_read_fails_the_unit_and_leaves_no_result() {
    if unsafe { libc::geteuid() } == 0 {
        return;
    }
    let scratch = Scratch::new();
    let (out, made) = (scratch.path("out"), scratch.path("out/made.txt"));
    fs::create_dir_all(&out).unwrap();
    let mut plugin = that_replaces(|| {
        if made.exists() {
            fs::remove_file(&made)?;
        }
        fs::write(&made, "made")
    });
    runs_then_keeps(&scratch, &mut plugin);
    chmod(&made, 0o000);
    chmod(&out, 0o555);
    let ends: Vec<End> = (0..2).map(|_| scratch.drive(&mut plugin).remove("make").unwrap()).collect();
    let said = now(&scratch, &mut plugin);
    chmod(&out, 0o755);
    chmod(&made, 0o644);
    let failed = |end: &End| matches!(end, End::Failed(_, word) if word.starts_with("no output: "));
    assert!(ends.iter().all(failed), "{ends:?}");
    assert!(matches!(said["make"], Now::Runs(_)), "{said:?}");
    assert_eq!(scratch.read("out/made.txt"), "made", "nothing was put over it");
}

#[test]
fn an_output_that_can_still_not_be_read_after_the_run_is_no_result() {
    if unsafe { libc::geteuid() } == 0 {
        return;
    }
    let scratch = Scratch::new();
    let made = scratch.path("out/made.txt");
    let mut plugin = that_replaces(|| {
        if !made.exists() {
            scratch.write("out/made.txt", "made");
        }
        Ok(())
    });
    plugin.units.push(unit("other"));
    let run = &mut plugin.run;
    let mut of_make = std::mem::replace(run, Box::new(|_: &str| unreachable!()));
    *run = Box::new(move |name| if name == "make" { of_make(name) } else { done(name, Vec::new()) });
    runs_then_keeps(&scratch, &mut plugin);
    chmod(&made, 0o000);
    let ends: Vec<_> = (0..2).map(|_| scratch.drive(&mut plugin)).collect();
    chmod(&made, 0o644);
    for ends in &ends {
        let End::Failed(_, word) = &ends["make"] else { panic!("{ends:?}") };
        assert!(word.contains("which can not be read") && word.contains("out/made.txt"), "{word}");
        assert_eq!(ends["other"], KEPT, "the run goes on");
    }
}
