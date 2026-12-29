//! Who has an address is in the kernel's tables of sockets, and those can lack one that is there all the while. The record
//! may never take such a table for the answer.

mod common;

use common::{Scratch, run, settings};
use observer::Way;
use std::io::Read;
use std::net::{TcpListener, TcpStream, UdpSocket};
use std::os::linux::net::SocketAddrExt;
use std::os::unix::net::{SocketAddr, UnixListener};
use std::path::Path;
use std::sync::atomic::{AtomicBool, Ordering::Relaxed};
use std::time::Duration;

const ODD: &str = env!("CARGO_BIN_EXE_odd");

/// Tables with 60 sockets, none of which has an address that a test asks for. With `twice` one of them is there two times, as
/// when others came and went between two reads of the kernel's table: what else such a table lacks, nobody can say.
fn tables(at: &Path, twice: bool) {
    std::fs::create_dir_all(at).expect("the directory");
    let numbers = || (1..=60).chain(twice.then_some(60));
    let inet = |state: &str, wide: usize| {
        let row = |n: u64| {
            format!("{n:4}: 0100007F:0001 00000000:0000 {state} 00000000:00000000 00:00000000 00000000 0 0 {n} 2 0 0")
        };
        let rows = std::iter::once("  sl  local_address rem_address   st".to_owned()).chain(numbers().map(row));
        rows.map(|row| format!("{row:wide$}\n")).collect::<String>()
    };
    let unix: String =
        numbers().map(|n| format!("0000000000000000: 00000002 00000000 00010000 0001 01 {n:5} @x{n:040}\n")).collect();
    let write = |name: &str, text: String| std::fs::write(at.join(name), text).expect("a table");
    write("tcp", inet("0A", 149));
    write("udp", inet("07", 127));
    write("tcp6", inet("0A", 149).lines().take(1).map(|line| format!("{line}\n")).collect());
    write("udp6", inet("07", 127).lines().take(1).map(|line| format!("{line}\n")).collect());
    write("unix", format!("Num       RefCount Protocol Flags    Type St Inode Path\n{unix}"));
}

/// What `odd` prints for these words, and the gaps of its record.
fn odd(scratch: &Scratch, words: &str, planted: Option<&Path>) -> (String, Vec<String>) {
    odd_by(Way::Either, scratch, words, planted)
}

/// The ways to watch that this kernel has.
fn ways() -> impl Iterator<Item = Way> {
    observer::can_notify().then_some(Way::Notify).into_iter().chain([Way::Trace])
}

fn odd_by(way: Way, scratch: &Scratch, words: &str, planted: Option<&Path>) -> (String, Vec<String>) {
    let mut settings = settings(&scratch.at);
    settings.way = way;
    settings.sockets = planted.map(Path::to_owned);
    settings.results = vec![scratch.at.join("said")];
    settings.variables = vec!["PATH".to_owned()];
    let (_, seen) = run(&scratch.at, &settings, &format!("{ODD} {words} > said"));
    (std::fs::read_to_string(scratch.at.join("said")).expect("what it said"), seen.gaps)
}

