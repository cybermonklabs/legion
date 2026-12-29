//! What the C compiler and the linker are, a port of `Lake.CcIdentity` (`Lake/Build/CcIdentity.lean` of the toolchain's
//! Lake). The same C source and flags give other bytes under another compiler, so an object's identity holds the
//! compiler's: its `--version` text and the bytes of its driver, the bytes of every program that the driver runs for the
//! compile (its `-###` output) with the shared libraries each loads, the headers in each directory that it searches outside
//! the toolchain, and the macros that it predefines. A link's identity holds the driver, every program that it runs for
//! the link with `collect2`'s linkers, and the files that the link reads outside the toolchain. The toolchain's own files
//! are in its digest. Each is found once for each process.
//!
//! Where a program or a file can not be told, there is no identity: the step runs each time and says why.

use super::Tools;
use crate::project::hex;
use sha2::{Digest, Sha256};
use std::collections::HashMap;
use std::io::Read as _;
use std::os::unix::process::CommandExt as _;
use std::path::{Path, PathBuf};
use std::process::{Command, Output, Stdio};
use std::sync::{LazyLock, Mutex, PoisonError};

type Res<T> = std::result::Result<T, String>;

/// What this process found, by what it was asked.
static MEMO: LazyLock<Mutex<HashMap<String, Res<String>>>> = LazyLock::new(|| Mutex::new(HashMap::new()));

fn memo(key: String, find: impl FnOnce() -> Res<String>) -> Res<String> {
    if let Some(known) = MEMO.lock().unwrap_or_else(PoisonError::into_inner).get(&key) {
        return known.clone();
    }
    let found = find();
    MEMO.lock().unwrap_or_else(PoisonError::into_inner).insert(key, found.clone());
    found
}

fn real(path: &Path) -> PathBuf {
    path.canonicalize().unwrap_or_else(|_| path.to_path_buf())
}

fn is_file(path: &Path) -> bool {
    path.metadata().is_ok_and(|meta| !meta.is_dir())
}

/// The file of `prog` on the search path `path`, as `execvp` looks it up.
fn on_path(prog: &str, path: &str) -> Option<PathBuf> {
    path.split(':')
        .map(|dir| if dir.is_empty() { PathBuf::from(prog) } else { Path::new(dir).join(prog) })
        .find(|f| is_file(f))
}

/// The file that the spawn of `prog` runs (`findProgram?`): a name with a directory names a file, and a bare name is
/// looked up on this process's `PATH`.
pub(super) fn find_program(prog: &str) -> Option<PathBuf> {
    if prog.contains('/') {
        return is_file(Path::new(prog)).then(|| PathBuf::from(prog));
    }
    on_path(prog, &std::env::var("PATH").ok()?)
}

/// The `PATH` of a native action (`nativeSearchPath`).
fn native_path(tools: &Tools) -> String {
    let path = tools.env.iter().find(|(name, _)| name == "PATH");
    path.map_or_else(|| "/usr/local/bin:/usr/bin:/bin".to_owned(), |(_, value)| value.clone())
}

/// The file of a program that the driver runs (`resolveDriverProgram`).
fn driver_program(tools: &Tools, prog: &str) -> Res<PathBuf> {
    if prog.contains('/') {
        return if is_file(Path::new(prog)) {
            Ok(PathBuf::from(prog))
        } else {
            Err(format!("the program '{prog}' that the driver runs does not exist"))
        };
    }
    on_path(prog, &native_path(tools))
        .ok_or_else(|| format!("the driver runs '{prog}', which is on no directory of its PATH"))
}

/// Runs the C compiler with `args` and a native action's environment (`runCompiler`), in `dir`, which is then its
/// temporary directory too, else in `cwd`.
fn run(tools: &Tools, args: &[String], dir: Option<&Path>, cwd: &Path) -> Res<Output> {
    let driver =
        find_program(&tools.cc).ok_or_else(|| format!("cannot tell which file the driver '{}' runs", tools.cc))?;
    let mut command = Command::new(driver);
    command.arg0(&tools.cc).args(args).env_clear().envs(tools.env.iter().map(|(k, v)| (k, v)));
    if let Some(dir) = dir {
        command.envs([("TMPDIR", dir), ("TMP", dir), ("TEMP", dir)]).current_dir(dir);
    } else {
        command.current_dir(cwd);
    }
    command
        .stdin(Stdio::null())
        .output()
        .map_err(|error| format!("failed to execute '{} {}': {error}", tools.cc, args.join(" ")))
}

