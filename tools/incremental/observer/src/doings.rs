//! The calls that change something, from when the recorder notes that until the kernel has made them.
//!
//! What a call changes is noted before the kernel makes it, and from then on it counts as the unit's own: who of the same unit looks there
//! has no question for it. But the kernel gives a call up whose thread is killed while the recorder has it. Then what is there is from
//! before, or somebody else puts something there, and the record has to say so.
//!
//! The recorder's own thread says how a call ended ([`Doings::ends`]), and that comes after the answer to the kernel. By then the thread of
//! the work can be gone, with that call as its last one, and its record be asked for. So a record waits for that word.

use crate::mem;
use crate::world::Call;
use std::cell::Cell;
use std::sync::atomic::{AtomicU64, AtomicUsize, Ordering::SeqCst};
use std::sync::{Mutex, MutexGuard};
use std::time::{Duration, Instant};

thread_local! {
    /// The number of what the call changes that this thread of the recorder has taken.
    static DOES: Cell<Option<u64>> = const { Cell::new(None) };
    /// That call.
    static CALL: Cell<Option<Call>> = const { Cell::new(None) };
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
    number: u64,
    tid: i32,
    doing: Doing,
    /// Whether it counts what the kernel gave for it, which the recorder notes before its word.
    asks: bool,
    /// The call, once the kernel gave it up.
    lost: Option<Call>,
}

impl One {
    /// Whether a record has to wait for the recorder's word about this call: what the kernel gave for it counts, or its thread is through
    /// with it, as it makes no call any more.
    fn is_open(&self) -> bool {
        self.lost.is_none() && (self.asks || mem::is_ending(self.tid) || mem::is_killed(self.tid))
    }
}

/// How long a record waits for the word about a call whose thread is gone. The recorder needs a moment of a processor for it.
const WAITS: Duration = Duration::from_secs(5);

#[derive(Default)]
pub struct Doings {
    all: Mutex<Vec<One>>,
    /// How many are in the list. Mostly none is, and then no call waits for it.
    count: AtomicUsize,
    next: AtomicU64,
}

