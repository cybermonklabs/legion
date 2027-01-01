//! What a run left at each output, as the plug-in says it in the `ran` line (`left`): the engine keeps an output that is named
//! there only where its store reads that. Somebody can write in the place of an output between the end of the run and that read.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::{Asked, Output, Question, Ran, Unit, Why};
use incremental::world::{self, digest};
use serde_json::{Value, json};
use std::cell::{Cell, RefCell};
use std::fs;
use std::os::unix::fs::{FileExt, MetadataExt, PermissionsExt, symlink};
use std::path::Path;
use std::thread::sleep;
use std::time::Duration;

/// Longer than a tick of the clock of a file system.
fn a_tick() {
    sleep(Duration::from_millis(60));
}

/// The `ran` line with `left` beside its outputs, as a plug-in writes it. An engine from before `left` refuses such a line: it
/// gets it without `left` then, as from a plug-in that can not say it, so that a scene shows what that engine keeps.
fn with_left(ran: Ran, left: Value) -> Ran {
    let mut line = serde_json::to_value(&ran).unwrap();
    line["left"] = left;
    match serde_json::from_value(line) {
        Ok(ran) => ran,
        Err(error) if error.to_string().contains("unknown field `left`") => ran,
        Err(error) => panic!("{error}"),
    }
}

/// The stamp of what is at this path itself, as `fstat(2)` gives it and a plug-in says it.
fn stamp_of(path: &Path) -> Value {
    let there = fs::symlink_metadata(path).unwrap();
    json!({
        "device": there.dev(),
        "inode": there.ino(),
        "size": there.size(),
        "mode": there.mode(),
        "changed": [there.ctime(), there.ctime_nsec()],
        "modified": [there.mtime(), there.mtime_nsec()],
    })
}

/// The content of a file or a directory as the engine writes it.
fn content_of(path: &Path) -> String {
    world::content(path, &mut |object| object.digest()).unwrap()
}

/// Somebody writes these bytes over the first ones of the file, which stays the same file: an editor that saves in place, or a
/// process that the run left behind.
fn write_in_place(path: &Path, bytes: &[u8]) {
    fs::OpenOptions::new().write(true).open(path).unwrap().write_all_at(bytes, 0).unwrap();
}

/// The run leaves `x` at its output `o`, and the plug-in says what it left as `say` gives it. In the first run somebody writes
/// `y` in its place before the engine reads it, so the store has `y`, which no run made. The record is not complete: the next
/// run starts the unit, says why in the unit's words, and keeps nothing with `y`. The one after it keeps.
fn written_in_place_is_not_kept(say: fn(&Path) -> Value) {
    let scratch = Scratch::new();
    let out = scratch.path("out");
    let runs = Cell::new(0);
    let run = |_: &str| {
        runs.set(runs.get() + 1);
        fs::write(&out, "x").unwrap();
        let left = json!({"o": say(&out)});
        if runs.get() == 1 {
            a_tick();
            write_in_place(&out, b"y");
        }
        with_left(with_path(done("u", Vec::new()), "o", "out"), left)
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    assert_eq!(scratch.drive(&mut plugin)["u"], End::Ran(Why::NoRecord, None));
    assert_eq!(scratch.read("out"), "y");
    let end = &scratch.drive(&mut plugin)["u"];
    assert!(
        ran_without(end, "incomplete/output_not_left", "its output o is not what its run left there"),
        "kept with y, which its run did not leave: {end:?}"
    );
    assert_eq!((runs.get(), scratch.read("out").as_str()), (2, "x"));
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "what its run left is there");
}

#[test]
fn an_output_written_in_place_after_its_digest_was_said_is_not_kept() {
    written_in_place_is_not_kept(|_| json!({"digest": digest(b"x")}));
}

/// The same with the stamp of the file: the write in place a tick later moves its times.
#[test]
fn an_output_written_in_place_after_its_stamp_was_said_is_not_kept() {
    written_in_place_is_not_kept(|out| json!({"stamp": stamp_of(out)}));
}

