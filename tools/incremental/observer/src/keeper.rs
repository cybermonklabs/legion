//! The keeper: a process between this one and the work, that ends all of the work. It does so when this process says it, and also
//! when this process is gone, however that ended.
//!
//! Where a process ends, the kernel gives its children to the nearest process above it that asked for such ones. So once this process
//! is gone, only one above the work can still find all of it, also what left its parent, its group and its session. And a process that
//! has no child left has nothing below it any more. That is how the keeper knows that it is done.
//!
//! This holds as long as the keeper lives. A work can end it, as each process can end its parent. Then the first process ends with it,
//! what that one had started can go on, and the record says so ([`crate::child::Child::lost`]).
//!
//! It is a fork of this process, and lives as long as the work. From its first step on it makes its calls itself and not through the C
//! library, whose memory it shares with the first process of the work until that starts its program ([`Both`]) and then gives back
//! ([`let_go_of_memory`]): else this process would pay for each page that it changes while a work is there.

use crate::child::Word;
use libc::*;
use std::arch::asm;
use std::sync::atomic::{AtomicI32, Ordering::SeqCst};

/// How long the work has after the first signal, until it is ended by the one that nobody can ignore.
const GRACE_NS: i64 = 2_000_000_000;

/// This process says with the first that all of the work ends now, and with the second that it is asked to end.
pub const END: c_int = SIGTERM;
pub const ASK: c_int = SIGINT;
/// The kernel sends this when the thread that made the keeper has ended, which can be with its process.
const GONE: c_int = SIGUSR1;

const LAST_DESCRIPTOR: usize = c_int::MAX as usize;
const CLOSE_RANGE_UNSHARE: usize = 2;
/// The stack of the first process, until its program starts.
const STACK: usize = 256 << 10;
/// A smaller piece of memory is not given back. The variables of the C library itself lie in smaller ones.
const LARGE: usize = 256 << 10;

/// What the keeper is told.
pub struct Setup {
    /// This process.
    pub by: i32,
    /// Where it says how the first process ended.
    pub say: i32,
    /// Whether it has this process's table of descriptors, so that the first process gets that too.
    pub shares: bool,
    /// Whether the work has the session of this process, with its terminal, and not one of its own.
    pub terminal: bool,
    /// Whether somebody watches the work. Without this process each call that opens or removes something fails then, so it can not tidy
    /// up any more, and is ended at once.
    pub watched: bool,
    /// A descriptor that stays open here as long as anything of the work is there, or -1. A lock that comes with it is held so long.
    pub holds: i32,
}

/// What the keeper and the first process both see, until that starts its program.
pub struct Both {
    /// The keeper.
    pub keeper: i32,
    /// Not zero as long as the first process has the memory of the keeper. The kernel changes it.
    in_memory: AtomicI32,
    /// Whether the keeper has closed all that was open in this process.
    is_alone: AtomicI32,
}

impl Both {
    /// Waits until the keeper has nothing open any more of what this process had.
    pub fn alone(&self) {
        while self.is_alone.load(SeqCst) == 0 {
            unsafe { call(SYS_futex, [self.is_alone.as_ptr() as usize, FUTEX_WAIT as usize, 0, 0, 0, 0]) };
        }
    }
}

/// A call of the kernel: what it gives, or the error below zero. It touches no memory of the C library.
unsafe fn call(nr: c_long, args: [usize; 6]) -> isize {
    let gave: isize;
    let [a, b, c, d, e, f] = args;
    unsafe {
        asm!("syscall", inlateout("rax") nr as isize => gave, in("rdi") a, in("rsi") b, in("rdx") c, in("r10") d, in("r8") e, in("r9") f,
            lateout("rcx") _, lateout("r11") _, options(nostack));
    }
    gave
}

/// Opens a file of the kernel for the keeper itself.
///
/// Pivot's watch library names each library whose code has the number of `openat` right before the instruction, because a stage can read
/// by it what nobody hears. No stage reads by this one, so the number comes from memory.
unsafe fn open(path: usize, how: c_int) -> isize {
    let openat = std::hint::black_box(SYS_openat);
    unsafe { call(openat, [AT_FDCWD as usize, path, (O_RDONLY | O_CLOEXEC | how) as usize, 0, 0, 0]) }
}

