//! What a step of native code read, from the lists that the C compiler (`-MD`) and the linker (`--dependency-file`)
//! write, as questions: each file that it read and no other question holds, and each earlier place where a name that is
//! searched in several directories was not found. The step asks the tool only where an argument of its library can name
//! such a file ([`is_closed`]): the toolchain's own flags and arguments such as `-O3` name none.
//!
//! A file that the tool or an argument named from the project is asked for by that name from the root, with its `..`
//! left in ([`Named`]), so that each checkout of the project answers the question with its own file, and one store
//! serves them both. Only a file that was named whole and lies outside the project is asked for by the whole path.

use incremental::message::{Asked, Question};
use incremental::place::ROOT;
use std::collections::HashSet;
use std::path::{Component, Path, PathBuf};

/// A file or directory that a tool or an argument named: where it stands now, and the name of its question.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(super) struct Named {
    /// Where it stands now: the path as its text says, below the root where that text is relative.
    pub path: PathBuf,
    /// The name of the question: a path from the root, with each `..` as it was named, where the name came from the
    /// project; the whole path where it was named whole and lies outside the project.
    pub name: String,
}

impl Named {
    /// Whether the name came from the project: a name that is relative, or one that is below the root by its words.
    /// A `..` in it may leave the project, and then it means another file in another checkout.
    pub fn is_from_project(&self) -> bool {
        !Path::new(&self.name).is_absolute()
    }
}

/// How a tool or an argument named this file or directory.
pub(super) fn named(root: &Path, text: &str) -> Named {
    let given = Path::new(text);
    let path = lexical(root, given);
    let is_from_project = !given.is_absolute() || given.starts_with(root);
    let name = match is_from_project {
        true => without_dots(given.strip_prefix(root).unwrap_or(given)),
        false => given.to_path_buf(),
    };
    Named { path, name: name.display().to_string() }
}

/// The same for a path that this program made itself, which is no text of a tool.
pub(super) fn named_path(root: &Path, path: &Path) -> Named {
    named(root, &path.display().to_string())
}

/// `path` without `.`, with each `..` left as it stands: a `..` after a link means another directory than the text of
/// the path says, so nothing here takes one back.
fn without_dots(path: &Path) -> PathBuf {
    path.components().filter(|part| *part != Component::CurDir).collect()
}

/// Whether all that this argument of the C compiler or of a link says is in its own text. An argument that is not known
/// here is not, and then the tool is asked what it read.
pub(crate) fn is_closed(arg: &str) -> bool {
    let is_word = |text: &str| text.chars().all(|one| one.is_ascii_alphanumeric() || "_=+-".contains(one));
    let reads = |text: &str| ["plugin", "profile", "module", "ld=", "native"].iter().any(|word| text.contains(word));
    let Some(text) = arg.strip_prefix('-') else { return false };
    match text.chars().next() {
        Some('D' | 'U') => text.len() > 1,
        Some('O' | 'g' | 'f' | 'm' | 'W' | 'w') => is_word(text) && !reads(text),
        _ => {
            ["pthread", "pipe", "shared", "lc", "lm", "ldl", "lpthread", "lrt"].contains(&text)
                || text.strip_prefix("std=").is_some_and(is_word)
        }
    }
}

/// `path` without `.` and with each `..` taken back, below `root` where it is relative.
pub(super) fn lexical(root: &Path, path: &Path) -> PathBuf {
    let mut out = PathBuf::new();
    for part in root.join(path).components() {
        match part {
            Component::CurDir => {}
            Component::ParentDir => {
                out.pop();
            }
            part => out.push(part),
        }
    }
    out
}

