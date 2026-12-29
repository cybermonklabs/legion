//! Trial: what a call of Lean to a library in Rust costs. The library holds a record for each module, which is the list of
//! the digests that its compile found, and says whether today's digests are the same.

use std::collections::HashMap;

/// The records by the name of the module.
#[derive(Default)]
pub struct Records(HashMap<Vec<u8>, Vec<u8>>);

impl Records {
    /// Keeps what a module's compile found.
    pub fn keep(&mut self, module: &[u8], then: &[u8]) {
        self.0.insert(module.to_owned(), then.to_owned());
    }

    /// Whether a module has a record, and all that it found is the same now.
    pub fn holds(&self, module: &[u8], now: &[u8]) -> bool {
        self.0.get(module).is_some_and(|then| then == now)
    }
}

#[unsafe(no_mangle)]
extern "C" fn records_new() -> *mut Records {
    Box::into_raw(Box::default())
}

/// # Safety
/// Each pointer is to so many bytes, and `records` is from `records_new`.
#[unsafe(no_mangle)]
unsafe extern "C" fn records_keep(
    records: *mut Records,
    name: *const u8,
    name_len: usize,
    then: *const u8,
    len: usize,
) {
    let (name, then) = unsafe {
        (
            std::slice::from_raw_parts(name, name_len),
            std::slice::from_raw_parts(then, len),
        )
    };
    unsafe { &mut *records }.keep(name, then);
}

/// # Safety
/// As `records_keep`.
#[unsafe(no_mangle)]
unsafe extern "C" fn records_holds(
    records: *const Records,
    name: *const u8,
    name_len: usize,
    now: *const u8,
    len: usize,
) -> u8 {
    let (name, now) = unsafe {
        (
            std::slice::from_raw_parts(name, name_len),
            std::slice::from_raw_parts(now, len),
        )
    };
    u8::from(unsafe { &*records }.holds(name, now))
}

/// One question alone, for the case in which Lean asks for each.
#[unsafe(no_mangle)]
extern "C" fn same(then: u64, now: u64) -> u8 {
    u8::from(then == now)
}

/// Whether a compile read one of the keys that differ in an import. Both lists are keys of 8 bytes in order, as a `.qkeys`
/// section holds them.
pub fn reads(keys: &[u8], changed: &[u8]) -> bool {
    let (keys, _) = keys.as_chunks::<8>();
    let (changed, _) = changed.as_chunks::<8>();
    let number = |key: &[u8; 8]| u64::from_le_bytes(*key);
    changed
        .iter()
        .any(|one| keys.binary_search_by_key(&number(one), number).is_ok())
}

/// # Safety
/// Each pointer is to so many bytes.
#[unsafe(no_mangle)]
unsafe extern "C" fn keys_read(
    keys: *const u8,
    len: usize,
    changed: *const u8,
    changed_len: usize,
) -> u8 {
    u8::from(unsafe {
        reads(
            std::slice::from_raw_parts(keys, len),
            std::slice::from_raw_parts(changed, changed_len),
        )
    })
}