/// Is the keeper: makes the first process of the work, which does `work`, and does not come back.
///
/// # Safety
///
/// This process was just forked, and all signals are blocked in it.
pub unsafe fn keep(setup: &Setup, work: &dyn Fn(&Both)) -> ! {
    let Setup { say, shares, terminal, holds, .. } = *setup;
    unsafe {
        let all = u64::MAX;
        call(SYS_rt_sigprocmask, [SIG_SETMASK as usize, &raw const all as usize, 0, 8, 0, 0]);
        call(SYS_prctl, [PR_SET_PDEATHSIG as usize, GONE as usize, 0, 0, 0, 0]);
        call(SYS_prctl, [PR_SET_CHILD_SUBREAPER as usize, 1, 0, 0, 0, 0]);
        // Else a list of the processes has the program of this one twice.
        call(SYS_prctl, [PR_SET_NAME as usize, c"work-keeper".as_ptr() as usize, 0, 0, 0, 0]);
        if !terminal {
            call(SYS_setsid, [0; 6]);
        }
        let keeper = call(SYS_getpid, [0; 6]) as i32;
        let both = Both { keeper, in_memory: AtomicI32::new(1), is_alone: AtomicI32::new(0) };
        // Both have to stay where they are: the first process reads them while this one goes on.
        let given: Given = (&both, work);
        let first = first(&given, shares);
        if first < 0 {
            tell(say, Word::Failed(-first));
            leave(0);
        }
        let error = close_all_but([say.min(holds), say.max(holds)], shares);
        if error < 0 {
            tell(say, Word::Failed(-error));
            leave(1);
        }
        both.is_alone.store(1, SeqCst);
        call(SYS_futex, [both.is_alone.as_ptr() as usize, FUTEX_WAKE as usize, 1, 0, 0, 0]);
        // Where this process ignores the end of a child, the kernel would say nothing of it. The first process has what that one had.
        let as_ever = [0_u64; 4];
        call(SYS_rt_sigaction, [SIGCHLD as usize, as_ever.as_ptr() as usize, 0, 8, 0, 0]);
        serve(setup, first, &both.in_memory)
    }
}

type Given<'a> = (&'a Both, &'a dyn Fn(&Both));

/// Makes the first process, in this memory: a second copy of the tables of all memory would cost as much as the first one.
unsafe fn first(given: &Given, shares: bool) -> i32 {
    extern "C" fn begin(given: *mut c_void) -> c_int {
        // SAFETY: the keeper never leaves the function that has it.
        let (both, work) = unsafe { &*given.cast::<Given>() };
        work(both);
        126
    }
    let how = [0, STACK, (PROT_READ | PROT_WRITE) as usize, (MAP_PRIVATE | MAP_ANONYMOUS) as usize, usize::MAX, 0];
    let stack = unsafe { call(SYS_mmap, how) };
    if stack < 0 {
        return stack as i32;
    }
    let flags = CLONE_VM | CLONE_CHILD_CLEARTID | SIGCHLD | if shares { CLONE_FILES } else { 0 };
    let (top, none) = ((stack as usize + STACK) as *mut c_void, std::ptr::null_mut::<c_void>());
    let in_memory = given.0.in_memory.as_ptr();
    let given = std::ptr::from_ref(given).cast_mut().cast();
    let pid = unsafe { clone(begin, top, flags, given, none, none, in_memory) };
    if pid < 0 { -std::io::Error::last_os_error().raw_os_error().unwrap_or(EAGAIN) } else { pid }
}

