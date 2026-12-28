# Rust CLI

The maintained Agenterm client, with a Ratatui / Crossterm interface. Release
builds and the server's embedded client downloads use this Rust implementation.
Networking and shell management use threads, with no asynchronous runtime.

## Build and run

Requires a current stable Rust toolchain (tested with Rust 1.99.1). The CLI
version comes from `Cargo.toml`. Build inside this repository so `build.rs` can
read the shared connection protocol version in `internal/version/client-wire.txt`
and UI translations in `internal/i18n/messages.json`. Dependencies are pinned
in `Cargo.lock`.

```sh
cargo build --release --locked --manifest-path components/agenterm-cli/Cargo.toml
components/agenterm-cli/target/release/agenterm-cli
```

The interactive prompt accepts a full device token, a short-code URL, or a bare
six-character short code when a server is already in `~/.agenterm/servers.json`.
Paste short-code URLs as issued. An address without a scheme uses HTTP.
For HTTPS, include the `https://` prefix.
Existing server history and per-server connection locks are shared.

```sh
components/agenterm-cli/target/release/agenterm-cli -token TOKEN
components/agenterm-cli/target/release/agenterm-cli -token https://SERVER/agenterm/c/ABC123
```

## Protocol links

Ordinary launches automatically register the current user's `agenterm-cli:`
protocol handler. Browser links open the CLI for local authorization:

```text
agenterm-cli://authorize?url=https%3A%2F%2Fexample.com%2Fagenterm%2Fc%2FABC123
```

The CLI displays the destination server and waits for approval before redeeming
the code or connecting. Legacy `connect` links still open in the updated CLI, but
their mode is ignored. Older clients reject the new browser link. The installer
requires CLI 0.22.0 or newer before passing connection credentials. After
upgrading, authorize a persistent connection from the new CLI to refresh the registered handler.
The former GUI's `agenterm:` scheme is not claimed by this terminal client.

The handler keeps a checksum-verified, content-addressed executable under the
user's configuration directory, so deleting the original download or installer
cache does not break browser launch. macOS installs `Agenterm CLI.app`, signs and
registers it with Launch Services, and opens Terminal using a private, one-use
`-link-file` rather than putting the link in shell history. Windows registers
`HKCU\Software\Classes\agenterm-cli`; Linux installs a `Terminal=true` desktop
entry and associates it using `xdg-mime`. Registration failure is reported as a
warning and does not prevent ordinary terminal connections. Protocol launches
skip registration to avoid replacing an active handler.

## Interactive interface

All connection entry points require local authorization. The CLI lists temporary,
persistent, then deny, with temporary selected initially in the terminal menu.
Pass `-connection-mode temporary` or `-connection-mode persistent` to request
a mode explicitly. The user must still approve it locally.

Temporary connections exit when assistance ends or after five idle minutes,
excluding time spent running commands. The one-click installer downloads to
the system temporary directory and removes
its copy when the client exits. Temporary connections stream output in memory
and support terminal access. Persistent authorization installs a reusable copy
for browser links. The interactive interface
is the default when both stdin and stdout are terminals; `-plain` or redirected
input/output selects plain output. Ctrl+C disconnects and stops owned shells.

`AGENTERM_LANG=zh-CN` selects Chinese (`LANG` / `LC_ALL` are also recognized).
Authorization text and connection menus share translations with the server. The TUI
has a header, dividers, input form, connection mode and server history
selectors, status colors, command counter and latency footer. It adapts to window
size. The terminal palette is built from [theme.json](../../internal/theme/theme.json).
`NO_COLOR` and `TERM=dumb` disable colors while retaining visible menu and
text-selection highlights.

Commands and output appear in a bounded 10 MiB log with timestamps, spacing,
wrapping and initial multiline folding. Click a folded block to expand/collapse;
use arrows, PageUp/PageDown, Home/End or the mouse wheel to scroll. Drag to select
and copy, including across wrapped lines; dragging beyond the log scrolls the
selection. Esc clears the selection, Ctrl+C retries copying while a selection is
active, otherwise it disconnects and returns to the connection form. On that
form Ctrl+C clears the token first, then quits. On Windows, use Ctrl+V,
Ctrl+Shift+V, or Shift+Insert to paste into the connection form. Ctrl+A selects
the input so Ctrl+C can copy it. Ctrl+Shift+C and Ctrl+Insert also copy selected
text. Clipboard writes use platform
commands locally and OSC 52 over SSH (including tmux/screen). Plain mode retains
natural terminal scrollback and command completion footers.

