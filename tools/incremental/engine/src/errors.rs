//! What a program writes to its standard error. It is a pipe of the engine's, so that no program finds a terminal there where the next
//! run has none, and each piece goes on to this process's own standard error at once.

use std::fs::File;
use std::io::{ErrorKind, Read, Write};
use std::os::fd::AsRawFd;
use std::sync::{Arc, Mutex, PoisonError};

/// The end of the pipe from which this process reads, until nobody takes what comes out of it.
pub struct Errors(Arc<Mutex<Option<File>>>);

impl Errors {
    /// Hands on what comes out of this pipe, from now on until nobody has its other end any more.
    pub fn hand_on(from: File) -> std::io::Result<Self> {
        let waits_for = from.try_clone()?;
        let from = Arc::new(Mutex::new(Some(from)));
        let all = Self(Arc::clone(&from));
        std::thread::Builder::new()
            .name("errors".to_owned())
            .spawn(move || while is_ready(&waits_for, libc::POLLIN) && all.now() {})?;
        Ok(Self(from))
    }

    /// Hands on all that is in the pipe now, and says whether somebody still takes it. The program wrote that before whatever else is
    /// known of it by now: who says this before it takes the next word of the program keeps the order in which the two came.
    pub fn now(&self) -> bool {
        // As long as somebody has this, nobody else has a piece that is not written yet.
        let mut from = self.0.lock().unwrap_or_else(PoisonError::into_inner);
        let Some(pipe) = from.as_mut() else { return false };
        let mut size: libc::c_int = 0;
        if unsafe { libc::ioctl(pipe.as_raw_fd(), libc::FIONREAD, &raw mut size) } != 0 || size <= 0 {
            return true;
        }
        let mut piece = vec![0; size.unsigned_abs() as usize];
        let is_taken = pipe.read(&mut piece).is_ok_and(|size| write(&piece[..size]));
        if !is_taken {
            // The program hears of it at its next write, as it would if that went there itself.
            *from = None;
        }
        is_taken
    }
}

/// Waits until this can be done with the file. Not where it is over: nobody has the other end, and nothing is left in the pipe.
fn is_ready(file: &impl AsRawFd, what: libc::c_short) -> bool {
    let mut one = libc::pollfd { fd: file.as_raw_fd(), events: what, revents: 0 };
    while unsafe { libc::poll(&raw mut one, 1, -1) } < 0 {
        if std::io::Error::last_os_error().kind() != ErrorKind::Interrupted {
            return false;
        }
    }
    one.revents & what != 0
}

/// Writes all of it, as one piece among the other lines of this process. Says whether somebody took it.
fn write(mut piece: &[u8]) -> bool {
    let mut to = std::io::stderr().lock();
    while !piece.is_empty() {
        match to.write(piece) {
            Ok(0) => return false,
            Ok(size) => piece = &piece[size..],
            Err(error) if error.kind() == ErrorKind::Interrupted => {}
            // Whoever started this process can have left it so that a write does not wait.
            Err(error) if error.kind() == ErrorKind::WouldBlock && is_ready(&to, libc::POLLOUT) => {}
            Err(_) => return false,
        }
    }
    true
}
