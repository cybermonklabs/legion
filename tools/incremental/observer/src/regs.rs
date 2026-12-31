//! The registers of a thread that ptrace holds, for the processor this is built for: the number of the call it is in, the
//! call's arguments, where it is, and what the call gave. Nothing else in the recorder knows a register by its name.

use libc::*;
use std::io::{Error, Result};

/// The call that a thread comes back from, where the kernel stops it on its way back to its program: as a signal comes to it,
/// or for an interrupt.
#[derive(Clone, Copy, Debug)]
pub struct Back {
    pub nr: i64,
    /// Its arguments. Where `has_first` is false, the first one is what the call gave.
    pub args: [u64; 6],
    pub has_first: bool,
    /// Where the program goes on after the call.
    pub next: u64,
    /// What the call gave: `-ERESTARTSYS` and its like where the kernel makes it again, unless a handler ends it.
    pub gave: i64,
}

#[cfg(target_arch = "x86_64")]
mod machine {
    use super::*;

    /// The architecture word that seccomp gives a call of this processor (AUDIT_ARCH_X86_64).
    pub const ARCH: u32 = 0xc000_003e;
    const ERESTARTNOINTR: i64 = 513;
    /// The registers, as PTRACE_GETREGS gives them.
    #[derive(Clone, Copy)]
    pub struct Regs(user_regs_struct);

    impl Regs {
        /// Those of a stopped thread.
        pub fn of(tid: i32) -> Result<Self> {
            let mut regs: user_regs_struct = unsafe { std::mem::zeroed() };
            if unsafe { ptrace(PTRACE_GETREGS, tid, 0, &raw mut regs) } != 0 {
                return Err(Error::last_os_error());
            }
            Ok(Self(regs))
        }

        /// Gives them back to the thread.
        pub fn put(&self, tid: i32) -> Result<()> {
            if unsafe { ptrace(PTRACE_SETREGS, tid, 0, &raw const self.0) } != 0 {
                return Err(Error::last_os_error());
            }
            Ok(())
        }

        /// The number of the call the thread is in; below 0 where it is in none.
        pub fn nr(&self) -> i64 {
            self.0.orig_rax.cast_signed()
        }

        /// The arguments of the call.
        pub fn args(&self) -> [u64; 6] {
            [self.0.rdi, self.0.rsi, self.0.rdx, self.0.r10, self.0.r8, self.0.r9]
        }

        /// Where the thread is: just after the instruction of the call.
        pub fn pc(&self) -> u64 {
            self.0.rip
        }

        /// What the call gave, once it ended.
        pub fn ret(&self) -> i64 {
            self.0.rax.cast_signed()
        }

        /// Makes the call give this.
        pub fn set_ret(&mut self, value: i64) {
            self.0.rax = value.cast_unsigned();
        }

        /// The architecture of the call: 0 for a 32-bit one, which no filter here lets through.
        pub fn arch(&self) -> u32 {
            if self.0.cs == 0x33 { ARCH } else { 0 }
        }

        /// The call that the thread comes back from, where it stopped on its way back to its program. The kernel keeps all of
        /// it until after the stop.
        pub fn back(&self, _tid: i32) -> Option<Back> {
            let nr = self.nr();
            (nr >= 0).then(|| Back { nr, args: self.args(), has_first: true, next: self.pc(), gave: self.ret() })
        }

        /// Has the kernel make that call again, after a handler too: as the kernel decides that after the stop, nothing else
        /// is needed.
        pub fn again(&mut self, tid: i32, _back: &Back, _is_caught: impl FnOnce() -> bool) -> Option<Frame> {
            self.set_ret(-ERESTARTNOINTR);
            let _ = self.put(tid);
            None
        }
    }

    /// Nothing on this processor.
    pub enum Frame {}

    impl Frame {
        pub fn put(&self, _tid: i32) -> bool {
            match *self {}
        }
    }
}

#[cfg(target_arch = "aarch64")]
mod machine {
    use super::*;

    /// The architecture word that seccomp gives a call of this processor (AUDIT_ARCH_AARCH64).
    pub const ARCH: u32 = 0xc000_00b7;
    const ERESTARTSYS: i64 = 512;
    /// The set of registers that holds the number of the call (NT_ARM_SYSTEM_CALL); -1 where the thread is in none.
    const SYSTEM_CALL: usize = 0x404;
    /// The bit of PSTATE that marks a 32-bit thread.
    const MODE32: u64 = 0x10;
    /// The instruction of a call, `svc #0`.
    const SVC: u32 = 0xd400_0001;
    /// Where the frame of a handler holds x0 and pc, from the start of the frame, where sp is as the handler begins: the
    /// kernel's struct rt_sigframe is a siginfo and then a ucontext.
    const FRAME_REGS: usize = size_of::<siginfo_t>() + std::mem::offset_of!(ucontext_t, uc_mcontext);
    const FRAME_X0: u64 = (FRAME_REGS + std::mem::offset_of!(mcontext_t, regs)) as u64;
    const FRAME_PC: u64 = (FRAME_REGS + std::mem::offset_of!(mcontext_t, pc)) as u64;
    const _: () = assert!(FRAME_X0 == 312 && FRAME_PC == 568, "the layout of the kernel's rt_sigframe");

    /// The registers, as PTRACE_GETREGSET gives them, with the number of the call, which they lack.
    #[derive(Clone, Copy)]
    pub struct Regs {
        regs: user_regs_struct,
        nr: c_int,
    }