/// A plug-in that gives `reader` what the run of `u` left, whatever lies at the place of its output: here `x`, where somebody put
/// `y` before the engine read it. What `reader` makes of it would stand in the store as made of `y`. So `u` fails, `reader` does
/// not run, and the next run makes both, of `x`. In the control the plug-in does not say that it gives what was left: `reader`
/// runs, and its record is complete.
#[test]
fn what_is_not_left_there_fails_where_the_plug_in_gives_what_was_left() {
    for gives in [true, false] {
        let scratch = Scratch::new();
        let (out, runs) = (scratch.path("out"), RefCell::new(Vec::new()));
        let run = |name: &str| {
            runs.borrow_mut().push(name.to_owned());
            if name == "reader" {
                let made = Question::Output("u".to_owned(), "o".to_owned());
                fs::write(scratch.path("made"), "of x").unwrap();
                return with_path(done(name, vec![Asked::Alone(made)]), "m", "made");
            }
            fs::write(&out, "x").unwrap();
            if runs.borrow().len() == 1 {
                a_tick();
                write_in_place(&out, b"y");
            }
            with_left(with_path(done(name, Vec::new()), "o", "out"), json!({"o": {"digest": digest(b"x")}}))
        };
        let reader = Unit { needs: vec!["u".to_owned()], ..unit("reader") };
        let mut plugin = Closures::new(vec![unit("u"), reader], |_, asked| yes(asked), run);
        plugin.gives_what_was_left = gives;
        let ends = scratch.drive(&mut plugin);
        if !gives {
            assert!(ends.values().all(|end| matches!(end, End::Ran(..))), "{ends:?}");
            continue;
        }
        let End::Failed(_, why) = &ends["u"] else { panic!("{ends:?}") };
        assert!(why.contains("its output o is not what its run left there"), "{why}");
        assert!(!ends["reader"].is_good(), "{ends:?}");
        assert_eq!(*runs.borrow(), ["u"]);
        let ends = scratch.drive(&mut plugin);
        assert!(ends.values().all(|end| matches!(end, End::Ran(..))), "{ends:?}");
        assert_eq!(
            (scratch.read("out").as_str(), &runs.borrow()[1..]),
            ("x", &["u".to_owned(), "reader".to_owned()][..])
        );
        let ends = scratch.drive(&mut plugin);
        assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
    }
}

