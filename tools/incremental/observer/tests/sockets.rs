//! Who has an address is in the kernel's tables of sockets, and those can lack one that is there all the while. The record
//! may never take such a table for the answer.

mod common;

use common::{Scratch, apart, free, is_free, run, settings};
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
    let one = free().port();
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
    let one = free().port();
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
/// be reason enough: beside it there can be a stranger with another part of the address. Where others come and go all the while,
/// the recorder rightly says that somebody can be missing, so this has a network in which nobody else is.
#[test]
fn its_own_server_is_the_reason_only_where_nobody_else_can_be_one() {
    if !is_in_its_own_network("its_own_server_is_the_reason_only_where_nobody_else_can_be_one") {
        return;
    }
    Change::Up.happens();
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

/// The address of a server that ended its last connection itself. The kernel keeps it for a minute.
fn ended() -> std::net::SocketAddr {
    apart(|| {
        let server = TcpListener::bind(free()).unwrap();
        let mut client = TcpStream::connect(server.local_addr().unwrap()).unwrap();
        drop(server.accept().unwrap());
        assert_eq!(client.read(&mut [0]).unwrap(), 0);
        server.local_addr().unwrap()
    })
}

/// The kernel keeps the address of a connection for a minute after its end. An earlier run of these tests can have had it, and whoever
/// asks for it without `SO_REUSEADDR` is told that it is taken.
#[test]
fn a_port_of_a_connection_that_has_just_ended_is_not_free() {
    let port = ended().port();
    assert!(TcpListener::bind(("127.0.0.1", port)).is_ok(), "the standard library asks for it with that");
    assert!(!is_free(&port), "{port}");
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
    let wants = format!("network: {at}: nobody could see whether the work got the address that it asks for");
    for time in 0..20 {
        let (said, gaps) = odd_by(Way::Notify, &scratch, &format!("bind-traced {at}"), None);
        assert!(said.contains("Ok") && said.contains("traced: true"), "it said {said}");
        assert!(gaps.contains(&wants), "time {time}: the record has {gaps:?}");
    }
}

/// The others are there all the while. In the network of the machine some could come and go, and then somebody can be missing.
#[test]
fn its_own_server_among_many_others_is_no_gap() {
    if !is_in_its_own_network("its_own_server_among_many_others_is_no_gap") {
        return;
    }
    Change::Up.happens();
    let scratch = Scratch::new("sockets-many");
    // More than the kernel gives in one read.
    let _held: Vec<_> =
        (0..60).map(|_| (TcpListener::bind("127.0.0.1:0").unwrap(), UdpSocket::bind("127.0.0.1:0").unwrap())).collect();
    for words in ["tcp-own", "udp-own", "port-closed"] {
        let (said, gaps) = odd(&scratch, words, None);
        assert_eq!(gaps, Vec::<String>::new(), "{words}: it said {said}");
    }
}

/// The same address in another network is another one: a stranger has it here, and the work has it in a network of its own.
#[test]
fn who_answers_is_asked_in_the_network_of_the_caller() {
    let stranger = TcpListener::bind("127.0.0.1:0").unwrap();
    let port = stranger.local_addr().unwrap().port();
    let scratch = Scratch::new("sockets-elsewhere");
    for way in ways() {
        let (said, gaps) = odd_by(way, &scratch, &format!("netns-own {port}"), None);
        assert!(said.starts_with("Ok"), "it said {said}");
        assert!(!gaps.iter().any(|gap| gap.contains(&format!(":{port}"))), "the record has {gaps:?}");
        // The control: the same call in the network of the stranger.
        let (_, gaps) = odd_by(way, &scratch, &format!("tcp 127.0.0.1:{port}"), None);
        let wants = format!("network: 127.0.0.1:{port}: what it answers is not in the record");
        assert!(gaps.contains(&wants), "the record has {gaps:?}");
    }
}

/// Whether this process has a network of its own, where it can give the machine an address and take it away. Where it does
/// not, this runs the named test alone in such a process, and that one has to pass.
fn is_in_its_own_network(test: &str) -> bool {
    use std::os::unix::process::CommandExt;
    const INSIDE: &str = "OBSERVER_TEST_HAS_ITS_OWN_NETWORK";
    if std::env::var_os(INSIDE).is_some() {
        return true;
    }
    let (user, group) = unsafe { (format!("0 {} 1", libc::geteuid()), format!("0 {} 1", libc::getegid())) };
    let mut alone = std::process::Command::new(std::env::current_exe().unwrap());
    // An ignored test runs there too, where it was named.
    alone.args(["--exact", test, "--nocapture", "--include-ignored"]).env(INSIDE, "yes");
    let enter = move || {
        if unsafe { libc::unshare(libc::CLONE_NEWUSER | libc::CLONE_NEWNET) } != 0 {
            return Err(std::io::Error::last_os_error());
        }
        std::fs::write("/proc/self/setgroups", "deny")?;
        std::fs::write("/proc/self/uid_map", &user)?;
        std::fs::write("/proc/self/gid_map", &group)
    };
    let done = unsafe { alone.pre_exec(enter) }.output().expect("a process with a network of its own");
    let said = format!("{}{}", String::from_utf8_lossy(&done.stdout), String::from_utf8_lossy(&done.stderr));
    assert!(done.status.success() && said.contains("1 passed"), "{said}");
    false
}

/// A change of the loopback interface of this network.
#[derive(Clone, Copy, Debug)]
enum Change {
    Up,
    Down,
    /// 10.9.8.7 comes or goes.
    Four(bool),
    /// This address of IPv6 comes or goes.
    Six(&'static str, bool),
    /// As a new network: down, and without an address, also of loopback.
    New,
}

impl Change {
    fn happens(self) {
        if let Self::New = self {
            Self::Up.happens();
            Self::Four(true).happens();
            Self::Four(false).happens();
            Self::Down.happens(); // no address of IPv6 stays then
        }
        let done = unsafe {
            let family = if let Self::Six(..) = self { libc::AF_INET6 } else { libc::AF_INET };
            let one = libc::socket(family, libc::SOCK_DGRAM, 0);
            let mut named: libc::ifreq = std::mem::zeroed();
            let name = if let Self::Four(_) = self { "lo:1" } else { "lo" };
            named.ifr_name.iter_mut().zip(name.bytes()).for_each(|(to, from)| *to = from as _);
            let done = match self {
                Self::Up | Self::Down | Self::Four(false) => {
                    named.ifr_ifru.ifru_flags = if let Self::Up = self { libc::IFF_UP as i16 } else { 0 };
                    libc::ioctl(one, libc::SIOCSIFFLAGS as _, &raw const named)
                }
                Self::Four(true) | Self::New => {
                    let mut at: libc::sockaddr_in = std::mem::zeroed();
                    let ip = if let Self::New = self { [0; 4] } else { [10, 9, 8, 7] };
                    (at.sin_family, at.sin_addr.s_addr) = (libc::AF_INET as _, u32::from_ne_bytes(ip));
                    named.ifr_ifru.ifru_addr = std::mem::transmute::<libc::sockaddr_in, libc::sockaddr>(at);
                    libc::ioctl(one, libc::SIOCSIFADDR as _, &raw const named)
                }
                Self::Six(at, comes) => {
                    // The address, how many of its bits count, and the interface, which is the first one.
                    let of: (std::net::Ipv6Addr, u32, i32) = (at.parse().unwrap(), 128, 1);
                    let mut text = [0u8; 24];
                    text[..16].copy_from_slice(&of.0.octets());
                    text[16..20].copy_from_slice(&of.1.to_ne_bytes());
                    text[20..].copy_from_slice(&of.2.to_ne_bytes());
                    libc::ioctl(one, if comes { libc::SIOCSIFADDR } else { libc::SIOCDIFADDR } as _, text.as_ptr())
                }
            };
            libc::close(one);
            done
        };
        assert_eq!(done, 0, "{self:?}: {}", std::io::Error::last_os_error());
        // The kernel gives a new address of IPv6 to nobody until it has looked whether another machine has it.
        if let Self::Six(at, true) = self {
            let at = std::net::SocketAddrV6::new(at.parse().unwrap(), 0, 0, 1);
            let begin = std::time::Instant::now();
            while UdpSocket::bind(at).is_err() {
                assert!(begin.elapsed().as_secs() < 10, "{at} is not there");
                std::thread::sleep(Duration::from_millis(1));
            }
        }
    }
}

/// What `odd` says for these words of `net`, and its record.
fn net(way: Way, words: &str) -> (String, observer::Seen) {
    let scratch = Scratch::new("sockets-net");
    let mut settings = settings(&scratch.at);
    settings.way = way;
    settings.results = vec![scratch.at.join("said"), scratch.at.join("waits")];
    settings.variables = vec!["PATH".to_owned()];
    let (_, seen) = run(&scratch.at, &settings, &format!("{ODD} net {words} > said"));
    (std::fs::read_to_string(scratch.at.join("said")).expect("what it said").trim_end().to_owned(), seen)
}

/// What a record asks of the network, each with the answer.
fn of_network(seen: &observer::Seen) -> Vec<&observer::Fact> {
    let shared = seen.shared.iter().flat_map(|(_, facts)| facts);
    seen.asked.iter().chain(shared).filter(|(ask, _)| is_of_network(ask)).collect()
}

/// The answer to a fact of the machine among what a record asks of the network: a program that runs as no unit has its facts
/// among the shared ones.
fn answer_of(seen: &observer::Seen, what: &str) -> Option<observer::Got> {
    let ask = observer::Ask::Host(what.to_owned());
    of_network(seen).into_iter().find(|(one, _)| *one == ask).map(|(_, got)| got.clone())
}

/// Whether the engine would keep it now: nothing was unseen, and the network is as it was.
fn still_holds(seen: &observer::Seen) -> bool {
    seen.gaps.is_empty() && of_network(seen).iter().all(|(ask, had)| observer::answer::now(ask) == *had)
}

fn is_of_network(ask: &observer::Ask) -> bool {
    match ask {
        observer::Ask::Host(what) => {
            what.starts_with("address ") || what.starts_with("listens ") || what == "interfaces"
        }
        observer::Ask::File(path) => path.starts_with("/proc/sys/net/"),
        _ => false,
    }
}

/// What a unit gets from the network by an address goes by whether the machine has that address. It is kept while that is so,
/// and no longer.
#[test]
fn whether_the_machine_has_an_address_is_in_the_record() {
    use Change::{Four, New, Six, Up};
    if !is_in_its_own_network("whether_the_machine_has_an_address_is_in_the_record") {
        return;
    }
    // What it does and what it gets, what the machine is like then, and what changes afterwards.
    let cases: &[(&str, &str, &[Change], Change)] = &[
        ("tcp=10.9.8.7:7001", "99", &[Up], Four(true)),
        ("udp=10.9.8.7:7001", "99", &[Up], Four(true)),
        ("tcp=10.9.8.7:0", "99", &[Up], Four(true)),
        ("tcp=[::1]:0", "99", &[Up, Six("::1", false)], Six("::1", true)),
        ("tcp=[fe80::1%1]:0", "99", &[Up], Six("fe80::1", true)),
        // It has no address at all, not even that of loopback.
        ("tcp=127.0.0.1:0", "99", &[], Up),
        // The other way round.
        ("tcp=10.9.8.7:7001", "0", &[Up, Four(true)], Four(false)),
        ("udp=10.9.8.7:0", "0", &[Up, Four(true)], Four(false)),
        ("tcp=[::1]:0", "0", &[Up], Six("::1", false)),
        // Its own server answers, through an address of the machine, and also after it was closed.
        ("tcp=0.0.0.0:7001 to=10.9.8.7:7001", "0 0", &[Up, Four(true)], Four(false)),
        ("tcp=0.0.0.0:7001 close to=10.9.8.7:7001", "0 0 111", &[Up, Four(true)], Four(false)),
        // Nobody can be there where IPv6 is off.
        ("tcp=127.0.0.1:7001 to=[::1]:7001", "0 99", &[Up, Six("::1", false)], Six("::1", true)),
        ("tcp=127.0.0.1:7001 to=[::]:7001", "0 99", &[Up, Six("::1", false)], Six("::1", true)),
    ];
    let mut wrong = Vec::new();
    for (words, gets, before, then) in cases {
        for way in ways() {
            New.happens();
            before.iter().for_each(|change| change.happens());
            let (said, seen) = net(way, words);
            let held = still_holds(&seen);
            then.happens();
            let holds = still_holds(&seen);
            if said != *gets || !held || holds {
                let asks = of_network(&seen);
                wrong.push(format!(
                    "{words}, by {way:?}: it said {said}; held {held}, holds {holds}; {:?}, {asks:?}",
                    seen.gaps
                ));
            }
        }
    }
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
}

/// Loopback is wherever a network is, so a unit that has a server there has nothing about it in its record.
#[test]
fn a_server_at_loopback_asks_nothing_of_the_machine() {
    let loopback = "tcp=127.0.0.1:0 udp=127.0.0.1:0 udp=0.0.0.0:0 listen";
    for way in ways() {
        // The last one shows that such a question would be seen here: nobody has that address.
        for (words, gets, asks) in [(loopback, "0 0 0 0", 0), (&format!("{loopback} udp=192.0.2.1:0"), "0 0 0 0 99", 1)]
        {
            let (said, seen) = net(way, words);
            assert_eq!((said.as_str(), &seen.gaps), (gets, &Vec::new()), "by {way:?}");
            assert_eq!(of_network(&seen).len(), asks, "by {way:?}: {:?}", of_network(&seen));
        }
    }
}

/// Nobody is there, and the port that the work has is another one: at another address, or of the other protocol. Whether
/// somebody listens there is then a fact of the machine, and no gap.
#[test]
fn a_port_of_its_own_is_its_own_only_where_it_has_it() {
    if !is_in_its_own_network("a_port_of_its_own_is_its_own_only_where_it_has_it") {
        return;
    }
    Change::Up.happens();
    for way in ways() {
        for (words, gets) in [
            ("tcp=127.0.0.1:7001 to=[::1]:7001", "0 111"),
            ("tcp=127.0.0.1:7001 close to=127.0.0.2:7001", "0 0 111"),
            ("udp=127.0.0.1:7001 to=127.0.0.1:7001", "0 111"),
            ("six=7001 to=127.0.0.1:7001", "0 111"),
            ("six=7001 close to=127.0.0.1:7001", "0 0 111"),
        ] {
            let (said, seen) = net(way, words);
            assert_eq!(said, gets, "{words}, by {way:?}");
            let to = words.rsplit_once("to=").unwrap().1;
            let fact = answer_of(&seen, &format!("listens tcp {to}"));
            assert_eq!(
                (&seen.gaps, fact),
                (&Vec::new(), Some(observer::Got::Found("nobody".to_owned()))),
                "{words}, by {way:?}"
            );
        }
        for ip in ["127.0.0.1", "[::]"] {
            let words = format!("tcp={ip}:7001 to=127.0.0.1:7001 close to=127.0.0.1:7001");
            let (said, seen) = net(way, &words);
            assert_eq!((said.as_str(), &seen.gaps), ("0 0 0 111", &Vec::new()), "{words}, by {way:?}");
        }
        // Its own server for IPv6 alone is no reason for a refusal over IPv4: a stranger is, whom the kernel does not list.
        let (stranger, port) = silent(false);
        let (said, seen) = net(way, &format!("six={port} tcp=127.0.0.1:{port}"));
        assert_eq!(said, "0 98", "by {way:?}");
        assert!(is_kept(&seen.gaps, &format!("127.0.0.1:{port}")), "by {way:?}: {:?}", seen.gaps);
        unsafe { libc::close(stranger) };
    }
}

/// Where nobody listened, a server at that address changes the answer, and so does one at every address: one of IPv6 also for
/// IPv4, where the machine gives it both, and one of IPv4 for none of IPv6. A client that tries `localhost` calls `[::1]` and
/// `127.0.0.1` in turn, and each is a fact of its own.
#[test]
fn where_nobody_listened_a_server_that_comes_there_changes_the_answer() {
    if !is_in_its_own_network("where_nobody_listened_a_server_that_comes_there_changes_the_answer") {
        return;
    }
    Change::Up.happens();
    let (six, four) = ("listens tcp [::1]:7004".to_owned(), "listens tcp 127.0.0.1:7004".to_owned());
    let nobody = observer::Got::Found("nobody".to_owned());
    let is_nobody = |what: &str| observer::answer::host(what) == nobody;
    for way in ways() {
        let (said, seen) = net(way, "to=[::1]:7004 to=127.0.0.1:7004");
        assert_eq!((said.as_str(), &seen.gaps), ("111 111", &Vec::new()), "by {way:?}");
        for what in [&six, &four] {
            let fact = answer_of(&seen, what);
            assert_eq!(fact, Some(nobody.clone()), "{what}, by {way:?}");
        }
        assert!(still_holds(&seen), "by {way:?}");
        for (server, at_six, at_four) in [
            ("[::1]:7004", true, false),
            ("127.0.0.1:7004", false, true),
            ("0.0.0.0:7004", false, true),
            ("[::]:7004", true, true),
        ] {
            let held = TcpListener::bind(server).unwrap();
            assert_eq!((is_nobody(&six), is_nobody(&four)), (!at_six, !at_four), "{server}, by {way:?}");
            assert!(!still_holds(&seen), "{server}, by {way:?}");
            drop(held);
        }
        assert!(still_holds(&seen), "by {way:?}: the servers are gone");
    }
}

/// The look at the call reads the kernel's table, and where that shows nobody at a port of loopback it makes a call too: a
/// packet rule (REDIRECT or DNAT) can pass the port on to a server that listens elsewhere, and the table does not show that.
/// Here the planted table is the look at the call, and it misses the server of this test as it misses one behind a rule. The
/// unit's call reaches that server, and so does the recorder's: what answers the unit is in no record, and no fact says
/// `nobody`. Whether a later look stands in for the first one is the marks case "a stranger came and is there".
#[test]
fn what_the_look_at_the_call_found_is_the_answer() {
    let scratch = Scratch::new("sockets-look");
    let whole = scratch.at.join("whole");
    tables(&whole, false);
    let held = TcpListener::bind("127.0.0.1:0").unwrap();
    let at = held.local_addr().unwrap();
    let what = format!("listens tcp {at}");
    let mut settings = settings(&scratch.at);
    settings.sockets = Some(whole);
    settings.results = vec![scratch.at.join("said")];
    settings.variables = vec!["PATH".to_owned()];
    let (_, seen) = run(&scratch.at, &settings, &format!("{ODD} tcp {at} > said"));
    let said = std::fs::read_to_string(scratch.at.join("said")).expect("what it said");
    // The control: the call reached the server, so the table was wrong for it.
    assert_eq!(said.trim(), "Ok(())");
    assert_ne!(answer_of(&seen, &what), Some(observer::Got::Found("nobody".to_owned())), "{:?}", seen.gaps);
    assert_eq!(seen.gaps, vec![format!("network: {at}: what it answers is not in the record")]);
}

/// Makes a packet rule in this network that passes calls over TCP to 127.0.0.1:`from` on to 127.0.0.1:`to`, with the first
/// program on `PATH` that can: `nft`, or `iptables` of either kind. Gives which rule it made, or why none could be made.
fn pass_on(from: u16, to: u16) -> Result<String, String> {
    let (from, to) = (from.to_string(), to.to_string());
    let nft = format!(
        "add table ip pass; add chain ip pass out {{ type nat hook output priority -100; }}; \
         add rule ip pass out ip daddr 127.0.0.1 tcp dport {from} redirect to :{to}"
    );
    let iptables = |program: &'static str| -> Vec<String> {
        let rest =
            ["-p", "tcp", "-d", "127.0.0.1", "--dport", from.as_str(), "-j", "REDIRECT", "--to-ports", to.as_str()];
        [program, "-t", "nat", "-A", "OUTPUT"].into_iter().chain(rest).map(str::to_owned).collect()
    };
    first_of(vec![
        vec!["nft".to_owned(), nft],
        iptables("iptables-nft"),
        iptables("iptables-legacy"),
        iptables("iptables"),
    ])
}

/// Makes a packet rule in this network that refuses each call over TCP to 127.0.0.1:`port` with a reset, as a firewall can,
/// in the same way as [`pass_on`].
fn refuse(port: u16) -> Result<String, String> {
    let port = port.to_string();
    let nft = format!(
        "add table ip refuse; add chain ip refuse out {{ type filter hook output priority 0; }}; \
         add rule ip refuse out ip daddr 127.0.0.1 tcp dport {port} reject with tcp reset"
    );
    let iptables = |program: &'static str| -> Vec<String> {
        let rest =
            ["-p", "tcp", "-d", "127.0.0.1", "--dport", port.as_str(), "-j", "REJECT", "--reject-with", "tcp-reset"];
        [program, "-A", "OUTPUT"].into_iter().chain(rest).map(str::to_owned).collect()
    };
    first_of(vec![
        vec!["nft".to_owned(), nft],
        iptables("iptables-nft"),
        iptables("iptables-legacy"),
        iptables("iptables"),
    ])
}

