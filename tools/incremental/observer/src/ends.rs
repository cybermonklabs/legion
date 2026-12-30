//! What `/proc` says of the processes above a thread, kept for as long as it holds. Each stopped call asks for it, and a read
//! for each process above was most of what calls waited for.
//!
//! The kernel gives a process another parent only when its parent ends, and uses a number again only after its process has
//! ended. So what is kept of a process holds until it or its parent has ended, and a descriptor for each of them says when.

use crate::mem;
use libc::*;
use std::collections::HashMap;
use std::os::fd::{AsRawFd, FromRawFd, OwnedFd};
use std::sync::Arc;

/// When a process began, and where the stack of its program begins ([`mem::program`]).
pub type Now = (u64, u64);

struct Process {
    /// It becomes ready once the process has ended.
    _end: OwnedFd,
    parent: i32,
    now: Now,
}

/// Becomes ready once a process that is kept has ended, until [`Ends::ended`] is asked.
pub struct Ready(OwnedFd);

impl Ready {
    /// Whether a process has ended that nobody heard of yet.
    pub fn waits(&self) -> bool {
        let mut poll = pollfd { fd: self.0.as_raw_fd(), events: POLLIN, revents: 0 };
        unsafe { libc::poll(&raw mut poll, 1, 0) != 0 }
    }
}

/// The processes that are kept.
pub struct Ends {
    /// Says which of the descriptors became ready.
    ready: Option<Arc<Ready>>,
    all: HashMap<i32, Process>,
    /// How many are kept at most, since each has a descriptor.
    most: usize,
}

/// A new descriptor, or `None` where the kernel gave none.
fn owned(fd: c_int) -> Option<OwnedFd> {
    (fd >= 0).then(|| unsafe { OwnedFd::from_raw_fd(fd) })
}

impl Ends {
    pub fn new() -> Self {
        let mut limit = rlimit { rlim_cur: 0, rlim_max: 0 };
        unsafe { getrlimit(RLIMIT_NOFILE, &raw mut limit) };
        Self {
            ready: owned(unsafe { epoll_create1(EPOLL_CLOEXEC) }).map(|ready| Arc::new(Ready(ready))),
            all: HashMap::new(),
            most: usize::try_from(limit.rlim_cur / 4).unwrap_or(usize::MAX),
        }
    }

    /// Says without this table whether a process has ended.
    pub fn ready(&self) -> Option<Arc<Ready>> {
        self.ready.clone()
    }

    /// The processes that have ended since the last time. Nothing is kept of them any more, nor of those that they started.
    pub fn ended(&mut self) -> Vec<i32> {
        let mut ended = Vec::new();
        let Some(ready) = &self.ready else { return ended };
        let mut events = [epoll_event { events: 0, u64: 0 }; 64];
        while !self.all.is_empty() {
            let count = unsafe { epoll_wait(ready.0.as_raw_fd(), events.as_mut_ptr(), events.len() as c_int, 0) };
            let said = &events[..usize::try_from(count).unwrap_or(0)];
            if said.is_empty() {
                break;
            }
            for event in said {
                let pid = event.u64 as i32;
                self.all.retain(|who, one| *who != pid && one.parent != pid);
                ended.push(pid);
            }
        }
        ended
    }

    /// What [`mem::parents`] says, and whether that holds until [`Ends::ended`] names one of these processes or one of them
    /// starts a program. `is_open` says of a process that its program can be another one at the next look. Only what is asked
    /// right after [`Ends::ended`] is of now.
    pub fn parents(&mut self, tid: i32, is_open: impl Fn(i32, Now) -> bool) -> (Vec<(i32, Option<Now>)>, bool) {
        for _ in 0..3 {
            let (chain, new) = self.walk(tid, &is_open);
            // A number can go to another process after it was read as that of a parent and before its descriptor was there. By
            // now it is there, so what is read once more is of the process that the descriptor is for.
            let is_other =
                |who: &i32| self.all.get(who).is_some_and(|one| mem::process(*who) != Some((one.parent, one.now.0)));
            let other: Vec<i32> = new.into_iter().filter(is_other).collect();
            if other.is_empty() {
                let holds = |(who, now): &(i32, Option<Now>)| {
                    now.is_some_and(|now| self.all.contains_key(who) && !is_open(*who, now))
                };
                let holds = !chain.is_empty() && chain.iter().all(holds);
                return (chain, holds);
            }
            for who in other {
                self.all.remove(&who);
            }
        }
        (mem::parents(tid), false)
    }