/// Waits for all of the work, and ends it where it has to.
unsafe fn serve(setup: &Setup, first: i32, in_memory: &AtomicI32) -> ! {
    /// How far the end is.
    enum Is {
        Running,
        Asked { until: i64 },
        Ending { since: i64 },
    }
    // Nothing of the memory of this process is read from here on but this stack.
    let Setup { by, say, terminal, watched, .. } = *setup;
    let (mut is, mut has_memory, mut pause) = (Is::Running, true, 1_000_000);
    loop {
        unsafe {
            loop {
                let mut status = 0;
                match call(SYS_wait4, [usize::MAX, &raw mut status as usize, (WNOHANG | __WALL) as usize, 0, 0, 0])
                    as i32
                {
                    0 => break,
                    pid if pid == first => tell(say, Word::Ended(status)),
                    pid if pid > 0 => {}
                    // No child, so nothing of the work is left.
                    _ => leave(0),
                }
            }
            if matches!(is, Is::Running) && call(SYS_getppid, [0; 6]) as i32 != by {
                if watched {
                    is = Is::Ending { since: now() };
                } else {
                    ask(terminal);
                    is = Is::Asked { until: now() + GRACE_NS };
                }
            }
            if matches!(is, Is::Asked { until } if until <= now()) {
                (is, pause) = (Is::Ending { since: now() }, 1_000_000);
            }
            if let Is::Ending { since } = &mut is {
                // What one of these leaves behind becomes a child of this one, and has its turn then.
                match to_children(SIGKILL) {
                    0 if now() - *since > GRACE_NS => leave(1), // it may end none of them
                    0 => {}
                    _ => *since = now(),
                }
            }
            if has_memory && in_memory.load(SeqCst) == 0 {
                let_go_of_memory();
                has_memory = false;
            }
            let within = match is {
                Is::Running if !has_memory => None,
                Is::Asked { until } => Some(until - now()),
                Is::Running | Is::Ending { .. } => {
                    pause = (pause * 2).min(50_000_000);
                    Some(pause)
                }
            };
            match heard(by, within) {
                END if !matches!(is, Is::Ending { .. }) => (is, pause) = (Is::Ending { since: now() }, 1_000_000),
                ASK if matches!(is, Is::Running) => {
                    ask(terminal);
                    is = Is::Asked { until: now() + GRACE_NS };
                }
                _ => {}
            }
        }
    }
}

/// Waits for a signal, and gives the one that this process sent, else 0. The work can send some to its parent too, and a terminal to
/// all that are at it.
unsafe fn heard(by: i32, within: Option<i64>) -> c_int {
    let set = [SIGCHLD, GONE, END, ASK].iter().fold(0_u64, |set, signal| set | 1 << (signal - 1));
    let time = within.map(|ns| timespec { tv_sec: ns.max(0) / 1_000_000_000, tv_nsec: ns.max(0) % 1_000_000_000 });
    let time = time.as_ref().map_or(0, |time| std::ptr::from_ref(time) as usize);
    // `struct siginfo`: number, error, code, and then who sent it.
    let mut about = [0_i32; 32];
    let signal =
        unsafe { call(SYS_rt_sigtimedwait, [&raw const set as usize, about.as_mut_ptr() as usize, time, 8, 0, 0]) };
    if signal > 0 && [END, ASK].contains(&(signal as c_int)) && about[2] == SI_USER && about[4] == by {
        signal as c_int
    } else {
        0
    }
}

/// Asks the work to end, as a terminal does for who presses Ctrl-C: all that are in the first group. With a terminal that is the group
/// of the client too, which nobody here may ask, so then it is the children of the keeper.
unsafe fn ask(terminal: bool) {
    if terminal {
        unsafe { to_children(ASK) };
    } else {
        unsafe { call(SYS_kill, [0, ASK as usize, 0, 0, 0, 0]) };
    }
}

/// Sends this signal to each child, and gives how many took it. None of them can have ended and given its number to another process,
/// since only the keeper buries them.
unsafe fn to_children(signal: c_int) -> usize {
    let mut sent = 0;
    let mut send = |pid: i32| {
        if unsafe { call(SYS_kill, [pid as usize, signal as usize, 0, 0, 0, 0]) } == 0 {
            sent += 1;
        }
    };
    unsafe {
        let mut numbers = Numbers::default();
        let is_told =
            each_piece(c"/proc/thread-self/children".as_ptr() as usize, |piece| numbers.take(piece, &mut send));
        numbers.take(b" ", &mut send);
        if !is_told {
            // A kernel that does not list them. Then each process is asked who its parent is.
            let me = call(SYS_getpid, [0; 6]) as i32;
            each_number(c"/proc".as_ptr() as usize, |pid, _| {
                if parent(pid) == Some(me) {
                    send(pid);
                }
            });
        }
    }
    sent
}

/// Reads numbers with something between them.
#[derive(Default)]
struct Numbers(Option<i32>);

