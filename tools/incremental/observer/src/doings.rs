//! The calls that change something, from when the recorder notes that until the kernel has made them.
//!
//! What a call changes is noted before the kernel makes it, and from then on it counts as the unit's own: who of the same unit looks there
//! has no question for it. But the kernel gives a call up whose thread is killed while the recorder has it. Then what is there is from
//! before, or somebody else puts something there, and the record has to say so.

use crate::mem;
use crate::world::Call;
use std::cell::Cell;
use std::sync::atomic::{AtomicBool, Ordering::SeqCst};
use std::sync::{Mutex, MutexGuard};

thread_local! {
    /// Whether the call that this thread of the recorder has taken changes something.
    static DOES: Cell<bool> = const { Cell::new(false) };
}

/// What a call is to change.
#[derive(Clone, Debug, PartialEq)]
pub struct Doing {
    /// Whose it is.
    pub span: usize,
    /// The first place that it changes.
    pub at: Vec<u8>,
}

struct One {
    tid: i32,
    doing: Doing,
    /// The call, once the kernel gave it up.
    lost: Option<Call>,
}

#[derive(Default)]
pub struct Doings {
    all: Mutex<Vec<One>>,
    /// Whether the kernel gave one up. Mostly it did not, and then no call waits for the list.
    has_lost: AtomicBool,
}

impl Doings {
    fn all(&self) -> MutexGuard<'_, Vec<One>> {
        self.all.lock().unwrap_or_else(|held| held.into_inner())
    }

    /// The recorder has taken the next call of this thread. Gives what the one before it was to change, where the kernel gave that up. A
    /// signal that kills nobody can end a call too, and then the kernel makes the very same one again.
    pub fn comes(&self, call: &Call) -> Option<Doing> {
        DOES.set(false);
        if !self.has_lost.load(SeqCst) {
            return None;
        }
        let mut all = self.all();
        let at = all.iter().position(|one| one.tid == call.tid && one.lost.is_some())?;
        let one = all.swap_remove(at);
        self.has_lost.store(all.iter().any(|one| one.lost.is_some()), SeqCst);
        one.lost.filter(|was| (was.nr, was.args) != (call.nr, call.args)).map(|_| one.doing)
    }

    /// This call changes what is at a place, which is noted now.
    pub fn begins(&self, tid: i32, span: usize, at: &[u8]) {
        if !DOES.replace(true) {
            self.all().push(One { tid, doing: Doing { span, at: at.to_vec() }, lost: None });
        }
    }

    /// Whether the call that this thread of the recorder has taken changes something, so that it has to hear whether the kernel makes it.
    pub fn is_one(&self) -> bool {
        DOES.get()
    }

    /// The kernel makes the call of this thread, or gave it up.
    pub fn ends(&self, call: &Call, is_made: bool) {
        let mut all = self.all();
        let Some(at) = all.iter().position(|one| one.tid == call.tid && one.lost.is_none()) else { return };
        if is_made {
            all.swap_remove(at);
        } else {
            all[at].lost = Some(*call);
            self.has_lost.store(true, SeqCst);
        }
    }

    /// The record of these is made now. Gives what the calls of theirs were to change that the kernel gave up. The recorder may not have
    /// heard of one yet whose thread is gone.
    pub fn lost_of(&self, is_of: impl Fn(usize) -> bool) -> Vec<Doing> {
        let mut all = self.all();
        let (lost, left) = all.drain(..).partition(|one| {
            is_of(one.doing.span) && (one.lost.is_some() || (mem::is_ending(one.tid) || mem::is_killed(one.tid)))
        });
        *all = left;
        self.has_lost.store(all.iter().any(|one| one.lost.is_some()), SeqCst);
        let lost: Vec<One> = lost;
        lost.into_iter().map(|one| one.doing).collect()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const HERE: &[u8] = b"/a/file";

    fn call(tid: i32, first: u64) -> Call {
        Call { tid, nr: 87, arch: 0, args: [first, 0, 0, 0, 0, 0] }
    }

    fn doing() -> Doing {
        Doing { span: 7, at: HERE.to_vec() }
    }

    #[test]
    fn a_call_that_was_given_up_is_lost_unless_the_very_same_one_comes_again() {
        let me = std::process::id().cast_signed();
        for (next, is_lost) in [(call(me, 1), false), (call(me, 2), true)] {
            let doings = Doings::default();
            assert_eq!(doings.comes(&call(me, 1)), None);
            assert!(!doings.is_one());
            doings.begins(me, 7, HERE);
            doings.begins(me, 7, b"/another/of/the/same/call");
            assert!(doings.is_one());
            doings.ends(&call(me, 1), false);
            assert_eq!(doings.comes(&call(me + 1, 5)), None, "that is another thread");
            assert_eq!(doings.comes(&next), is_lost.then(doing));
            assert_eq!(doings.lost_of(|_| true), []);
        }
    }

    #[test]
    fn a_record_names_each_call_of_its_own_that_was_given_up() {
        let doings = Doings::default();
        let me = std::process::id().cast_signed();
        for is_made in [true, false] {
            doings.comes(&call(me, 1));
            doings.begins(me, 7, HERE);
            assert_eq!(doings.lost_of(|_| true), [], "nobody knows it yet, and the thread is there");
            doings.ends(&call(me, 1), is_made);
        }
        assert_eq!(doings.lost_of(|span| span == 8), []);
        assert_eq!(doings.lost_of(|span| span == 7), [doing()]);
        assert_eq!(doings.lost_of(|span| span == 7), [], "it is told once");
        // The thread is gone, and the recorder is late with its answer.
        let mut gone = std::process::Command::new("/bin/true").spawn().unwrap();
        gone.wait().unwrap();
        let gone = gone.id().cast_signed();
        doings.comes(&call(gone, 1));
        doings.begins(gone, 7, HERE);
        assert_eq!(doings.lost_of(|_| true), [doing()]);
        doings.ends(&call(gone, 1), false);
        assert_eq!(doings.lost_of(|_| true), [], "it is told once");
    }
}
