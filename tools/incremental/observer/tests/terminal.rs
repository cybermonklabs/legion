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
fn terminal(rows: u16) -> (OwnedFd, OwnedFd) {
    let (mut ours, mut its) = (0, 0);
    let none = std::ptr::null_mut();
    let mut size = libc::winsize { ws_row: rows, ws_col: 80, ws_xpixel: 0, ws_ypixel: 0 };
    assert_eq!(unsafe { libc::openpty(&raw mut ours, &raw mut its, none, none.cast(), &raw mut size) }, 0);
    // The work gets neither: it would hold the other end.
    for one in [ours, its] {
        assert_eq!(unsafe { libc::fcntl(one, libc::F_SETFD, libc::FD_CLOEXEC) }, 0);
    }
    unsafe { (OwnedFd::from_raw_fd(ours), OwnedFd::from_raw_fd(its)) }
}

/// Runs the work under a recorder that is in a session of its own, which has a terminal or not, and whose standard error is one or a
/// file. Gives what the work said and what the record says.
fn run(scratch: &Scratch, has: bool, is: bool) -> (String, String) {
    let at = scratch.at.join(format!("{has}-{is}"));
    std::fs::create_dir(&at).unwrap();
    std::fs::write(at.join("said"), "").unwrap();
    let record = recorded(scratch, &at, has, is, WORK);
    (std::fs::read_to_string(at.join("said")).unwrap(), fact(&record, "terminal").expect("the fact"))
}

/// What the record has of this fact of the machine.
fn fact(record: &str, name: &str) -> Option<String> {
    let after = record.split(&format!("{{\"host\":\"{name}\"}},\"got\":{{\"found\":\"")).nth(1)?;
    Some(after.split('"').next().unwrap().to_owned())
}

/// The record of this work, with a terminal of 24 rows or none.
fn recorded(scratch: &Scratch, at: &std::path::Path, has: bool, is: bool, work: &str) -> String {
    recorded_at(scratch, at, has.then_some(24), is, work)
}