/// Runs the first of these programs that succeeds. Gives its words, or what each one said.
fn first_of(rules: Vec<Vec<String>>) -> Result<String, String> {
    let mut tried = Vec::new();
    for rule in rules {
        match std::process::Command::new(&rule[0]).args(&rule[1..]).output() {
            Ok(done) if done.status.success() => return Ok(rule.join(" ")),
            Ok(done) => tried.push(format!("{}: {}", rule[0], String::from_utf8_lossy(&done.stderr).trim())),
            Err(error) => tried.push(format!("{}: {error}", rule[0])),
        }
    }
    Err(tried.join("; "))
}

/// What the recorder's own call found at the unit's call is the answer, and its next look does not stand in for it. A
/// server that comes after that call and before the next look would else be the answer, `somebody`, with no gap: the record
/// would then hold while that server is there, for a unit whose call reached a server that is in no record. So it is a
/// change while the work ran. Here the planted table stands for the look before the server came, and a rule that refuses
/// each call to the port stands for the recorder's call before it came; the server is there at the next look.
#[test]
#[ignore = "it needs nft or iptables: tests/rules.sh fetches nft where it is missing and runs it, or says UNKNOWN"]
fn a_server_after_the_recorders_call_is_a_change_while_the_work_ran() {
    if !is_in_its_own_network("a_server_after_the_recorders_call_is_a_change_while_the_work_ran") {
        return;
    }
    Change::Up.happens();
    let at = "127.0.0.1:7107";
    let what = format!("listens tcp {at}");
    let server = TcpListener::bind(at).unwrap();
    let rule = refuse(7107).unwrap_or_else(|why| panic!("UNKNOWN: no packet rule could be made here: {why}"));
    // The scene: the kernel lists the server, and a call there is refused all the same.
    assert!(matches!(observer::answer::listeners_of(&what), Some(Ok(all)) if !all.is_empty()), "{rule}");
    let refused = TcpStream::connect(at).map(drop).map_err(|error| error.kind());
    assert_eq!(refused, Err(std::io::ErrorKind::ConnectionRefused), "{rule}");
    let scratch = Scratch::new("sockets-after-call");
    let whole = scratch.at.join("whole");
    tables(&whole, false);
    let mut settings = settings(&scratch.at);
    settings.sockets = Some(whole);
    settings.results = vec![scratch.at.join("said")];
    settings.variables = vec!["PATH".to_owned()];
    let (_, seen) = run(&scratch.at, &settings, &format!("{ODD} tcp {at} > said"));
    let said = std::fs::read_to_string(scratch.at.join("said")).expect("what it said");
    assert!(!said.trim().starts_with("Ok") && said.contains("efused"), "{rule}: the unit's call said {said}");
    assert_eq!(seen.gaps, vec![format!("host: {what}: it changed while the work ran")], "{rule}");
    drop(server);
}