    impl Regs {
        /// Those of a stopped thread.
        pub fn of(tid: i32) -> Result<Self> {
            let mut regs: user_regs_struct = unsafe { std::mem::zeroed() };
            let mut nr: c_int = -1;
            let mut v = iovec { iov_base: (&raw mut regs).cast(), iov_len: size_of::<user_regs_struct>() };
            if unsafe { ptrace(PTRACE_GETREGSET, tid, NT_PRSTATUS as usize, &raw mut v) } != 0 {
                return Err(Error::last_os_error());
            }
            let mut v = iovec { iov_base: (&raw mut nr).cast(), iov_len: size_of::<c_int>() };
            if unsafe { ptrace(PTRACE_GETREGSET, tid, SYSTEM_CALL, &raw mut v) } != 0 {
                return Err(Error::last_os_error());
            }
            Ok(Self { regs, nr })
        }

        /// Gives them back to the thread. The number of the call stays as it is.
        pub fn put(&self, tid: i32) -> Result<()> {
            let mut regs = self.regs;
            let mut v = iovec { iov_base: (&raw mut regs).cast(), iov_len: size_of::<user_regs_struct>() };
            if unsafe { ptrace(PTRACE_SETREGSET, tid, NT_PRSTATUS as usize, &raw mut v) } != 0 {
                return Err(Error::last_os_error());
            }
            Ok(())
        }

        /// The number of the call the thread is in; below 0 where it is in none.
        pub fn nr(&self) -> i64 {
            i64::from(self.nr)
        }

        /// The arguments of the call. Once it ended, the first is its result.
        pub fn args(&self) -> [u64; 6] {
            let mut args = [0; 6];
            args.copy_from_slice(&self.regs.regs[..6]);
            args
        }

        /// Where the thread is: just after the instruction of the call.
        pub fn pc(&self) -> u64 {
            self.regs.pc
        }

        /// What the call gave, once it ended.
        pub fn ret(&self) -> i64 {
            self.regs.regs[0].cast_signed()
        }

        /// Makes the call give this.
        pub fn set_ret(&mut self, value: i64) {
            self.regs.regs[0] = value.cast_unsigned();
        }

        /// The architecture of the call: 0 for a 32-bit one, which no filter here lets through.
        pub fn arch(&self) -> u32 {
            if self.regs.pstate & MODE32 == 0 { ARCH } else { 0 }
        }

        /// The call that the thread comes back from, where it stopped on its way back to its program. Before such a stop the
        /// kernel forgets the number of the call, and where it makes the call again it has already put the first argument back
        /// into x0 and pc onto the instruction of the call: a tracer can't change that any more. x8 still holds the number.
        pub fn back(&self, tid: i32) -> Option<Back> {
            let (args, pc) = (self.args(), self.pc());
            if self.nr >= 0 {
                return Some(Back { nr: self.nr(), args, has_first: false, next: pc, gave: self.ret() });
            }
            let nr = self.regs.regs[8].cast_signed();
            if crate::mem::word32(tid, pc) == Some(SVC) {
                // Any of the restarts, which the kernel does not tell apart here.
                Some(Back { nr, args, has_first: true, next: pc + 4, gave: -ERESTARTSYS })
            } else if crate::mem::word32(tid, pc.wrapping_sub(4)) == Some(SVC) {
                Some(Back { nr, args, has_first: false, next: pc, gave: self.ret() })
            } else {
                None
            }
        }

        /// Has the kernel make that call again, after a handler too. The kernel makes it again by itself where no handler
        /// comes, or one with `SA_RESTART`. After another handler it ends the call with `EINTR`, unless pc is elsewhere, and
        /// only a frame that says otherwise makes the call again then: the guard steps the thread into its handler and puts
        /// that there ([`Frame::put`]). A call that ended by itself goes back onto its instruction, where its first argument is
        /// known.
        pub fn again(&mut self, tid: i32, back: &Back, is_caught: impl FnOnce() -> bool) -> Option<Frame> {
            if back.next == self.pc() + 4 {
                return is_caught().then_some(Frame { at: self.pc(), first: self.regs.regs[0] });
            }
            if back.has_first {
                self.regs.pc = back.next - 4;
                self.set_ret(back.args[0].cast_signed()); // x0 holds both
                let _ = self.put(tid);
            }
            None
        }
    }

    /// What the frame of a handler has to hold, so that the thread makes its call again after the handler.
    pub struct Frame {
        /// The instruction of the call.
        at: u64,
        first: u64,
    }

    impl Frame {
        /// Puts that into the frame of the handler at whose start the thread stands. The frame holds where the kernel lets
        /// the thread go on after the handler: after the call, or at it. Anything else is no frame of that signal.
        pub fn put(&self, tid: i32) -> bool {
            let Ok(regs) = Regs::of(tid) else { return false };
            let frame = regs.regs.sp;
            let poke = |at: u64, word: u64| unsafe { ptrace(PTRACE_POKEDATA, tid, at, word) } == 0;
            match crate::mem::words::<1>(tid, frame + FRAME_PC) {
                Ok([pc]) if pc == self.at || pc == self.at + 4 => {
                    poke(frame + FRAME_X0, self.first) && poke(frame + FRAME_PC, self.at)
                }
                _ => false,
            }
        }
    }
}

pub use machine::*;
