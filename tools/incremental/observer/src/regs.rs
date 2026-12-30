//! The registers of a thread that ptrace holds, for the processor this is built for: the number of the call it is in, the
//! call's arguments, where it is, and what the call gave. Nothing else in the recorder knows a register by its name.

use libc::*;
use std::io::{Error, Result};

#[cfg(target_arch = "x86_64")]
mod machine {
    use super::*;

    /// The architecture word that seccomp gives a call of this processor (AUDIT_ARCH_X86_64).
    pub const ARCH: u32 = 0xc000_003e;
    /// The first argument that a call that ended still holds in the registers: the result has a register of its own.
    pub const FIRST_KEPT: usize = 0;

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
    }
}

#[cfg(target_arch = "aarch64")]
mod machine {
    use super::*;

    /// The architecture word that seccomp gives a call of this processor (AUDIT_ARCH_AARCH64).
    pub const ARCH: u32 = 0xc000_00b7;
    /// The first argument that a call that ended still holds in the registers: the result takes x0, the first one's.
    pub const FIRST_KEPT: usize = 1;
    /// The set of registers that holds the number of the call (NT_ARM_SYSTEM_CALL); -1 where the thread is in none.
    const SYSTEM_CALL: usize = 0x404;
    /// The bit of PSTATE that marks a 32-bit thread.
    const MODE32: u64 = 0x10;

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

        /// The arguments of the call. Once it ended, the first is its result ([`FIRST_KEPT`]).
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
    }
}

pub use machine::*;