impl Numbers {
    fn take(&mut self, piece: &[u8], mut to: impl FnMut(i32)) {
        for byte in piece {
            match (byte, self.0) {
                (b'0'..=b'9', n) => self.0 = Some(n.unwrap_or(0).wrapping_mul(10).wrapping_add(i32::from(byte - b'0'))),
                (_, Some(n)) => {
                    to(n);
                    self.0 = None;
                }
                (_, None) => {}
            }
        }
    }
}

/// Reads a file piece by piece. Says whether it is there.
unsafe fn each_piece(path: usize, mut to: impl FnMut(&[u8])) -> bool {
    unsafe {
        let fd = open(path, 0);
        if fd < 0 {
            return false;
        }
        let mut piece = [0_u8; 2048];
        while let got @ 1.. = call(SYS_read, [fd as usize, piece.as_mut_ptr() as usize, piece.len(), 0, 0, 0]) {
            to(&piece[..got as usize]);
        }
        call(SYS_close, [fd as usize, 0, 0, 0, 0, 0]);
    }
    true
}

/// Goes through the names of a directory that are numbers, each with the descriptor of the directory.
unsafe fn each_number(path: usize, mut to: impl FnMut(i32, i32)) {
    unsafe {
        let fd = open(path, O_DIRECTORY);
        if fd < 0 {
            return;
        }
        let mut piece = [0_u64; 256];
        while let got @ 1.. =
            call(SYS_getdents64, [fd as usize, piece.as_mut_ptr() as usize, size_of_val(&piece), 0, 0, 0])
        {
            let mut at = 0;
            while at < got as usize {
                // The length of the entry stands at 16, and its name from 19 on.
                let entry = piece.as_ptr().cast::<u8>().add(at);
                let len = entry.add(16).cast::<u16>().read_unaligned() as usize;
                let name = std::slice::from_raw_parts(entry.add(19), len - 19);
                let end = name.iter().position(|byte| *byte == 0).unwrap_or(0);
                if end > 0 && name[..end].iter().all(u8::is_ascii_digit) {
                    Numbers::default().take(&name[..=end], |number| to(number, fd as i32));
                }
                at += len;
            }
        }
        call(SYS_close, [fd as usize, 0, 0, 0, 0, 0]);
    }
}

/// The parent of a process, as `/proc` says it.
unsafe fn parent(pid: i32) -> Option<i32> {
    let mut path = *b"/proc/0000000000/stat\0";
    let mut rest = pid;
    for digit in path[6..16].iter_mut().rev() {
        (*digit, rest) = (b'0' + (rest % 10) as u8, rest / 10);
    }
    // A number there has no zero before it.
    let zeros = path[6..15].iter().take_while(|digit| **digit == b'0').count();
    path.copy_within(6 + zeros.., 6);
    let mut stat = [0_u8; 256];
    let mut len = 0;
    unsafe {
        each_piece(path.as_ptr() as usize, |piece| {
            let more = piece.len().min(stat.len() - len);
            stat[len..len + more].copy_from_slice(&piece[..more]);
            len += more;
        });
    }
    // Its name can hold anything. Then come its state and its parent.
    let after = stat[..len].iter().rposition(|byte| *byte == b')')? + 1;
    let (mut n, mut found) = (0, None);
    Numbers::default().take(&stat[after..len], |number| {
        if n == 0 {
            found = Some(number);
        }
        n += 1;
    });
    found
}

/// Gives this process a table of descriptors of its own, with these alone in it, the lower one first. Gives the error below zero where
/// it still shares one.
unsafe fn close_all_but(keeps: [i32; 2], shares: bool) -> i32 {
    let [low, high] = keeps.map(|fd| fd as isize);
    let own = if shares { CLOSE_RANGE_UNSHARE } else { 0 };
    unsafe {
        let gave = call(SYS_close_range, [(high + 1) as usize, LAST_DESCRIPTOR, own, 0, 0, 0]);
        if gave == 0 {
            for (from, to) in [(0, low - 1), (low + 1, high - 1)] {
                if from <= to {
                    call(SYS_close_range, [from as usize, to as usize, 0, 0, 0, 0]);
                }
            }
        }
        if gave == 0 || shares {
            return gave as i32;
        }
        // Linux before 5.9. What is closed while the list is read can make it leave something out.
        for _ in 0..100 {
            let mut is_new = false;
            each_number(c"/proc/self/fd".as_ptr() as usize, |one, list| {
                if one != list && !keeps.contains(&one) {
                    call(SYS_close, [one as usize, 0, 0, 0, 0, 0]);
                    is_new = true;
                }
            });
            if !is_new {
                break;
            }
        }
    }
    0
}

