//! sni-spoof.exe: standalone core (xray.exe role).
//!
//! CLI surface (exact, no other flags):
//!   sni-spoof.exe version        -> version on stdout, exit 0
//!   sni-spoof.exe run -c <file>  -> load config, start engine, stdout logs, run until stopped
//!                                 (a `stop` line on stdin, or an OS signal;
//!                                  `reset-stats` clears counters without stopping)
//!   sni-spoof.exe probe --host=<sni> [--ip=<ipv4>] [--port=443]
//!                                 [--vector=whole,split,split_paced,lead5] [--reps=5]
//!                                 [--profile=legacy|chrome|firefox] [--delay=20] [--timeout=3000]
//!                                -> [PROBE]/[SUMMARY] JSON lines, exit 0 if a shape traversed
//!   sni-spoof.exe help           -> usage on stdout, exit 0
//!
//! Logging: plain text to stdout, `[INFO]/[WARN]/[ERROR]/[STATS]` prefixes.
//! Stats: `[STATS] {snapshot JSON}` every 200ms from the shared `Stats`.
//! Shutdown: the host's `stop` line on stdin (the channel a Windows Go
//! parent actually has), or SIGINT/SIGTERM (Windows: Ctrl+C/Close/Shutdown/
//! Break for a human at a terminal) -> `EngineHandle::shutdown`.
//!
//! FIX(nested-runtime): this binary owns NO async runtime on purpose.
//! EngineHandle::start builds + block_ons its own runtime internally, so an
//! async entry-point macro here nested runtime-inside-runtime and panicked
//! after the WinDivert setup. Signal wait + [STATS] ticker are plain std
//! threads on one process-wide AtomicBool stop flag.

use sni_core::stats::Stats;
use sni_engine::engine::EngineHandle;
use std::io::Write as _;
use std::sync::{
    atomic::{AtomicBool, Ordering},
    Arc,
};
use std::time::Duration;

mod probe;

// ---------------------------------------------------------------------------
// tracing -> stdout layer (stable prefixes for the host line reader)
// ---------------------------------------------------------------------------

struct StdoutLayer;

struct FieldVisitor {
    message: String,
}

impl tracing::field::Visit for FieldVisitor {
    fn record_str(&mut self, field: &tracing::field::Field, value: &str) {
        if field.name() == "message" {
            self.message = value.to_string();
        } else if !value.is_empty() {
            if !self.message.is_empty() {
                self.message.push(' ');
            }
            self.message
                .push_str(&format!("{}={}", field.name(), value));
        }
    }
    fn record_debug(&mut self, field: &tracing::field::Field, value: &dyn std::fmt::Debug) {
        let s = format!("{:?}", value);
        if field.name() == "message" {
            self.message = s;
        } else {
            if !self.message.is_empty() {
                self.message.push(' ');
            }
            self.message
                .push_str(&format!("{}={:?}", field.name(), value));
        }
    }
}

impl<S> tracing_subscriber::layer::Layer<S> for StdoutLayer
where
    S: tracing::Subscriber,
{
    fn on_event(
        &self,
        event: &tracing::Event<'_>,
        _ctx: tracing_subscriber::layer::Context<'_, S>,
    ) {
        let tag = match *event.metadata().level() {
            tracing::Level::ERROR => "[ERROR]",
            tracing::Level::WARN => "[WARN]",
            tracing::Level::INFO => "[INFO]",
            tracing::Level::DEBUG => "[DEBUG]",
            tracing::Level::TRACE => "[TRACE]",
        };
        let mut v = FieldVisitor {
            message: String::new(),
        };
        event.record(&mut v);
        let body = v.message.trim();
        let line = if body.is_empty() {
            tag.to_string()
        } else {
            format!("{} {}", tag, body)
        };
        let mut out = std::io::stdout().lock();
        let _ = writeln!(out, "{}", line);
        let _ = out.flush();
    }
}

fn init_stdout_logging() {
    use tracing_subscriber::prelude::*;
    let _ = tracing_subscriber::registry()
        .with(tracing_subscriber::EnvFilter::new("info"))
        .with(StdoutLayer)
        .try_init();
}

fn out_line(tag: &str, msg: &str) {
    let mut out = std::io::stdout().lock();
    let _ = writeln!(out, "{} {}", tag, msg);
    let _ = out.flush();
}

