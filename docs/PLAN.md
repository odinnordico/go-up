# `go-up` Implementation & Release Plan

This document outlines the phased implementation roadmap, verification milestones, and release/packaging strategy for `go-up` (`github.com/odinnordico/go-up`, Go `1.27`).

Each phase must meet its acceptance criteria before the next one starts.

---

## Phase 1: Project Scaffolding, CI & Localization Foundation

**Goal:** Establish the repository, Go module, continuous integration, and embedded bilingual i18n engine.

### Deliverables
- Git repository.
- `main.go` entrypoint wiring `internal/cli` (a minimal stub until Phase 5) and process exit codes (`os.Exit(run())`, so deferred cleanup runs).
- `.github/workflows/ci.yml`: `go test -race ./...`, `go vet ./...`, and static checks on `ubuntu-latest`, `macos-latest`, and `windows-latest`.
- `internal/i18n`:
  - `locales/en.json` and `locales/es-419.json` embedded via `embed.FS` and decoded with `encoding/json/v2` (rejecting duplicate keys and invalid UTF-8).
  - Locale resolver (`--lang` > `GO_UP_LANG` > `LC_ALL` > `LC_MESSAGES` > `LANG` > Windows UI language > `en`).
  - `text/template` formatter and localized confirmation parser (`[y/N]` / `[s/N]`).
  - Parity unit tests guaranteeing identical keys and template placeholders across locales.

### Acceptance Criteria
- CI passes on all three operating systems.
- `go test ./internal/i18n/...` passes with 100% key and placeholder coverage.
- Language detection tests pass for POSIX locales (`es_MX.UTF-8`, `es_AR.UTF-8`, `en_US.UTF-8`, `C`), `GO_UP_LANG`, `--lang`, and the Windows fallback.

---

## Phase 2: Upstream Release Discovery & Local Environment Detection

**Goal:** Accurately query official Go releases and detect how Go is installed locally across Linux, macOS, and Windows.

