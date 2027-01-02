//! Writes the lines of the engine to its two outputs.
//!
//! Whether a full pipe lets its writer wait or refuses more is a setting of the pipe. Each program that has the pipe can change
//! it for all others, and a plug-in has the engine's error output. `println!` ends the process where a pipe refuses more, and
//! where its reader is gone. So each line goes through here.

use crate::{On, Result};
use std::fmt::Display;
use std::io::{self, ErrorKind, Write, stderr, stdout};
use std::os::fd::{AsFd, AsRawFd};

/// An output that waits where its pipe refuses more.
pub struct Waits<W>(pub W);

impl<W: Write + AsFd> Waits<W> {
    fn until_taken<T>(&mut self, write: impl Fn(&mut W) -> io::Result<T>) -> io::Result<T> {
        loop {
            match write(&mut self.0) {
                Err(error) if error.kind() == ErrorKind::WouldBlock => {
                    let mut poll = libc::pollfd { fd: self.0.as_fd().as_raw_fd(), events: libc::POLLOUT, revents: 0 };
                    // SAFETY: it is one struct, and the output is open. Where a signal ends the wait, the next write waits again.
                    unsafe { libc::poll(&raw mut poll, 1, -1) };
                }
                done => return done,
            }
        }
    }
}

impl<W: Write + AsFd> Write for Waits<W> {
    fn write(&mut self, bytes: &[u8]) -> io::Result<usize> {
        self.until_taken(|to| to.write(bytes))
    }

    fn flush(&mut self) -> io::Result<()> {
        self.until_taken(Write::flush)
    }
}

fn line(to: impl Write + AsFd, text: impl Display) -> io::Result<()> {
    let mut to = Waits(to);
    to.write_all(format!("{text}\n").as_bytes())?;
    to.flush()
}

/// Writes a line of what was asked for.
pub fn print(text: impl Display) -> Result<()> {
    line(stdout().lock(), text).on("the standard output")
}

/// Writes a line beside that on the error output. Where nobody reads that one, the run goes on: what was asked for and the exit
/// code say how it went.
pub fn warn(text: impl Display) {
    let _ = line(stderr().lock(), text);
}