    /// The process of a thread and all above it, and those of them for which a descriptor is new, each with the one below it.
    fn walk(&mut self, tid: i32, is_open: &impl Fn(i32, Now) -> bool) -> (Vec<(i32, Option<Now>)>, Vec<i32>) {
        let me = std::process::id().cast_signed();
        let (mut chain, mut new): (Vec<(i32, Option<Now>)>, _) = (Vec::new(), Vec::new());
        let mut at = if self.all.contains_key(&tid) { tid } else { mem::group(tid) };
        while at > 1 && at != me && chain.len() < 64 {
            let now = match self.all.get_mut(&at) {
                Some(one) if !is_open(at, one.now) => Some((one.parent, one.now)),
                Some(one) => mem::look(at).map(|(_, now)| {
                    one.now = now;
                    (one.parent, now)
                }),
                None => {
                    new.extend(chain.last().map(|(below, _)| *below));
                    new.push(at);
                    self.read(at)
                }
            };
            chain.push((at, now.map(|(_, now)| now)));
            match now {
                Some((up, _)) => at = up,
                None => break,
            }
        }
        (chain, new)
    }

    /// Reads what is said of a process, and keeps it where the kernel can say when it ends.
    fn read(&mut self, pid: i32) -> Option<(i32, Now)> {
        let has_place = self.all.len() < self.most;
        let end = has_place.then(|| owned(unsafe { syscall(SYS_pidfd_open, pid, 0) } as c_int)).flatten();
        let (parent, now) = mem::look(pid)?;
        if let (Some(ready), Some(end)) = (&self.ready, end) {
            // It is said once. A copy of the descriptor in a process that this one just makes can not say it again and again.
            let mut event = epoll_event { events: (EPOLLIN | EPOLLET) as u32, u64: pid as u64 };
            if unsafe { epoll_ctl(ready.0.as_raw_fd(), EPOLL_CTL_ADD, end.as_raw_fd(), &raw mut event) } == 0 {
                self.all.insert(pid, Process { _end: end, parent, now });
            }
        }
        Some((parent, now))
    }

    #[cfg(test)]
    pub fn keeps_at_most(&mut self, most: usize) {
        self.most = most;
    }
}

/// Three processes, each made by the one before. The first is a child of this one.
#[cfg(test)]
pub struct Three {
    top: std::process::Child,
    pub pids: [i32; 3],
}

#[cfg(test)]
impl Three {
    pub fn new() -> Self {
        use std::io::{BufRead, BufReader};
        let _alone = mem::STARTS.lock().unwrap_or_else(|held| held.into_inner());
        // It gets its own text as `$0`.
        let each =
            "echo $$; [ $1 = 1 ] && exec sleep 60 > /dev/null; sh -c \"$0\" \"$0\" $(($1 - 1)) & wait; exec sleep 60";
        let mut command = std::process::Command::new("sh");
        command.args(["-c", each, each, "3"]).stdout(std::process::Stdio::piped());
        let mut top = command.spawn().expect("a shell starts");
        let said = BufReader::new(top.stdout.take().unwrap()).lines().take(3);
        let pids: Vec<i32> = said.map(|line| line.unwrap().parse().unwrap()).collect();
        Self { top, pids: pids.try_into().unwrap() }
    }

    /// Ends the one in the middle, and waits until the last one has another parent.
    pub fn end_middle(&self) {
        let [_, middle, last] = self.pids;
        unsafe { kill(middle, SIGKILL) };
        while mem::process(last).is_some_and(|(parent, _)| parent == middle) {
            std::thread::yield_now();
        }
    }
}