/// The kernel's list of sockets shows nobody at a port that a packet rule passes on to a server elsewhere, as a container that
/// publishes a port without a proxy process does, and a call there connects all the same. So `nobody` is an answer only where
/// a call is refused. A record made before the rule came does not hold after it, and a unit that calls such a port while the
/// rule is there has the gap of a server that is in no record.
#[test]
#[ignore = "it needs nft or iptables: tests/rules.sh fetches nft where it is missing and runs it, or says UNKNOWN"]
fn where_a_rule_passes_the_port_on_nobody_is_no_answer() {
    if !is_in_its_own_network("where_a_rule_passes_the_port_on_nobody_is_no_answer") {
        return;
    }
    Change::Up.happens();
    let (from, to) = (7105, 7106);
    let what = format!("listens tcp 127.0.0.1:{from}");
    let (nobody, somebody) = (observer::Got::Found("nobody".to_owned()), observer::Got::Found("somebody".to_owned()));
    let server = TcpListener::bind(("127.0.0.1", to)).unwrap();
    // Before the rule: the call is refused, and the record holds on `nobody`.
    let mut made = Vec::new();
    for way in ways() {
        let (said, seen) = net(way, &format!("to=127.0.0.1:{from}"));
        assert_eq!((said.as_str(), &seen.gaps), ("111", &Vec::new()), "by {way:?}");
        assert_eq!(answer_of(&seen, &what), Some(nobody.clone()), "by {way:?}");
        assert!(still_holds(&seen), "by {way:?}");
        made.push((way, seen));
    }
    assert_eq!(observer::answer::host(&what), nobody, "before the rule");
    let rule = pass_on(from, to).unwrap_or_else(|why| panic!("UNKNOWN: no packet rule could be made here: {why}"));
    // The scene: a plain call connects now, and the kernel's list still shows nobody at that port. Else it shows nothing.
    assert!(TcpStream::connect(("127.0.0.1", from)).is_ok(), "{rule}: the rule passes nothing on");
    assert_eq!(observer::answer::listeners_of(&what), Some(Ok(Vec::new())), "{rule}");
    // So somebody answers there, and the records made before the rule do not hold.
    assert_eq!(observer::answer::host(&what), somebody, "{rule}");
    for (way, seen) in &made {
        assert!(!still_holds(seen), "{rule}: the record made by {way:?} before the rule still holds");
    }
    // A unit that calls there now is answered by a server that is in no record.
    for way in ways() {
        let (said, seen) = net(way, &format!("to=127.0.0.1:{from}"));
        let gap = format!("network: 127.0.0.1:{from}: what it answers is not in the record");
        assert!(said == "0" && seen.gaps == [gap], "{rule}, by {way:?}: {said} {:?}", seen.gaps);
        assert_ne!(answer_of(&seen, &what), Some(nobody.clone()), "{rule}, by {way:?}");
    }
    drop(server);
}