fn text(output: &Output) -> String {
    format!("{}\n{}", String::from_utf8_lossy(&output.stdout), String::from_utf8_lossy(&output.stderr))
}

/// The SHA-256 of a file's bytes, read once for each real path.
fn file_hash(file: &Path) -> Res<String> {
    let file = real(file);
    memo(format!("file {}", file.display()), || {
        let mut from =
            std::fs::File::open(&file).map_err(|error| format!("failed to read '{}': {error}", file.display()))?;
        let (mut hash, mut chunk) = (Sha256::new(), vec![0u8; 1 << 20]);
        loop {
            let read =
                from.read(&mut chunk).map_err(|error| format!("failed to read '{}': {error}", file.display()))?;
            if read == 0 {
                break;
            }
            hash.update(&chunk[..read]);
        }
        Ok(hex(&hash.finalize()))
    })
}

/// The shared libraries that the program `file` loads, as the loader lists them with a native action's environment
/// (`loadedLibraries`): each by the path it resolves to, or by its line where it is not found.
fn loaded_libraries(tools: &Tools, file: &Path) -> Vec<String> {
    let mut command = Command::new(file);
    command.env_clear().envs(tools.env.iter().map(|(k, v)| (k, v))).env("LD_TRACE_LOADED_OBJECTS", "1");
    let Ok(output) = command.stdin(Stdio::null()).output() else { return Vec::new() };
    if !output.status.success() {
        return Vec::new();
    }
    let mut libs = Vec::new();
    for line in String::from_utf8_lossy(&output.stdout).lines().map(str::trim).filter(|line| !line.is_empty()) {
        let head = |text: &str| text.split(" (").next().unwrap_or(text).to_owned();
        match line.split_once(" => ") {
            Some((_, rest)) => libs.push(head(rest)),
            None if line.starts_with('/') => libs.push(head(line)),
            None => {}
        }
    }
    libs
}

/// The hash of a program: its bytes, those of every shared library it loads, and for a script, its interpreter's
/// (`programHash`).
fn program_hash(tools: &Tools, file: &Path) -> Res<String> {
    let file = real(file);
    memo(format!("program {}", file.display()), || {
        let binary = |file: &Path| -> Res<String> {
            let mut text = file_hash(file)?;
            for lib in loaded_libraries(tools, file) {
                text.push('\n');
                text.push_str(&if lib.starts_with('/') { file_hash(Path::new(&lib))? } else { lib });
            }
            Ok(text)
        };
        let mut text = binary(&file)?;
        let mut head = [0u8; 256];
        let read = std::fs::File::open(&file).and_then(|mut from| from.read(&mut head)).unwrap_or(0);
        let head = String::from_utf8_lossy(&head[..read]);
        if let Some(line) = head.strip_prefix("#!") {
            if let Some(interp) = line.lines().next().and_then(|line| line.split_whitespace().next()) {
                text.push('\n');
                text.push_str(&binary(&real(Path::new(interp)))?);
            }
        }
        Ok(hex(&Sha256::digest(text.as_bytes())))
    })
}

/// The hash of every file below `dir`, by its path from there and its bytes, in the order of those paths
/// (`dirTreeHash`).
fn tree_hash(dir: &Path) -> Res<String> {
    let dir = real(dir);
    memo(format!("tree {}", dir.display()), || {
        if !dir.is_dir() {
            return Ok(format!("no directory {}", dir.display()));
        }
        fn walk(dir: &Path, out: &mut Vec<PathBuf>) -> Res<()> {
            let entries =
                std::fs::read_dir(dir).map_err(|error| format!("failed to list '{}': {error}", dir.display()))?;
            for entry in entries.flatten() {
                let path = entry.path();
                if path.is_dir() {
                    walk(&path, out)?;
                } else {
                    out.push(path);
                }
            }
            Ok(())
        }
        let mut files = Vec::new();
        walk(&dir, &mut files)?;
        files.sort();
        let mut text = String::new();
        for file in files {
            let rel = file.strip_prefix(&dir).unwrap_or(&file).display().to_string();
            let hash = file_hash(&file).unwrap_or_else(|_| "unreadable".to_owned());
            text.push_str(&format!("{rel}\t{hash}\n"));
        }
        Ok(hex(&Sha256::digest(text.as_bytes())))
    })
}

