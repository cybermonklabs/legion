//! What a record says of the terminal. A program can have one in two ways: one of its first three descriptors is a terminal, or its
//! session has one, which it opens as `/dev/tty`. Neither says anything of the other: `make 2> log` has only the second.

mod common;

use common::Scratch;
use std::os::fd::{FromRawFd, OwnedFd};
use std::os::unix::process::CommandExt;
use std::process::{Command, Stdio};

/// What the work says of its terminal: whether it can open it, and whether its standard error is one.
const WORK: &str = "( : > /dev/tty ) 2> /dev/null && echo opens > said; [ -t 2 ] && echo is >> said; :";

/// The two ends of a terminal that nobody has yet.
fn terminal() -> (OwnedFd, OwnedFd) {
    let (mut ours, mut its) = (0, 0);
    let none = std::ptr::null_mut();
    assert_eq!(unsafe { libc::openpty(&raw mut ours, &raw mut its, none, none.cast(), none.cast()) }, 0);
    unsafe { (OwnedFd::from_raw_fd(ours), OwnedFd::from_raw_fd(its)) }
}

/// Runs the work under a recorder that is in a session of its own, which has a terminal or not, and whose standard error is one or a
/// file. Gives what the work said and what the record says.
fn run(scratch: &Scratch, has: bool, is: bool) -> (String, String) {
    let at = scratch.at.join(format!("{has}-{is}"));
    std::fs::create_dir(&at).unwrap();
    std::fs::write(at.join("said"), "").unwrap();
    let (_ours, its) = terminal();
    let log = std::fs::File::create(scratch.at.join("log")).unwrap();
    let errors = if is { Stdio::from(its.try_clone().unwrap()) } else { log.into() };
    let mut recorder = Command::new(env!("CARGO_BIN_EXE_incremental-observe"));
    recorder.args(["run", "-o", "../record", "--variable", "PATH", "--", "/bin/sh", "-c", WORK]);
    recorder.current_dir(&at).stdin(Stdio::null()).stdout(Stdio::null()).stderr(errors);
    let its = std::os::fd::AsRawFd::as_raw_fd(&its);
    let own = move || {
        let is_done = unsafe { libc::setsid() } >= 0 && (!has || unsafe { libc::ioctl(its, libc::TIOCSCTTY, 0) } == 0);
        if is_done { Ok(()) } else { Err(std::io::Error::last_os_error()) }
    };
    assert!(unsafe { recorder.pre_exec(own) }.status().unwrap().success());
    let record = std::fs::read_to_string(scratch.at.join("record")).unwrap();
    let fact = record.split("{\"host\":\"terminal\"},\"got\":{\"found\":\"").nth(1).expect("the fact");
    (std::fs::read_to_string(at.join("said")).unwrap(), fact.split('"').next().unwrap().to_owned())
}

/// Else a result that hangs on the terminal would be kept where another one comes out.
#[test]
fn where_the_work_finds_another_terminal_the_record_says_another_thing() {
    let scratch = Scratch::new("terminal");
    let all = [(true, true), (true, false), (false, true), (false, false)].map(|(has, is)| run(&scratch, has, is));
    println!("{all:#?}");
    let said = all.each_ref().map(|(said, _)| said.as_str());
    assert_eq!(said, ["opens\nis\n", "opens\n", "is\n", ""], "what the work finds");
    for (at, one) in all.iter().enumerate() {
        let same = all[at + 1..].iter().find(|other| other.1 == one.1);
        assert_eq!(same, None, "the record says the same as for {one:?}");
    }
    assert_eq!((&*all[0].1, &*all[3].1), ("yes", "no"), "as in each record until now");
}
