components.tar.xz is the single tracked archive embedded by every Server build.

Contents (one shared XZ stream, not nested compressed downloads):
    manifest.json       Schema 3: CLI/P2P versions and raw executable sizes/SHA-256
    client-cli/         Six raw Rust CLI executables (Windows names end in .exe)
    p2p-cli/            Six raw P2P executables with OS/architecture names

Build the Rust CLI on each native OS/architecture runner:
    python3 scripts/build_client.py --output dist

Collect all six executables and their .build.json files in dist, then regenerate the embedded bundle
while retaining existing native P2P binaries:
    go generate ./internal/components

Update P2P from all six verified native build outputs and pack all six Rust CLIs:
    python3 scripts/build_components.py --client-dir dist --p2p-assets build-macos-* build-windows-* build-linux-*

Packing rejects distributions missing any OS/architecture combination. The
Python builder applies strong XZ compression to the solid bundle at build time.
Native build outputs are raw binaries and a version/checksum manifest.

Only agenterm-server needs deployment. Startup validates and atomically extracts
raw executables under components/<bundle-sha256>/, then writes the raw CLI checksum
list and P2P source manifest. No platform archives are generated at startup.
Valid caches are verified and reused. Old frontends retain immutable directories.
The server embeds a Go XZ decoder, independent of installed compression programs.

Distribution packs only the requested OS/architecture/format. The frontend shares
concurrent packing work and caches derived bytes in bounded memory (128 MiB per
component). It does not write derived archives into the raw component directory.
CLI/P2P endpoints offer tar.xz, Unix tar.gz, Windows ZIP, and the raw executable.
Each downloadable filename also supports a .sha256 endpoint. Installers verify
archive downloads and the final executable against its source SHA-256.

macOS/Linux probe tar support and select tar.xz, then tar.gz, then the raw
binary. Windows CMD installers and P2P scripts share internal/cmdfetch. They
probe the system tar.exe for tar.xz and ZIP in order, then use the raw EXE
if neither works. curl.exe downloads the selected payload. certutil.exe and
findstr.exe verify archives before extraction and always verify executables
against the source hash, including cache hits. Verification failures are fatal.

A release with existing CLI binaries can use --client-dir and --download-output.
The Go packer and HTTP download path share the deterministic per-file encoders.
GitHub Release publishes only original executables and version metadata.
HTTP distribution generates archives only on demand. scripts/build_server.py prepares raw sources for local build/deploy
helpers without generating all download formats.

The two Cargo.toml package versions determine component reuse. Bump the relevant
package version to release changes. A bundle with matching versions and verified
artifacts can be reused. SHA-256 validates the downloaded and embedded bytes.
Use scripts/build_server.py or Docker Compose to validate the embedded bundle
against both declared versions before compiling the Server.
