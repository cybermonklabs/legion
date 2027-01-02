//! Whether a full pipe lets its writer wait or refuses more is a setting of the pipe, and each program that writes to it can
//! change it for all others. Bun does so with its error output, which a plug-in shares with the engine. The engine waits in
//! both cases. Where the reader is gone, it says so and ends as after any other error.
#![allow(missing_docs)]

mod common;

use common::{Scratch, engine_program, program_at};
use std::io::{ErrorKind, PipeReader, PipeWriter, Read, Write, pipe};
use std::os::fd::AsRawFd;
use std::process::{Child, Command, Stdio};
use std::time::{Duration, Instant};

/// A pipe that refuses more while it is full, and the number of bytes that fill it.
fn full_pipe() -> (PipeReader, PipeWriter, usize) {
    let (from, mut to) = pipe().unwrap();
    // SAFETY: the calls change the setting of this pipe alone.
    let done = unsafe {
        let now = libc::fcntl(to.as_raw_fd(), libc::F_GETFL);
        libc::fcntl(to.as_raw_fd(), libc::F_SETFL, now | libc::O_NONBLOCK)
    };
    assert_eq!(done, 0);
    let mut full = 0;
    loop {
        match to.write(&[b'.'; 4096]) {
            Ok(more) => full += more,
            Err(error) if error.kind() == ErrorKind::WouldBlock => return (from, to, full),
            Err(error) => panic!("{error}"),
        }
    }
}

/// Starts it with such a pipe for both outputs. Nobody reads until it ended or a second is over. Gives what came then, page by
/// page, and the exit code.
fn read_late(mut engine: Command, input: &str) -> (String, Option<i32>) {
    let (mut from, to, full) = full_pipe();
    let mut child: Child = engine.stdin(Stdio::piped()).stdout(to.try_clone().unwrap()).stderr(to).spawn().unwrap();
    // It holds the other ends of the pipe.
    drop(engine);
    child.stdin.take().unwrap().write_all(input.as_bytes()).unwrap();
    let began = Instant::now();
    while child.try_wait().unwrap().is_none() && began.elapsed() < Duration::from_secs(1) {
        std::thread::sleep(Duration::from_millis(5));
    }
    let (mut said, mut page) = (Vec::new(), [0; 4096]);
    loop {
        match from.read(&mut page).unwrap() {
            0 => break,
            got => said.extend_from_slice(&page[..got]),
        }
    }
    let code = child.wait().unwrap().code();
    (String::from_utf8(said.split_off(full)).unwrap(), code)
}

/// A run of the toy plug-in.
fn run(scratch: &Scratch) -> Command {
    scratch.write("lines.txt", "one\ntwo\n");
    let mut engine = engine_program();
    engine.arg("run").arg("--store").arg(scratch.store_dir()).arg("--root").arg(scratch.path(""));
    engine.env("INCREMENTAL_PROFILE", "1").args(["--", program_at(env!("CARGO_BIN_EXE_toy-plugin"))]);
    engine
}

#[test]
fn a_late_reader_gets_each_line_of_a_run() {
    let scratch = Scratch::new();
    let (said, code) = read_late(run(&scratch), "");
    let begin = |line: &str| line.split([':', '{']).next().unwrap().to_owned();
    let mut lines: Vec<String> = said.lines().map(begin).collect();
    lines.retain(|line| !line.is_empty());
    assert_eq!(
        (lines, code),
        (["ran       count", "ran       first", "ran       upper"].map(str::to_owned).into(), Some(0)),
        "{said}"
    );
    assert!(said.contains(r#"{"profile":"#), "{said}");
}

/// The text has more bytes than a full pipe takes at once when its reader took one page.
#[test]
fn a_late_reader_gets_all_of_a_long_error() {
    let option = format!("--{}", "no".repeat(10_000));
    let mut engine = engine_program();
    engine.args(["run", &option]);
    let (said, code) = read_late(engine, "");
    assert!(said.starts_with(&format!("incremental: {option} is no option\nusage: ")), "{said}");
    assert!(said.ends_with("which it says.\n") && code == Some(2), "{code:?}: {said}");
}

#[test]
fn a_late_host_gets_each_answer() {
    let scratch = Scratch::new();
    let mut engine = engine_program();
    engine.args(["host", "--maker", "late=1", "--store"]).arg(scratch.store_dir()).arg("--root").arg(scratch.path(""));
    let (said, code) = read_late(engine, &"\"done\"\n".repeat(3));
    assert_eq!((said.as_str(), code), ("\"done\"\n\"done\"\n\"done\"\n", Some(0)));
}

#[test]
fn a_reader_that_is_gone_ends_the_run_with_an_error() {
    let (scratch, gone) = (Scratch::new(), || pipe().unwrap().1);
    let out = run(&scratch).stdout(gone()).output().unwrap();
    let said = String::from_utf8(out.stderr).unwrap();
    assert!(said.ends_with("incremental: the standard output: Broken pipe (os error 32)\n"), "{said}");
    assert_eq!(out.status.code(), Some(2), "{said}");
    // The units ran, and what they gave is kept.
    let out = run(&scratch).output().unwrap();
    let said = String::from_utf8(out.stdout).unwrap();
    assert!(said.lines().count() == 3 && said.lines().all(|line| line.starts_with("kept ")), "{said}");

    let both = run(&scratch).stdout(gone()).stderr(gone()).status().unwrap();
    assert_eq!(both.code(), Some(2));
    // Nobody reads the notes, and the lines of the units and the exit code say how it went.
    let out = run(&scratch).stderr(gone()).stdout(Stdio::piped()).spawn().unwrap().wait_with_output().unwrap();
    assert_eq!((out.stdout.split(|byte| *byte == b'\n').count(), out.status.code()), (4, Some(0)));
}
