//! What a host has open keeps its locks, and ends when the host closes it, whatever the engine reads meanwhile in the same
//! process (contract test 39).
#![cfg(target_os = "linux")]
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::apart::{self, Opens};
use incremental::away::Expect;
use incremental::drive::End;
use incremental::message::{Answer, Asked, Question, Why};
use incremental::place::Places;
use incremental::world::{World, never_open};
use std::fs::{self, File};
use std::io::{Read, Write};
use std::os::fd::{AsRawFd, FromRawFd, OwnedFd, RawFd};
use std::path::Path;
use std::sync::mpsc::channel;
use std::sync::{Mutex, MutexGuard, PoisonError};
use std::thread;
use std::time::{Duration, Instant};

/// One test at a time: what one has open, a program or a thread that another starts can have too.
fn alone() -> MutexGuard<'static, ()> {
    static ALONE: Mutex<()> = Mutex::new(());
    ALONE.lock().unwrap_or_else(PoisonError::into_inner)
}

/// Takes a lock of `fcntl(2)` on the whole file, as a database does.
fn lock(host: &File, kind: libc::c_int) {
    let whole = libc::flock {
        l_type: kind as libc::c_short,
        l_whence: libc::SEEK_SET as libc::c_short,
        l_start: 0,
        l_len: 0,
        l_pid: 0,
    };
    // SAFETY: the descriptor is open, and the lock lives until the call returns.
    assert_eq!(unsafe { libc::fcntl(host.as_raw_fd(), libc::F_SETLK, &whole) }, 0);
}

/// Whether another process that wants to write to the file is refused, because of a lock of this one. The kernel is asked, for
/// a lock that would belong to the open file and not to the process: then those of this process count as another's. The list
/// `/proc/locks` can miss a lock while other processes take and drop theirs.
fn is_locked(host: &File) -> bool {
    let mut wants = libc::flock {
        l_type: libc::F_WRLCK as libc::c_short,
        l_whence: libc::SEEK_SET as libc::c_short,
        l_start: 0,
        l_len: 0,
        l_pid: 0,
    };
    // SAFETY: the descriptor is open, and what it reads and writes lives until the call returns.
    assert_eq!(unsafe { libc::fcntl(host.as_raw_fd(), libc::F_OFD_GETLK, &raw mut wants) }, 0);
    libc::c_int::from(wants.l_type) != libc::F_UNLCK && wants.l_pid.cast_unsigned() == std::process::id()
}

/// All ways in which the engine reads a file of the project.
fn read_in_each_way(scratch: &Scratch, see: &mut dyn FnMut(&str, Option<Answer>)) {
    let world = || World::new(scratch.path(""));
    see("a file", world().answer(&file("db/base")));
    see("a link to it", world().answer(&file("link")));
    see("its directory", world().answer(&Question::Tree("db".to_owned())));
    let store = scratch.store();
    let mut search = Places::new(scratch.path("")).search();
    let content = store.put(&scratch.path("db/base"), &mut search).unwrap().unwrap();
    see("an output", Some(Answer::Found(content.clone())));
    // The project can have the file of the store itself, by another name.
    let object = store.file(&content).unwrap();
    fs::remove_file(&object).unwrap();
    fs::hard_link(scratch.path("db/base"), &object).unwrap();
    see("the file of the store", scratch.store().file(&content).map(|_| Answer::Absent));
    assert!(
        scratch
            .store()
            .restore(&content, &scratch.path("again"), true, false, &Expect::default())
            .unwrap()
            .unwrap()
            .is_some()
    );
    see("an output that is put back", None);
}

fn with_a_database() -> (Scratch, File) {
    let scratch = Scratch::new();
    scratch.write("db/base", "pages");
    std::os::unix::fs::symlink("db/base", scratch.path("link")).unwrap();
    let host = File::options().read(true).write(true).open(scratch.path("db/base")).unwrap();
    (scratch, host)
}

#[test]
fn a_lock_of_the_host_is_kept() {
    let _alone = alone();
    let (scratch, host) = with_a_database();
    lock(&host, libc::F_WRLCK);
    read_in_each_way(&scratch, &mut |way, _| assert!(is_locked(&host), "{way}"));
    // One who only reads has a lock too, and what he has open has an answer.
    let reader = File::open(scratch.path("db/base")).unwrap();
    drop(host);
    lock(&reader, libc::F_RDLCK);
    let found = World::new(scratch.path("")).answer(&file("db/base"));
    assert!(matches!(found, Some(Answer::Found(_))), "{found:?}");
    assert!(is_locked(&reader));
}

/// Runs this in a new thread, for which nobody reads yet and which decides alone how it reads.
fn in_a_new_thread(run: impl FnOnce() + Send) {
    thread::scope(|scope| scope.spawn(run).join().unwrap());
}