/// The files that a list in the form of a makefile names as what its first target needs: `-MD` of the C compiler, and
/// `--dependency-file` of `ld.lld` and of GNU `ld`. A backslash at the end of a line goes on with the next one; a
/// backslash before a space or `#`, and `$$`, stand for the character.
pub(super) fn depfile(text: &str) -> Vec<String> {
    let (mut words, mut word, mut chars) = (Vec::new(), String::new(), text.chars().peekable());
    let mut is_target = true;
    let end_word = |word: &mut String, words: &mut Vec<String>, is_target: &mut bool| {
        if word.is_empty() {
            return;
        }
        let taken = std::mem::take(word);
        if *is_target {
            // the target ends at its colon
            if taken.ends_with(':') {
                *is_target = false;
            }
        } else {
            words.push(taken);
        }
    };
    while let Some(c) = chars.next() {
        match c {
            '\\' => match chars.peek() {
                Some('\n') => {
                    chars.next();
                    end_word(&mut word, &mut words, &mut is_target);
                }
                Some('\r') => {
                    chars.next();
                    if chars.peek() == Some(&'\n') {
                        chars.next();
                    }
                    end_word(&mut word, &mut words, &mut is_target);
                }
                Some(' ' | '#' | '\\') => word.push(chars.next().expect("it was there")),
                _ => word.push('\\'),
            },
            '$' if chars.peek() == Some(&'$') => {
                chars.next();
                word.push('$');
            }
            ' ' | '\t' => end_word(&mut word, &mut words, &mut is_target),
            '\n' | '\r' => {
                end_word(&mut word, &mut words, &mut is_target);
                if !is_target {
                    // the first rule ended: the others name no more than it does
                    break;
                }
            }
            c => word.push(c),
        }
    }
    end_word(&mut word, &mut words, &mut is_target);
    if is_target { Vec::new() } else { words }
}

/// The files that the arguments `args` name by their text: an argument that is no option, the value after `=` or `@`, and
/// each part of a `-Wl,` or `-Xlinker` list. Each one that is a file now, below `root` where it is relative.
pub(super) fn named_files(root: &Path, args: &[String]) -> Vec<(String, PathBuf)> {
    let mut found = Vec::new();
    for arg in args {
        let parts: Vec<&str> = match arg.strip_prefix("-Wl,") {
            Some(list) => list.split(',').collect(),
            None => vec![arg.as_str()],
        };
        for part in parts {
            let mut names = Vec::new();
            if let Some(file) = part.strip_prefix('@') {
                names.push(file);
            } else if !part.starts_with('-') {
                names.push(part);
            }
            if let Some((_, value)) = part.rsplit_once('=') {
                names.push(value);
            }
            for name in names.into_iter().filter(|name| !name.is_empty()) {
                let path = lexical(root, Path::new(name));
                if path.is_file() {
                    found.push((arg.clone(), path));
                }
            }
        }
    }
    found
}

/// What a compile of C read, as the list `listed` of the C compiler says, beside the copy of the source in `staged`:
/// each file outside the toolchain that the identity does not hold, and for each header found in a directory of the
/// search list `dirs`, its name in each directory of the project that is looked at before it. Those are the directories
/// before it in the list, the directories that it skipped because they were not there (`gone`), and the directories in
/// which an `#include "…"` is looked for first, `includers`: the root, where `-include` looks first, and the directory of
/// each file of the project that it read. `hashed` says which directories the identity holds with all their files, and
/// `made` the directories in which the units of the build write.
pub(super) struct Compile<'a> {
    pub root: &'a Path,
    pub is_toolchain: &'a dyn Fn(&Path) -> bool,
    pub hashed: &'a dyn Fn(&Path) -> bool,
    pub staged: &'a [PathBuf],
    pub dirs: &'a [Named],
    pub gone: &'a [Named],
    pub includers: &'a [Named],
    pub made: &'a [PathBuf],
}