const USAGE: &[&str] = &[
    "usage:",
    "  sni-spoof.exe version",
    "  sni-spoof.exe run -c <config.json>",
    "  sni-spoof.exe probe --host=<sni> [--ip=<public ipv4>] [--port=443]",
    "                      [--vector=whole,split,split_paced,lead5] [--reps=5]",
    "                      [--profile=legacy|chrome|firefox] [--delay=20] [--timeout=3000]",
    "  sni-spoof.exe help",
];

fn usage_stdout() {
    let mut out = std::io::stdout().lock();
    for line in USAGE {
        let _ = writeln!(out, "{line}");
    }
    let _ = out.flush();
}

fn usage_stderr() {
    for line in USAGE {
        eprintln!("{line}");
    }
}

// ---------------------------------------------------------------------------
// shutdown signal (std only, no runtime): one process-wide stop flag.
// Unix: SIGINT + SIGTERM via signal-hook. Windows: Ctrl+C/Break/Close/
// Shutdown via SetConsoleCtrlHandler (same four events as before).
// ---------------------------------------------------------------------------

/// Process-wide stop flag. Set by the OS signal/console handler, polled by
/// `run()` and the stats thread. Plain static: one run per process.
static STOP: AtomicBool = AtomicBool::new(false);

/// Stats emission cadence for the host's live-traffic readout. The GUI polls
/// the scraped snapshot at 4 Hz, so emitting slightly faster (5 Hz here) keeps
/// every poll on fresh cumulative counters while still waking in 100ms slices
/// so shutdown stays under 100ms late.
const STATS_TICK_MS: u64 = 100;
const STATS_INTERVAL_MS: u64 = 200;
const STATS_TICKS_PER_EMIT: u32 = (STATS_INTERVAL_MS / STATS_TICK_MS) as u32;

/// Recognize the host's clean-exit command. Case- and whitespace-insensitive;
/// unrelated lines must not tear down a working tunnel.
fn is_stop_request(line: &str) -> bool {
    line.trim().eq_ignore_ascii_case("stop")
}

/// Recognize the host's stats-clear command with the same matching rules.
fn is_reset_stats_request(line: &str) -> bool {
    line.trim().eq_ignore_ascii_case("reset-stats")
}

/// Apply one stdin command. Returns true when the listener should exit.
fn handle_stdin_line<W: std::io::Write>(line: &str, stats: &Stats, output: &mut W) -> bool {
    if is_stop_request(line) {
        STOP.store(true, Ordering::Relaxed);
        true
    } else if is_reset_stats_request(line) {
        stats.reset();
        let _ = writeln!(output, "[INFO] stats counters reset");
        let _ = output.flush();
        false
    } else {
        false
    }
}

/// Read host commands off stdin on its own thread.
///
/// This exists because NekoGo cannot signal us: Go's `os.Process.signal` on
/// Windows answers EWINDOWS for every signal except Kill, so the console
/// handler below only ever fires for a human at a terminal, and a parent
/// `proc.Kill()` was the only stop the engine ever saw — with
/// `EngineHandle::shutdown` and the "[WARN] engine stopped" line never
/// running. `reset-stats` clears the same shared counters without stopping.
/// EOF and read errors are ignored on purpose: an unclaimed stdin must never
/// look like a shutdown order.
fn spawn_stop_listener(stats: Arc<Stats>) {
    let _ = std::thread::Builder::new()
        .name("stop-listener".into())
        .spawn(move || {
            for line in std::io::stdin().lines() {
                match line {
                    Ok(l) => {
                        let mut output = std::io::stdout().lock();
                        if handle_stdin_line(&l, &stats, &mut output) {
                            return;
                        }
                    }
                    Err(_) => return,
                }
            }
        });
}

/// Returns true when at least one shutdown path is armed. A false return
/// means signals would be missed entirely (flag never flips, run() parks
/// forever) — the caller must refuse to run in that case.
fn install_signal_handlers() -> bool {
    #[cfg(unix)]
    {
        use signal_hook::consts::{SIGINT, SIGTERM};
        // low_level needs its SigIds retained (drop unregisters); the
        // registration lives as long as the process, so forget them.
        let mut ids = Vec::with_capacity(2);
        for sig in [SIGINT, SIGTERM] {
            match signal_hook::low_level::register(sig, || {
                STOP.store(true, Ordering::Relaxed);
            }) {
                Ok(id) => ids.push(id),
                Err(e) => out_line(
                    "[WARN]",
                    &format!("signal handler install failed for {}: {}", sig, e),
                ),
            }
        }
        let armed = !ids.is_empty();
        std::mem::forget(ids);
        armed
    }
    #[cfg(windows)]
    {
        install_windows_console_handler()
    }
    #[cfg(not(any(unix, windows)))]
    {
        // No signal API here; the engine cannot start on this platform
        // anyway (WinDivert stub fails fast), so the flag is never polled.
        true
    }
}

