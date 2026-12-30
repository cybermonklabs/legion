//! A run that begins on a guess does nothing that stays before that is known to hold ([`Engine::behind`]).
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::engine::{Engine, Ready};
use incremental::message::{Answer, Asked, Question, Ran, Unit};
use incremental::place::Search;
use incremental::store::{Maker, Store};
use incremental::world::World;
use incremental::{Error, Result};
use std::cell::Cell;
use std::collections::BTreeMap;
use std::fs;
use std::os::unix::ffi::OsStrExt;
use std::os::unix::fs::{MetadataExt, PermissionsExt, symlink};
use std::path::Path;
use std::thread::sleep;
use std::time::Duration;

/// Long enough that what was written before has an older time than what comes now, for the engine too.
fn later() {
    sleep(Duration::from_millis(70));
}

/// All below a directory: what each is, its mode, the time of its last change and its content.
fn all(dir: &Path) -> BTreeMap<String, (u32, i64, i64, Vec<u8>)> {
    let mut found = BTreeMap::new();
    let mut left = vec![dir.to_owned()];
    while let Some(at) = left.pop() {
        let there = fs::symlink_metadata(&at).unwrap();
        let content = if there.is_dir() {
            left.extend(fs::read_dir(&at).unwrap().map(|entry| entry.unwrap().path()));
            Vec::new()
        } else if there.is_symlink() {
            fs::read_link(&at).unwrap().into_os_string().into_encoded_bytes()
        } else {
            fs::read(&at).unwrap()
        };
        // The clock's file comes and goes in the store's own directory, and moves only the time of that.
        let time = if there.is_dir() { (0, 0) } else { (there.mtime(), there.mtime_nsec()) };
        found.insert(at.display().to_string(), (there.mode(), time.0, time.1, content));
    }
    found
}

/// An engine that begins on a guess, which `load` says.
fn begun<'a>(
    scratch: &Scratch,
    plugin: &'a mut Closures,
    load: impl FnOnce() -> Result<bool> + 'a,
) -> Result<Engine<'a>> {
    plugin.root = Some(scratch.path(""));
    let (world, mut store) = (World::new(scratch.path("")), scratch.store());
    let ready = Ready::of(&mut store, Maker::default())?;
    Engine::behind(world, store, Some(plugin), Maker::default(), ready, Box::new(load))
}

/// One run that begins on a guess. `load` is what happens until it is known whether that holds, and says it.
fn guessing(
    scratch: &Scratch,
    plugin: &mut Closures,
    load: impl FnOnce() -> Result<bool>,
) -> Result<BTreeMap<String, End>> {
    drive(&mut begun(scratch, plugin, load)?, &[], 4)
}

/// Three units, one behind the other, each of which reads a source of its own and writes one output.
fn units(scratch: &Scratch) -> Vec<Unit> {
    ["a", "b", "c"].iter().for_each(|name| scratch.write(&format!("{name}.src"), "one"));
    vec![unit("a"), needs("b", &["a"]), needs("c", &["b"])]
}

fn reads_its_source(scratch: &Scratch, name: &str) -> Ran {
    scratch.write(&format!("out/{name}"), &scratch.read(&format!("{name}.src")));
    with_path(done(name, vec![Asked::Alone(file(&format!("{name}.src")))]), "text", &format!("out/{name}"))
}

fn plugin(scratch: &Scratch) -> Closures<'_> {
    Closures::new(units(scratch), |_, asked| yes(asked), |name| reads_its_source(scratch, name))
}

fn started(plugin: &Closures) -> usize {
    plugin.started.borrow().iter().map(Vec::len).sum()
}

/// Whoever has nothing to do still waits, since the run ends then, and says whether the guess holds.
#[test]
fn the_gate_is_asked_once_and_before_the_first_unit_starts() {
    let scratch = Scratch::new();
    let mut plugin = plugin(&scratch);
    scratch.drive(&mut plugin);
    later();
    let asked = Cell::new(0);
    let load = || {
        asked.set(asked.get() + 1);
        Ok(true)
    };
    let ends = guessing(&scratch, &mut plugin, load).unwrap();
    assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
    assert_eq!(asked.get(), 1, "a run with nothing to do");

    scratch.write("b.src", "two");
    later();
    let before = started(&plugin);
    let load = || {
        asked.set(asked.get() + 1);
        assert_eq!(scratch.read("out/b"), "one", "b ran before it was known what the project is");
        Ok(true)
    };
    guessing(&scratch, &mut plugin, load).unwrap();
    assert_eq!(asked.get(), 2, "one changed source");
    assert!(started(&plugin) > before);
    assert_eq!(scratch.read("out/b"), "two");

    fs::remove_file(scratch.path("out/b")).unwrap();
    let load = || {
        assert!(!scratch.path("out/b").exists(), "b came back before it was known what the project is");
        Ok(true)
    };
    let ends = guessing(&scratch, &mut plugin, load).unwrap();
    assert!(matches!(ends["b"], End::Restored(_)), "{ends:?}");
    assert_eq!(scratch.read("out/b"), "two");
}