#[test]
fn a_table_that_can_lack_somebody_is_no_answer() {
    let scratch = Scratch::new("sockets-torn");
    let (torn, whole) = (scratch.at.join("torn"), scratch.at.join("whole"));
    tables(&torn, true);
    tables(&whole, false);
    let (tcp, udp) = (TcpListener::bind("127.0.0.1:0").unwrap(), UdpSocket::bind("127.0.0.1:0").unwrap());
    let name = format!("observer-sockets-{}", std::process::id());
    let _held = UnixListener::bind_addr(&SocketAddr::from_abstract_name(&name).unwrap()).unwrap();
    let (tcp, udp) = (tcp.local_addr().unwrap(), udp.local_addr().unwrap());
    // Each stranger holds its address, and the table does not show him.
    let free = {
        let (tcp, udp) = (TcpListener::bind("127.0.0.1:0").unwrap(), UdpSocket::bind("127.0.0.1:0").unwrap());
        (tcp.local_addr().unwrap(), udp.local_addr().unwrap())
    };
    let mut wrong = Vec::new();
    for (words, who, says) in [
        (format!("bind {tcp}"), tcp.to_string(), "AddrInUse"),
        (format!("bind-udp {udp}"), udp.to_string(), "AddrInUse"),
        (format!("bind-abstract {name}"), format!("unix @{name}"), "AddrInUse"),
        // And here nobody can say whether the one who answers is a stranger.
        (format!("again {}", free.0), free.0.to_string(), ""),
        (format!("again-udp {}", free.1), free.1.to_string(), ""),
        (format!("again-abstract {name}-2"), format!("unix @{name}-2"), ""),
    ] {
        let (said, gaps) = odd(&scratch, &words, Some(&torn));
        assert!(said.contains(says), "{words}: it said {said}");
        if !gaps.iter().any(|gap| gap.starts_with(&format!("network: {who}: "))) {
            wrong.push(format!("{words}: it said {}, and the record has {gaps:?}", said.trim()));
        }
        // The same without the one that is there twice: this table shows all, and then it is an answer. But the work was
        // told that somebody has the address, so it can not be all.
        let (_, gaps) = odd(&scratch, &words, Some(&whole));
        let known = format!("network: {who}: somebody else has the address that the work asks for");
        assert_eq!(gaps, if says.is_empty() { Vec::new() } else { vec![known] }, "{words}");
    }
    assert!(wrong.is_empty(), "nothing says that the table can lack somebody:\n{}", wrong.join("\n"));
}

#[test]
fn whoever_keeps_an_address_from_the_work_is_a_gap() {
    let scratch = Scratch::new("sockets-kept");
    let one = TcpListener::bind("127.0.0.1:0").unwrap().local_addr().unwrap().port();
    let (tcp, other) = (TcpListener::bind("127.0.0.1:0").unwrap(), TcpListener::bind(("127.0.0.2", one)).unwrap());
    // The kernel lists none of these three: one that has a port and does not listen, an open connection, and a server whose
    // connection ended a moment ago. The last one keeps the port from whoever does not say that it may be used again.
    let (_, silent) = silent(false);
    let open = TcpStream::connect(tcp.local_addr().unwrap()).unwrap();
    let ended = ended();
    // It sends to one address only, and still nobody else can have its own.
    let udp = UdpSocket::bind("127.0.0.1:0").unwrap();
    udp.connect(("127.0.0.1", 9)).unwrap();
    let port = |at: std::io::Result<std::net::SocketAddr>| at.unwrap().port();
    let mut wrong = Vec::new();
    for words in [
        format!("bind [::]:{}", port(tcp.local_addr())),
        format!("bind 0.0.0.0:{}", port(other.local_addr())),
        format!("bind 127.0.0.1:{silent}"),
        format!("bind [::]:{silent}"),
        format!("bind {}", open.local_addr().unwrap()),
        format!("bind-often {ended} 1 again"),
        format!("bind-udp {}", udp.local_addr().unwrap()),
        format!("bind-udp 0.0.0.0:{}", port(udp.local_addr())),
    ] {
        for way in ways() {
            let (said, gaps) = odd_by(way, &scratch, &words, None);
            let is_refused = said.contains("AddrInUse") || said.contains("Some(98): 1");
            if !is_refused && words.contains("[::]") {
                println!("no IPv6 here: {said}");
                continue;
            }
            assert!(is_refused, "{words}: it said {said}");
            if !is_kept(&gaps, words.split(' ').nth(1).unwrap()) {
                wrong.push(format!("{words}, by {way:?}: the record has {gaps:?}"));
            }
        }
    }
    assert!(
        wrong.is_empty(),
        "it was told that the address is taken, and nothing says who has it:\n{}",
        wrong.join("\n")
    );
}

