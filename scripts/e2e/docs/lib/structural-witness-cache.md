# lib/structural-witness-cache.sh

The dependency cache of the Jobs of [`structural-witness-job.sh`](../structural-witness-job.md): a restore of a cache object, the content check of a checkout object, and a write of an object where it is absent.
Sourced, never run: it defines the `structural_witness_cache_*` functions, `structural_witness_verify_checkout`, `structural_witness_bun_cache_name` and `structural_witness_browsers_name`.
The driver writes its text into each Job's script, after [`lib/dispatch-driver.sh`](dispatch-driver.md)'s and ahead of the heredoc `IN_JOB_SCRIPT`, since a Job restores the cache before it holds a checkout, and holds it to its blob at the commit as it holds that library.
The in-Job script supplies its settings: `CACHE`, `CACHE_MAX_OBJECT`, `CACHE_MAX_UNPACKED`, `CACHE_COMMAND_SECONDS`, `CACHE_MAX_MEMBERS_CHECKOUT`, `CACHE_MAX_MEMBERS_BUN`, `CACHE_MAX_MEMBERS_BROWSERS`, `CACHE_UNPINNED_USED`, `OUT`, `SRC`, `BUN_INSTALL_CACHE_DIR`, `PLAYWRIGHT_BROWSERS_PATH` and the `SWJ_CACHE_*` settings, and the functions `structural_witness_storage_curl`, `structural_witness_storage_name` and `structural_witness_step`.
The driver's document says what a Job may use from the cache and why; this one says how the functions bound it.

`structural_witness_cache_restore <name> <directory> <absent marker> <commit> <max members> [tar argument...]` reads the object, and before anything of it is unpacked rejects one that holds no member, more than `<max members>` members, or members of over `CACHE_MAX_UNPACKED` bytes in all, as `tar --zstd -tv` lists those the tar arguments select.
tar lists a member from its header and then reads through the member's data to reach the next header, since a compressed stream cannot be skipped, so a member whose header claims a large size makes the listing last as long as decompressing that size: an 8 GiB member of zeros, held in a 291 KB object, takes about 5 seconds to list, and an object of 2 GiB can claim thousands of times that.
Neither the byte bounds nor the member bound limit that time, since such an object is small and its members few; the command bound below does, and the object it stops is rejected.
tar stops at the archive's end marker, so a stream with no tar header, such as one of zeros, lists no member at once and is rejected as holding none.
Once the listing has ended, the restore logs how long the sha256 and the listing took, so that a Job's step log shows the time of the check apart from the unpack's.
Each kind has its member bound: 10,000 for a checkout object's `repo/.git/objects` (a real one holds 6 packs), 250,000 for a bun cache (75,945 in the one of `bun.lock` at the time of writing) and 10,000 for Chromium (616).

`structural_witness_verify_checkout <dir> <commit>` reads each entry's type and link count with `stat`, so its refusal of anything but files and directories, and of a file of more than one link, does not rest on the type a directory listing reports.
It then bounds the files' apparent size and the size their objects inflate to by `CACHE_MAX_UNPACKED`, links the objects into a fresh repository, and checks them with `git fsck --full --strict` before it checks out the commit's tree.
A line of `git cat-file --batch-all-objects` that is no size refuses the object, since its leading digits would read as one.

`structural_witness_cache_bounded <command...>` runs each command of the cache on an object, its files or `bun.lock` under `timeout`, in a process group of its own, and stops it after `CACHE_COMMAND_SECONDS` (TERM, then KILL 10 seconds later), logging the stop; the caller then rejects the object.
The transfers are bounded by curl's own limits instead.

`structural-witness-cache.test.ts` runs the functions over crafted objects with the transfers stubbed by copies to and from a directory: a valid checkout object; a symbolic link, a file of two links, a FIFO, a sparse member, objects that inflate past the bound, and an object of more members than its kind's bound, each refused before git reads it; a compressor that never ends and a `git cat-file` that never ends, each stopped at the command bound; and the rule that a Job that used an unpinned object writes none, against one that used a pinned object and writes one.
It lowers each bound for its row, so its fixtures stay small.