/// What the kernel refuses for a reason of the machine's own is a question or a gap, and never nothing.
#[test]
fn an_address_that_the_kernel_refuses_says_why() {
    if !is_in_its_own_network("an_address_that_the_kernel_refuses_says_why") {
        return;
    }
    Change::Up.happens();
    for way in ways() {
        // There is no such interface.
        let (said, seen) = net(way, "tcp=[fe80::1%99]:0");
        assert_eq!(said, "19");
        assert!(
            seen.gaps.len() == 1 && seen.gaps[0].contains("error 19 at the question"),
            "by {way:?}: {:?}",
            seen.gaps
        );
    }
    // Somebody has each port that the kernel picks from. The recorder needs descriptors beside them.
    let range = std::fs::read_to_string("/proc/sys/net/ipv4/ip_local_port_range").unwrap();
    let range: Vec<u16> = range.split_whitespace().map(|port| port.parse().unwrap()).collect();
    let (mut had, all) = (libc::rlimit { rlim_cur: 0, rlim_max: 0 }, usize::from(range[1] - range[0]) + 1);
    unsafe { libc::getrlimit(libc::RLIMIT_NOFILE, &raw mut had) };
    let many = libc::rlimit { rlim_cur: had.rlim_max.min(100_000), rlim_max: had.rlim_max };
    assert_eq!(unsafe { libc::setrlimit(libc::RLIMIT_NOFILE, &raw const many) }, 0);
    let held: Vec<_> =
        (range[0]..=range[1]).map(|port| TcpListener::bind(("0.0.0.0", port)).expect("a port")).collect();
    assert_eq!(held.len(), all);
    for way in ways() {
        for (words, gets) in [("tcp=127.0.0.1:0", "98"), ("listen", "98")] {
            let (said, seen) = net(way, words);
            assert_eq!(said, gets, "{words}, by {way:?}");
            assert!(
                seen.gaps.len() == 1 && seen.gaps[0].contains("no port left"),
                "{words}, by {way:?}: {:?}",
                seen.gaps
            );
        }
        // Its own end of a call gets none either.
        let (said, seen) = net(way, "tcp=127.0.0.1:7001 to=127.0.0.1:7001");
        assert_eq!(said, "0 99", "by {way:?}");
        assert!(seen.gaps.len() == 1 && seen.gaps[0].contains("can have no port left"), "by {way:?}: {:?}", seen.gaps);
    }
}