/// Windows console handler: Ctrl+C, Break, Close, Shutdown all mean stop.
/// Uses the already-workspace-pinned `windows` crate (same pattern as
/// windivert/). Runs on an OS thread — only touches the AtomicBool.
/// Returns true when the handler is armed.
#[cfg(windows)]
fn install_windows_console_handler() -> bool {
    use windows::Win32::Foundation::BOOL;
    use windows::Win32::System::Console::{
        SetConsoleCtrlHandler, CTRL_BREAK_EVENT, CTRL_CLOSE_EVENT, CTRL_C_EVENT,
        CTRL_SHUTDOWN_EVENT,
    };
    unsafe extern "system" fn handler(ctrl_type: u32) -> BOOL {
        match ctrl_type {
            CTRL_C_EVENT | CTRL_BREAK_EVENT | CTRL_CLOSE_EVENT | CTRL_SHUTDOWN_EVENT => {
                STOP.store(true, Ordering::Relaxed);
                true.into()
            }
            _ => false.into(),
        }
    }
    // SAFETY: `handler` is a plain fn item (no captures); the OS only calls
    // it with a console-event code, and it only stores an AtomicBool.
    match unsafe { SetConsoleCtrlHandler(Some(handler), true) } {
        Ok(()) => true,
        Err(e) => {
            out_line(
                "[WARN]",
                &format!("console handler install failed: {:?}", e),
            );
            false
        }
    }
}

// ---------------------------------------------------------------------------
// main
// ---------------------------------------------------------------------------

fn main() {
    let args: Vec<String> = std::env::args().collect();
    let rest = &args[1..];
    match rest {
        [cmd] if cmd == "version" => {
            println!("sni-spoof {}", env!("CARGO_PKG_VERSION"));
        }
        [cmd] if cmd == "help" => {
            usage_stdout();
        }
        [cmd, flag, file] if cmd == "run" && flag == "-c" && !file.trim().is_empty() => {
            run(file);
        }
        // Driverless measurement: no config, no driver, no Admin. The exit
        // code is the answer (0 = a shape traversed), the [SUMMARY] lines are
        // the detail.
        [cmd, tail @ ..] if cmd == "probe" => {
            let code = match probe::parse_args(tail) {
                Ok(args) => probe::run(&args),
                Err(e) => {
                    eprintln!("probe: {e}");
                    usage_stderr();
                    2
                }
            };
            std::process::exit(code);
        }
        _ => {
            usage_stderr();
            std::process::exit(2);
        }
    }
}

fn run(config_path: &str) {
    init_stdout_logging();
    let path = std::path::PathBuf::from(config_path);
    let cfg = match sni_core::config::load(&path) {
        Ok(c) => c,
        Err(e) => {
            out_line(
                "[ERROR]",
                &format!("cannot load config {}: {}", path.display(), e),
            );
            std::process::exit(1);
        }
    };
    if !install_signal_handlers() {
        out_line(
            "[ERROR]",
            "no shutdown signal handler armed; refusing to run",
        );
        std::process::exit(1);
    }
    let stats = Arc::new(Stats::new());
    let mut handle = match EngineHandle::start(cfg, Arc::clone(&stats)) {
        Ok(h) => h,
        Err(e) => {
            out_line("[ERROR]", &format!("start failed: {}", e));
            std::process::exit(1);
        }
    };
    out_line("[INFO]", "engine RUNNING");
    // Armed only after the engine is live, so a stdin that is already at EOF
    // when the process is exec'd can never cut a startup short.
    spawn_stop_listener(Arc::clone(&stats));

    // Stats line for the host (no RPC): `[STATS] {...}` every 200ms.
    // Sleeps in 100ms slices so shutdown stays snappy (<100ms late).
    let ticker = std::thread::Builder::new()
        .name("stats-ticker".into())
        .spawn({
            let stats = Arc::clone(&stats);
            move || {
                let mut slices: u32 = 0;
                while !STOP.load(Ordering::Relaxed) {
                    std::thread::sleep(Duration::from_millis(STATS_TICK_MS));
                    if STOP.load(Ordering::Relaxed) {
                        break;
                    }
                    slices += 1;
                    if slices >= STATS_TICKS_PER_EMIT {
                        slices = 0;
                        match serde_json::to_string(&stats.snapshot()) {
                            Ok(js) => out_line("[STATS]", &js),
                            Err(e) => out_line("[WARN]", &format!("stats serialize failed: {}", e)),
                        }
                    }
                }
            }
        });
    let ticker = match ticker {
        Ok(h) => h,
        Err(e) => {
            out_line("[ERROR]", &format!("stats thread failed: {}", e));
            handle.shutdown();
            std::process::exit(1);
        }
    };

    // Block on the stop flag (100ms poll, no runtime, no busy-spin).
    while !STOP.load(Ordering::Relaxed) {
        std::thread::sleep(Duration::from_millis(100));
    }
    out_line("[WARN]", "shutdown signal received");
    // Ticker exits on the same flag; join it first (existing order:
    // stats stop -> engine shutdown -> stopped line -> exit 0).
    let _ = ticker.join();
    handle.shutdown();
    out_line("[WARN]", "engine stopped");
}