impl Compile<'_> {
    pub fn asked(&self, listed: &[Named]) -> (Vec<Asked>, Vec<String>) {
        let root = self.root;
        let is_staged = |one: &Named| self.staged.iter().any(|staged| one.path.starts_with(staged));
        let listed: Vec<&Named> = listed.iter().filter(|one| !is_staged(one)).collect();
        let mut includers: Vec<Named> = self.includers.to_vec();
        includers.extend(listed.iter().filter(|one| one.path.starts_with(root)).filter_map(|one| parent(one)));
        includers.extend(self.gone.iter().cloned());
        let mut files: Vec<(Named, bool)> = Vec::new();
        for one in &listed {
            if !(self.is_toolchain)(&one.path) && (one.path.starts_with(root) || !(self.hashed)(&one.path)) {
                files.push(((*one).clone(), true));
            }
            for (at, dir) in self.dirs.iter().enumerate() {
                let Ok(rest) = one.path.strip_prefix(&dir.path) else { continue };
                let earlier = self.dirs[..at].iter().chain(&includers);
                let earlier = earlier.filter(|other| other.is_from_project() && other.path != dir.path);
                files.extend(earlier.map(|other| (below(other, rest), false)));
            }
        }
        let dirs = self.dirs.iter().chain(self.gone).chain(self.includers);
        questions(self.made, files, leads_out(root, dirs))
    }
}

/// The directory of a file that a tool named, named as the file was.
fn parent(one: &Named) -> Option<Named> {
    let name = Path::new(&one.name).parent()?;
    Some(Named { path: one.path.parent()?.to_path_buf(), name: name.display().to_string() })
}

/// The file `rest` below a directory that a tool or an argument named, named as that directory was.
fn below(dir: &Named, rest: &Path) -> Named {
    Named { path: dir.path.join(rest), name: Path::new(&dir.name).join(rest).display().to_string() }
}

/// Whether a directory of the project leads out of it by a link, so that what the tool found there is no file of this
/// checkout: a tool names such a file by its real path, which says nothing of the project.
fn leads_out<'a>(root: &Path, dirs: impl Iterator<Item = &'a Named>) -> bool {
    let real_root = std::fs::canonicalize(root).unwrap_or_else(|_| root.to_path_buf());
    let out = |dir: &Named| std::fs::canonicalize(&dir.path).is_ok_and(|real| !real.starts_with(&real_root));
    dirs.filter(|dir| dir.is_from_project()).any(out)
}

/// What a link read, as the list `listed` of the linker says, beside its inputs `inputs`: each file outside the
/// toolchain, and for each library that `-l` names, its names in each directory of the project that `-L` gives before the
/// one where the linker found it. `made` is as in [`Compile`].
pub(super) fn link_asked(
    root: &Path,
    is_toolchain: &dyn Fn(&Path) -> bool,
    inputs: &[PathBuf],
    made: &[PathBuf],
    args: &[String],
    listed: &[Named],
) -> (Vec<Asked>, Vec<String>) {
    let read = listed.iter().filter(|one| !inputs.contains(&one.path) && !is_toolchain(&one.path));
    let mut files: Vec<(Named, bool)> = read.map(|one| (one.clone(), true)).collect();
    let (mut dirs, mut libs): (Vec<Named>, Vec<String>) = (Vec::new(), Vec::new());
    let mut args = args.iter().flat_map(|arg| match arg.strip_prefix("-Wl,") {
        Some(list) => list.split(',').map(str::to_owned).collect(),
        None => vec![arg.clone()],
    });
    while let Some(arg) = args.next() {
        if arg == "-L" || arg == "-l" {
            let Some(value) = args.next() else { break };
            if arg == "-L" { dirs.push(named(root, &value)) } else { libs.push(value) }
        } else if let Some(dir) = arg.strip_prefix("-L").filter(|dir| !dir.is_empty()) {
            dirs.push(named(root, dir));
        } else if let Some(lib) = arg.strip_prefix("-l").filter(|lib| !lib.is_empty()) {
            libs.push(lib.to_owned());
        }
    }
    for lib in &libs {
        let names = match lib.strip_prefix(':') {
            Some(file) => vec![file.to_owned()],
            None => vec![format!("lib{lib}.so"), format!("lib{lib}.a")],
        };
        'dirs: for dir in &dirs {
            for name in &names {
                let place = below(dir, Path::new(name));
                if listed.iter().any(|one| one.path == place.path) {
                    break 'dirs;
                }
                if dir.is_from_project() {
                    files.push((place, false));
                }
            }
        }
    }
    questions(made, files, leads_out(root, dirs.iter()))
}