impl Doings {
    fn all(&self) -> MutexGuard<'_, Vec<One>> {
        self.all.lock().unwrap_or_else(|held| held.into_inner())
    }

    /// The recorder has taken the next call of this thread. Gives what the one before it was to change, where the kernel gave that up. A
    /// signal that kills nobody can end a call too, and then the kernel makes the very same one again. Of one that nobody saw end, the
    /// thread is behind it now. That is all there is to know of it, unless it counts what the kernel gave.
    pub fn comes(&self, call: &Call) -> Option<Doing> {
        self.takes();
        CALL.set(Some(*call));
        if self.count.load(SeqCst) == 0 {
            return None;
        }
        let mut all = self.all();
        let at = all.iter().position(|one| one.tid == call.tid && (one.lost.is_some() || !one.asks))?;
        let one = all.swap_remove(at);
        self.count.store(all.len(), SeqCst);
        one.lost.filter(|was| (was.nr, was.args) != (call.nr, call.args)).map(|_| one.doing)
    }

    /// This thread of the recorder has taken a call, and so far nothing says that it changes something.
    pub fn takes(&self) {
        DOES.set(None);
    }

    /// This call changes what is at a place, which is noted now.
    pub fn begins(&self, tid: i32, span: usize, at: &[u8]) {
        if DOES.get().is_some() {
            return;
        }
        let number = self.next.fetch_add(1, SeqCst);
        DOES.set(Some(number));
        let mut all = self.all();
        all.push(One { number, tid, doing: Doing { span, at: at.to_vec() }, asks: false, lost: None });
        self.count.store(all.len(), SeqCst);
    }

    /// It counts what the kernel gives for this call, whether it changes something at a place or not.
    pub fn asks(&self, tid: i32, span: usize) {
        self.begins(tid, span, b"");
        let number = DOES.get();
        self.all().iter_mut().filter(|one| Some(one.number) == number).for_each(|one| one.asks = true);
    }

    /// The number of what the call changes that this thread of the recorder has taken. Then somebody has to say whether the kernel makes it
    /// ([`Doings::ends`]).
    pub fn number(&self) -> Option<u64> {
        DOES.get()
    }

    /// The call that this thread of the recorder has taken.
    pub fn call() -> Option<Call> {
        CALL.get()
    }

    /// The kernel makes this call, which had this number, or gave it up. Nothing is there any more of one whose thread made another call
    /// since.
    pub fn ends(&self, number: u64, call: &Call, is_made: bool) {
        let mut all = self.all();
        let Some(at) = all.iter().position(|one| one.number == number) else { return };
        if is_made {
            all.swap_remove(at);
            self.count.store(all.len(), SeqCst);
        } else {
            all[at].lost = Some(*call);
        }
    }

    /// The record of these is made now. Gives what the calls of theirs were to change that the kernel gave up, or of which nobody says how
    /// they ended.
    pub fn lost_of(&self, is_of: impl Fn(usize) -> bool) -> Vec<Doing> {
        self.lost_within(is_of, WAITS)
    }

    fn lost_within(&self, is_of: impl Fn(usize) -> bool, waits: Duration) -> Vec<Doing> {
        let until = Instant::now() + waits;
        let mut all = self.all();
        while all.iter().any(|one| is_of(one.doing.span) && one.is_open()) && Instant::now() < until {
            drop(all);
            std::thread::sleep(Duration::from_micros(100));
            all = self.all();
        }
        let (lost, left) =
            all.drain(..).partition(|one| is_of(one.doing.span) && (one.lost.is_some() || one.is_open()));
        *all = left;
        self.count.store(all.len(), SeqCst);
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
            assert_eq!(doings.number(), None);
            doings.begins(me, 7, HERE);
            doings.begins(me, 7, b"/another/of/the/same/call");
            doings.ends(doings.number().unwrap(), &call(me, 1), false);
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
            doings.ends(doings.number().unwrap(), &call(me, 1), is_made);
        }
        assert_eq!(doings.lost_of(|span| span == 8), []);
        assert_eq!(doings.lost_of(|span| span == 7), [doing()]);
        assert_eq!(doings.lost_of(|span| span == 7), [], "it is told once");
    }

    /// The thread is gone, and the recorder has not said yet how its last call ended.
    #[test]
    fn a_record_waits_for_the_word_about_the_last_call_of_a_thread_that_is_gone() {
        let mut gone = std::process::Command::new("/bin/true").spawn().unwrap();
        gone.wait().unwrap();
        let gone = gone.id().cast_signed();
        for (is_made, lost) in [(Some(true), vec![]), (Some(false), vec![doing()]), (None, vec![doing()])] {
            let doings = Doings::default();
            doings.comes(&call(gone, 1));
            doings.begins(gone, 7, HERE);
            let number = doings.number().unwrap();
            std::thread::scope(|scope| {
                scope.spawn(|| {
                    std::thread::sleep(Duration::from_millis(50));
                    if let Some(is_made) = is_made {
                        doings.ends(number, &call(gone, 1), is_made);
                    }
                });
                assert_eq!(doings.lost_within(|span| span == 8, WAITS), [], "that is another unit");
                let waits = if is_made.is_some() { WAITS } else { Duration::from_millis(100) };
                assert_eq!(doings.lost_within(|_| true, waits), lost, "{is_made:?}");
            });
            doings.ends(number, &call(gone, 1), false);
            assert_eq!(doings.lost_of(|_| true), [], "it is told once");
        }
    }

    /// The thread goes on, and what the kernel gave for its call before is not noted yet.
    #[test]
    fn a_record_waits_for_what_the_kernel_gave_for_a_call_though_the_thread_made_another_one() {
        let (doings, me) = (Doings::default(), std::process::id().cast_signed());
        doings.comes(&call(me, 1));
        doings.asks(me, 7);
        let number = doings.number().unwrap();
        assert_eq!(doings.comes(&call(me, 2)), None);
        assert_eq!(doings.lost_within(|span| span == 8, WAITS), []);
        let noted = AtomicUsize::new(0);
        std::thread::scope(|scope| {
            scope.spawn(|| {
                std::thread::sleep(Duration::from_millis(50));
                noted.store(1, SeqCst);
                doings.ends(number, &call(me, 1), true);
            });
            assert_eq!(doings.lost_within(|_| true, WAITS), []);
            assert_eq!(noted.load(SeqCst), 1, "the record was made before");
        });
    }

    /// Two threads of the recorder can have two calls of one thread at once: the second one comes before the first one heard that its answer
    /// was taken.
    #[test]
    fn who_makes_another_call_has_made_the_one_before() {
        let (doings, me) = (Doings::default(), std::process::id().cast_signed());
        doings.comes(&call(me, 1));
        doings.begins(me, 7, HERE);
        let first = doings.number().unwrap();
        assert_eq!(doings.comes(&call(me, 2)), None);
        doings.begins(me, 8, b"/a/second");
        doings.ends(first, &call(me, 1), false);
        assert_eq!(doings.lost_of(|_| true), [], "the first one was made, and nobody knows of the second one yet");
        doings.comes(&call(me, 3));
        doings.begins(me, 8, b"/a/third");
        doings.ends(first, &call(me, 1), true);
        doings.ends(doings.number().unwrap(), &call(me, 3), false);
        assert_eq!(doings.lost_of(|_| true), [Doing { span: 8, at: b"/a/third".to_vec() }]);
    }
}
