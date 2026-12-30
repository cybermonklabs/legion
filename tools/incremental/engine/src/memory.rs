//! The memory of a program that runs an engine for a large project.

/// How much room the heap gets. It is only an address space: a page of it counts once something is written there.
#[cfg(all(target_os = "linux", target_env = "gnu"))]
const ROOM: libc::c_int = 1 << 30;

/// By how much the heap grows once that is used up, and at least what the heap of another thread gets at once.
#[cfg(all(target_os = "linux", target_env = "gnu"))]
const LATER: libc::c_int = 64 << 20;

/// Asks the kernel to give this process its heap in large pages. A run for a large project takes some hundred megabytes in many
/// small pieces, and in pages of 4 KB the kernel has to stop the process for each: 100,000 times for 400 MB, which took as long
/// as to order the units.
///
/// It is for a program, before it does anything else, and holds for this process alone: a process that it starts has its own
/// heap. Where the kernel gives no large pages (`never` in `/sys/kernel/mm/transparent_hugepage/enabled`), or has no room for
/// such a heap, all is as without it. What another thread than the first takes can lie elsewhere, in small pages.
pub fn in_large_pages() {
    #[cfg(all(target_os = "linux", target_env = "gnu"))]
    // SAFETY: the settings change only where `malloc` takes memory from. The pages that `madvise` gets are those of the heap,
    // which stays, and it changes nothing of what they hold.
    unsafe {
        // The heap grows at once by all that the program will need, and does not give anything back. A large piece comes from
        // the heap too, up to the largest for which this can be said.
        let largest = 32 << 20;
        libc::mallopt(libc::M_MMAP_THRESHOLD, largest);
        libc::mallopt(libc::M_TRIM_THRESHOLD, libc::c_int::MAX);
        libc::mallopt(libc::M_TOP_PAD, ROOM);
        let begin = libc::sbrk(0) as usize;
        // The compiler takes a piece that nobody uses away.
        libc::free(std::hint::black_box(libc::malloc(largest as usize / 2)));
        let end = libc::sbrk(0) as usize;
        let page = usize::try_from(libc::sysconf(libc::_SC_PAGESIZE)).unwrap_or(1 << 12);
        let begin = begin.next_multiple_of(page);
        // Later growth is by less: with a limit on its memory, a process that asks for as much again gets nothing. One that did
        // not even get the first goes on as it was, by steps of 128 KB.
        let later = if begin < end { LATER } else { 128 << 10 };
        libc::mallopt(libc::M_TOP_PAD, later);
        if begin < end {
            libc::madvise(begin as *mut libc::c_void, end - begin, libc::MADV_HUGEPAGE);
        }
    }
}