/// Whether `path` is `root` or below it, both with their links resolved where they exist (`isUnder`).
fn is_under(path: &Path, root: &Path) -> bool {
    if root.as_os_str().is_empty() {
        return false;
    }
    let (path, root) = (real(path), real(root));
    path == root || path.starts_with(&root)
}

/// The arguments of a line of a driver's `-###` output (`parseDriverLine`).
fn driver_line(line: &str) -> Vec<String> {
    let (mut args, mut cur, mut in_arg, mut quoted, mut escaped) = (Vec::new(), String::new(), false, false, false);
    for c in line.chars() {
        if escaped {
            cur.push(c);
            escaped = false;
        } else if quoted {
            match c {
                '\\' => escaped = true,
                '"' => quoted = false,
                _ => cur.push(c),
            }
        } else if c == ' ' || c == '\t' || c == '\r' {
            if in_arg {
                args.push(std::mem::take(&mut cur));
                in_arg = false;
            }
        } else if c == '"' {
            quoted = true;
            in_arg = true;
        } else {
            cur.push(c);
            in_arg = true;
        }
    }
    if in_arg {
        args.push(cur);
    }
    args
}

/// `arg` with each path below the probe's directory `dir` made `<tmp>/N`, `N` the place of that file's name in `seen`
/// (`normalizeTempPaths`).
fn tmp_paths(dir: &str, seen: &mut Vec<String>, arg: &str) -> String {
    let mut parts = arg.split(dir);
    let mut out = parts.next().unwrap_or_default().to_owned();
    for part in parts {
        if part.starts_with('/') {
            let rest = &part[1..];
            let end = rest.find(|c: char| !(c.is_alphanumeric() || ".-_+".contains(c))).unwrap_or(rest.len());
            let name = rest[..end].to_owned();
            let at = seen.iter().position(|one| *one == name).unwrap_or_else(|| {
                seen.push(name);
                seen.len() - 1
            });
            out.push_str(&format!("<tmp>/{at}{}", &rest[end..]));
        } else {
            out.push_str("<tmp>");
            out.push_str(part);
        }
    }
    out
}

/// The probe's own directory (`probeDir`), made once.
fn probe_dir() -> Res<PathBuf> {
    let dir = std::env::temp_dir().join("leanplug-cc-probe");
    std::fs::create_dir_all(&dir).map_err(|error| format!("failed to make '{}': {error}", dir.display()))?;
    Ok(dir)
}

/// The commands that the driver runs with `args`, from its `-###` output, each with its arguments but the program
/// normalized (`driverCommands`, `normalizeProbeArgs`).
fn driver_commands(
    tools: &Tools,
    args: &[String],
    roots: &[(String, &str)],
    cwd: &Path,
) -> Res<Vec<(Vec<String>, Vec<String>)>> {
    let dir = probe_dir()?;
    let mut probe = vec!["-###".to_owned()];
    probe.extend(args.iter().cloned());
    let output = run(tools, &probe, Some(&dir), cwd)?;
    if !output.status.success() {
        return Err(format!("'{} {}' exited with {}", tools.cc, probe.join(" "), output.status));
    }
    let lines = text(&output);
    let commands: Vec<Vec<String>> = lines
        .lines()
        .filter(|line| line.starts_with(' ') && line.trim() != "(in-process)")
        .map(driver_line)
        .filter(|argv| !argv.is_empty())
        .collect();
    if commands.is_empty() {
        return Err(format!("'{} {}' printed no command", tools.cc, probe.join(" ")));
    }
    let dir = dir.display().to_string();
    let mut seen = Vec::new();
    Ok(commands
        .into_iter()
        .map(|argv| {
            let args = argv[1..]
                .iter()
                .map(|arg| {
                    let arg = tmp_paths(&dir, &mut seen, arg);
                    roots
                        .iter()
                        .fold(arg, |arg, (path, name)| if path.is_empty() { arg } else { arg.replace(path, name) })
                })
                .collect();
            (argv, args)
        })
        .collect())
}

