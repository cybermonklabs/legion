//! What the kernel says of its own accord when a network interface or an address changes, whoever changed it and however.
//!
//! The recorder asks for the interfaces when the work does, and once more at the end. What somebody changed in between and took back is the
//! same at both looks. The work can do that by requests that the recorder can't see: a write to a socket stops nowhere, and a device that
//! makes an interface is a file like others. So nobody has to know the ways: each change is news.

use libc::*;
use std::io::{Error, ErrorKind};
use std::os::fd::{AsRawFd, FromRawFd, OwnedFd};
use std::sync::{Mutex, PoisonError};

/// A socket on which the kernel tells of each change, and how many it told of.
pub struct News {
    /// Nothing where the kernel tells nobody, as gVisor.
    socket: Option<OwnedFd>,
    told: Mutex<u64>,
}

impl News {
    /// Listens from now on.
    pub fn listen() -> Self {
        let socket = unsafe {
            let socket = socket(AF_NETLINK, SOCK_RAW | SOCK_CLOEXEC | SOCK_NONBLOCK, NETLINK_ROUTE);
            (socket >= 0).then(|| OwnedFd::from_raw_fd(socket))
        };
        let can_hear = |socket: &OwnedFd| unsafe {
            let mut at: sockaddr_nl = std::mem::zeroed();
            at.nl_family = AF_NETLINK as _;
            at.nl_groups = (RTMGRP_LINK | RTMGRP_IPV4_IFADDR | RTMGRP_IPV6_IFADDR) as u32;
            bind(socket.as_raw_fd(), (&raw const at).cast(), size_of_val(&at) as _) == 0
        };
        Self { socket: socket.filter(can_hear), told: Mutex::new(0) }
    }

    /// How many changes there were until now. The kernel tells of a change before the call that makes it ends, and where it had no room to
    /// tell of one it says so, which counts as well.
    pub fn count(&self) -> u64 {
        let mut told = self.told.lock().unwrap_or_else(PoisonError::into_inner);
        let Some(socket) = &self.socket else { return *told };
        loop {
            let mut start = [0_u8; 1];
            if unsafe { recv(socket.as_raw_fd(), start.as_mut_ptr().cast(), 1, MSG_DONTWAIT) } < 0 {
                match Error::last_os_error() {
                    error if error.kind() == ErrorKind::WouldBlock => return *told,
                    error if error.kind() == ErrorKind::Interrupted => continue,
                    error if error.raw_os_error() == Some(ENOBUFS) => {}
                    // Nobody knows what it can't say any more.
                    _ => {
                        *told += 1;
                        return *told;
                    }
                }
            }
            *told += 1;
        }
    }
}
