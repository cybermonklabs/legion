//! A kernel or a container that refuses a call which the start of the work needs. It is a program of its own, since here threads
//! have a filter that is not the recorder's.

mod common;

use common::Scratch;
use observer::{Settings, Way};
use std::ffi::OsString;

/// What a thread gets for the call `close_range`, or only for the form of it by which a process takes a table of descriptors of its
/// own. Each thread and process that it starts gets the same, and no other one.
fn refuse(only_own_table: bool, answer: u32) {
    use libc::{BPF_ABS, BPF_JEQ, BPF_JMP, BPF_K, BPF_LD, BPF_RET, BPF_W, sock_filter};
    let one = |code: u32, jt, jf, k| sock_filter { code: code as u16, jt, jf, k };
    let flags = if only_own_table { libc::CLOSE_RANGE_UNSHARE } else { 0 };
    let mut lines = [
        one(BPF_LD | BPF_W | BPF_ABS, 0, 0, 0),
        one(BPF_JMP | BPF_JEQ | BPF_K, 0, 3, libc::SYS_close_range as u32),
        // The third argument.
        one(BPF_LD | BPF_W | BPF_ABS, 0, 0, 32),
        one(BPF_JMP | libc::BPF_JSET | BPF_K, 0, u8::from(only_own_table), flags),
        one(BPF_RET | BPF_K, 0, 0, answer),
        one(BPF_RET | BPF_K, 0, 0, libc::SECCOMP_RET_ALLOW),
    ];
    let program = libc::sock_fprog { len: lines.len() as u16, filter: lines.as_mut_ptr() };
    let nothing_new = unsafe { libc::prctl(libc::PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) };
    let mode = libc::SECCOMP_MODE_FILTER;
    assert_eq!((nothing_new, unsafe { libc::prctl(libc::PR_SET_SECCOMP, mode, &raw const program) }), (0, 0));
}

/// Runs a line that reads a file. Gives how it ended and whether the record has the file. Each test has another name.
fn reads(name: &str, way: Way) -> std::io::Result<(i32, bool)> {
    let scratch = Scratch::new(name);
    scratch.write("a.txt", "a\n");
    let settings = Settings { way, ..common::settings(&scratch.at) };
    let env = [("PATH".to_owned(), OsString::from("/usr/bin:/bin"))];
    let line = ["/bin/sh", "-c", "read x < a.txt"].map(OsString::from);
    let mut watched = observer::start(&line, &scratch.at, &env, &settings, false)?;
    let ended = watched.wait()?;
    Ok((ended, format!("{:?}", common::all(&watched.whole(&[]))).contains("a.txt")))
}

/// Without that call the work can not leave the table of descriptors that it shares with the recorder at its start. A profile of a
/// container can refuse it.
#[test]
fn where_the_work_can_have_no_table_of_its_own_it_is_traced() {
    if !observer::can_notify() {
        return;
    }
    let all = || {
        refuse(false, libc::SECCOMP_RET_ERRNO | libc::EPERM as u32);
        assert!(!observer::can_notify());
        let error = reads("no-table", Way::Notify).unwrap_err();
        assert_eq!(error.kind(), std::io::ErrorKind::PermissionDenied);
        assert!(error.to_string().starts_with("the work can not be watched: "), "{error}");
        assert_eq!(reads("no-table", Way::Either).unwrap(), (0, true));
    };
    std::thread::spawn(all).join().unwrap();
}

/// Here it is killed at that very call: it has the filter, and has not said yet where the recorder finds its stops.
#[test]
fn a_start_says_that_it_failed_where_the_work_dies_before_it_has_said_anything() {
    if !observer::can_notify() {
        return;
    }
    let (say, said) = std::sync::mpsc::channel();
    std::thread::spawn(move || {
        let no_core = libc::rlimit { rlim_cur: 0, rlim_max: 0 };
        unsafe { libc::setrlimit(libc::RLIMIT_CORE, &raw const no_core) };
        refuse(true, libc::SECCOMP_RET_KILL_PROCESS);
        assert!(observer::can_notify(), "only the call of the work is another one");
        let _ = say.send(reads("killed", Way::Notify).map_err(|error| error.to_string()));
    });
    let came = said.recv_timeout(std::time::Duration::from_secs(20)).expect("an answer");
    assert_eq!(came, Err("the work can not be watched: the process ended before its program could start".to_owned()));
}