/// The control: each form of what a run left, where the store reads that. The record is complete, and the next run keeps the
/// unit. Of a file, the digest of its bytes is enough, also where its owner may run it; of a directory and of a link, it is
/// their content as the engine writes it.
#[test]
fn what_the_run_left_and_the_store_reads_keeps_its_unit() {
    let scratch = Scratch::new();
    scratch.write("target", "t");
    let run = |name: &str| {
        let out = scratch.path(name);
        let said = match name {
            "dir" => {
                fs::create_dir_all(&out).unwrap();
                fs::write(out.join("a"), "x").unwrap();
                json!({"digest": content_of(&out)})
            }
            "link" => {
                let _ = fs::remove_file(&out);
                symlink("target", &out).unwrap();
                json!({"digest": world::link_content(b"target")})
            }
            _ => {
                fs::write(&out, "x").unwrap();
                if name.starts_with("program") {
                    fs::set_permissions(&out, fs::Permissions::from_mode(0o755)).unwrap();
                }
                match name {
                    "stamp" => json!({"stamp": stamp_of(&out)}),
                    "program_as_content" => json!({"digest": content_of(&out)}),
                    _ => json!({"digest": digest(b"x")}),
                }
            }
        };
        with_left(with_path(done(name, Vec::new()), "o", name), json!({"o": said}))
    };
    let names = ["digest", "stamp", "program", "program_as_content", "dir", "link"];
    let mut plugin = Closures::new(names.map(unit).into(), |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
}

/// A host that keeps a copy of each output in its cache names it (`copies`), and the store keeps that file as its object where
/// nobody may write it: the stamp is then that of the store's read there. `itself` is the output linked into the cache, as a
/// checkout by hard links leaves it, and `beside` another file with the same bytes. The plug-in takes the stamp after it made
/// its copy, as a link moves the time of a change.
#[test]
fn a_stamp_holds_where_the_store_keeps_the_copy_of_the_host() {
    let scratch = Scratch::new();
    let cache = scratch.store_dir().with_file_name("cache");
    fs::create_dir_all(&cache).unwrap();
    let run = |name: &str| {
        let (out, copy) = (scratch.path(name), cache.join(name));
        let _ = fs::remove_file(&copy);
        fs::write(&out, name).unwrap();
        if name == "itself" {
            fs::set_permissions(&out, fs::Permissions::from_mode(0o444)).unwrap();
            fs::hard_link(&out, &copy).unwrap();
        } else {
            fs::write(&copy, name).unwrap();
            fs::set_permissions(&copy, fs::Permissions::from_mode(0o444)).unwrap();
        }
        let mut ran = with_path(done(name, Vec::new()), "o", name);
        ran.copies.insert(out.clone(), copy);
        with_left(ran, json!({"o": {"stamp": stamp_of(&out)}}))
    };
    let names = ["itself", "beside"];
    let mut plugin = Closures::new(names.map(unit).into(), |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    let number = |path: &Path| fs::metadata(path).map(|there| (there.dev(), there.ino())).unwrap();
    for name in names {
        let object = scratch.store_dir().join("objects").join(digest(name.as_bytes()));
        assert_eq!(number(&object), number(&cache.join(name)), "{name}: the store took a copy of its own");
    }
}

/// A stamp is of a plain file alone: one of a directory or of a link says nothing of what is in it. A name in `left` that is
/// no output of the line, and a text output, are not what a run left at a place either. Each of them makes the record not
/// complete.
#[test]
fn a_stamp_of_what_is_no_file_and_a_name_of_no_path_output_are_not_what_a_run_left() {
    let scratch = Scratch::new();
    scratch.write("target", "t");
    let run = |name: &str| {
        let out = scratch.path(name);
        let path_output = || with_path(done(name, Vec::new()), "o", name);
        match name {
            "dir" => {
                fs::create_dir_all(&out).unwrap();
                fs::write(out.join("a"), "x").unwrap();
                with_left(path_output(), json!({"o": {"stamp": stamp_of(&out)}}))
            }
            "link" => {
                let _ = fs::remove_file(&out);
                symlink("target", &out).unwrap();
                with_left(path_output(), json!({"o": {"stamp": stamp_of(&out)}}))
            }
            "text" => {
                let mut ran = done(name, Vec::new());
                ran.outputs.insert("o".to_owned(), Output::Text("x".to_owned()));
                with_left(ran, json!({"o": {"digest": digest(b"x")}}))
            }
            _ => {
                fs::write(&out, "x").unwrap();
                with_left(path_output(), json!({"p": {"digest": digest(b"x")}}))
            }
        }
    };
    let names = ["dir", "link", "text", "no_such_output"];
    let mut plugin = Closures::new(names.map(unit).into(), |_, asked| yes(asked), run);
    let first = scratch.drive(&mut plugin);
    assert!(first.values().all(|end| *end == End::Ran(Why::NoRecord, None)), "{first:?}");
    let ends = scratch.drive(&mut plugin);
    for name in names {
        assert!(ran_without(&ends[name], "incomplete/output_not_left", ""), "{name} was kept: {:?}", ends[name]);
    }
}

/// Without `left` nobody says what the run left, and the engine keeps what its store reads, as it always did: also where
/// somebody wrote in the place of the output before that. A line without it has no `left`.
#[test]
fn without_left_an_output_is_kept_as_the_store_reads_it() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        let out = scratch.path(name);
        fs::write(&out, "x").unwrap();
        if name == "in_place" {
            a_tick();
            write_in_place(&out, b"y");
        }
        with_path(done(name, Vec::new()), "o", name)
    };
    let names = ["as_left", "in_place"];
    let mut plugin = Closures::new(names.map(unit).into(), |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    assert_eq!((scratch.read("as_left"), scratch.read("in_place")), ("x".to_owned(), "y".to_owned()));
    let line = serde_json::to_value(with_path(done("u", Vec::new()), "o", "out")).unwrap();
    assert_eq!(line.get("left"), None, "{line}");
}