#[cfg(test)]
mod tests {
    use super::{
        handle_stdin_line, is_reset_stats_request, is_stop_request, STATS_INTERVAL_MS,
        STATS_TICKS_PER_EMIT, STATS_TICK_MS,
    };
    use sni_core::stats::Stats;
    use std::sync::Arc;

    #[test]
    fn stats_cadence_is_fast_enough_for_live_traffic() {
        // The host samples GetStats at 4 Hz (250ms). Emitting slower than that
        // makes the live sparkline jump between snapshots; emitting a little
        // faster guarantees every poll sees fresh cumulative counters.
        // black_box keeps the runtime test from tripping clippy's
        // assertions_on_constants lint.
        let interval = std::hint::black_box(STATS_INTERVAL_MS);
        let tick = std::hint::black_box(STATS_TICK_MS);
        let ticks = std::hint::black_box(STATS_TICKS_PER_EMIT);
        assert!(
            interval <= 250,
            "stats cadence is slower than the host poll"
        );
        assert_eq!(
            interval % tick,
            0,
            "cadence must align with the shutdown-friendly sleep slices"
        );
        assert_eq!(ticks * tick as u32, interval as u32);
    }

    #[test]
    fn stop_request_accepts_the_hosts_word_only() {
        // The host writes exactly "stop\n"; CRLF from a Windows pipe and any
        // casing still count as the order.
        for ok in ["stop", "stop\n", "stop\r\n", "  STOP  ", "Stop"] {
            assert!(is_stop_request(ok), "{ok:?} must be a stop request");
        }
        // Anything else must not tear down a working tunnel — a blank line,
        // and words that merely contain the order.
        for no in ["", "\n", "stats", "stopp", "stop it", "unstop"] {
            assert!(!is_stop_request(no), "{no:?} must not be a stop request");
        }
    }

    #[test]
    fn reset_stats_request_accepts_the_hosts_command_only() {
        for ok in [
            "reset-stats",
            "reset-stats\n",
            "reset-stats\r\n",
            "  RESET-STATS  ",
            "Reset-Stats",
        ] {
            assert!(is_reset_stats_request(ok), "{ok:?} must reset stats");
        }
        for no in [
            "",
            "\n",
            "reset",
            "stats",
            "reset-stats-now",
            "reset stats",
            "please reset-stats",
            "stop",
        ] {
            assert!(!is_reset_stats_request(no), "{no:?} must not reset stats");
        }
    }

    #[test]
    fn reset_stats_command_resets_shared_counters_and_logs() {
        let stats = Arc::new(Stats::new());
        stats.increment_active();
        stats.increment_total();
        stats.increment_success();
        stats.increment_failed();
        stats.add_traffic(123, 456);
        stats.record_result("203.0.113.1:443", "example.com", true, "whole");

        let listener_stats = Arc::clone(&stats);
        let mut output = Vec::new();
        assert!(!handle_stdin_line(
            "unrelated\n",
            &listener_stats,
            &mut output
        ));
        assert!(output.is_empty());
        assert_eq!(stats.snapshot().total, 1);

        assert!(!handle_stdin_line(
            " \tReSeT-StAtS \r\n",
            &listener_stats,
            &mut output
        ));
        let snapshot = stats.snapshot();
        assert_eq!(snapshot.active, 0);
        assert_eq!(snapshot.total, 0);
        assert_eq!(snapshot.success, 0);
        assert_eq!(snapshot.failed, 0);
        assert_eq!(snapshot.success_rate, 0.0);
        assert_eq!(snapshot.up_bytes, 0);
        assert_eq!(snapshot.down_bytes, 0);
        assert!(snapshot.methods.is_empty());
        assert_eq!(
            String::from_utf8(output).unwrap(),
            "[INFO] stats counters reset\n"
        );
    }
}