### Deliverables
- `internal/upstream`:
  - HTTP client for `https://go.dev/dl/?mode=json` (and `&include=all` for targeted `--go-version` queries) decoded via `encoding/json/v2.UnmarshalRead`.
  - Version normalization and comparison on top of the standard `go/version` package.
  - Action resolution (`none`, `install`, `upgrade`, `downgrade`, `replace`, `reinstall`).
  - Artifact selector matching `runtime.GOOS`, the architecture of the machine (`amd64`, `arm64`; `runtime.GOARCH` unless `go-up` runs emulated, where it is the machine's), and installation kind (`archive` vs `installer`).
- `internal/detect`:
  - Read-only detector that runs `go` with `GOTOOLCHAIN=local`.
  - Package and version manager detection per the [detection matrix](DESIGN.md#detection-matrix).
  - macOS `pkgutil --pkg-info org.golang.go` check for `.pkg` detection.
  - Windows MSI detection by `UpgradeCode` (verified against `golang.org/x/build/internal/installer/windowsmsi`).
  - Fresh-install fallback defaults when Go is absent.

### Acceptance Criteria
- Table-driven tests cover the action table, missing OS/arch artifacts, every detection matrix row, and path-segment false positives.

---

## Phase 3: Secure Downloader & Temp Lifecycle

**Goal:** Download release artifacts safely with mandatory integrity verification and guaranteed temporary directory cleanup.

### Deliverables
- `internal/download`:
  - Per-run temp folder (`os.MkdirTemp("", "go-up-*")`) with cleanup on completion, error, and cancellation. `SIGINT`/`SIGTERM` cancel the context through `signal.NotifyContext`, created by the caller (wired in Phase 5); the package documents the pattern and a test sends real signals.
  - HTTPS-only enforcement (initial request + redirects).
  - Streaming download + SHA-256 computation + progress indicator on stderr (suppressed in `--json` mode).
  - Filename validation, size limit, stall timeout, and checksum validation against `go.dev` metadata.

### Acceptance Criteria
- `httptest.Server` tests verify successful downloads, rejection and deletion on SHA-256 mismatch, oversized and stalled bodies, redirect downgrade rejection, and no leftover temp directories.

---

## Phase 4: Installers, Elevation & Post-Install Verification

**Goal:** Implement archive and native OS installer engines, the elevated install step, and post-install verification.

### Deliverables
- `internal/install`:
  - **Archive installer (`.tar.gz`, `.zip`):**
    - `GOROOT` guard.
    - Extraction confined by `os.Root`; links and special files rejected.
    - Staging and backup beside `GOROOT`, swap, rollback, and leftover-backup reporting.
  - **Elevation (Linux/macOS):** hidden `__install` command run through `sudo`, with SHA-256 re-verification (respects `--no-elevate`).
  - **macOS `.pkg`:** GUI via `open -W`; silent via `installer -pkg ... -target /`.
  - **Windows `.msi`:** GUI via `msiexec /i`; silent via `/qn /norestart`; reinstall properties and exit code mapping.
- `internal/verify`:
  - Execute `<targetGOROOT>/bin/go version`.
  - Detect a missing `PATH` entry or shadowing by another `go`, and print localized guidance without editing shell profiles or registry keys.

### Acceptance Criteria
- Tests prove that a failed swap restores the original tree and that a failed rollback keeps the backup.
- Guard, traversal, and link tests fail without writing outside staging.
- Command construction tests verify exact arguments for `sudo`, `installer`, and `msiexec`.

---

## Phase 5: Cobra CLI, JSON Mode & Interactive UX

**Goal:** Assemble the complete CLI interface matching [CLI.md](CLI.md).

### Deliverables
- `internal/cli`:
  - Root `go-up` command + `check`, `version`, and localized `completion` subcommands via `github.com/spf13/cobra`.
  - Localized help, flag descriptions, and parse errors (`en` and `es-419`).
  - Flags and validation rules from [CLI.md](CLI.md#2-flags).
  - Package manager guard, downgrade rule, and non-terminal confirmation failure.
  - JSON output for check, install, version, and errors via `encoding/json/v2.MarshalWrite` and `jsontext.WithIndent`.
  - Exit code mapping (`0`, `1`, `2`).
  - Build metadata with `runtime/debug.ReadBuildInfo` fallback.

### Acceptance Criteria
- CLI integration tests verify `check`, `--json` (stdout is valid JSON only), `--version --json`, global `--lang`/`--help`, `--check` rejecting install-only flags, `--exit-code`, `--lang es-419`, confirmation acceptance and declination, completion output for all four shells, and that no flag bypasses the guard.
- The manual macOS and Windows checks in [DESIGN.md](DESIGN.md#5-testing-strategy) pass.

---

## Phase 6: Packaging & Distribution

**Goal:** Automate end-to-end testing, multi-platform builds, Linux packages, and installer recipes via GitHub Actions and GoReleaser.

### Deliverables
1. **End-to-end CI job:** containerized Linux upgrade/rollback test against a mock `go.dev` server and a real Go `.tar.gz`.
2. **GoReleaser configuration (`.goreleaser.yaml`):**
   - Static builds (`CGO_ENABLED=0`) for `linux`, `darwin`, `windows` (`amd64`, `arm64`) with `ldflags` injecting version/commit/date.
   - Archives: `.tar.gz` (Linux/macOS), `.zip` (Windows) + SHA-256 `checksums.txt`.
   - Linux packages via `nfpm`: `.deb`, `.rpm`, `.apk` installing `go-up` to `/usr/bin/go-up`.
   - Package manager manifests: Homebrew tap, Scoop bucket manifest, and Winget manifest template.
3. **Unsigned native installer recipes (`packaging/`, `.github/workflows/installers.yml` & `release.yml`):**
   - **Built on every push to `main`** (merges included, not pull requests) by `installers.yml`, which publishes nothing, and by `release.yml` for each `v*` tag, which attaches them to the release; `installers.yml` builds the binaries once (a snapshot on `main`) and each installer takes its version from that build.
   - **macOS `.pkg`:** a job on `macos-latest` using `pkgbuild` and `productbuild` to produce unsigned `go-up-<version>-darwin-<arch>.pkg`, whose license pane has the license and the third-party notices; each package is then installed, run and removed on a Mac of its architecture (`macos-latest`, arm64, and `macos-15-intel`), which must refuse the package of the other.
   - **Windows `.msi`:** `.wxs` definition built with msitools' `wixl` (LGPL; no WiX EULA) in a pinned Debian container by a CI job on `ubuntu-latest`, producing unsigned `go-up-<version>-windows-<arch>.msi`; jobs on `windows-latest` (amd64) and `windows-11-arm` (arm64) install, upgrade and remove the package of their architecture; x64 Windows must refuse the `arm64` one.
   - Release notes stating that **no `go-up` artifact is code-signed**, so Gatekeeper or SmartScreen may warn, with extension points for Apple Developer ID and Windows Authenticode secrets.

### Acceptance Criteria
- The end-to-end job passes.
- `goreleaser check` passes and a snapshot release builds every artifact.
- `.deb`, `.rpm`, and `.apk` install `go-up` in clean containers.
- `.pkg` and `.msi` install and uninstall on macOS and Windows test machines.
- A `go install` build reports a version.

---

## Risk Register & Mitigations

| Risk | Impact | Mitigation |
| :--- | :--- | :--- |
| Upstream `go.dev/dl/?mode=json` schema or redirect changes | Broken version discovery/download | Strict schema validation, clear localized error messages, integration test fixtures |
| Wrong `--goroot` or detection result | Loss of unrelated files | `GOROOT` guard: absent, empty, or recognized Go root only |
| Partial extraction or interrupted swap | Broken Go toolchain | SHA-256 pre-check, staging beside `GOROOT`, signals held during swap, backup kept until verified |
| The macOS `.pkg` has no rollback | Broken Go toolchain | State it in the confirmation prompt |
| Overwriting package-managed Go | Package manager conflicts | Detect ownership first; refuse with no bypass |
| `winget` installs look like manual MSI installs | `go-up` upgrades a `winget`-installed Go | Same official MSI; documented behavior |
| macOS `open -W` waits while Installer stays open | `go-up` appears to hang | Tell the user to quit Installer; evaluate `open -n` |
| Unsigned `go-up` artifacts | Friction on macOS/Windows | Document clearly; offer `go install`; keep CI signing-ready |