/// The hash of a command of a `-###` output: its program, its normalized arguments, and each plugin it loads
/// (`commandHash`, `pluginArgs`).
fn command_hash(tools: &Tools, argv: &[String], args: &[String]) -> Res<String> {
    let prog = argv.first().ok_or("an empty command")?;
    let mut text = program_hash(tools, &driver_program(tools, prog)?)?;
    text.push('\n');
    text.push_str(&args.join("\n"));
    let mut at = 1;
    while at < argv.len() {
        let arg = &argv[at];
        let plugin = if (arg == "-plugin" || arg == "-load") && at + 1 < argv.len() {
            at += 1;
            Some(argv[at].clone())
        } else {
            arg.strip_prefix("-fplugin=").or_else(|| arg.strip_prefix("-fpass-plugin=")).map(str::to_owned)
        };
        if let Some(plugin) = plugin {
            if !plugin.contains('/') || !is_file(Path::new(&plugin)) {
                return Err(format!("'{prog}' loads the plugin '{plugin}', whose file can not be told"));
            }
            text.push('\n');
            text.push_str(&program_hash(tools, Path::new(&plugin))?);
        } else if let Some(opt) = arg.strip_prefix("-plugin-opt=").filter(|opt| opt.starts_with('/')) {
            if is_file(Path::new(opt)) {
                text.push('\n');
                text.push_str(&program_hash(tools, Path::new(opt))?);
            }
        }
        at += 1;
    }
    Ok(text)
}

/// The file that the driver runs as `tool` (`findDriverTool?`).
fn driver_tool(tools: &Tools, tool: &str, bare: bool, opts: &[String], cwd: &Path) -> Res<Option<PathBuf>> {
    let mut args = opts.to_vec();
    args.push(format!("-print-prog-name={tool}"));
    let output = run(tools, &args, None, cwd)?;
    let path = String::from_utf8_lossy(&output.stdout).trim().to_owned();
    if !output.status.success() || path.is_empty() || (!bare && !path.contains('/')) {
        return Ok(None);
    }
    if path.contains('/') {
        return Ok(is_file(Path::new(&path)).then(|| PathBuf::from(&path)));
    }
    Ok(on_path(&path, &native_path(tools)))
}

/// Every linker that `gcc`'s `collect2`, run as `argv`, can run, each with its role (`collect2Linkers`).
fn collect2_linkers(tools: &Tools, opts: &[String], argv: &[String], cwd: &Path) -> Res<Vec<(String, PathBuf)>> {
    let ld_path = argv.iter().rev().find_map(|arg| arg.strip_prefix("--ld-path="));
    if let Some(path) = ld_path {
        return Ok(vec![("ld-path".to_owned(), driver_program(tools, path)?)]);
    }
    let flavor = argv.iter().rev().find_map(|arg| arg.strip_prefix("-fuse-ld=")).filter(|flavor| !flavor.is_empty());
    let ld = flavor.map_or_else(|| "ld".to_owned(), |flavor| format!("ld.{flavor}"));
    let mut found = Vec::new();
    for (role, bare) in [("real-ld", false), ("collect-ld", false), (ld.as_str(), true)] {
        if let Some(file) = driver_tool(tools, role, bare, opts, cwd)? {
            found.push((role.to_owned(), file));
        }
    }
    if let Some(flavor) = flavor {
        if let Some(default) = driver_tool(tools, "ld", false, opts, cwd)? {
            let file = PathBuf::from(format!("{}.{flavor}", default.display()));
            if is_file(&file) {
                found.push((format!("default.{flavor}"), file));
            }
        }
    }
    if found.is_empty() {
        return Err(format!("'{}' runs collect2, which finds no linker '{ld}'", tools.cc));
    }
    Ok(found)
}

/// The driver's `--version` text, without what names where it is installed or the name it is run by, and the hash of
/// its file (`computeDriverHash`, `normalizeVersion`).
fn driver_hash(tools: &Tools, cwd: &Path) -> Res<String> {
    memo(format!("driver {}", tools.cc), || {
        let output = run(tools, &["--version".to_owned()], None, cwd)?;
        if !output.status.success() {
            return Err(format!("'{} --version' exited with {}", tools.cc, output.status));
        }
        let version = String::from_utf8_lossy(&output.stdout).replace("\r\n", "\n");
        let name =
            Path::new(&tools.cc).file_name().map_or(tools.cc.clone(), |name| name.to_string_lossy().into_owned());
        let mut lines: Vec<String> = version
            .split('\n')
            .filter(|line| !line.starts_with("InstalledDir:") && !line.starts_with("Configuration file:"))
            .map(str::to_owned)
            .collect();
        if let Some(rest) = lines.first().and_then(|line| line.strip_prefix(&format!("{name} "))) {
            if !rest.starts_with("version ") {
                lines[0] = format!("<cc> {rest}");
            }
        }
        let file =
            find_program(&tools.cc).ok_or_else(|| format!("cannot tell which file the driver '{}' runs", tools.cc))?;
        Ok(format!("{}\n{}", lines.join("\n"), program_hash(tools, &file)?))
    })
}

