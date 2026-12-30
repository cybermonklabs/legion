//! Places at which a test holds this program, so that it forces an order for which it would have to hope otherwise, and
//! places at which it tells a test what it did there. A program that is built for use has none of them: they are there with
//! debug assertions alone.
//!
//! The variable `LEANPLUG_HOLDS` names a directory. Where it has the file `<place>.hold`, this program makes `<place>.reached`
//! there and goes on once the first one is gone. What it tells at a place it adds to `<place>.told` there.

/// The program comes to this place.
#[cfg(debug_assertions)]
pub fn at(place: &str) {
    let Some(dir) = std::env::var_os("LEANPLUG_HOLDS").map(std::path::PathBuf::from) else { return };
    let hold = dir.join(format!("{place}.hold"));
    if hold.exists() {
        std::fs::write(dir.join(format!("{place}.reached")), "").expect("a test gave this directory");
        let until = std::time::Instant::now() + std::time::Duration::from_secs(60);
        while hold.exists() {
            assert!(std::time::Instant::now() < until, "nobody lets this go on: {}", hold.display());
            std::thread::sleep(std::time::Duration::from_millis(1));
        }
    }
}

/// The program comes to this place.
#[cfg(not(debug_assertions))]
pub fn at(_: &str) {}

/// The program tells a test what `text` gives, at this place.
#[cfg(debug_assertions)]
pub fn tell(place: &str, text: impl FnOnce() -> String) {
    use std::io::Write as _;
    let Some(dir) = std::env::var_os("LEANPLUG_HOLDS").map(std::path::PathBuf::from) else { return };
    let told = dir.join(format!("{place}.told"));
    let mut file = std::fs::File::options().create(true).append(true).open(&told).expect("a test gave this directory");
    file.write_all(text().as_bytes()).expect("a test gave this directory");
}

/// The program tells a test what `text` gives, at this place.
#[cfg(not(debug_assertions))]
pub fn tell(_: &str, _: impl FnOnce() -> String) {}