/// What a wrong guess left behind would be taken for a result of the real project by the next run.
#[test]
fn a_wrong_guess_leaves_store_and_project_as_they_were() {
    let scratch = Scratch::new();
    let mut plugin = plugin(&scratch);
    scratch.drive(&mut plugin);
    type Edit = fn(&Scratch);
    let edits: [(&str, Edit); 4] = [
        ("nothing", |_| ()),
        ("a source", |scratch| scratch.write("b.src", "two")),
        ("an output that is gone", |scratch| fs::remove_file(scratch.path("out/b")).unwrap()),
        ("an output of a unit that is no more", |_| ()),
    ];
    for (name, edit) in edits {
        edit(&scratch);
        later();
        let before = all(scratch.store_dir().parent().unwrap());
        let ran = started(&plugin);
        if name.ends_with("no more") {
            let mut engine = begun(&scratch, &mut plugin, || Ok(false)).unwrap();
            let error = engine.clear_gone(&["a".to_owned()].into()).unwrap_err();
            assert!(error.starts_over(), "{name}: {error}");
        } else {
            let error = guessing(&scratch, &mut plugin, || Ok(false)).unwrap_err();
            assert!(error.starts_over(), "{name}: {error}");
        }
        assert_eq!(started(&plugin), ran, "{name}: a unit started");
        assert!(before == all(scratch.store_dir().parent().unwrap()), "{name}: something stayed");
        // The run without the guess goes as if nothing had been.
        scratch.drive(&mut plugin);
    }
    assert_eq!(scratch.read("out/b"), "two");
}

/// An error of the load is told as it is, and is no reason to begin once more.
#[test]
fn an_error_of_the_load_is_no_wrong_guess() {
    let scratch = Scratch::new();
    let mut plugin = plugin(&scratch);
    let error = guessing(&scratch, &mut plugin, || Err(Error::new("no such package"))).unwrap_err();
    assert_eq!((error.to_string().as_str(), error.starts_over()), ("no such package", false));
    assert_eq!(started(&plugin), 0);
}

/// Whoever loads a project can write in it, as a `lakefile.lean` that makes a source. What was looked at before that is then no
/// longer so, whatever the kind of look.
#[test]
fn what_the_load_changes_after_a_look_ends_the_run() {
    let link = |to: &str| Question::Link(to.into());
    type Edit = fn(&Scratch);
    let cases: Vec<(&str, Question, Edit)> = vec![
        ("a source", file("a.src"), |scratch| scratch.write("a.src", "two")),
        ("a source that was not there", file("new.src"), |scratch| scratch.write("new.src", "new")),
        ("a source that is gone", file("a.src"), |scratch| fs::remove_file(scratch.path("a.src")).unwrap()),
        ("a source with other rights", file("a.src"), |scratch| {
            fs::set_permissions(scratch.path("a.src"), fs::Permissions::from_mode(0o600)).unwrap();
        }),
        ("another entry", Question::Dir("dir".into()), |scratch| scratch.write("dir/two", "")),
        ("another entry beside", Question::OthersIn("dir".into(), vec!["one".into()]), |scratch| {
            scratch.write("dir/two", "");
        }),
        ("a file deep in a tree", Question::Tree("dir".into()), |scratch| scratch.write("dir/deep/file", "two")),
        ("an entry deep in a tree", Question::Tree("dir".into()), |scratch| scratch.write("dir/deep/new", "")),
        ("where a link leads", link("link"), |scratch| {
            fs::remove_file(scratch.path("link")).unwrap();
            symlink("b.src", scratch.path("link")).unwrap();
        }),
        ("a link in place of a file", file("a.src"), |scratch| {
            fs::rename(scratch.path("a.src"), scratch.path("moved.src")).unwrap();
            symlink("moved.src", scratch.path("a.src")).unwrap();
        }),
        ("a right", Question::May("a.src".into(), "write".into()), |scratch| {
            fs::set_permissions(scratch.path("a.src"), fs::Permissions::from_mode(0o444)).unwrap();
        }),
        ("an output", file("b.src"), |scratch| scratch.write("out/u", "edited")),
    ];
    for (name, question, edit) in cases {
        for keeps_layers in [true, false] {
            let scratch = Scratch::new();
            units(&scratch);
            scratch.write("dir/one", "one");
            scratch.write("dir/deep/file", "one");
            symlink("a.src", scratch.path("link")).unwrap();
            later();
            let runs = |name: &str| {
                scratch.write("out/u", "made");
                let got = World::new(scratch.path("")).answer(&question).unwrap();
                with_path(done(name, vec![Asked::Got(question.clone(), got)]), "text", "out/u")
            };
            let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), runs);
            scratch.drive(&mut plugin);
            // The second run keeps the unit by its record, and the third by what the second kept.
            if keeps_layers {
                later();
                scratch.drive(&mut plugin);
            }
            later();
            let same = guessing(&scratch, &mut plugin, || Ok(true)).unwrap();
            assert_eq!(same["u"], KEPT, "{name}, layers {keeps_layers}: nothing changed");
            let loads = || {
                edit(&scratch);
                Ok(true)
            };
            let error = guessing(&scratch, &mut plugin, loads).unwrap_err();
            assert!(error.starts_over(), "{name}, layers {keeps_layers}: {error}");
        }
    }
}

