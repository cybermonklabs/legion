//! What a record says of the terminal. A program can have one in two ways: one of its first three descriptors is a terminal, or its
//! session has one, which it opens as `/dev/tty`. Neither says anything of the other: `make 2> log` has only the second.

mod common;

use common::Scratch;
use std::os::fd::{FromRawFd, OwnedFd};
use std::os::unix::process::CommandExt;
use std::process::{Command, Stdio};

/// What the work says of its terminal: whether it can open it, and whether its standard error is one.
const WORK: &str = "( : > /dev/tty ) 2> /dev/null && echo opens > said; [ -t 2 ] && echo is >> said; :";

/// The two ends of a terminal that nobody has yet. No program that another test starts meanwhile gets them.
fn terminal(rows: u16) -> (OwnedFd, OwnedFd) {
    let how = libc::O_RDWR | libc::O_NOCTTY | libc::O_CLOEXEC;
    let size = libc::winsize { ws_row: rows, ws_col: 80, ws_xpixel: 0, ws_ypixel: 0 };
    unsafe {
        let ours = libc::posix_openpt(how);
        let mut name = [0; 64];
        assert_eq!((libc::unlockpt(ours), libc::ptsname_r(ours, name.as_mut_ptr(), name.len())), (0, 0));
        let its = libc::open(name.as_ptr(), how);
        assert!(its >= 0 && libc::ioctl(its, libc::TIOCSWINSZ, &raw const size) == 0);
        (OwnedFd::from_raw_fd(ours), OwnedFd::from_raw_fd(its))
    }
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
    let mut recorder = Command::new(common::program(env!("CARGO_BIN_EXE_incremental-observe")));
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

/// A terminal has a name of its own too. What somebody types there is in no record.
#[test]
fn what_somebody_types_at_a_terminal_that_is_opened_by_its_name_is_a_gap() {
    let program = common::program(env!("CARGO_BIN_EXE_odd"));
    let mut wrong = Vec::new();
    for way in if observer::can_notify() { &["notify", "trace"][..] } else { &["trace"] } {
        for (work, says, is_gap) in [
            (format!("{program} reads-a-line NAME"), "typed\n", true),
            (": > NAME".to_owned(), "", false),
            ("[ -c NAME ] && echo there".to_owned(), "there\n", false),
        ] {
            let scratch = Scratch::new("terminal-by-name");
            let (ours, its) = terminal(24);
            let name = std::fs::read_link(format!("/proc/self/fd/{}", std::os::fd::AsRawFd::as_raw_fd(&its))).unwrap();
            // It is there as long as this end is open.
            let mut ours = std::fs::File::from(ours);
            std::io::Write::write_all(&mut ours, b"typed\n").unwrap();
            let work = work.replace("NAME", name.to_str().unwrap());
            let mut recorder = Command::new(common::program(env!("CARGO_BIN_EXE_incremental-observe")));
            recorder.args(["run", "--by", way, "-o", "record", "--variable", "PATH", "--", "/bin/sh", "-c", &work]);
            let done = recorder.current_dir(&scratch.at).stdin(Stdio::null()).stderr(Stdio::null()).output().unwrap();
            let record = std::fs::read_to_string(scratch.at.join("record")).unwrap();
            let got = (
                String::from_utf8(done.stdout).unwrap(),
                record.contains("what somebody types there is not in the record"),
            );
            if got != (says.to_owned(), is_gap) || record.contains("\"whole\":true") == is_gap {
                wrong.push(format!("{way}, {work}: {got:?}"));
            }
        }
    }
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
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