#[test]
fn an_address_that_nobody_keeps_from_the_work_is_no_gap() {
    let scratch = Scratch::new("sockets-free");
    // `0.0.0.0` is each address of IPv4 and none of IPv6.
    let stranger = TcpListener::bind("0.0.0.0:0").unwrap();
    let port = stranger.local_addr().unwrap().port();
    let one = TcpListener::bind("127.0.0.1:0").unwrap().local_addr().unwrap().port();
    let _other = TcpListener::bind(("127.0.0.2", one)).unwrap();
    // The standard library says that the port may be used again.
    let ended = ended();
    for words in [
        format!("bind [::1]:{port}"),
        format!("bind 127.0.0.1:{one}"),
        format!("bind {ended}"),
        format!("bind-shared {}", free().port()),
    ] {
        for way in ways() {
            let (said, gaps) = odd_by(way, &scratch, &words, None);
            if !said.contains("Ok") && words.contains("[::1]") {
                println!("no IPv6 here: {said}");
                continue;
            }
            let is_right = said.contains("Ok") && gaps.is_empty();
            assert!(is_right, "{words}, by {way:?}: it said {said}, and the record has {gaps:?}");
        }
    }
}

/// Its own server can be the one who keeps an address from the work, and then the record needs nobody else. But it has to
/// be reason enough: beside it there can be a stranger with another part of the address.
#[test]
fn its_own_server_is_the_reason_only_where_nobody_else_can_be_one() {
    let _alone = LISTS.lock().unwrap_or_else(|held| held.into_inner());
    let scratch = Scratch::new("sockets-twice");
    let (tcp, silent, udp) =
        (TcpListener::bind("127.0.0.1:0").unwrap(), silent(false).1, UdpSocket::bind("127.0.0.1:0").unwrap());
    udp.connect(("127.0.0.1", 9)).unwrap();
    let (tcp, udp) = (tcp.local_addr().unwrap().port(), udp.local_addr().unwrap().port());
    let port = || free().port();
    for (way, own, asks, port, is_gap) in [
        ("bind-twice", "127.0.0.1", "127.0.0.1", port(), false),
        ("bind-twice", "0.0.0.0", "127.0.0.1", port(), false),
        ("bind-twice-udp", "127.0.0.1", "127.0.0.1", port(), false),
        ("bind-twice-udp", "127.0.0.2", "0.0.0.0", port(), false),
        ("bind-twice", "127.0.0.2", "0.0.0.0", tcp, true),
        ("bind-twice", "127.0.0.2", "0.0.0.0", silent, true),
        ("bind-twice-udp", "127.0.0.2", "0.0.0.0", udp, true),
    ] {
        let (said, gaps) = odd(&scratch, &format!("{way} {own}:{port} {asks}:{port}"), None);
        assert!(said.contains("AddrInUse"), "{way}, {own} and {asks}: it said {said}");
        let is_right = if is_gap { is_kept(&gaps, &format!("{asks}:{port}")) } else { gaps.is_empty() };
        assert!(is_right, "{way}, {own} and {asks}: the record has {gaps:?}");
    }
}

/// Whether the record says of this address, and of nothing else, that somebody kept it from the work. Whether that was the
/// work's own server the recorder can not always tell where others come and go, and then it says that.
fn is_kept(gaps: &[String], at: &str) -> bool {
    let is_that = |gap: &String| {
        gap.strip_prefix(&format!("network: {at}: ")).is_some_and(|why| {
            why.starts_with("somebody else has the address that the work asks for")
                || why.starts_with("the list of who listens changed at each look")
        })
    };
    !gaps.is_empty() && gaps.iter().all(is_that)
}

/// Held by the test that opens and closes thousands of sockets, and by those that need a list which stands still for a
/// moment: beside the other one the recorder rightly says that somebody can be missing.
static LISTS: std::sync::Mutex<()> = std::sync::Mutex::new(());