/// The directories on the way to a file get entries all the time, as `/tmp` does, and that is nothing the run rests on.
#[test]
fn an_entry_that_nobody_asked_for_does_not_end_the_run() {
    let scratch = Scratch::new();
    let mut plugin = plugin(&scratch);
    scratch.drive(&mut plugin);
    later();
    let loads = || {
        scratch.write("beside", "new");
        scratch.write("out/beside", "new");
        Ok(true)
    };
    let ends = guessing(&scratch, &mut plugin, loads).unwrap();
    assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
}

/// Every way into the store and out of it is shut, also for a plug-in that has the store in its hands.
#[test]
fn nothing_gets_into_a_shut_store_nor_out_of_it() {
    let scratch = Scratch::new();
    scratch.write("a", "one");
    let store = scratch.store();
    let content = store.put(&scratch.path("a"), &mut Search::nothing()).unwrap().unwrap();
    store.shut();
    let before = all(scratch.store_dir().parent().unwrap());
    let refused = |what: &str, error: Option<Error>| {
        let error = error.unwrap_or_else(|| panic!("{what} was let through"));
        assert!(error.starts_over(), "{what}: {error}");
    };
    scratch.write("b", "two");
    let scratch_b = scratch.path("b");
    refused("an output", store.put(&scratch_b, &mut Search::nothing()).err());
    refused("one through a link", store.put_through(&scratch_b, &mut Search::nothing()).err());
    refused("what is put back", store.restore(&content, &scratch.path("c"), true).err());
    refused("the digests", store.keep_stamps(&Default::default()).err());
    refused("a file of the plug-in", store.write_whole(&scratch.path("a"), b"d").err());
    refused("what an edit was", store.keep_original(&scratch.path("a"), b"1", b"2").err());
    refused("the halves", store.clean(&scratch.path("")).err());
    refused("the uses", store.keep_uses().err());
    fs::remove_file(&scratch_b).unwrap();
    assert!(before == all(scratch.store_dir().parent().unwrap()), "something was written");
    store.unshut();
    store.write_whole(&scratch.path("a"), b"d").unwrap();
    assert_eq!(scratch.read("a"), "d");
}

/// After a gate that did not open, nothing is let through any more, also not by whoever goes on after the error. After one that
/// opened, what an engine left that was killed is removed, as at the start of any other run.
#[test]
fn the_gate_stays_as_it_was_found() {
    let scratch = Scratch::new();
    let mut plugin = plugin(&scratch);
    scratch.drive(&mut plugin);
    let half = scratch.path("out/.a.incremental-1");
    fs::write(&half, "half").unwrap();
    fs::write(scratch.store().halves().join("note"), half.as_os_str().as_bytes()).unwrap();

    let mut engine = begun(&scratch, &mut plugin, || Ok(false)).unwrap();
    assert!(engine.store().is_shut(), "it began open");
    for turn in 0..2 {
        assert!(engine.pass().unwrap_err().starts_over(), "turn {turn}");
        assert!(engine.close().unwrap_err().starts_over(), "turn {turn}");
        assert!(engine.store().is_shut() && half.exists(), "turn {turn}");
    }
    drop(engine);

    let mut engine = begun(&scratch, &mut plugin, || Ok(true)).unwrap();
    assert!(half.exists(), "something was removed before the gate");
    engine.pass().unwrap();
    assert!(!engine.store().is_shut() && !half.exists());
    engine.pass().unwrap();
}

/// A result that is taken back stays taken back, so that is a thing that stays.
#[test]
fn no_result_is_taken_back_on_a_guess() {
    let scratch = Scratch::new();
    let mut plugin = plugin(&scratch);
    scratch.drive(&mut plugin);
    let record = scratch.store().records("a")[0].clone();
    let before = all(scratch.store_dir().parent().unwrap());
    let error = begun(&scratch, &mut plugin, || Ok(false)).unwrap().withdraw(&record, "a test").unwrap_err();
    assert!(error.starts_over(), "{error}");
    assert!(before == all(scratch.store_dir().parent().unwrap()), "something stayed");
    begun(&scratch, &mut plugin, || Ok(true)).unwrap().withdraw(&record, "a test").unwrap();
    assert_ne!(scratch.drive(&mut plugin)["a"], KEPT);
}

/// [`Store::shut`] is of one opened store: the next one that is opened writes.
#[test]
fn another_store_of_the_same_directory_is_not_shut() {
    let scratch = Scratch::new();
    scratch.store().shut();
    let store: Store = scratch.store();
    assert!(!store.is_shut());
    let answer = World::new(scratch.path("")).answer(&file("nothing"));
    assert_eq!(answer, Some(Answer::Absent));
}
