# go-up

[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](LICENSE)
[![Go Version](https://img.shields.io/badge/Go-1.27-00ADD8.svg)](go.mod)

**English** | [Español (Latinoamérica)](README.es.md)

> **Project Status:** The CLI is implemented: `check`, the install and update flow, `version`, and shell completion, in English and Latin American Spanish. Release packaging is in progress and no release has been published yet, so install `go-up` with `go install` for now. See the [Implementation Plan](docs/PLAN.md), [Technical Design](docs/DESIGN.md), and [CLI Specification](docs/CLI.md).

`go-up` is a cross-platform command-line tool written in Go that checks the official Go download feed (`go.dev/dl/?mode=json`), inspects your local Go installation, prompts for confirmation, verifies SHA-256 checksums, and updates (or installs) Go cleanly using the matching local mode—either file/archive extraction or native OS installers.

---

## Features

- **Official Version Discovery:** Queries `https://go.dev/dl/?mode=json` to detect the latest stable Go release (or a specific `--go-version`).
- **Smart Local Detection:**
  - Detects archive-based (`GOROOT`) installations vs. native macOS (`.pkg`) and Windows (`.msi`) installations.
  - Detects package and version managers (`apt`, `dnf`, `zypper`, `pacman`, `apk`, `snap`, `brew`, `macports`, `nix`, `scoop`, `chocolatey`, `mise`, `asdf`, `gvm`, `goenv`, and others), suggests their upgrade command, and **never modifies** what they manage.
  - Supports **fresh installation** when Go is not yet installed.
- **Safe & Clean Execution:**
  - Mandatory SHA-256 checksum verification over HTTPS.
  - Staged extraction with automatic `GOROOT` backup and rollback on archive updates (the macOS `.pkg` installer has no rollback).
  - Never downgrades unless you ask for a version with `--go-version`.
  - Uses `sudo` only for the install step, never for downloads.
  - Never modifies shell profiles (`~/.bashrc`, `~/.zshrc`) or Windows registry `PATH`—prints clear instructions and warns if another `go` binary shadows `PATH`.
  - Deletes temporary downloads, staging folders, and backups before exiting (a backup needed for recovery is kept).
- **Native Installer Modes:** Launches the interactive GUI installer by default on macOS (`.pkg`) and Windows (`.msi`), or runs headlessly with `--silent` / `--unattended`.
- **Bilingual CLI:** Full support for **English (`en`)** and **Latin American Spanish (`es-419`)**, including help text, prompts, and errors.

---

## Installation

### Via Go

```bash
go install github.com/odinnordico/go-up@latest
```

`go-up version` then reports the module version. Its commit and date show as `unknown`: a module downloaded by `go install` carries no version-control data, which the Go toolchain needs to record them. Release binaries carry all three.

### Prebuilt Binaries & Packages

Each release on the [Releases](https://github.com/odinnordico/go-up/releases) page provides, for `amd64` and `arm64`, the files below and a `checksums.txt` with their SHA-256 sums. The archives also contain `LICENSE`, both READMEs, and `THIRD_PARTY_NOTICES.txt` (the licenses of the bundled Go modules).

| Platform | Files | Install |
| :--- | :--- | :--- |
| **Linux** | `go-up_<version>_linux_<arch>.tar.gz`, `.deb`, `.rpm`, `.apk` | `sudo dpkg -i go-up_<version>_linux_amd64.deb`<br>`sudo dnf install ./go-up_<version>_linux_amd64.rpm`<br>`sudo apk add --allow-untrusted go-up_<version>_linux_amd64.apk` |
| **macOS** | `go-up_<version>_darwin_<arch>.tar.gz`, `go-up-<version>-darwin-<arch>.pkg`, Homebrew cask | `brew install --cask odinnordico/tap/go-up`<br>`sudo installer -pkg go-up-<version>-darwin-arm64.pkg -target /` |
| **Windows** | `go-up_<version>_windows_<arch>.zip`, `go-up-<version>-windows-<arch>.msi`, Scoop manifest | `scoop bucket add odinnordico https://github.com/odinnordico/scoop-bucket`<br>`scoop install odinnordico/go-up`<br>`msiexec /i go-up-<version>-windows-amd64.msi /qn` (as an administrator) |

The Linux packages install `go-up` to `/usr/bin/go-up`. The macOS `.pkg` installs it to `/usr/local/bin/go-up`: `arm64` is for Apple silicon and `amd64` for Intel Macs, and each refuses the other kind of Mac. It has no uninstaller; remove it with `sudo rm /usr/local/bin/go-up && sudo pkgutil --forget io.github.odinnordico.go-up` ([details](packaging/macos/README.md)). The Windows `.msi` installs it for all users in `%ProgramFiles%\go-up` and adds that folder to the system `PATH`, so it asks for administrator rights (Windows shows an unknown publisher) and a terminal opened afterwards finds `go-up`. Use the package of your processor: `amd64` for x64 and `arm64` for ARM64 Windows (x64 Windows refuses the `arm64` one). Installing a later version upgrades it. Remove it in Settings → Apps → Installed apps, or with `msiexec /x go-up-<version>-windows-amd64.msi` ([details](packaging/windows/README.md)). The installers are built, installed and removed on a Mac and a Windows machine of each architecture for every change that reaches `main`, and attached to each release. A [Winget manifest template](packaging/winget/README.md) is kept in the repository.

Check a download before you run it:

```bash
sha256sum -c checksums.txt --ignore-missing    # macOS: shasum -a 256 -c checksums.txt --ignore-missing
```

> **Note:** No `go-up` artifact is code-signed, and the Linux packages are not signed:
>
> - **macOS:** Gatekeeper may refuse to run it; remove the quarantine attribute with `xattr -d com.apple.quarantine ./go-up`. For the `.pkg`, choose *Open Anyway* in System Settings → Privacy & Security, or install it with `sudo installer` as above.
> - **Windows:** SmartScreen may warn; choose *More info* → *Run anyway*. The prompt of the `.msi` for administrator rights shows an unknown publisher.
> - **Linux:** `rpm -i` needs `--nosignature`, and `apk add` needs `--allow-untrusted`; `dnf install` and `dpkg -i` accept the packages as they are.
>
> To avoid all of this, build it from source with `go install`.

---

## Usage

```bash
# Check latest Go release, prompt for confirmation, and update/install
go-up

# Check for updates without downloading or installing
go-up --check
go-up check --json --exit-code

# Non-interactive update (skip confirmation)
go-up --yes

# Run macOS .pkg or Windows .msi installer silently
go-up --yes --silent

# Install, update, or downgrade to a specific Go version
go-up --go-version 1.27.5

# Reinstall the current target version
go-up --force

# Force Latin American Spanish output
go-up --lang es-419

# Install Go into a GOROOT of your choice (archive mode)
go-up --goroot "$HOME/go-sdk"

# Print go-up's own version, commit, and commit date
go-up version

# Print the shell completion script (bash, zsh, fish, powershell)
go-up completion zsh
```

`go-up` never changes an installation that a package or version manager owns: it prints the manager's command instead. Without `--yes`, it asks before any change; when it cannot ask (no terminal, or `--json`), it fails with `confirmation_required`.

### Key Flags

| Flag | Description |
| :--- | :--- |
| `-y`, `--yes` | Skip confirmation prompt |
| `-c`, `--check` | Check for updates only |
| `--go-version <ver>` | Target a specific Go version |
| `-m`, `--mode <auto\|archive\|installer>` | Override installation mode |
| `--silent`, `--unattended` | Run `.pkg` / `.msi` installer non-interactively |
| `-f`, `--force` | Reinstall the same version |
| `-l`, `--lang <en\|es\|es-419>` | Set CLI language |
| `--goroot <path>` | Custom `GOROOT` path for archive mode |
| `--json` | Emit structured JSON output |
| `--exit-code` | Exit with code `2` when `--check` finds an update |
| `--no-elevate` | Do not use `sudo` |
| `--version` | Print the `go-up` version |

### Exit Codes

| Code | Meaning |
| :---: | :--- |
| `0` | Success: Go is up to date or was installed or updated, `check` succeeded, or you declined the confirmation. |
| `1` | Error (see the error codes below). |
| `2` | An install or upgrade is available (only with `check` and `--exit-code`). |

```bash
go-up check --exit-code; status=$?   # 0: up to date, 2: update available, 1: error
```

### JSON Output

With `--json`, stdout holds exactly one JSON document and everything else goes to stderr: the check status (`go-up check --json`), the install result (`go-up --yes --json`, with a `status` such as `installed`, `updated`, or `up_to_date`), the version (`go-up version --json`), or, on failure, an error with a stable `code`:

```json
{
  "status": "error",
  "code": "package_manager_managed",
  "message": "Detected Go installed via brew (/opt/homebrew/bin/go). ..."
}
```

For the complete specification, including every field and error code, see [docs/CLI.md](docs/CLI.md).

---

## Platform Support Matrix (v1)

| OS | Architectures | Existing Install Detection | Fresh Install Default |
| :--- | :--- | :--- | :--- |
| **Linux** | `amd64`, `arm64` | Archive (`GOROOT`), `apt`, `dnf`, `zypper`, `pacman`, `apk`, `snap`, `brew`, version managers | Archive (`.tar.gz`) to `/usr/local/go` |
| **macOS** | `amd64`, `arm64` | Official `.pkg` (`pkgutil`), Archive, `brew`, `macports`, version managers | Installer (`.pkg`) |
| **Windows** | `amd64`, `arm64` | Official `.msi`, Archive (`.zip`), `scoop`, `chocolatey`, version managers | Installer (`.msi`) |

`go-up` installs the Go build for the architecture of the machine, not of the `go-up` binary: an `amd64` `go-up` running under Rosetta 2 on Apple silicon, or under x64 emulation on Windows on ARM, installs `arm64` Go. Choose the `go-up` package of your processor, which runs without emulation. `go-up version` reports the architecture the binary was built for, and `go-up check` the one it installs for.

On Windows on ARM, the official Go `.msi` packages of `amd64` and `arm64` have different upgrade codes, so installing one does not replace the other. If you change the architecture of Go, uninstall the Go `.msi` of the other architecture first, or two Go products stay registered. `go-up` does not do it for you.

---

## Documentation

- [Implementation & Release Plan](docs/PLAN.md)
- [Technical Design Document](docs/DESIGN.md)
- [CLI & Localization Specification](docs/CLI.md)

---

## License

Licensed under the [Apache License, Version 2.0](LICENSE).