/// The include directories of a `-v` report, in their order (`parseSearchDirs`).
fn search_dirs(report: &str) -> Vec<PathBuf> {
    let (mut dirs, mut inside) = (Vec::new(), false);
    for line in report.lines().map(str::trim) {
        if line.starts_with("#include") && line.ends_with("search starts here:") {
            inside = true;
        } else if line == "End of search list." {
            inside = false;
        } else if inside && !line.is_empty() {
            dirs.push(PathBuf::from(line.split(" (framework directory)").next().unwrap_or(line)));
        }
    }
    dirs
}

/// Each directory that the compiler searches for headers outside the toolchain and the project, with every file in it
/// (`searchDirsHash`).
fn search_dirs_hash(tools: &Tools, args: &[String], sysroot: &Path, cwd: &Path) -> Res<String> {
    let mut probe = args.to_vec();
    probe.extend(["-E", "-v", "-x", "c", "-"].map(str::to_owned));
    let dirs = search_dirs(&text(&run(tools, &probe, None, cwd)?));
    if dirs.is_empty() {
        return Err(format!("'{} {}' reports no include search list", tools.cc, probe.join(" ")));
    }
    let mut text = String::new();
    for dir in dirs.iter().filter(|dir| !is_under(dir, sysroot) && !is_under(dir, cwd)) {
        text.push_str(&format!("{}\t{}\n", dir.display(), tree_hash(dir)?));
    }
    Ok(text)
}

/// The macros that the compiler predefines for `args` without its `-D` and `-U` (`computeMacrosHash`).
fn macros(tools: &Tools, args: &[String], cwd: &Path) -> Res<String> {
    let mut kept = Vec::new();
    let mut skip = false;
    for arg in args {
        if std::mem::take(&mut skip) {
            continue;
        }
        if arg == "-D" || arg == "-U" {
            skip = true;
        } else if !arg.starts_with("-D") && !arg.starts_with("-U") {
            kept.push(arg.clone());
        }
    }
    kept.extend(["-dM", "-E", "-x", "c", "-"].map(str::to_owned));
    let output = run(tools, &kept, None, cwd)?;
    if !output.status.success() {
        return Err(format!("'{} {}' exited with {}", tools.cc, kept.join(" "), output.status));
    }
    let mut lines: Vec<String> =
        String::from_utf8_lossy(&output.stdout).lines().filter(|l| !l.is_empty()).map(str::to_owned).collect();
    lines.sort();
    Ok(lines.join("\n"))
}

/// The hash of a library file that a link reads: its bytes, and for a linker script, those of each absolute path it
/// names (`linkInputHash`).
fn link_input_hash(file: &Path) -> Res<String> {
    let mut text = file_hash(file)?;
    let mut head = vec![0u8; 4096];
    let read = std::fs::File::open(file).and_then(|mut from| from.read(&mut head)).unwrap_or(0);
    if let Ok(script) = std::str::from_utf8(&head[..read]) {
        if !script.starts_with("\x7fELF") && !script.starts_with("!<arch>") {
            for word in script.replace(['(', ')'], " ").split_whitespace().filter(|word| word.starts_with('/')) {
                if Path::new(word).exists() {
                    text.push_str(&format!("\n{word}\t{}", file_hash(Path::new(word))?));
                }
            }
        }
    }
    Ok(text)
}