/// The work asks, then the machine changes, and the work goes on with what it was told. The record is made at the end.
#[test]
fn a_fact_of_the_machine_that_changes_while_the_work_runs_is_a_gap() {
    if !is_in_its_own_network("a_fact_of_the_machine_that_changes_while_the_work_runs_is_a_gap") {
        return;
    }
    Change::Up.happens();
    for (words, what) in [("asks waits", "interfaces"), ("tcp=10.9.8.7:7001 waits", "address 10.9.8.7")] {
        for changes in [false, true] {
            let at = std::env::temp_dir().join(format!("observer-sockets-net-{}/waits", std::process::id()));
            let (_, seen) = std::thread::scope(|scope| {
                scope.spawn(|| {
                    while !at.exists() {
                        std::thread::sleep(Duration::from_millis(1));
                    }
                    if changes {
                        Change::Four(true).happens();
                    }
                });
                net(Way::Either, words)
            });
            let gap = format!("host: {what}: it changed while the work ran");
            assert_eq!(seen.gaps, if changes { vec![gap] } else { Vec::new() }, "{words}, {changes}");
            if changes {
                Change::Four(false).happens();
            }
        }
    }
}

/// Who may take a low port is a setting of the network. In a new one it is the usual 1024.
#[test]
fn a_low_port_goes_by_a_setting_that_is_in_the_record() {
    if !is_in_its_own_network("a_low_port_goes_by_a_setting_that_is_in_the_record") {
        return;
    }
    Change::Up.happens();
    let is_asked = |seen: &observer::Seen| {
        let asks: Vec<_> = of_network(seen).into_iter().map(|(ask, _)| ask.clone()).collect();
        asks == [observer::Ask::File("/proc/sys/net/ipv4/ip_unprivileged_port_start".to_owned())]
    };
    for way in ways() {
        let (said, seen) = net(way, "tcp=127.0.0.1:80");
        assert_eq!((said.as_str(), &seen.gaps, is_asked(&seen)), ("0", &Vec::new(), true), "by {way:?}");
    }
    // From here on this process has no rights, and no program that it starts gets any.
    unsafe {
        const NO_ROOT: libc::c_ulong = 1; // SECBIT_NOROOT
        assert_eq!(libc::prctl(libc::PR_SET_SECUREBITS, NO_ROOT, 0, 0, 0), 0);
        let (head, none) = ([0x2008_0522u32, 0], [0u32; 6]); // the third version of the call, for this process
        assert_eq!(libc::syscall(libc::SYS_capset, head.as_ptr(), none.as_ptr()), 0);
    }
    for way in ways() {
        for (words, gets, asks) in [("tcp=127.0.0.1:80", "13", true), ("tcp=127.0.0.1:7001", "0", false)] {
            let (said, seen) = net(way, words);
            assert_eq!((said.as_str(), &seen.gaps), (gets, &Vec::new()), "{words}, by {way:?}");
            assert_eq!(is_asked(&seen), asks, "{words}, by {way:?}: {:?}", of_network(&seen));
        }
    }
}
