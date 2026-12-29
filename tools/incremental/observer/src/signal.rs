//! Which signals can have come to a process of the work. Only one that came can have ended a call of it.

use libc::*;

/// A set of signals, with one bit for each.
pub type Signals = u64;
pub const ALL: Signals = u64::MAX;

/// The set of this one. Empty for a number that no signal has, such as the 0 that only asks whether a process is there.
pub const fn only(signal: u64) -> Signals {
    if signal >= 1 && signal <= 64 { 1 << (signal - 1) } else { 0 }
}

const fn all_of(signals: &[c_int]) -> Signals {
    let (mut all, mut at) = (0, 0);
    while at < signals.len() {
        all |= only(signals[at] as u64);
        at += 1;
    }
    all
}

/// The kernel sends it when a child ends, and also when one stops or goes on.
pub const CHILD: Signals = all_of(&[SIGCHLD]);
/// What stops a process, or lets it go on.
const STOPS: Signals = all_of(&[SIGSTOP, SIGTSTP, SIGTTIN, SIGTTOU, SIGCONT]);
/// What a terminal sends to those that have it.
pub const OF_A_TERMINAL: Signals = all_of(&[SIGHUP, SIGINT, SIGQUIT, SIGWINCH]) | STOPS;
/// What the kernel sends for something that makes no call which stops: a descriptor is ready, or a limit of time is reached.
pub const AT_ANY_TIME: Signals = all_of(&[SIGIO, SIGURG, SIGXCPU]);

/// The request of `fcntl` that names another signal than `SIGIO` for a descriptor.
pub const F_SETSIG: c_int = 10;

/// These signals, and what the kernel sends to a parent for them.
pub const fn with_what_follows(signals: Signals) -> Signals {
    if signals & STOPS == 0 { signals } else { signals | CHILD }
}