/// The files that a linker command reads outside the toolchain and the project: its absolute files, each `-l` library as
/// the linker finds it on the `-L` directories, and the names in each such directory (`linkInputsHash`).
fn link_inputs_hash(argv: &[String], sysroot: &Path, input: &Path, cwd: &Path) -> Res<String> {
    let outside =
        |path: &Path| path != input && !is_under(path, input) && !is_under(path, sysroot) && !is_under(path, cwd);
    let (mut dirs, mut libs, mut files) = (Vec::new(), Vec::new(), Vec::new());
    let mut at = 1;
    while at < argv.len() {
        let arg = &argv[at];
        if (arg == "-L" || arg == "-l") && at + 1 < argv.len() {
            if arg == "-L" {
                dirs.push(PathBuf::from(&argv[at + 1]))
            } else {
                libs.push(argv[at + 1].clone())
            }
            at += 2;
            continue;
        }
        if let Some(dir) = arg.strip_prefix("-L").filter(|dir| !dir.is_empty()) {
            dirs.push(PathBuf::from(dir));
        } else if let Some(lib) = arg.strip_prefix("-l").filter(|lib| !lib.is_empty()) {
            libs.push(lib.to_owned());
        } else if arg.starts_with('/') && is_file(Path::new(arg)) {
            files.push(PathBuf::from(arg));
        }
        at += 1;
    }
    let mut text = String::new();
    for file in files.iter().filter(|file| outside(file)) {
        text.push_str(&format!("{}\t{}\n", file.display(), link_input_hash(file)?));
    }
    for dir in dirs.iter().filter(|dir| outside(dir) && dir.is_dir()) {
        let mut names: Vec<String> = std::fs::read_dir(dir)
            .map(|entries| entries.flatten().map(|entry| entry.file_name().to_string_lossy().into_owned()).collect())
            .unwrap_or_default();
        names.sort();
        text.push_str(&format!("{}: {}\n", dir.display(), names.join("\n")));
    }
    for lib in &libs {
        let names = match lib.strip_prefix(':') {
            Some(file) => vec![file.to_owned()],
            None => vec![format!("lib{lib}.so"), format!("lib{lib}.a")],
        };
        let found = dirs.iter().find_map(|dir| names.iter().map(|name| dir.join(name)).find(|path| path.exists()));
        match found {
            Some(path) if outside(&path) => {
                text.push_str(&format!("-l{lib}: {}\t{}\n", path.display(), link_input_hash(&path)?))
            }
            Some(_) => {}
            None => text.push_str(&format!("-l{lib}: not found\n")),
        }
    }
    Ok(text)
}

/// The identity of the C compiler for a compile of C with `args`, all but its input and output files
/// (`computeCompilerHash` and `computeMacrosHash`).
pub(super) fn compiler(tools: &Tools, args: &[String], sysroot: &Path, cwd: &Path) -> Res<String> {
    memo(format!("compiler {}\n{}", cwd.display(), args.join("\n")), || {
        let mut text = driver_hash(tools, cwd)?;
        let mut probe = args.to_vec();
        probe.extend(["-x", "c", "-c", "-"].map(str::to_owned));
        let roots = [(sysroot.display().to_string(), "<sysroot>")];
        for (argv, args) in driver_commands(tools, &probe, &roots, cwd)? {
            text.push_str(&format!("\ncommand\n{}", command_hash(tools, &argv, &args)?));
        }
        text.push_str(&format!("\nheaders\n{}", search_dirs_hash(tools, args, sysroot, cwd)?));
        text.push_str(&format!("\nmacros\n{}", macros(tools, args, cwd)?));
        Ok(hex(&Sha256::digest(text.as_bytes())))
    })
}

/// The identity of what the driver runs to link with `opts`, all of the link's arguments but its inputs and output
/// (`computeLinkerHash`).
pub(super) fn linker(tools: &Tools, opts: &[String], sysroot: &Path, cwd: &Path) -> Res<String> {
    memo(format!("linker {}\n{}", cwd.display(), opts.join("\n")), || {
        let input = probe_dir()?.join("input.o");
        if !input.exists() {
            std::fs::write(&input, b"").map_err(|error| format!("failed to make '{}': {error}", input.display()))?;
        }
        let mut text = driver_hash(tools, cwd)?;
        let mut probe = opts.to_vec();
        probe.push(input.display().to_string());
        let roots = [(input.display().to_string(), "<input>"), (sysroot.display().to_string(), "<sysroot>")];
        for (argv, args) in driver_commands(tools, &probe, &roots, cwd)? {
            text.push_str(&format!("\ncommand\n{}", command_hash(tools, &argv, &args)?));
            text.push_str(&format!("\ninputs\n{}", link_inputs_hash(&argv, sysroot, &input, cwd)?));
            let is_collect2 = Path::new(&argv[0]).file_name().is_some_and(|name| name == "collect2");
            if is_collect2 {
                for (role, file) in collect2_linkers(tools, opts, &argv, cwd)? {
                    text.push_str(&format!("\n{role}\t{}", program_hash(tools, &file)?));
                }
            }
        }
        Ok(hex(&Sha256::digest(text.as_bytes())))
    })
}