/// Shows that the test above can fail in each way.
#[test]
fn a_thread_that_reads_itself_takes_the_lock() {
    let _alone = alone();
    in_a_new_thread(|| {
        let (scratch, host) = with_a_database();
        apart::set(Opens::Here);
        lock(&host, libc::F_WRLCK);
        read_in_each_way(&scratch, &mut |way, _| {
            assert!(!is_locked(&host), "{way}");
            lock(&host, libc::F_WRLCK);
        });
    });
}

/// Whether this is so within 300 ms.
fn soon(mut is_so: impl FnMut() -> bool) -> bool {
    let began = Instant::now();
    while !is_so() {
        if began.elapsed() > Duration::from_millis(300) {
            return false;
        }
        thread::sleep(Duration::from_millis(5));
    }
    true
}

/// A thread with a table of its own that keeps a copy of all that the process has open. It ends when what this gives goes.
fn with_copies() -> std::sync::mpsc::Sender<()> {
    let (end, ends) = channel::<()>();
    let (is_there, there) = channel();
    thread::spawn(move || {
        // SAFETY: it closes the last number alone, which nobody has, and gives this thread a table of its own.
        let own = unsafe { libc::syscall(libc::SYS_close_range, u32::MAX, u32::MAX, libc::CLOSE_RANGE_UNSHARE) };
        is_there.send(own).unwrap();
        ends.recv().unwrap_err();
    });
    assert_eq!(there.recv().unwrap(), 0);
    end
}

fn pipe() -> (File, File) {
    let mut ends: [RawFd; 2] = [0; 2];
    // SAFETY: it writes two descriptors, which nobody else owns.
    let [from, to] = unsafe {
        assert_eq!(libc::pipe2(ends.as_mut_ptr(), libc::O_CLOEXEC), 0);
        ends.map(|end| File::from(OwnedFd::from_raw_fd(end)))
    };
    (from, to)
}

/// Whether the reader of a pipe gets its end soon.
fn ends(from: &File) -> bool {
    let mut poll = libc::pollfd { fd: from.as_raw_fd(), events: libc::POLLIN, revents: 0 };
    // SAFETY: it reads and writes one entry.
    unsafe { libc::poll(&raw mut poll, 1, 300) == 1 && poll.revents & libc::POLLHUP != 0 }
}

/// Whether nobody has this file open any more, in any table of this process.
fn is_let_go(name: &str) -> bool {
    let tasks: Vec<_> = fs::read_dir("/proc/self/task").unwrap().map(|task| task.unwrap().path().join("fd")).collect();
    assert!(tasks.len() > 1);
    let open = tasks.iter().filter_map(|task| fs::read_dir(task).ok()).flatten().flatten();
    let to: Vec<_> = open.filter_map(|one| fs::read_link(one.path()).ok()).collect();
    assert!(!to.is_empty());
    !to.iter().any(|to| to.to_string_lossy().contains(name))
}

/// What the host closes after `start`, which makes a thread that reads, has its end at once: a pipe, a lock of `flock(2)`
/// and a removed file.
fn end_at_once<T>(scratch: &Scratch, start: impl FnOnce() -> T) -> [bool; 3] {
    let (from, to) = pipe();
    scratch.write("lock", "");
    let (host, other) = (File::open(scratch.path("lock")).unwrap(), File::open(scratch.path("lock")).unwrap());
    host.try_lock().unwrap();
    assert!(other.try_lock().is_err());
    let name = format!("removed-{:?}", thread::current().id()).replace(['(', ')'], "-");
    scratch.write(&name, "");
    let removed = File::open(scratch.path(&name)).unwrap();
    fs::remove_file(scratch.path(&name)).unwrap();
    let kept = start();
    drop((to, host, removed));
    let found = [ends(&from), soon(|| other.try_lock().is_ok()), soon(|| is_let_go(&name))];
    drop(kept);
    found
}

#[test]
fn what_the_host_closes_ends_at_once() {
    let _alone = alone();
    in_a_new_thread(|| {
        let scratch = Scratch::new();
        scratch.write("a", "a");
        let world = World::new(scratch.path(""));
        let read = || assert!(matches!(world.answer(&file("a")), Some(Answer::Found(_))));
        assert_eq!(end_at_once(&scratch, read), [true; 3]);
        // The control: with copies nothing ends.
        assert_eq!(end_at_once(&scratch, with_copies), [false; 3]);
    });
}