/// A TCP socket that has a port and does not listen, and the port. It stays until this program ends. One that shares lets
/// others have the port too who say the same, as long as nobody listens.
fn silent(shares: bool) -> (i32, u16) {
    unsafe {
        let (one, on) = (libc::socket(libc::AF_INET, libc::SOCK_STREAM | libc::SOCK_CLOEXEC, 0), i32::from(shares));
        let mut at: libc::sockaddr_in = std::mem::zeroed();
        (at.sin_family, at.sin_addr.s_addr) = (libc::AF_INET as _, u32::from_ne_bytes([127, 0, 0, 1]));
        let mut size = size_of::<libc::sockaddr_in>() as libc::socklen_t;
        assert_eq!(libc::bind(one, (&raw const at).cast(), size), 0);
        assert_eq!(libc::getsockname(one, (&raw mut at).cast(), &raw mut size), 0);
        assert_eq!(libc::setsockopt(one, libc::SOL_SOCKET, libc::SO_REUSEADDR, (&raw const on).cast(), 4), 0);
        (one, u16::from_be(at.sin_port))
    }
}

/// Two can have an address until one of them listens. Then it is `listen` that says who came too late.
#[test]
fn whoever_listens_before_the_work_does_is_a_gap() {
    for way in ways() {
        let scratch = Scratch::new("sockets-late");
        let (stranger, port) = silent(true);
        let (said, gaps) = std::thread::scope(|scope| {
            scope.spawn(|| {
                while !scratch.at.join("bound").exists() {
                    std::thread::sleep(Duration::from_millis(1));
                }
                assert_eq!(unsafe { libc::listen(stranger, 1) }, 0);
                std::fs::write(scratch.at.join("listens"), "").unwrap();
            });
            odd_by(way, &scratch, &format!("listen-late {port}"), None)
        });
        assert!(said.starts_with("-1 Address already in use"), "by {way:?}: it said {said}");
        // The file by which the stranger tells that it listens came while the work ran: that is another gap, and a right one.
        let of_network: Vec<_> = gaps.iter().filter(|gap| gap.starts_with("network: ")).cloned().collect();
        assert!(is_kept(&of_network, &format!("127.0.0.1:{port}")), "by {way:?}: the record has {gaps:?}");
    }
}

/// A process with a handler is traced already ([`observer`]'s `guard`), and only one can trace it.
#[test]
fn a_handler_for_a_signal_changes_nothing_of_that() {
    let _alone = LISTS.lock().unwrap_or_else(|held| held.into_inner());
    let scratch = Scratch::new("sockets-handled");
    let taken = TcpListener::bind("127.0.0.1:0").unwrap();
    let (_, silent) = silent(false);
    let silent = format!("127.0.0.1:{silent}");
    for way in ways() {
        for how in ["before", "after", "in a new thread", "in an old thread", "in a child"] {
            let ask = |at: &str| odd_by(way, &scratch, &format!("bind-handled '{how}' {at}"), None);
            let (said, gaps) = ask(&free().to_string());
            assert!(!said.contains("Err") && said.contains("Ok"), "{how}, by {way:?}: it said {said}");
            assert_eq!(gaps, Vec::<String>::new(), "{how}, by {way:?}");
            for at in [&taken.local_addr().unwrap().to_string(), &silent] {
                let (said, gaps) = ask(at);
                assert!(!said.contains("Ok") && said.contains("AddrInUse"), "{how}, by {way:?}: it said {said}");
                assert!(is_kept(&gaps, at), "{how}, by {way:?}: the record has {gaps:?}");
            }
        }
        // And where it comes while another thread asks.
        for after in 0..20 {
            let (said, gaps) =
                odd_by(way, &scratch, &format!("bind-handled meanwhile {} {}", free(), after * 200), None);
            assert_eq!((said, gaps), ("Ok(())\n".repeat(400), Vec::new()), "after {after} times 200 us, by {way:?}");
        }
    }
}

