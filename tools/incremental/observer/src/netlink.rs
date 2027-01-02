//! The netlink sockets of the work. Over one of them a program can ask the kernel for anything of the network, and a question sent with
//! `write`, or with `send` and no address, stops nowhere. So each of them is a gap from its creation, and only a question that the
//! recorder read and knows takes that gap away: the one for the interfaces or for their addresses, as the C library and Go ask it. A
//! socket that somebody made before is a gap for who holds it, since nobody sees what is asked over it now.

use crate::mem;
use std::collections::{BTreeMap, HashMap, VecDeque, btree_map, hash_map::Entry};

/// The gap of a socket over which nobody saw a question that the recorder knows.
pub const SILENT: &str = "what it asks over netlink: nobody saw a question for the interfaces over this socket";
/// The gap of who holds one that was made before, or elsewhere.
pub const FROM_BEFORE: &str = "what it asks over netlink: it has a socket that was made before, or by another process";
/// The gap of a socket whose owner says how it asks, which who asks for the interfaces alone does not do.
pub const ITS_OWN_WAY: &str = "what it asks over netlink: it asks in a way of its own";

/// How many sockets of a process are known at most, over which it asked for the interfaces. Who asks closes them again.
const KNOWN: usize = 16;

/// What a process did with its netlink sockets.
#[derive(Default)]
struct Held {
    /// How many it made that are silent still, by whose gap that is.
    silent: BTreeMap<usize, u64>,
    /// The others by their inodes, each with who asked over it.
    known: VecDeque<(u64, usize)>,
    /// Whether one of them can be open.
    can_be_open: bool,
}

/// Which socket it was that a question went over which the recorder knows.
#[derive(PartialEq, Eq, Debug)]
pub enum Asked {
    /// One of this process and this unit, over which nothing was asked until now.
    First,
    Again,
    /// Nobody can say where it comes from.
    FromBefore,
}

/// The processes that made one, or that began a unit since there is one, each by its number and by when it began.
#[derive(Default)]
pub struct Netlink(HashMap<(i32, u64), Held>);

fn process(tid: i32) -> (i32, u64) {
    let who = mem::group(tid);
    (who, mem::process(who).map_or(0, |(_, began)| began))
}

impl Netlink {
    /// Whether the work never made one.
    pub fn is_empty(&self) -> bool {
        self.0.is_empty()
    }

    /// A process makes one for this span. Gives whether it has one already that somebody else made.
    pub fn makes(&mut self, tid: i32, target: usize) -> bool {
        let is_first = self.is_empty();
        let held = self.0.entry(process(tid));
        // What the work was born with is a gap of its own, so before the first one there is none.
        let has_others = matches!(held, Entry::Vacant(_)) && !is_first && mem::has_netlink(tid, false);
        let held = held.or_default();
        *held.silent.entry(target).or_default() += 1;
        held.can_be_open = true;
        has_others
    }

    /// A process asks what the recorder knows over the socket with this inode.
    pub fn asks(&mut self, tid: i32, socket: Option<u64>, target: usize) -> Asked {
        let (Some(socket), Some(held)) = (socket, self.0.get_mut(&process(tid))) else { return Asked::FromBefore };
        if held.known.contains(&(socket, target)) {
            return Asked::Again;
        }
        // Where another span has a silent one too, nobody can say which of them this is.
        let is_ours = held.silent.len() == 1 && held.silent.contains_key(&target);
        if !is_ours || held.known.iter().any(|(one, _)| *one == socket) {
            return Asked::FromBefore;
        }
        if let btree_map::Entry::Occupied(mut many) = held.silent.entry(target) {
            *many.get_mut() -= 1;
            if *many.get() == 0 {
                many.remove();
            }
        }
        held.known.push_back((socket, target));
        if held.known.len() > KNOWN {
            held.known.pop_front();
        }
        Asked::First
    }

    /// Whether this process holds one when a unit begins in it.
    pub fn is_held(&mut self, who: i32) -> bool {
        if self.is_empty() {
            return false;
        }
        let held = self.0.entry(process(who)).or_insert_with(|| Held { can_be_open: true, ..Held::default() });
        if held.can_be_open && !mem::has_netlink(who, false) {
            *held = Held::default();
        }
        held.can_be_open
    }

    /// Whether the program that this thread starts now gets one.
    pub fn goes_on(&self, tid: i32) -> bool {
        !self.is_empty() && mem::has_netlink(tid, true)
    }
}