/// The same with a terminal of so many rows.
fn recorded_at(scratch: &Scratch, at: &std::path::Path, rows: Option<u16>, is: bool, work: &str) -> String {
    let (_ours, its) = terminal(rows.unwrap_or(24));
    let has = rows.is_some();
    let log = std::fs::File::create(scratch.at.join("log")).unwrap();
    let errors = if is { Stdio::from(its.try_clone().unwrap()) } else { log.into() };
    let mut recorder = Command::new(env!("CARGO_BIN_EXE_incremental-observe"));
    recorder.args(["run", "-o", "../record", "--variable", "PATH", "--", "/bin/sh", "-c", work]);
    recorder.current_dir(at).stdin(Stdio::null()).stdout(Stdio::null()).stderr(errors);
    let its = std::os::fd::AsRawFd::as_raw_fd(&its);
    let own = move || {
        let is_done = unsafe { libc::setsid() } >= 0 && (!has || unsafe { libc::ioctl(its, libc::TIOCSCTTY, 0) } == 0);
        if is_done { Ok(()) } else { Err(std::io::Error::last_os_error()) }
    };
    assert!(unsafe { recorder.pre_exec(own) }.status().unwrap().success());
    std::fs::read_to_string(scratch.at.join("record")).unwrap()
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

/// Who gives each unit a pipe says that `terminal` does not count, and then nothing else tells of a unit that goes round the pipe.
#[test]
fn an_open_of_the_terminal_of_the_session_has_a_fact_of_its_own() {
    let scratch = Scratch::new("tty");
    let at = scratch.at.join("work");
    std::fs::create_dir(&at).unwrap();
    std::os::unix::fs::symlink("/dev/tty", at.join("link")).unwrap();
    let (none, one) = (Some("opens none"), Some("opens one, 24 rows of 80"));
    let reads = "what somebody types there is not in the record";
    let mut wrong = Vec::new();
    for (has, work, wants, is_gap) in [
        (false, ": < /dev/tty", none, false),
        (false, ": > /dev/tty", none, false),
        (false, ": <> link", none, false),
        (true, ": < /dev/tty", one, true),
        (true, ": <> /dev/tty", one, true),
        (true, ": < link", one, true),
        // What goes out to it brings nothing in.
        (true, ": > /dev/tty", one, false),
        (true, ": >> link", one, false),
        // These open none.
        (true, "[ -e /dev/tty ] && [ -c link ] && ls -lL /dev/tty link", None, false),
        (true, ": < /dev/null", None, false),
    ] {
        let record = recorded(&scratch, &at, has, false, &format!("( {work} ) 2> /dev/null; :"));
        let got = (fact(&record, "tty"), record.contains(reads));
        println!("{has}, {work}: {got:?}");
        if (got.0.as_deref(), got.1) != (wants, is_gap) {
            wrong.push((has, work, got));
        }
    }
    assert!(wrong.is_empty(), "{wrong:#?}");
}

/// Who only writes to the terminal can still ask how large it is.
#[test]
fn the_fact_of_the_terminal_has_its_size() {
    let scratch = Scratch::new("tty-size");
    let at = scratch.at.join("work");
    std::fs::create_dir(&at).unwrap();
    let facts = [24, 50].map(|rows| {
        let record =
            recorded_at(&scratch, &at, Some(rows), false, "( stty size <&3 > said ) 3> /dev/tty 2> /dev/null; :");
        assert!(!record.contains("what somebody types"), "it is open for writing alone");
        (fact(&record, "tty").expect("the fact"), std::fs::read_to_string(at.join("said")).unwrap())
    });
    println!("{facts:#?}");
    assert_eq!(facts.each_ref().map(|(_, said)| said.as_str()), ["24 80\n", "50 80\n"], "what the work finds");
    assert_ne!(facts[0].0, facts[1].0);
}

/// Whoever knows its name can open the terminal of somebody else. One that the work made itself has nothing from outside: what comes in
/// there the work wrote to the other end.
#[test]
fn a_terminal_by_its_number_counts_only_where_the_work_made_it() {
    let scratch = Scratch::new("tty-number");
    let at = scratch.at.join("work");
    std::fs::create_dir(&at).unwrap();
    let (ours, its) = terminal(24);
    let name = std::fs::read_link(format!("/proc/self/fd/{}", std::os::fd::AsRawFd::as_raw_fd(&its))).unwrap();
    let name = name.to_str().unwrap();
    assert!(name.starts_with("/dev/pts/"), "UNKNOWN: this terminal has no number: {name}");
    std::os::unix::fs::symlink(name, at.join("link")).unwrap();
    std::fs::write(at.join("there"), "").unwrap(); // the program below looks at it
    let foreign = "it is the terminal of somebody else";
    let mut wrong = Vec::new();
    for (work, is_gap) in [
        (format!(": < {name} && echo there > said"), true),
        (format!(": > {name} && echo there > said"), true),
        (format!("stty size < {name} > said"), true),
        (": <> link && echo there > said".to_owned(), true),
        // Its first process has the first end, and only the second one opens the other.
        (format!("{} hears terminal && echo there > said", env!("CARGO_BIN_EXE_odd")), false),
        // These open none.
        (format!("ls -l {name} > said"), false),
        (": < /dev/null && echo there > said".to_owned(), false),
    ] {
        std::fs::write(at.join("said"), "").unwrap();
        let record = recorded(&scratch, &at, false, false, &format!("( {work} ) 2> /dev/null; :"));
        assert_ne!(std::fs::read_to_string(at.join("said")).unwrap(), "", "UNKNOWN: this did nothing: {work}");
        let of_device = record.matches("\"device").count();
        println!("{work}: {} {of_device}", record.contains(foreign));
        if record.contains(foreign) != is_gap || !is_gap && of_device != 0 {
            wrong.push((work, record.contains(foreign), of_device));
        }
    }
    assert!(wrong.is_empty(), "{wrong:#?}");
    // Work that has the other end from the start did not make the pair, and its record says so in another way.
    assert_eq!(unsafe { libc::fcntl(std::os::fd::AsRawFd::as_raw_fd(&ours), libc::F_SETFD, 0) }, 0);
    let record = recorded(&scratch, &at, false, false, &format!("( : < {name} ) 2> /dev/null; :"));
    assert!(record.contains("was open at the start: /dev/pts/ptmx") || record.contains(foreign), "{record}");
}