/// Gives back this process's copy of the memory, but for the piece with this stack. The program itself and its libraries stay.
unsafe fn let_go_of_memory() {
    let mut line = [0_u8; 256];
    let mut len = 0;
    let here = line.as_ptr() as usize;
    unsafe {
        each_piece(c"/proc/self/maps".as_ptr() as usize, |piece| {
            for byte in piece {
                if *byte != b'\n' {
                    if len < line.len() {
                        line[len] = *byte;
                        len += 1;
                    }
                    continue;
                }
                if let Some((from, to)) = own_memory(&line[..len])
                    && to - from >= LARGE
                    && !(from..to).contains(&here)
                {
                    call(SYS_madvise, [from, to - from, MADV_DONTNEED as usize, 0, 0, 0]);
                }
                len = 0;
            }
        });
    }
}

/// The piece of memory that such a line of `/proc/self/maps` is about, if it is of no file and the process may write there:
/// `start-end rights offset device inode`, and a name in some.
fn own_memory(line: &[u8]) -> Option<(usize, usize)> {
    let hex = |text: &[u8]| {
        text.iter().try_fold(0_usize, |all, byte| Some(all << 4 | (*byte as char).to_digit(16)? as usize))
    };
    let mut words = line.split(|byte| *byte == b' ');
    let range = words.next()?;
    let dash = range.iter().position(|byte| *byte == b'-')?;
    let is_own = words.next()? == b"rw-p" && words.nth(2)? == b"0";
    if is_own { Some((hex(&range[..dash])?, hex(&range[dash + 1..])?)) } else { None }
}

fn now() -> i64 {
    let mut now = timespec { tv_sec: 0, tv_nsec: 0 };
    unsafe { call(SYS_clock_gettime, [CLOCK_MONOTONIC as usize, &raw mut now as usize, 0, 0, 0, 0]) };
    now.tv_sec * 1_000_000_000 + now.tv_nsec
}

unsafe fn tell(say: i32, word: Word) {
    let word = word.bytes();
    unsafe { call(SYS_write, [say as usize, word.as_ptr() as usize, word.len(), 0, 0, 0]) };
}

unsafe fn leave(code: usize) -> ! {
    loop {
        unsafe { call(SYS_exit_group, [code, 0, 0, 0, 0, 0]) };
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_line_about_memory_is_read_as_the_kernel_writes_it() {
        assert_eq!(
            own_memory(b"55e0a000-55e0b000 rw-p 00000000 00:00 0          [heap]"),
            Some((0x55e0_a000, 0x55e0_b000))
        );
        assert_eq!(own_memory(b"7f10000-7f20000 rw-p 00000000 00:00 0 "), Some((0x7f1_0000, 0x7f2_0000)));
        for other in [
            "7f1-7f2 r--p 00000000 00:00 0 ",
            "7f1-7f2 rw-p 00002000 08:01 77 /lib/libc.so.6",
            "7f1-7f2 rw-s 0 00:01 0 ",
        ] {
            assert_eq!(own_memory(other.as_bytes()), None, "{other}");
        }
    }

    /// Where the kernel does not list the children of a process, each process is asked for its parent.
    #[test]
    fn a_process_says_who_its_parent_is_also_with_a_name_that_looks_like_the_rest() {
        let dir = std::env::temp_dir().join(format!("observer-parent-{}", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        let name = dir.join("a) S 1 (b");
        std::os::unix::fs::symlink("/bin/sleep", &name).unwrap();
        let mut child = std::process::Command::new(&name).arg("30").spawn().unwrap();
        let mut all = Vec::new();
        unsafe { each_number(c"/proc".as_ptr() as usize, |pid, _| all.push(pid)) };
        let (pid, me) = (child.id().cast_signed(), std::process::id().cast_signed());
        let said = unsafe { parent(pid) };
        child.kill().unwrap();
        child.wait().unwrap();
        std::fs::remove_dir_all(&dir).unwrap();
        assert_eq!((said, all.contains(&pid), all.contains(&me)), (Some(me), true, true));
        assert_eq!(unsafe { parent(pid) }, None, "nobody is there any more");
    }
}
