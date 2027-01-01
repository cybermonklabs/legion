//! Digests of large files that are made while the work runs ([`crate::Settings::ahead`]).
//!
//! A recorder reads what its work read once the work is over, and whoever waits for the record waits for that. The library of a linker
//! alone is 200 MB. So the read of a large file begins when the work first looks at it, on a thread of its own, and recorders of this
//! process that meet the same file at the same time share that read.
//!
//! Nothing is kept here: such a read is gone with the last recorder that met the file. What it gives goes where every digest goes
//! ([`crate::cache::Cache`]), and it gives one only where the rule for those lets a digest stand for its stamp.

use crate::answer::{self, Stamp};
use crate::looks::Listens;
use std::collections::{HashMap, VecDeque};
use std::sync::{Arc, LazyLock, Mutex, MutexGuard, OnceLock, PoisonError, Weak};

/// From this size on a file is read ahead. The smaller ones cost little: those of a C compile and a link are 8 MB together.
const LARGE: i64 = 1 << 20;
/// So many threads of this process read ahead. What comes meanwhile waits for one of them, or for a recorder that wants it first.
const READERS: usize = 4;

/// The read of one file, for each recorder that has this.
pub struct Ahead {
    path: Vec<u8>,
    stamp: Stamp,
    sum: OnceLock<Option<String>>,
}

/// The reads that some recorder has.
static READS: LazyLock<Mutex<HashMap<Stamp, Weak<Ahead>>>> = LazyLock::new(Mutex::default);
static QUEUE: Mutex<Queue> = Mutex::new(Queue { files: VecDeque::new(), readers: 0 });

struct Queue {
    files: VecDeque<Arc<Ahead>>,
    /// The threads that are there. Each ends once no file is left.
    readers: usize,
}

fn locked<T>(what: &Mutex<T>) -> MutexGuard<'_, T> {
    what.lock().unwrap_or_else(PoisonError::into_inner)
}

/// Begins to read the file that has this stamp, or joins who reads it. `None` for a small one. The stamp has to stand for what is read
/// of the file from now on ([`answer::stands`], [`answer::tells`]).
pub fn begin(path: &[u8], stamp: Stamp) -> Option<Arc<Ahead>> {
    if stamp.size < LARGE {
        return None;
    }
    let mut reads = locked(&READS);
    if let Some(ahead) = reads.get(&stamp).and_then(Weak::upgrade) {
        return Some(ahead);
    }
    reads.retain(|_, ahead| ahead.strong_count() > 0);
    let ahead = Arc::new(Ahead { path: path.to_vec(), stamp, sum: OnceLock::new() });
    reads.insert(stamp, Arc::downgrade(&ahead));
    drop(reads);
    // A new thread waits for the queue, and so finds this file in it.
    let mut queue = locked(&QUEUE);
    if queue.readers < READERS && std::thread::Builder::new().spawn(read_on).is_ok() {
        queue.readers += 1;
    }
    // Where the system gives no thread, whoever asks for the digest first reads the file.
    if queue.readers > 0 {
        queue.files.push_back(ahead.clone());
    }
    Some(ahead)
}

fn read_on() {
    loop {
        let ahead = {
            let mut queue = locked(&QUEUE);
            let Some(ahead) = queue.files.pop_front() else {
                queue.readers -= 1;
                return;
            };
            ahead
        };
        // Else its recorders are gone, and nobody asks for it any more.
        if Arc::strong_count(&ahead) > 1 {
            ahead.digest();
        }
    }
}

impl Ahead {
    /// The digest that stands for the stamp, once it is there. `None` where none does: then the file has to be read for the question.
    pub fn digest(&self) -> Option<String> {
        self.sum.get_or_init(|| self.read()).clone()
    }

    fn read(&self) -> Option<String> {
        // What is lost here is no loss of anybody: whoever gets no digest reads the file itself, and says what it lost.
        let listens = Listens::new();
        let (sum, stands) =
            answer::read_for(&self.path, self.stamp, || answer::digest_of_stamp(&self.path, self.stamp));
        listens.heard();
        stands.and(sum)
    }
}