/// An address that nobody has.
fn free() -> std::net::SocketAddr {
    TcpListener::bind("127.0.0.1:0").unwrap().local_addr().unwrap()
}

/// The address of a server that ended its last connection itself. The kernel keeps it for a minute.
fn ended() -> std::net::SocketAddr {
    let server = TcpListener::bind("127.0.0.1:0").unwrap();
    let mut client = TcpStream::connect(server.local_addr().unwrap()).unwrap();
    drop(server.accept().unwrap());
    assert_eq!(client.read(&mut [0]).unwrap(), 0);
    server.local_addr().unwrap()
}

/// Whoever is there when the recorder looks can come after its look and go before the next one. What the work was told
/// stands in the record all the same.
#[test]
fn a_stranger_who_comes_and_goes_is_a_gap_just_where_the_work_met_him() {
    let scratch = Scratch::new("sockets-flicker");
    let at = free();
    let is_over = AtomicBool::new(false);
    let all: Vec<_> = std::thread::scope(|scope| {
        scope.spawn(|| {
            while !is_over.load(Relaxed) {
                let held = TcpListener::bind(at);
                std::thread::sleep(Duration::from_micros(500));
                drop(held);
                std::thread::sleep(Duration::from_micros(500));
            }
        });
        let all = ways()
            .flat_map(|way| (0..20).map(move |_| way))
            .map(|way| odd_by(way, &scratch, &format!("bind {at}"), None));
        let all = all.collect();
        is_over.store(true, Relaxed);
        all
    });
    let (free, met): (Vec<_>, Vec<_>) = all.iter().partition(|(said, _)| said.contains("Ok"));
    println!("{} times the port was free, and {} times somebody had it", free.len(), met.len());
    assert!(!free.is_empty() && !met.is_empty(), "this shows nothing: {all:?}");
    assert!(free.iter().all(|(_, gaps)| gaps.is_empty()), "the work got the address: {free:?}");
    assert!(met.iter().all(|(_, gaps)| gaps.len() == 1), "the work did not get the address: {met:?}");
}

/// To see what the kernel gives, the recorder stops the thread after its call. The work may never notice that, also where
/// signals come all the while.
#[test]
fn the_recorder_never_keeps_an_address_from_the_work() {
    let scratch = Scratch::new("sockets-often");
    for way in ways() {
        for restarts in ["again", "not again"] {
            let (said, gaps) = odd_by(way, &scratch, &format!("bind-often {} 1000 '{restarts}'", free()), None);
            assert_eq!((said.as_str(), gaps), ("refused: {}\n", Vec::new()), "{restarts}, by {way:?}");
        }
    }
}

#[test]
fn where_the_work_traces_the_one_who_asks_the_record_says_so() {
    if !observer::can_notify() {
        return println!("not tried: a process that is traced already can not be traced by the work");
    }
    let scratch = Scratch::new("sockets-traced");
    let at = free();
    let (said, gaps) = odd_by(Way::Notify, &scratch, &format!("bind-traced {at}"), None);
    assert!(said.contains("Ok") && said.contains("traced: true"), "it said {said}");
    let wants = format!("network: {at}: nobody could see whether the work got the address that it asks for");
    assert!(gaps.contains(&wants), "the record has {gaps:?}");
}

#[test]
fn its_own_server_among_many_others_is_no_gap() {
    let _alone = LISTS.lock().unwrap_or_else(|held| held.into_inner());
    let scratch = Scratch::new("sockets-many");
    // More than the kernel gives in one read.
    let _held: Vec<_> =
        (0..60).map(|_| (TcpListener::bind("127.0.0.1:0").unwrap(), UdpSocket::bind("127.0.0.1:0").unwrap())).collect();
    for words in ["tcp-own", "udp-own", "port-closed"] {
        let (said, gaps) = odd(&scratch, words, None);
        assert_eq!(gaps, Vec::<String>::new(), "{words}: it said {said}");
    }
}