#[test]
fn a_program_and_a_copy_of_the_process_have_what_the_host_has() {
    let _alone = alone();
    let (scratch, host) = with_a_database();
    let (mut from, to) = pipe();
    let world = World::new(scratch.path(""));
    assert!(world.answer(&file("link")).is_some());
    // SAFETY: the descriptor is open.
    unsafe { libc::fcntl(to.as_raw_fd(), libc::F_SETFD, 0) };
    let script = format!("echo there >&{}; ls -l /proc/self/fd", to.as_raw_fd());
    let said = std::process::Command::new("sh").arg("-c").arg(script).output().unwrap();
    assert!(said.status.success(), "{said:?}");
    let mut there = [0; 6];
    from.read_exact(&mut there).unwrap();
    assert_eq!(&there, b"there\n");
    assert!(!String::from_utf8_lossy(&said.stdout).contains("/dev/null -> "), "{said:?}");
    // The copy has no thread that reads, and gets one of its own. The one that waits here for the next thread is not there.
    in_a_new_thread(|| assert!(World::new(scratch.path("")).answer(&file("link")).is_some()));
    lock(&host, libc::F_WRLCK);
    // SAFETY: the child calls nothing that another thread could have held a lock for, but the allocator, which libc makes
    // fit for use in the child.
    let child = unsafe { libc::fork() };
    if child == 0 {
        // SAFETY: it ends the child where that waits for a thread that is not there.
        unsafe { libc::alarm(20) };
        let is_right = catch(|| {
            World::new(scratch.path("")).answer(&file("db/base")).is_some() && (&to).write_all(b"child\n").is_ok()
        });
        // SAFETY: it ends the child at once.
        unsafe { libc::_exit(i32::from(!is_right)) }
    }
    let mut status = 0;
    // SAFETY: it waits for that child.
    unsafe { assert_eq!(libc::waitpid(child, &raw mut status, 0), child) };
    assert_eq!(status, 0);
    from.read_exact(&mut there).unwrap();
    assert_eq!(&there, b"child\n");
    assert!(is_locked(&host));
}

fn catch(run: impl FnOnce() -> bool) -> bool {
    std::panic::catch_unwind(std::panic::AssertUnwindSafe(run)).unwrap_or(false)
}

/// The signals that a thread blocks, as bits. None where it has ended.
fn blocked(task: &Path) -> Option<u64> {
    let status = fs::read_to_string(task.join("status")).ok()?;
    let line = status.lines().find_map(|line| line.strip_prefix("SigBlk:")).unwrap();
    Some(u64::from_str_radix(line.trim(), 16).unwrap())
}

/// The handler of a host writes to a handle that the thread does not have.
#[test]
fn no_signal_for_the_host_goes_to_the_thread_that_reads() {
    let _alone = alone();
    let scratch = Scratch::new();
    scratch.write("a", "a");
    let own = Path::new("/proc/thread-self");
    let before = blocked(own).unwrap();
    assert!(World::new(scratch.path("")).answer(&file("a")).is_some());
    assert_eq!(blocked(own), Some(before));
    let readers = fs::read_dir("/proc/self/task").unwrap().map(|task| task.unwrap().path());
    let readers: Vec<_> = readers
        .filter(|task| fs::read_to_string(task.join("comm")).is_ok_and(|name| name.trim() == "reads-files"))
        // That of a test before this one ends with its thread, which can be now.
        .filter_map(|task| blocked(&task))
        .collect();
    assert!(!readers.is_empty());
    for signal in [libc::SIGINT, libc::SIGTERM, libc::SIGCHLD, libc::SIGWINCH, libc::SIGUSR1, libc::SIGALRM] {
        assert_eq!(before >> (signal - 1) & 1, 0, "{signal}");
        assert!(readers.iter().all(|blocks| blocks >> (signal - 1) & 1 == 1), "{signal}");
    }
}

#[test]
fn a_file_that_the_host_named_is_never_read() {
    let _alone = alone();
    let (scratch, _host) = with_a_database();
    never_open(scratch.path("db/base"));
    let world = World::new(scratch.path(""));
    for question in [file("db/base"), file("link"), Question::Tree("db".to_owned())] {
        assert_eq!(world.answer(&question), Some(Answer::Unknown), "{question:?}");
        assert!(world.why_not_read(&question).unwrap().contains("never read"));
    }
}

/// It is told by the file and not by a name: a link in another directory with a name of its own, a second hard link, and the
/// link that the host itself named. No other test names a file as this one does, since the process has one list of them.
#[test]
fn a_file_that_is_never_read_is_told_by_what_it_is() {
    let _alone = alone();
    let scratch = Scratch::new();
    scratch.write("db/told", "pages");
    scratch.write("beside/plain", "plain");
    for name in ["beside/soft", "beside/named"] {
        std::os::unix::fs::symlink("../db/told", scratch.path(name)).unwrap();
    }
    fs::hard_link(scratch.path("db/told"), scratch.path("beside/hard")).unwrap();
    never_open(scratch.path("beside/named"));
    let answer = |name: &str| World::new(scratch.path("")).answer(&file(name));
    for name in ["beside/named", "beside/soft", "beside/hard", "db/told"] {
        assert_eq!(answer(name), Some(Answer::Unknown), "{name}");
    }
    assert!(matches!(answer("beside/plain"), Some(Answer::Found(_))));
    // With one name left, only that tells.
    fs::remove_file(scratch.path("beside/hard")).unwrap();
    assert_eq!(answer("db/told"), Some(Answer::Unknown));
}