## Implemented

- Current token formats: packed hostname, IPv4/IPv6, custom prefixes and ports,
  public device identifiers; invitation and short-code redemption.
- Authenticated WS/WSS with version/API negotiation, heartbeat responses, resume
  credentials, and bounded reconnect backoff. Ordinary transport loss preserves
  shells and cached output; permanent rejection and explicit exit stop them.
- `execute`, `read`, `list`, and `control`: persistent environment/cwd, anonymous
  command retention after wait expiry, interactive input, Unix interrupt/EOF,
  output pagination, pinned command IDs, and exit codes.
- Ten live shells, 1 MiB of retained UTF-8 output per shell, ten closed records
  retained for up to thirty minutes. Canceling an API waiter does not kill the
  accepted command. Concurrent network requests are bounded.
- Unix PTYs and Windows pipes with a kill-on-close Job Object. Windows defaults
  to a persistent Command Prompt that runs UTF-8 batch scripts. Available
  PowerShell installations can be selected with `setup.shell` set to `powershell`. See [terminal sessions](../../docs/mcp-tools.md#terminal-sessions).
- P2P file transfers through the server's `p2p_transfer_start` tool. The client
  runs the verified native helper in the foreground and stops it when the
  WebSocket connection ends.
  Windows installation and P2P use CMD, curl.exe, certutil.exe and findstr.exe.
  Both probe the system tar.exe for tar.gz support and download the EXE
  directly when extraction is unavailable. Each archive
  is verified before extraction and the EXE is verified before use.
  The optional PowerShell one-liner starts the same installer. The CMD
  invitation and P2P transfers work without PowerShell.

## Networking and portability

The client uses Rust HTTP/WebSocket framing (`httparse` / `tungstenite`)
and uses **platform TLS** through `native-tls`: Security.framework on macOS,
Schannel on Windows, dynamically linked OpenSSL on Linux. It does not use
URLSession or WinHTTP. Certificate and hostname validation stay enabled.

macOS and Windows use system components. Linux builds require OpenSSL development
headers and `pkg-config` (e.g. `libssl-dev pkg-config` on Debian/Ubuntu); the target
machine needs the matching OpenSSL shared libraries. This is not a fully static,
dependency-free Linux executable. Build Linux binaries on the intended baseline
distribution. A Linux/macOS/Windows artifact is built separately for each CPU.

The historical plain-client Linux builds require glibc 2.34 or newer, OpenSSL 3, and
`libgcc_s.so.1`. The Windows x64 build statically links the MSVC CRT and imports
only Windows system DLLs; it does not require a separate VC runtime DLL.

`AGENTERM_CA_FILE=/path/to/ca.pem` adds an explicit private CA without changing
the system trust store. `AGENTERM_POWERSHELL` can select a PowerShell executable
on Windows. Unix supports sh/bash/zsh and otherwise uses `/bin/sh`.

Not yet supported: elevation/relaunch, proxy configuration,
fish integration, or Windows legacy-code-page output decoding. Session behavior
has dedicated tests.
Errors currently use English where there is no ported localized message.

## Verification

```sh
cargo fmt --check --manifest-path components/agenterm-cli/Cargo.toml
cargo clippy --locked --manifest-path components/agenterm-cli/Cargo.toml --all-targets -- -D warnings
cargo test --locked --manifest-path components/agenterm-cli/Cargo.toml
AGENTERM_LANG=en cargo test --locked --manifest-path components/agenterm-cli/Cargo.toml tui::tests
AGENTERM_LANG=zh-CN cargo test --locked --manifest-path components/agenterm-cli/Cargo.toml tui::tests
cargo build --release --locked --manifest-path components/agenterm-cli/Cargo.toml

# Real Go token encoder + HTTP/WebSocket/TLS server fixtures.
AGENTERM_RUST_CLI="$PWD/components/agenterm-cli/target/release/agenterm-cli" \
  go test -v ./components/agenterm-cli/tests

# Full isolated Go server/runtime + official MCP SDK + Rust client.
go build -trimpath -gcflags=all=-l -ldflags='-s -w' \
  -o components/agenterm-cli/target/agenterm-server ./cmd/agenterm-server
AGENTERM_RUST_CLI="$PWD/components/agenterm-cli/target/release/agenterm-cli" \
AGENTERM_GO_SERVER="$PWD/components/agenterm-cli/target/agenterm-server" \
  go test -v ./components/agenterm-cli/tests

python3 components/agenterm-cli/measure.py

# macOS only, opt-in: registers the real handler and opens a Terminal window.
AGENTERM_RUST_CLI="$PWD/components/agenterm-cli/target/release/agenterm-cli" \
AGENTERM_TEST_NATIVE_LINK=1 \
  go test -v ./components/agenterm-cli/tests -run '^TestRustNativeMacProtocolLaunch$'
```

The tests use local servers, a temporary home, and an explicitly trusted temporary
certificate. On macOS/Linux, PTY integration tests exercise actual authorization,
connection, latency, log folding, mouse selection / OSC 52, reconnect, disconnect,
reuse of redeemed invitations, and protocol-link connection modes over WS/WSS.
They do not modify the system clipboard or OS protocol registration; child
processes set `AGENTERM_SKIP_LINK_REGISTRATION=1` to keep those tests isolated.
One hundred reference screens cover English/Chinese, five terminal widths, and
ten UI states, checked against committed screen snapshots. The full-server test owns a
uniquely named instance and stops it on cleanup. No production server or system
certificate-store changes are involved.

The initial prototype passed the integration suite on macOS ARM64 and, under
Rosetta, macOS x86-64. It also passed unit and HTTP/WebSocket/TLS tests on Windows
10 x64, and unit/fixture/full runtime-MCP tests in local Linux Docker (x64 through
QEMU, ARM64 directly). `verification.json` records those historical artifacts;
their sizes and hashes do not describe subsequent source revisions.

The Ratatui rewrite passed native unit, PTY, protocol and full-runtime/MCP tests
on macOS ARM64, plus unit tests on macOS x86-64 through Rosetta. Its Windows x64
release and test executables were cross-compiled; Windows runtime tests have not
been rerun for this rewrite. Linux runtime tests for the TUI remain unverified
because the local Docker daemon was unavailable.

The reviewed source adds regression coverage for idle expiry across reconnects
and Windows descendant cleanup after shell exit. The revised source passed
macOS and Linux unit/runtime tests; the new Windows regression was cross-compiled
but has not yet been rerun on a Windows machine. Synchronous DNS/TLS calls use
OS/socket timeouts: cancellation stops further handshake work when they return,
but cannot interrupt every underlying blocking call immediately.

## Release builds

Native runners build each of the six OS/architecture combinations with:

```sh
python3 scripts/build_client.py --output dist
```

The script preserves the public `agenterm-client-cli-<platform>-<arch>` filenames
used by installers. Linux downloads require the OpenSSL and glibc versions of
the build distribution (currently Ubuntu 24.04 in the release workflow). Windows
builds statically link the CRT. Collect all six executables and their accompanying
`.build.json` version and checksum files before packing:

```sh
python3 scripts/build_components.py --client-dir dist
```

This rebuilds the tracked server bundle while retaining its native P2P binaries.
Pass `--p2p-assets` to replace those as well.

Bump the CLI package version when shipping CLI changes. A Server release reuses
the previous Rust CLI when its version matches `Cargo.toml` and the verified
files are available. Server releases and CLI releases keep their own version
numbers. The Server distributes the embedded CLI under `/downloads/v<cli-version>/`.

## Local cross builds

On this ARM64 Mac, Windows can be linked entirely locally with Rust's bundled
LLD linker and existing x64 MSVC CRT/Windows SDK `.lib` files. The SDK files
belong in an ignored build directory, not source control:

```sh
rustup target add x86_64-pc-windows-msvc
python3 components/agenterm-cli/build_windows.py \
  --sdk-lib components/agenterm-cli/target/cross/windows-sdk --tests
```

The SDK directory must contain the combined libraries from MSVC `lib/x64`,
Windows SDK `ucrt/x64`, and SDK `um/x64`. The executable is written to
`target/cross/windows-amd64/agenterm-cli.exe`. The Windows test machine only
needs the compiled executables to run tests, not a Rust installation.

Linux builds and runtime tests use an ARM64 Docker image with an x64 cross
compiler, both OpenSSL development packages, a target glibc sysroot, and QEMU:

```sh
cargo fetch --locked --manifest-path components/agenterm-cli/Cargo.toml
python3 components/agenterm-cli/build_linux.py --build-image --test
```

The helper shares the local Cargo registry cache and builds offline. It writes
`target/cross/linux-arm64/agenterm-cli` and `target/cross/linux-amd64/agenterm-cli`.
Subsequent runs can omit `--build-image`; `--arch arm64` or `--arch amd64`
selects one architecture. All paths above are relative to `components/agenterm-cli`
unless the full repository path is shown. Build products and SDKs are ignored.
