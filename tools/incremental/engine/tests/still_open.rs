//! An output that is still open for writing when its unit ends. The engine notes each file that somebody keeps open for the
//! whole process, and from the fourth on it waits only a little for the others, so these tests have a program of their own.
#![cfg(target_os = "linux")]
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::clock::settle;
use incremental::drive::End;
use incremental::message::Ran;
use std::fs::{self, File};
use std::io::Read;
use std::path::PathBuf;
use std::process::{Child, Stdio};
use std::sync::mpsc::{Sender, channel};
use std::thread::{sleep, spawn};
use std::time::Duration;

fn ran(end: &End) -> bool {
    matches!(end, End::Ran(..))
}

/// The work of a unit `u` whose process starts a program that has the output open for writing, as each program has the open
/// files of its starter until it runs its own code. The program ends when its input does: after this time, or not by itself.
/// Then the unit waits as each plug-in does before it says that a unit ended.
fn leaves_open(out: PathBuf, held: Option<Duration>, started: Sender<Child>) -> impl FnMut(&str) -> Ran {
    move |_| {
        fs::write(&out, "made").unwrap();
        let writer = File::options().append(true).open(&out).unwrap();
        let mut holds = program("sh");
        holds.args(["-c", "echo runs >&2; read line"]).stdin(Stdio::piped()).stdout(writer).stderr(Stdio::piped());
        let mut child = holds.spawn().unwrap();
        // The time of its own start is not what this measures.
        child.stderr.take().unwrap().read_exact(&mut [0]).unwrap();
        if let Some(held) = held {
            let input = child.stdin.take();
            spawn(move || {
                sleep(held);
                drop(input);
            });
        }
        started.send(child).unwrap();
        settle(std::slice::from_ref(&out));
        with_path(done("u", Vec::new()), "text", "out")
    }
}

/// How the unit ends in the run after that.
fn next_end(held: Option<Duration>) -> End {
    let scratch = Scratch::new();
    let (started, programs) = channel();
    let run = leaves_open(scratch.path("out"), held, started);
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    assert!(ran(&scratch.drive(&mut plugin)["u"]));
    let end = scratch.drive(&mut plugin)["u"].clone();
    for mut program in programs.try_iter() {
        drop(program.stdin.take());
        program.wait().unwrap();
    }
    assert!(end == KEPT || ran_without(&end, "incomplete/output_open", "open for writing"), "{end:?}");
    end
}

/// That is no reason to run the unit again. The wait of the engine has an end, and on a busy machine the program can need
/// longer than that to let the output go, so one of three attempts is enough. An engine that does not wait keeps none.
#[test]
fn an_output_that_a_program_of_the_unit_has_open_for_a_moment_is_kept() {
    assert!((0..3).any(|_| next_end(Some(Duration::from_millis(40))) == KEPT));
}

/// The control: a program that keeps the output open can write to it at any time. The wait has an end, and the unit is not kept.
#[test]
fn an_output_that_a_program_of_the_unit_keeps_open_is_not_kept() {
    assert_ne!(next_end(None), KEPT);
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