/// The host makes its database after it named it.
#[test]
fn a_file_that_is_made_after_it_was_named_is_never_read() {
    let _alone = alone();
    let scratch = Scratch::new();
    never_open(scratch.path("later/base"));
    scratch.write("later/base", "a database");
    std::os::unix::fs::symlink("later/base", scratch.path("other")).unwrap();
    for name in ["later/base", "other"] {
        assert_eq!(World::new(scratch.path("")).answer(&file(name)), Some(Answer::Unknown), "{name}");
    }
}

/// How many threads of this process read files for others.
fn readers() -> usize {
    let tasks = fs::read_dir("/proc/self/task").unwrap().map(|task| task.unwrap().path().join("comm"));
    tasks.filter(|name| fs::read_to_string(name).is_ok_and(|name| name.trim() == "reads-files")).count()
}

/// A host starts a thread for each unit. What reads for one of them reads for the next, and all of them keep the locks.
#[test]
fn threads_one_after_the_other_have_one_reader() {
    let _alone = alone();
    let (scratch, host) = with_a_database();
    lock(&host, libc::F_WRLCK);
    let read = || in_a_new_thread(|| assert!(World::new(scratch.path("")).answer(&file("db/base")).is_some()));
    read();
    let before = readers();
    for _ in 0..50 {
        read();
    }
    assert_eq!(readers(), before);
    assert!(is_locked(&host));
    // At once each has its own, and not all of them stay.
    let (all_read, go_on) = (std::sync::Barrier::new(40), std::sync::Barrier::new(40));
    thread::scope(|scope| {
        for _ in 0..40 {
            scope.spawn(|| {
                assert!(World::new(scratch.path("")).answer(&file("db/base")).is_some());
                all_read.wait();
                assert!(readers() >= 40);
                go_on.wait();
            });
        }
    });
    let until = Instant::now() + Duration::from_secs(10);
    let mut there = readers();
    while there > before + 16 && Instant::now() < until {
        thread::sleep(Duration::from_millis(5));
        there = readers();
    }
    assert!(there <= before + 16, "{there} readers, {before} before");
    assert!(is_locked(&host));
}

/// The thread that reads for another one has other handles, and the kernel says other things of it. So what names the thread that
/// asks is read there, and a file that is open there has no answer instead of none being there.
#[test]
fn what_names_the_thread_that_asks_is_not_read_by_another_one() {
    let _alone = alone();
    in_a_new_thread(|| {
        let (_scratch, host) = with_a_database();
        lock(&host, libc::F_WRLCK);
        let read = |path: &str| apart::apart(Path::new(path), || fs::read_to_string(path));
        let number = |stat: String| stat.split(' ').next().unwrap().to_owned();
        let me = number(fs::read_to_string("/proc/thread-self/stat").unwrap());
        assert_eq!(number(read("/proc/thread-self/stat").unwrap()), me);
        let open = read(&format!("/proc/thread-self/fd/{}", host.as_raw_fd())).unwrap_err();
        assert_eq!(open.kind(), std::io::ErrorKind::ResourceBusy, "{open}");
        assert!(is_locked(&host));
    });
}

/// Where the system gives a thread no table of its own, the unit runs each time, and it says why.
#[test]
fn without_a_table_of_its_own_a_file_that_is_open_has_no_answer() {
    let _alone = alone();
    in_a_new_thread(|| {
        let (scratch, host) = with_a_database();
        scratch.write("other", "other");
        apart::set(Opens::NotOpen);
        drop(host);
        let host = File::open(scratch.path("db/base")).unwrap();
        lock(&host, libc::F_RDLCK);
        let settle = |unit_that: &'static str| {
            let run = |name: &str| done(name, vec![Asked::Alone(file(unit_that))]);
            let mut plugin = Closures::new(vec![unit(unit_that)], |_, question| yes(question), run);
            scratch.drive(&mut plugin).into_values().next().unwrap()
        };
        assert!(matches!(settle("other"), End::Ran(..)));
        assert!(matches!(settle("other"), End::Kept(_)));
        assert!(matches!(settle("db/base"), End::Ran(Why::NoRecord, _)));
        let again = settle("db/base");
        let End::Ran(Why::Excluded(why), _) = &again else { panic!("{again:?}") };
        assert_eq!(kind_of(why), "incomplete/no_answer", "{why}");
        assert!(why.why.contains("is open in the process that asks") && why.why.contains("db/base"), "{why}");
        assert!(is_locked(&host));
    });
}