#[cfg(test)]
impl Drop for Three {
    fn drop(&mut self) {
        for pid in self.pids.iter().rev() {
            unsafe { kill(*pid, SIGKILL) };
        }
        let _ = self.top.wait();
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::time::{Duration, Instant};

    fn numbers(chain: &[(i32, Option<Now>)]) -> Vec<i32> {
        chain.iter().map(|(pid, _)| *pid).collect()
    }

    fn wait_for(ends: &mut Ends, pid: i32) {
        let start = Instant::now();
        while !ends.ended().contains(&pid) {
            assert!(start.elapsed() < Duration::from_secs(20), "nothing says that {pid} has ended");
            std::thread::yield_now();
        }
    }

    #[test]
    fn what_is_kept_goes_when_a_process_above_ends() {
        let (three, mut ends) = (Three::new(), Ends::new());
        let [top, middle, last] = three.pids;
        for _ in 0..2 {
            assert!(ends.ended().is_empty());
            let (chain, holds) = ends.parents(last, |_, _| false);
            assert_eq!((numbers(&chain), holds), (vec![last, middle, top], true));
        }
        three.end_middle();
        wait_for(&mut ends, middle);
        let (chain, _) = ends.parents(last, |_, _| false);
        assert_eq!(numbers(&chain), numbers(&mem::parents(last)));
        assert!(!numbers(&chain).contains(&middle));
    }

    #[test]
    fn a_parent_whose_number_went_to_another_process_is_no_parent() {
        let (three, other, mut ends) = (Three::new(), Three::new(), Ends::new());
        let [top, middle, last] = three.pids;
        assert!(ends.parents(last, |_, _| false).1);
        // The last one was read when it had a parent that nobody kept, and that number is of another process now.
        ends.all.get_mut(&last).unwrap().parent = other.pids[2];
        let (chain, holds) = ends.parents(last, |_, _| false);
        assert_eq!((numbers(&chain), holds), (vec![last, middle, top], true));
    }

    #[test]
    fn a_process_below_an_ended_one_is_read_anew_also_where_that_number_is_kept_of_another() {
        let (three, other, mut ends) = (Three::new(), Three::new(), Ends::new());
        let [_, middle, last] = three.pids;
        assert!(ends.parents(last, |_, _| false).1);
        three.end_middle();
        wait_for(&mut ends, middle);
        // The kernel gave the number of the ended one to another process, and somebody asked for that one first.
        assert!(ends.parents(other.pids[2], |_, _| false).1);
        let there = ends.all.remove(&other.pids[2]).unwrap();
        ends.all.insert(middle, there);
        assert_eq!(numbers(&ends.parents(last, |_, _| false).0), numbers(&mem::parents(last)));
    }

    #[test]
    fn a_program_that_can_be_another_one_is_read_each_time() {
        let (three, mut ends) = (Three::new(), Ends::new());
        let [_, middle, last] = three.pids;
        let (first, _) = ends.parents(last, |_, _| false);
        ends.all.get_mut(&middle).unwrap().now.1 = 1;
        assert_eq!(ends.parents(last, |_, _| false).0[1].1.unwrap().1, 1, "it is kept");
        let (chain, holds) = ends.parents(last, |who, now| who == middle && now.1 == 1);
        assert_eq!((chain, holds), (first, true));
        assert!(!ends.parents(last, |who, _| who == middle).1);
    }

    #[test]
    fn what_has_no_descriptor_does_not_hold() {
        let (three, mut ends) = (Three::new(), Ends::new());
        let [top, middle, last] = three.pids;
        ends.keeps_at_most(1);
        for _ in 0..2 {
            let (chain, holds) = ends.parents(last, |_, _| false);
            assert_eq!((numbers(&chain), holds), (vec![last, middle, top], false));
        }
        three.end_middle();
        assert_eq!(numbers(&ends.parents(last, |_, _| false).0), numbers(&mem::parents(last)));
    }
}
