# go-up

[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](LICENSE)
[![Go Version](https://img.shields.io/badge/Go-1.27-00ADD8.svg)](go.mod)

**English** | [Español (Latinoamérica)](README.es.md)

> **Project Status:** Foundation in place (Phase 1: project scaffolding, CI configuration, and localization). The Go update and installation functionality is **not implemented yet**. See the [Implementation Plan](docs/PLAN.md), [Technical Design](docs/DESIGN.md), and [CLI Specification](docs/CLI.md).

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

## Planned Installation

### Via Go

```bash
go install github.com/odinnordico/go-up@latest
```

### Prebuilt Binaries & Packages (Planned via GoReleaser)

- **Linux:** `.tar.gz` archives plus `.deb`, `.rpm`, and `.apk` packages (`amd64`, `arm64`).
- **macOS:** `.tar.gz` archives, Homebrew tap, and unsigned `.pkg` installer recipe (`amd64`, `arm64`).
- **Windows:** `.zip` archives, Scoop/Winget manifests, and unsigned `.msi` installer recipe (`amd64`, `arm64`).

> **Note:** No `go-up` artifact is code-signed. macOS Gatekeeper or Windows SmartScreen may warn when you run downloaded binaries or installers.

---

## Usage (Planned CLI)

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

# Print the shell completion script (bash, zsh, fish, powershell)
go-up completion zsh
```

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

For the complete specification, see [docs/CLI.md](docs/CLI.md).

---

## Platform Support Matrix (v1)

| OS | Architectures | Existing Install Detection | Fresh Install Default |
| :--- | :--- | :--- | :--- |
| **Linux** | `amd64`, `arm64` | Archive (`GOROOT`), `apt`, `dnf`, `zypper`, `pacman`, `apk`, `snap`, `brew`, version managers | Archive (`.tar.gz`) to `/usr/local/go` |
| **macOS** | `amd64`, `arm64` | Official `.pkg` (`pkgutil`), Archive, `brew`, `macports`, version managers | Installer (`.pkg`) |
| **Windows** | `amd64`, `arm64` | Official `.msi`, Archive (`.zip`), `scoop`, `chocolatey`, version managers | Installer (`.msi`) |

---

## Documentation

- [Implementation & Release Plan](docs/PLAN.md)
- [Technical Design Document](docs/DESIGN.md)
- [CLI & Localization Specification](docs/CLI.md)

---

## License

Licensed under the [Apache License, Version 2.0](LICENSE).
