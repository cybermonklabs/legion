//! Scratch for one measurement, never kept: what each part of a native step costs.
#![allow(missing_docs)]

use std::cell::Cell;
use std::sync::atomic::{AtomicU64, Ordering::Relaxed};

pub const NAMES: [&str; 22] = [
    "stops",
    "stop_cpu_ns",
    "stop_wall_ns",
    "hashes",
    "hash_bytes",
    "hash_cpu_ns",
    "hash_cpu_in_stops_ns",
    "scans",
    "scan_cpu_ns",
    "scan_cpu_in_stops_ns",
    "start_cpu_ns",
    "start_wall_ns",
    "end_cpu_ns",
    "end_wall_ns",
    "kill_cpu_ns",
    "save_cpu_ns",
    "engine_hashes",
    "engine_hash_bytes",
    "engine_hash_cpu_ns",
    "stops_during_start",
    "read_cpu_ns",
    "read_wall_ns",
];
pub const STOPS: usize = 0;
pub const STOP_CPU: usize = 1;
pub const STOP_WALL: usize = 2;
pub const HASHES: usize = 3;
pub const HASH_BYTES: usize = 4;
pub const HASH_CPU: usize = 5;
pub const HASH_CPU_IN_STOPS: usize = 6;
pub const SCANS: usize = 7;
pub const SCAN_CPU: usize = 8;
pub const SCAN_CPU_IN_STOPS: usize = 9;
pub const START_CPU: usize = 10;
pub const START_WALL: usize = 11;
pub const END_CPU: usize = 12;
pub const END_WALL: usize = 13;
pub const KILL_CPU: usize = 14;
pub const SAVE_CPU: usize = 15;
pub const ENGINE_HASHES: usize = 16;
pub const ENGINE_HASH_BYTES: usize = 17;
pub const ENGINE_HASH_CPU: usize = 18;
pub const STOPS_DURING_START: usize = 19;
pub const READ_CPU: usize = 20;
pub const READ_WALL: usize = 21;

pub static C: [AtomicU64; 22] = [const { AtomicU64::new(0) }; 22];
/// The waiting thread's clock when the first process of the work was waited for.
pub static ENDED: [AtomicU64; 2] = [const { AtomicU64::new(0) }; 2];

thread_local! {
    pub static IN_STOP: Cell<bool> = const { Cell::new(false) };
}

pub fn add(at: usize, value: u64) {
    C[at].fetch_add(value, Relaxed);
}

pub fn get(at: usize) -> u64 {
    C[at].load(Relaxed)
}

fn clock(id: libc::clockid_t) -> u64 {
    let mut now: libc::timespec = unsafe { std::mem::zeroed() };
    unsafe { libc::clock_gettime(id, &raw mut now) };
    now.tv_sec.unsigned_abs() * 1_000_000_000 + now.tv_nsec.unsigned_abs()
}

pub fn thread_ns() -> u64 {
    clock(libc::CLOCK_THREAD_CPUTIME_ID)
}

pub fn process_ns() -> u64 {
    clock(libc::CLOCK_PROCESS_CPUTIME_ID)
}

pub fn wall_ns() -> u64 {
    clock(libc::CLOCK_MONOTONIC)
}

/// The counts as JSON fields, and all set to 0.
pub fn take() -> String {
    let fields: Vec<String> = NAMES.iter().zip(&C).map(|(name, at)| format!("\"{name}\": {}", at.swap(0, Relaxed))).collect();
    fields.join(", ")
}