/// A question for each name, once: what is there, after the run. A file that the units of the build write has no
/// question that the engine answers: where the tool read one that is no input of the step, nobody can say what it was,
/// and that is said; a place where it only looked for one is left out. Where a directory of the project leads out of it
/// (`out`), the step asks for the project's place as well: what the tool named by its real path then says nothing of
/// which checkout it belongs to.
fn questions(made: &[PathBuf], files: Vec<(Named, bool)>, out: bool) -> (Vec<Asked>, Vec<String>) {
    let mut seen = HashSet::new();
    let (mut asked, mut missing) = (Vec::new(), Vec::new());
    // by the name, not by the path: where a directory is a link, `native/../shared/x.h` and `link/../shared/x.h` have
    // one path as their text says and are two files
    for (one, was_read) in files.into_iter().filter(|(one, _)| seen.insert(one.name.clone())) {
        if made.iter().any(|dir| one.path.starts_with(dir)) {
            if was_read {
                missing.push(format!("it read {}, which the units of this build write", one.name));
            }
            continue;
        }
        asked.push(Asked::Alone(Question::File(one.name)));
    }
    if out {
        asked.push(Asked::Alone(Question::Place(ROOT.to_owned())));
    }
    (asked, missing)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn an_argument_that_names_nothing_is_closed() {
        for arg in
            ["-O3", "-DNDEBUG", "-DX=\"a/b\"", "-UX", "-g", "-ffinite-math-only", "-fPIC", "-std=c++20", "-Wall", "-lm"]
        {
            assert!(is_closed(arg), "{arg}");
        }
        let open = [
            "",
            "-",
            "-D",
            "x.o",
            "native/libd.so",
            "@args",
            "-I/usr/include",
            "-Inative",
            "-include",
            "-Lnative",
            "-lfoo",
            "-Wl,-rpath,/usr/lib",
            "-Wl,--version-script=exports.map",
            "-fplugin=x",
            "-fprofile-use",
            "-fuse-ld=mold",
            "-march=native",
            "-specs=x",
            "-isystem",
            "-fsanitize-ignorelist=a.txt",
            "-Xclang",
            "--sysroot=/",
        ];
        for arg in open {
            assert!(!is_closed(arg), "{arg}");
        }
    }

    #[test]
    fn a_list_in_the_form_of_a_makefile() {
        let text =
            "x: src/a.c native/shim.h \\\n /usr/include/stdio.h a\\ b.h \\\r\n c$$d.h\n\nnative/shim.h:\n/other.h:\n";
        assert_eq!(depfile(text), ["src/a.c", "native/shim.h", "/usr/include/stdio.h", "a b.h", "c$d.h"]);
        // `ld.lld` puts each on a line of its own, and then each one as a target
        let text = "out.so: \\\n  a.o \\\n  native/libfoo.a \\\n  exports.map\n\na.o:\n\nnative/libfoo.a:\n";
        assert_eq!(depfile(text), ["a.o", "native/libfoo.a", "exports.map"]);
        assert_eq!(depfile(""), Vec::<String>::new());
        assert_eq!(depfile("x:"), Vec::<String>::new());
        // A list that ends before its target is no list
        assert_eq!(depfile("x"), Vec::<String>::new());
    }

    #[test]
    fn files_that_arguments_name() {
        let dir = std::env::temp_dir().join(format!("leanplug-named-{}", std::process::id()));
        std::fs::create_dir_all(dir.join("native")).unwrap();
        for file in ["exports.map", "native/shim.h", "args"] {
            std::fs::write(dir.join(file), "").unwrap();
        }
        let args: Vec<String> = [
            "-Wl,--version-script=exports.map",
            "-include",
            "native/shim.h",
            "-Inative",
            "@args",
            "-DX=missing",
            "-O2",
        ]
        .map(str::to_owned)
        .to_vec();
        let found: Vec<String> = named_files(&dir, &args)
            .into_iter()
            .map(|(arg, path)| format!("{arg} {}", path.strip_prefix(&dir).unwrap().display()))
            .collect();
        assert_eq!(
            found,
            ["-Wl,--version-script=exports.map exports.map", "native/shim.h native/shim.h", "@args args"]
        );
        std::fs::remove_dir_all(&dir).unwrap();
    }

    fn names(asked: &[Asked]) -> Vec<String> {
        asked
            .iter()
            .map(|asked| match asked {
                Asked::Alone(Question::File(name)) => name.clone(),
                other => panic!("{other:?}"),
            })
            .collect()
    }

    #[test]
    fn a_header_and_the_places_before_it() {
        let root = Path::new("/p");
        let is_toolchain = |path: &Path| path.starts_with("/tc");
        let hashed = |path: &Path| path.starts_with("/usr/include");
        let dirs = ["native/a", "native/b", "/tc/include", "/usr/include"].map(|dir| named(root, dir));
        let compile = Compile {
            root,
            is_toolchain: &is_toolchain,
            hashed: &hashed,
            staged: &[PathBuf::from("/p/.lake/stage/src")],
            dirs: &dirs,
            gone: &[named(root, "native/c")],
            // the directory of the `.c` that it compiles, where no question stands for what is there
            includers: &[named(root, ""), named(root, ".lake/build/ir")],
            made: &[PathBuf::from("/p/.lake/build")],
        };
        let listed = [
            "/p/.lake/stage/src/D.c",
            "/p/native/b/shim.h",
            "/tc/include/lean/lean.h",
            "/usr/include/stdint.h",
            "/p/.lake/build/ir/made.h",
        ]
        .map(|path| named(root, path));
        let (asked, missing) = compile.asked(&listed);
        // each name once, though the root, `native/b` and `native/c` are all directories in which `"…"` looks first
        let expected = [
            "native/b/shim.h",
            "native/a/shim.h",
            "shim.h",
            "native/c/shim.h",
            "native/a/lean/lean.h",
            "native/b/lean/lean.h",
            "lean/lean.h",
            "native/c/lean/lean.h",
            "native/a/stdint.h",
            "native/b/stdint.h",
            "stdint.h",
            "native/c/stdint.h",
        ];
        assert_eq!(names(&asked), expected);
        assert_eq!(
            missing,
            [".lake/build/ir/made.h, which the units of this build write"].map(|why| format!("it read {why}"))
        );
    }

    #[test]
    fn a_library_and_the_places_before_it() {
        let root = Path::new("/p");
        let is_toolchain = |path: &Path| path.starts_with("/tc");
        let args: Vec<String> = ["-Lnative/a", "-L", "native/b", "-Wl,-L,/outside", "-lfoo", "-lbar", "-l:libz.a"]
            .map(str::to_owned)
            .to_vec();
        let listed =
            ["/p/x.o", "/p/native/b/libfoo.a", "/outside/libbar.so", "/tc/lib/libc.so"].map(|path| named(root, path));
        let made = [PathBuf::from("/p/.lake/build")];
        let (asked, missing) = link_asked(root, &is_toolchain, &[PathBuf::from("/p/x.o")], &made, &args, &listed);
        let expected = [
            "native/b/libfoo.a",
            "/outside/libbar.so",
            "native/a/libfoo.so",
            "native/a/libfoo.a",
            "native/b/libfoo.so",
            "native/a/libbar.so",
            "native/a/libbar.a",
            "native/b/libbar.so",
            "native/b/libbar.a",
            "native/a/libz.a",
            "native/b/libz.a",
        ];
        assert_eq!(names(&asked), expected);
        assert_eq!(missing, Vec::<String>::new());
    }

    /// Case 46 of the contract: a file beside the project is asked for by its name from the root, so that the second
    /// checkout answers with the file beside itself and not with the first checkout's.
    #[test]
    fn a_name_from_the_project_keeps_its_dots() {
        let root = Path::new("/p");
        let named = |text| named(root, text);
        for (text, name) in [
            ("native/shim.h", "native/shim.h"),
            ("./native/shim.h", "native/shim.h"),
            ("../shared/shim.h", "../shared/shim.h"),
            ("/p/../shared/shim.h", "../shared/shim.h"),
            ("/p/native/shim.h", "native/shim.h"),
        ] {
            assert_eq!(named(text).name, name);
            assert!(named(text).is_from_project(), "{text}");
        }
        // a whole path outside the project means the same file in each checkout, and is asked for whole
        assert_eq!(named("/elsewhere/shim.h").name, "/elsewhere/shim.h");
        assert!(!named("/elsewhere/shim.h").is_from_project());
    }

    #[test]
    fn a_header_beside_the_project_and_one_outside_it() {
        let root = Path::new("/p");
        let is_toolchain = |path: &Path| path.starts_with("/tc");
        let hashed = |_: &Path| false;
        let dirs = ["../shared", "/elsewhere"].map(|dir| named(root, dir));
        let compile = Compile {
            root,
            is_toolchain: &is_toolchain,
            hashed: &hashed,
            staged: &[],
            dirs: &dirs,
            gone: &[],
            includers: &[named(root, "")],
            made: &[],
        };
        let listed = ["/p/../shared/shim.h", "/elsewhere/other.h"].map(|path| named(root, path));
        let (asked, missing) = compile.asked(&listed);
        let expected = ["../shared/shim.h", "shim.h", "/elsewhere/other.h", "../shared/other.h", "other.h"];
        assert_eq!(names(&asked), expected);
        assert_eq!(missing, Vec::<String>::new());
    }

    /// Where a directory is a link, two names have one path as their text says and are two files: each is asked.
    #[test]
    fn two_names_of_one_path_are_two_questions() {
        let root = Path::new("/p");
        let (first, second) = (named(root, "native/../shared/x.h"), named(root, "link/../shared/x.h"));
        assert_eq!(first.path, second.path);
        let (asked, missing) = questions(&[], vec![(first, true), (second, true)], false);
        assert_eq!(names(&asked), ["native/../shared/x.h", "link/../shared/x.h"]);
        assert_eq!(missing, Vec::<String>::new());
    }

    /// Where a directory of the project leads out of it by a link, the tool names what it found there by its real
    /// path, which says nothing of the checkout: the step asks for the project's place as well.
    #[test]
    fn a_directory_that_leads_out_asks_for_the_place() {
        let dir = std::env::temp_dir().join(format!("reads-out-{}", std::process::id()));
        std::fs::create_dir_all(dir.join("root")).unwrap();
        std::fs::create_dir_all(dir.join("shared")).unwrap();
        std::os::unix::fs::symlink(dir.join("shared"), dir.join("root/sys")).unwrap();
        let root = &dir.join("root");
        let is_toolchain = |_: &Path| false;
        let hashed = |_: &Path| false;
        let dirs = [named(root, "sys")];
        let compile = Compile {
            root,
            is_toolchain: &is_toolchain,
            hashed: &hashed,
            staged: &[],
            dirs: &dirs,
            gone: &[],
            includers: &[],
            made: &[],
        };
        let listed = [named(root, &dir.join("shared/shim.h").display().to_string())];
        let (asked, _) = compile.asked(&listed);
        assert_eq!(asked.last(), Some(&Asked::Alone(Question::Place(ROOT.to_owned()))));
        // and a directory of the project that stays in it asks for no place
        let dirs = [named(root, "native")];
        let compile = Compile { dirs: &dirs, ..compile };
        let (asked, _) = compile.asked(&listed);
        assert!(!asked.iter().any(|one| matches!(one, Asked::Alone(Question::Place(_)))));
        std::fs::remove_dir_all(&dir).unwrap();
    }
}
