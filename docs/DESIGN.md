# `go-up` Technical Design Document

**Module:** `github.com/odinnordico/go-up`  
**Go Version:** `1.27`  
**License:** Apache-2.0  
**Target Platforms (v1):** Linux, macOS (`darwin`), Windows (`amd64`, `arm64`)  
**Supported Languages:** English (`en`), Latin American Spanish (`es-419`, formal register)

---

## 1. Overview & Goals

`go-up` is a self-contained CLI tool written in Go 1.27 that checks the official Go download feed, inspects the local Go installation (or absence of one), confirms the change with the user, verifies artifact integrity via SHA-256, and performs either a file-based upgrade/install or a native OS installer upgrade/install.

### Core Design Principles

1. **Safety first:** Mandatory SHA-256 verification against `go.dev` metadata, HTTPS-only downloads, path traversal guards, a guard on the target `GOROOT`, and backup and rollback on archive updates. `go-up`'s rollback applies to archive mode only; native installers manage their own files. Windows Installer rolls back a failed `.msi`, but the official `.pkg` removes `/usr/local/go` before installing and cannot restore it.
2. **Never override package-managed Go:** If the active Go, or the target `GOROOT`, belongs to a package manager or version manager (`apt`, `brew`, `snap`, `scoop`, `chocolatey`, `mise`, `asdf`, etc.), `go-up` prints that manager's command and exits. No flag bypasses this.
3. **No temporary leftovers:** Downloads, staging folders, and rollback backups are deleted before `go-up` exits. Exceptions: a backup that may be the only intact copy of Go, and an installer file that a running native installer may still be reading, are kept and their paths are printed.
4. **Never mutate shell profiles:** `go-up` does not edit `~/.bashrc`, `~/.zshrc`, or Windows registry `PATH`. If `go` is missing from `PATH` or shadowed, `go-up` prints clear instructions.
5. **Minimal dependency surface:** Uses `github.com/spf13/cobra` for CLI ergonomics, the Go 1.27 standard library (including `encoding/json/v2`, `encoding/json/jsontext`, `go/version`, and `os.Root`) for core logic, and `golang.org/x/...` only where OS integration requires it (`x/sys`, `x/term`).
6. **Full bilingual support:** Every user-facing string written by `go-up` (help text, prompts, progress, warnings, and errors) is localized in English (`en`) and formal Latin American Spanish (`es-419`). Error details produced by the OS or external tools are shown verbatim under a localized message.

---

## 2. High-Level Architecture

### Package Layout

```text
.
├── main.go                     # Entrypoint (executes internal/cli and maps exit codes)
├── notices_test.go             # Keeps THIRD_PARTY_NOTICES.txt in step with the linked modules
├── go.mod                      # module github.com/odinnordico/go-up, go 1.27
├── LICENSE                     # Apache-2.0
├── THIRD_PARTY_NOTICES.txt     # Licenses of the modules in the binaries, shipped with every release
├── README.md
├── README.es.md
├── .goreleaser.yaml            # Release builds, archives, checksums, nfpm packages, Homebrew cask, Scoop
├── .github/workflows/
│   ├── ci.yml                  # Format, modules, vet, lint, tests, cross-compilation, GoReleaser snapshot, end-to-end test
│   ├── installers.yml          # On every push to main and for each release: binaries, macOS .pkg and Windows .msi, each installed and removed on a runner of its architecture; publishes nothing
│   └── release.yml             # On v* tags, after ci and installers: GoReleaser, which publishes the archives, packages and installers
├── docs/
│   ├── PLAN.md
│   ├── DESIGN.md
│   └── CLI.md
├── packaging/                  # check-packaged.sh and the recipes of the unsigned installers
│   ├── macos/                  # build-pkg.sh and distribution.xml: the .pkg
│   ├── windows/                # build-msi.sh, go-up.wxs, a Dockerfile (wixl) and test-msi.ps1: the .msi
│   └── winget/                 # Winget manifest template
├── e2e/                        # Containerized end-to-end test (build tag e2e)
│   └── mockgodev/              # Stand-in for go.dev and dl.google.com
└── internal/
    ├── cli/                    # Cobra commands, flags, prompt UI, JSON output
    ├── i18n/                   # Embedded JSON locales (en, es-419) & lookup helpers
    │   └── locales/
    │       ├── en.json
    │       └── es-419.json
    ├── upstream/               # go.dev JSON feed client, version comparison, file selector
    ├── detect/                 # Local Go & package-manager detector (OS-specific)
    ├── download/               # HTTPS streaming downloader, SHA-256 verifier, temp cleanup
    ├── install/                # Archive & native installer runners + elevation helpers
    ├── gotool/                 # Shared helpers: SHA-256 hex, `go version` parsing, go's environment, target-OS paths
    └── verify/                 # Post-install `go version` & PATH shadowing checks
```

### End-to-End Execution Flow

```mermaid
flowchart TD
    Start["Start go-up"] --> Locale["Resolve locale (en / es-419), then parse and validate flags"]
    Locale --> Detect["Inspect local Go installation (PATH, GOROOT, OS receipts, package managers) and the GOROOT given with --goroot"]
    Detect --> Owned{"Owned by a package or version manager?"}
    Owned -- "No" --> Guard["GOROOT guard and mode selection"]
    Guard -- "Refused" --> ExitErr["Report & exit 1"]
    Guard -- "Passed" --> Upstream["Fetch release metadata from go.dev/dl/?mode=json"]
    Owned -- "Yes" --> Upstream
    Upstream --> Resolve["Resolve target version, action, GOROOT and artifact"]
    Resolve --> CheckOnly{"check?"}
    CheckOnly -- "Yes" --> PrintCheck["Output status (text or --json) & exit"]
    CheckOnly -- "No" --> Needed{"Action required?"}
    Needed -- "No" --> ExitOK["Report up to date & exit 0"]
    Needed -- "Yes" --> PkgMgr{"Managed?"}
    PkgMgr -- "Yes" --> WarnPkg["Print the manager's command & exit 1"]
    PkgMgr -- "No" --> Preflight["Preflight: leftover backups, permissions"]
    Preflight -- "Failed" --> ExitErr
    Preflight -- "Passed" --> Confirm{"Confirm with user (unless --yes)"}
    Confirm -- "Declined" --> ExitCancel["Cancel & exit 0"]
    Confirm -- "Cannot prompt" --> ExitErr
    Confirm -- "Confirmed" --> Download["Create temp dir, download over HTTPS, verify SHA-256"]
    Download --> Install["Install (only this step is elevated, if required)"]
    Install --> Verify["Verify installed go & check PATH shadowing (unprivileged)"]
    Verify --> Cleanup["Remove temp files"]
    Cleanup --> Done["Exit 0"]
```

Everything that needs no network comes first: detection, then, unless a manager owns Go, the `GOROOT` guard (§3.5.B) and the choice of the mode, so that a target the installation would refuse fails before go.dev is queried. `check` runs the guard too, on the `GOROOT` given with `--goroot`, and fails as the installation would. A managed Go is reported by `check` and refused by the installation once the action is known.

---

## 3. Component Design

### 3.1 `internal/i18n` (Localization)

#### Language Resolution Order

1. `--lang` CLI flag (`en`, `es`, `es-419`)
2. `GO_UP_LANG` environment variable
3. `LC_ALL` environment variable
4. `LC_MESSAGES` environment variable
5. `LANG` environment variable
6. Windows only: the user's preferred UI language (`windows.GetUserPreferredUILanguages`), since Windows does not normally set the variables above
7. Default fallback: `en`

Normalization rules:
- Values starting with `es` (e.g., `es`, `es-419`, `es_MX.UTF-8`, `es_CO`, `es_AR`) resolve to `es-419`.
- Values starting with `en`, and `C` / `POSIX`, resolve to `en`.
- Empty variables are skipped.
- Unknown values when explicitly passed to `--lang` return a validation error; unknown environment values fall back silently to `en`.

#### Catalog & Embedding

- Catalogs live in `internal/i18n/locales/en.json` and `internal/i18n/locales/es-419.json`, are embedded into the binary via `//go:embed locales/*.json`, and are decoded using `encoding/json/v2.UnmarshalRead` (automatically catching duplicate keys or invalid UTF-8 in translation files).
- Flat dotted keys (e.g., `"prompt.confirm_update"`, `"error.checksum_mismatch"`) with `text/template` interpolation (`{{.Version}}`, `{{.Path}}`) and `Option("missingkey=error")`.
- Unit tests verify **100% key parity** and placeholder parity between `en.json` and `es-419.json` on every test run.
- Localized confirmation parser accepts:
  - `en`: `y`, `yes` (affirmative); `n`, `no`, empty input (negative, default `N`).
  - `es-419`: `s`, `si`, `sí`, `y`, `yes` (affirmative); `n`, `no`, empty input (negative, default `N`).
- Tone for `es-419`: Formal Latin American Spanish (*usted*, e.g., *"¿Desea continuar? [s/N]"*, *"Descargando..."*, *"Archivo temporal eliminado"*), avoiding Spain-specific terms (*fichero*, *vosotros*).

#### Cobra Localization

Cobra and `pflag` ship English strings, so:
- The locale is resolved from the raw arguments and environment **before** the command tree is built.
- `go-up` defines its own `help` and `completion` commands and `--help` / `--version` flags, replacing Cobra's defaults. `completion` writes `bash`, `zsh`, `fish`, or `powershell` scripts with Cobra's generators.
- Flag parsing and argument errors are mapped to localized messages (`SetFlagErrorFunc`, custom `Args` validators).

---

### 3.2 `internal/upstream` (Official Go Release Discovery)

#### Endpoints & Decoding

- **Default (latest stable):** `https://go.dev/dl/?mode=json`
- **Targeted (`--go-version` specified):** Checks `https://go.dev/dl/?mode=json` first; if the requested version is archived or a pre-release (`rc`/`beta`), queries `https://go.dev/dl/?mode=json&include=all`.
- **JSON decoding:** Uses `encoding/json/v2.UnmarshalRead` directly from `resp.Body` (strictly rejecting duplicate object keys and invalid UTF-8, with case-sensitive struct field matching). Note that `encoding/json/v2` is enabled by default in Go 1.27 (`JSONv2: true`), so builds must not disable it with `GOEXPERIMENT=nojsonv2`.

#### Data Model

```go
type Release struct {
    Version string `json:"version"` // e.g., "go1.27.5"
    Stable  bool   `json:"stable"`
    Files   []File `json:"files"`
}

type File struct {
    Filename string `json:"filename"`
    OS       string `json:"os"`      // "linux", "darwin", "windows"
    Arch     string `json:"arch"`    // "amd64", "arm64"
    Version  string `json:"version"`
    SHA256   string `json:"sha256"`
    Size     int64  `json:"size"`
    Kind     string `json:"kind"`    // "archive", "installer", "source"
}
```

#### Version Parsing & Comparison

Uses the standard `go/version` package (`IsValid`, `Compare`, `Lang`); no custom parser. Both user input and feed values are normalized first:

- Add the `go` prefix when missing (`1.27.5` becomes `go1.27.5`).
- Append `.0` to a bare language version, detected with `version.Lang(v) == v` (`go1.27` becomes `go1.27.0`). Without this, `go/version` sorts `go1.27` below `go1.27rc1`. Feed entries are matched after the same normalization, because releases before Go 1.21 are published as `go1.20`.
- A version that is invalid, or is a development build (contains `devel`), is **unrecognized**.

#### Action Resolution

| Installed vs. target | Without `--go-version` | With `--go-version` |
| :--- | :--- | :--- |
| Not installed | `install` | `install` |
| Older | `upgrade` | `upgrade` |
| Equal | `none` (`reinstall` with `--force`) | `none` (`reinstall` with `--force`) |
| Newer | `none` (reported as up to date) | `downgrade` |
| Unrecognized | `none` (reported, not replaced) | `replace` (the prompt shows the current unrecognized version) |

#### Target Artifact Selection

- Download URL: `https://go.dev/dl/<file.Filename>`.
- Filter `Files` by `OS == runtime.GOOS`, `Arch ==` the architecture of the machine, and `Kind == desiredKind` (`"archive"` or `"installer"`). The architecture is `runtime.GOARCH` except when `go-up` runs emulated, where it is the machine's, so that it installs Go for the machine: `arm64` for an `amd64` build under Rosetta 2 (`sysctl.proc_translated` is `1`) and under x64 emulation on Windows on ARM (`IsWow64Process2` reports an ARM64 native machine). When the platform cannot say (macOS before 11, Windows before 10 1709, an error), or on Linux, where `go-up` does not look for emulation, it is `runtime.GOARCH`. The architecture of an installed Go is not compared: a later version, or `--force`, replaces it with a Go for the machine. On Windows on ARM, the official Go `.msi` packages of `amd64` and `arm64` have different upgrade codes, so installing one does not replace the other; the Go `.msi` of the other architecture has to be uninstalled first, or two Go products stay registered. `go-up` does not do that, and this is documented only.
- `Filename` must be a plain base name; anything containing a path separator or `..` is rejected.
- Note: Linux has `"archive"` (`.tar.gz`) only; requesting `--mode=installer` on Linux produces a localized error explaining that official Go releases for Linux are archive-only.

---

### 3.3 `internal/detect` (Local Installation & Mode Detection)

Detection runs read-only probes in a strict order to determine:
1. Whether Go is currently installed (`Installed bool`).
2. Active `go` path (first on `PATH`) and resolved symlink target. If there is none, the default location is checked (`/usr/local/go`, `%ProgramFiles%\Go`).
3. Resolved `GOROOT`: the parent of the resolved binary's `bin` directory, or `go env GOROOT` for a managed install (a shim's location says nothing about `GOROOT`). A conflicting `GOROOT` environment variable produces a warning.
4. Installed version: first line of `<GOROOT>/VERSION` (the file has further lines), or `go version`.
5. Installation ownership / mode (`Mode`, `ManagerName`, `SuggestedUpgradeCmd`).

Every `go` invocation sets `GOTOOLCHAIN=local` and removes `GOROOT` from the child environment. Otherwise a `go.mod` in the working directory can switch, or download, another toolchain, which is neither read-only nor the installed version. When `go-up` runs as root on Unix, every `go` it runs, here and in `internal/verify` and the installation, gets instead exactly the privileged step's environment (`GOTOOLCHAIN=local GOENV=off PATH=/usr/bin:/bin`, §3.5.A), so that `go` writes nothing as root in the user's home, which `sudo -E` and macOS's `sudo` keep in `HOME`. `internal/cli` builds that environment once and gives it to `detect.New` and `verify.New`; detection itself still reads the real environment (`PATH`, `GOROOT`, `HOME` and the managers' variables). The ownership queries (`dpkg -S`, `rpm -qf`, `pacman -Qo`, `apk info --who-owns`, `pkgutil --pkg-info`) inherit the environment; they only read.

#### Detection Matrix

Rows are evaluated top to bottom. Path rules are tested against both the `PATH` entry and its resolved target, because `snap` and `mise` shims are symlinks to the manager's own binary. Paths are matched by **whole path segments**, never by substring (`/home/promise/go` must not match `mise`). Windows paths are matched case-insensitively.

| Platform | Signal Checked | Detected Owner | Suggested command |
| :--- | :--- | :--- | :--- |
| **All** | `mise/installs`, `mise/shims`, `.rtx` | `mise` | `mise use -g go@<version>` |
| **All** | `.asdf` | `asdf` | `asdf install golang <version> && asdf set -u golang <version>` (`asdf set` requires asdf 0.16 or later) |
| **All** | `.gvm` | `gvm` | `gvm install go<version>`, then `gvm use go<version> --default` |
| **All** | `.goenv` | `goenv` | `goenv install <version> && goenv global <version>` |
| **All** | `.go/current` or `.go/go<version>` | `goup` (owenthereal) | `goup install <version>` |
| **All** | Under `<home>/sdk/go<version>` (e.g., `~/sdk/go1.27.5`) or `<home>/sdk/gotip`; a bare `<home>/sdk/go` is a manual extraction and is not matched | `golang.org/dl` | `go install golang.org/dl/go<version>@latest && go<version> download` |
| **Linux, macOS** | Under `/nix/store/` | Nix | Update through the Nix configuration |
| **Linux** | `/snap/bin/go`, or inside `/snap/go/` | `snap` | `sudo snap refresh go --classic` |
| **Linux** | Binary inside a `.linuxbrew` directory (`/home/linuxbrew/.linuxbrew/` or `~/.linuxbrew/`) | `brew` | `brew upgrade go`; none for a versioned formula (`go@<version>`) |
| **Linux** | `dpkg -S <resolved-go>` succeeds | `apt` / `dpkg` | `sudo apt update && sudo apt install --only-upgrade golang-go` |
| **Linux** | `rpm -qf <resolved-go>` succeeds | `dnf` or `zypper` | `sudo dnf upgrade golang`, or `sudo zypper update go` when `zypper` is present |
| **Linux** | `pacman -Qo <resolved-go>` succeeds | `pacman` | `sudo pacman -Syu go` |
| **Linux** | `apk info --who-owns <resolved-go>` succeeds | `apk` | `sudo apk upgrade go` |
| **macOS** | Binary inside `/opt/homebrew/`, `/usr/local/Cellar/go` or `/usr/local/opt/go`, or the versioned formulae `go@<version>` in the same two directories | `brew` | `brew upgrade go`; none for a versioned formula (`go@<version>`), which that command does not update |
| **macOS** | Binary inside `/opt/local/` | `macports` | `sudo port upgrade go` |
| **Windows** | Path contains `\scoop\apps\go` or `\scoop\shims` | `scoop` | `scoop update go` |
| **Windows** | `%ProgramData%\chocolatey\lib\golang` exists (for a `--goroot` target, only when it is `%ProgramFiles%\Go`, where the package's `.msi` installs Go), or binary under `%ProgramData%\chocolatey\` | `chocolatey` | `choco upgrade golang` |

If no manager matches:

| Platform | Signal Checked | Mode |
| :--- | :--- | :--- |
| **macOS** | `pkgutil --pkg-info org.golang.go` succeeds & `GOROOT == /usr/local/go` | `installer` (`.pkg`) |
| **Windows** | Official MSI product found by `UpgradeCode`, with an install location equal to `GOROOT` | `installer` (`.msi`) |
| **Any** | Standalone `<GOROOT>` with a `VERSION` file | `archive` |
| **Any** | No `go` on `PATH` and no standalone `GOROOT` at the default location | `not_installed` |

**Notes:**
- **Package manager guard:** Applies to the active Go and to the target `GOROOT` (including one given with `--goroot`). The user must remove the managed Go before `go-up` will install anything. `check` still reports status.
- **`--goroot` target:** `detect.Inspect` applies the path rules to the directory, but asks the package databases (`dpkg -S`, `rpm -qf`, `pacman -Qo`, `apk info --who-owns`) about `<GOROOT>/bin/go` alone, and only when a Go is installed there: a directory such as `/opt` or `/usr/local` belongs to the filesystem package whatever it holds.
- **MSI detection:** Uses `MsiEnumRelatedProductsW` with the official `UpgradeCode`: `{22ea7650-4ac6-4001-bf29-f4b8775db1c0}` (amd64) or `{21ade9a3-3fdd-4ba6-bea6-c85abadc9488}` (arm64), as defined in `golang.org/x/build/internal/installer/windowsmsi` (both GUIDs were checked against that source in Phase 2). The `HKCU\Software\GoProgrammingLanguage` key is per user and is not used. Both codes are queried whatever the architecture of `go-up`, so a Go installed under emulation is still recognized.
- **`winget`:** `winget install GoLang.Go` runs the official `.msi` and cannot be reliably told apart from a manual MSI install, so it is treated as `installer` (`.msi`).

#### Mode Selection

- Fresh install defaults: Linux `archive` into `/usr/local/go`; macOS `installer` (`.pkg`); Windows `installer` (`.msi`).
- Existing install: the detected mode.
- `--goroot` selects `archive` under `--mode=auto`; combined with `--mode=installer` it is an error.
- `--mode=archive` on a `GOROOT` owned by the official `.pkg` / `.msi` is an error, because the installer's records would no longer match the files.
- `--mode=installer` installs to the installer's own location. If the current archive install is elsewhere, `go-up` warns that it remains and may come first on `PATH`, and inspects the installer's location (`detect.Inspect`): the action, the status and `previous_version` are those of the Go there (`installed` when there is none), and a Go that a manager owns there is `package_manager_managed`.
- `--mode=installer` is unavailable on Linux.

---

### 3.4 `internal/download` (Download, Integrity & Temp Lifecycle)

1. **Workspace isolation:** Creates a unique temp directory per run, `os.MkdirTemp("", "go-up-*")`, used for downloads only. Its path is made absolute, so a relative `TMPDIR` cannot make it depend on the working directory.
2. **Guaranteed cleanup:** Deletes the temp directory on completion, cancellation, error, or `SIGINT` / `SIGTERM` / `SIGHUP` (`SIGHUP` on Unix only; except during a native installer, see 3.5). Signals cancel a context (`signal.NotifyContext`) so that deferred cleanup runs, and `main` exits with the code returned by `run()`. The package does not wrap `signal.NotifyContext`: the caller creates the context, releases the handler after the first signal (`go func() { <-ctx.Done(); stop() }()`) so that a second Ctrl-C is not swallowed during cleanup, and defers `Workspace.Close`. When a native installer that go-up stopped waiting for may still read the artifact (`install.NativeResult.KeepArtifact`), the caller calls `Workspace.Keep`, which returns the directory's path to print; the deferred `Close` then removes nothing. `Close` stays safe to call more than once; the methods are not safe for concurrent use. A cancelled `Download` removes its partial file and returns an error wrapping `context.Canceled`, which the CLI maps to `interrupted`. A failure of the local disk wraps none of the package's sentinels, and the CLI maps it to `filesystem_error`.
3. **Transport security:**
   - Enforces `https://` on the initial URL and on every HTTP redirect (`CheckRedirect`).
   - Uses `TLSHandshakeTimeout` (10 s), `ResponseHeaderTimeout` (30 s), and a stall timeout (30 s by default) that aborts the transfer when no byte arrives for that long. The stall timer starts with the request, so it also covers connecting and waiting for headers, where `ResponseHeaderTimeout` also applies and a longer stall timeout does not extend it. It measures waiting for the network only: it is stopped while the chunk is written to disk and while the progress hook runs, and restarted afterwards, so a slow disk is not a stall. A read that returns no data does not restart it. There is no overall timeout, which would cut off large downloads on slow links. Respects `HTTP_PROXY` / `HTTPS_PROXY`.
   - Allows at most 10 requests per download: the original one and 9 followed redirects. A URL that carries credentials (`user:password@host`) is refused, as the first URL and as a redirect target, and errors never repeat the credentials. Sends `Accept-Encoding: identity`, because otherwise the transport decompresses gzip transparently and the verified bytes would not be the published ones. Only a `200` answer is accepted (not `206` or `304`).
4. **Streaming & Checksum:**
   - Streams the download to `<tmpDir>/<filename>` while feeding `sha256.New()` via `io.MultiWriter`. The file is created with `O_EXCL` and mode `0600`; an existing file is never replaced.
   - Refuses before reading the body when the server announces a `Content-Length` other than `Size`. Reads at most `Size + 1` bytes, then verifies the byte count and the exact lowercase hex SHA-256 digest against upstream metadata.
   - On any failure (mismatch, oversized or short body, stall, cancellation, write error): immediately closes and deletes the file and returns an error. This also holds when the progress hook panics or ends the goroutine, and the panic is not swallowed. An error removing the file is joined to the error that caused the cleanup, unless the file is already gone. A wrong size or digest wraps `ErrChecksumMismatch` (`checksum_mismatch`, `exit 1`); transport failures and stalls wrap `ErrNetwork` (`network`).
5. **Artifact checks:** Before any request, the downloader refuses (`ErrInvalidArtifact`) an empty destination directory, a file name that is not printable ASCII, contains `<>:"/\|?*`, ends with a dot or whose part before the first dot is a Windows device name (`CON`, `PRN`, `AUX`, `NUL`, `COM0`-`COM9`, `LPT0`-`LPT9`, on every OS; `console.tar.gz` is accepted, `CON.tar.gz` is not), a digest that is not 64 lowercase hex characters, a size outside 1 byte to 1 GiB, and a URL that is not absolute `https` or carries credentials. `upstream.Artifact` already guarantees most of this; the downloader does not rely on it.
6. **Progress:** `Downloader.Progress(downloaded, total)` is called when the transfer starts, at most every 100 ms while bytes are still to come, and once when the download completes, after size and digest have been verified, so a download that fails verification never reports completion; `nil` is silent, which is how `--json` runs. `Reporter` renders it on stderr with the `download.progress` message: on a terminal (a character device) it rewrites one line with `\r`, without escape sequences, and otherwise it prints a line for every tenth of the file.

---

### 3.5 `internal/install` (Installation Execution & Privilege Elevation)

#### A. Privilege Elevation

**Linux and macOS.** Only the install step is elevated:

1. **Preflight (before downloading):** Determine whether root is required (an archive install where the parent of `GOROOT`, `GOROOT` or a directory in it is not writable, or a silent `.pkg` install). With `--no-elevate`, fail with `elevation_required`. Without a terminal, `sudo -n` is used so the run fails instead of waiting for a password. A parent that root would refuse (§3.5.B) is `unsafe_goroot` here, before a password is asked for.
2. Download and verification run as the invoking user.
3. `go-up` runs `sudo -- <absolute path of go-up> __install ...` (hidden command), passing the artifact path, SHA-256, kind, archive format, version, `GOROOT` and the user's home directory. No language: the step's result is data, which go-up renders.
4. The privileged step copies the artifact into a root-only temp directory, verifies the SHA-256 **of that copy** (the original is user-writable), applies the `GOROOT` guard again, installs, and returns one JSON result on stdout; progress goes to stderr.

Do not grant passwordless `sudo` for `go-up`: the hidden command installs the artifact it is given. Running `sudo go-up` produces a warning, because detection then sees root's `PATH`.

**Windows.** `go-up` does not elevate itself. If an archive target is not writable (the parent, `GOROOT` or a directory in it), it fails with `elevation_required` naming that directory, with instructions to use an elevated terminal. The interactive MSI shows its own UAC prompt. A silent MSI install without administrator rights fails with `elevation_required`.

**Implementation notes:**
- **API:** `Preflight(PreflightOptions{Kind, Silent, GOROOT, NoElevate, Terminal})` returns `ElevationNone`, `ElevationSudo` or `ElevationSudoNonInteractive` (no terminal: `sudo -n`), or an `*ElevationError` that wraps `ErrElevationRequired` (`elevation_required`) with a `Reason`: `goroot_not_writable` (with the directory in `Path`), `silent_pkg`, `silent_msi` or `sudo_failed`; or `ErrUnsafeGOROOT` when root would be needed under a parent it refuses. `InstallArchiveElevated(ctx, ArchiveOptions, ElevateOptions{Elevation, SHA256})` runs the archive installation through `sudo`; a silent `.pkg` goes through `NativeOptions{SHA256, Elevation}`. `RunPrivileged(ctx, args, stdout, stderr)` is the hidden `__install` command (`PrivilegedCommand`); its arguments are internal to the package. `IsElevated()` reports root on Unix and an elevated token (User Account Control) on Windows.
- **Writability:** checked without writing, on the parent of the resolved `GOROOT` and, when `GOROOT` is a directory, on it and every directory below it. The tree is walked like `lstat`: links are not followed and only plain directories are checked (not files), stopping at the first one that fails and after 100,000 entries. A directory that cannot be read counts as not writable, since it cannot be emptied. On Unix each check is `access(2)` with `W_OK|X_OK`. On Windows the parent is opened for `FILE_ADD_SUBDIRECTORY`, the right to create the staging directory and the backup (in `C:\`, where `C:\go` is, users may create directories but not files), and each directory of `GOROOT` for `DELETE`, the right to move it aside and remove it; opening runs the same access check as the operation. Only a permission error asks for root: not `EPERM` (an immutable file, or one that System Integrity Protection keeps), which root cannot change either, nor a read-only file system, a missing parent or anything else, which are left for the installation to report. When root would be needed, the parent must pass the trust that root requires (§3.5.B), checked here with the same rule; otherwise `unsafe_goroot`, with or without `--no-elevate`. Windows has no such owner check. A process that is root already needs nothing more.
- **Command:** `sudo [-n] -- <go-up> __install --kind=… --artifact=… --sha256=… [--format=… --goroot=… --version=… [--home=…]]`, where `<go-up>` is `os.Executable` with its links resolved, every value is one argument (nothing goes through a shell) and the name of an argument ends at the first `=`. `sudo` is looked up in `PATH`, since some systems keep it elsewhere than `/usr/bin` (NixOS); a relative `PATH` entry is refused by `os/exec`. `--home` is the invoking user's home directory, which the guard refuses as a target although `sudo` may change `HOME`. The request is validated before `sudo` asks for a password and again by the privileged step, strictly: only known names, each once, only those of the kind (`archive` or `pkg`), absolute paths that are valid UTF-8, a digest of exactly 64 lowercase hexadecimal digits and a version `go<digit>[0-9a-z.]*`. The CLI dispatches `__install` on the first argument before the command tree is built and passes the rest as they are, so that no flag of `go-up` reads them (the root command's `--version` flag must not capture `--version=go…`) and the step appears in no help or completion.
- **Privileged step:** creates a `0700` directory in `os.TempDir`, which, with every directory above it up to `/`, must be owned by root (or the running user) and not be writable by group or others unless it is sticky; there is no fallback to another directory. It copies the artifact into it after an `lstat` that refuses anything but a regular file, opening it with `O_NOFOLLOW|O_NONBLOCK` (a FIFO swapped in cannot block it) and checking that the open file is the one inspected; reads at most 1 GiB; and checks the SHA-256 of the bytes written against the request (`checksum_mismatch` otherwise). The copy is what is installed: an archive with `InstallArchive`, which applies the guard again with the parent trust of a run as root and runs `go version` in the private directory, in a process group of its own, limited to one minute, with exactly `GOTOOLCHAIN=local`, `GOENV=off` and `PATH=/usr/bin:/bin` as its environment; a `.pkg` with `installer` (§3.5.C). Without `HOME` and `XDG_CONFIG_HOME`, Go's telemetry finds no configuration directory and stays off: it writes nothing and starts no background process, which would outlive the check as root (with a private, empty configuration directory, go1.27 writes its counters there and may start one). The directory is removed on every path; when that fails, the warning `privileged_temp_not_removed` names it. A panic in the step is reported as `install_failed` with the panic's text, and then goes on.
- **Result:** exactly one JSON document on stdout, one line: `{"status":"ok"|"error","goroot","backup_path","warnings":[{"code","detail"}],"signal":"SIGINT"|"SIGTERM"|"SIGHUP","error":{"codes":[…],"message","exit_code"}}`. `codes` names every sentinel the error wraps (`rollback_failed` with `verification_failed`, for example), from a vocabulary internal to go-up that also has `invalid_archive`, `permission_denied` and `interrupted`; `exit_code` is that of `installer`. Text that is not UTF-8 is replaced with U+FFFD rather than losing the document. `__install` exits with `0` once the document is written, and with `3` (`PrivilegedNoResultStatus`) when `RunPrivileged` returns an error, which means it could not write one. The unprivileged side reads at most 1 MiB, never through a file, and decodes strictly: unknown members, duplicate names, trailing data, a second document, unknown codes, warnings or signals, and a status that contradicts the error are `install_failed`. The error it returns has the step's message and wraps the same sentinels (and an `*InstallerExitError`), so callers treat it like the error of a run without `sudo`. Without a document, exit status `1` (or `sudo` missing) is `sudo_failed`, since `sudo` exits with `1` when it does not run the command (no password without a terminal, a wrong password, a user who may not use it); `3` and any other status are `install_failed`.
- **Signals:** the unprivileged side waits for `sudo` whatever its context does: the privileged step receives the terminal's signals itself, stops before changing anything or holds them while the trees are swapped (§3.5.B) or `installer` runs, and its report is the only account of the state the installation is in. A context that ended before `sudo` starts, or while it ran without producing a report (`Ctrl+C` at the password prompt), is reported as the context's error (`interrupted`), not as `sudo_failed`. The context the CLI gives `RunPrivileged` must end on `SIGINT`, `SIGTERM` and `SIGHUP`, so that a closed terminal stops the step before it changes anything.

#### B. Archive Mode (`archive`: Linux `.tar.gz`, macOS `.tar.gz`, Windows `.zip`)

Upgrading an archive-based Go installation **must never extract over an existing `GOROOT`**, as stale standard-library files cause build errors.

1. **`GOROOT` guard:** Resolve symlinks, then require the target to be (a) absent, (b) an empty directory, or (c) a recognized Go root (`VERSION` begins with `go` and `bin/go` exists). It must never be a filesystem root, a home directory, or a source checkout (contains `.git`). Otherwise fail with `unsafe_goroot`. The home directories are the one of the process and the `Home` the caller passes, because `sudo` can change `HOME`.
2. **Stage extraction:** Extract into `<parent of GOROOT>/.go-up-staging-<name>+*`, on the same filesystem as `GOROOT` (the system temp directory is often a different filesystem, where `os.Rename` fails).
   - All writes go through `os.Root`; entry names must satisfy `filepath.IsLocal` and be under `go/`.
   - Only directories and regular files are accepted. Symlinks, hard links, and special files are rejected (official archives contain none).
   - Permissions are set explicitly, so a restrictive `umask` cannot make Go unreadable to other users.
   - Verify that the staged `go/bin/go` (or `go.exe`) exists.
3. **Backup & swap:**
   - `SIGINT`, `SIGTERM` and `SIGHUP` are held from here until step 4 finishes, which includes the verification and the deletion of the backup. (`SIGHUP` is a refinement of the original design, which held only the first two: a terminal closed in the middle of the swap left the new, unverified tree in place with no rollback.)
   - Rename `GOROOT` to `<parent>/.go-up-backup-<name>+<random>`, then rename the staged `go` directory to `GOROOT`.
   - If the first rename fails (mount point, or files in use on Windows by `go` / `gopls`), nothing changes. If the second fails, restore the backup.
4. **Verify & clean:**
   - Run `<GOROOT>/bin/go version` and compare it with the target.
   - On success, flush the file systems once (best effort) and delete the backup. If deletion fails, warn with its path.
   - On failure, remove the new tree and restore the backup. If the restore fails, keep the backup, print its path, and fail with `rollback_failed`.
5. **Interrupted runs:** A leftover `.go-up-backup-<name>+*` (after `SIGKILL` or power loss) is reported with the restore command and never deleted automatically. If `GOROOT` is also missing, `go-up` stops with `leftover_backup`. Leftover staging directories are reported too. `<name>` is the base name of `GOROOT`, so the glob is per `GOROOT`: what was left for `~/sdk/go1.27` does not block `~/sdk/go1.28`.

**Implementation notes:**
- **API:** `InstallArchive(ctx, ArchiveOptions{Artifact, Format, GOROOT, Home, Version, RunGoVersion})` returns an `ArchiveResult{GOROOT, BackupPath, Warnings, Signal}` even on failure. The caller picks the `Format` (`tar.gz` or `zip`) from the artifact it downloaded and supplies `RunGoVersion`, so this package neither guesses formats nor runs `go` itself. `GuardGOROOT(path, home)` and `FindLeftovers(goroot)` are exported for the callers that need them without installing (dry runs, diagnostics); `RestoreCommand(backup, goroot)` renders the command that restores a backup (see *Restore command*).
- **Guard:** `VERSION` must begin with `go` followed by a digit, which accepts `go1.27.5` and `go1.27rc1` and rejects `gopher` and `go`. Home directories are compared with `os.SameFile`, which sees through symlinks and differently spelled paths. A target whose parent does not exist is `install_failed`, since go-up never creates parents. The staged tree has to pass the same guard, so an installation can always be upgraded later.
- **Empty target:** an empty `GOROOT` is moved aside like any other tree (instead of being replaced in place), so that a rollback gives it back exactly as it was.
- **Parent directory:** the staging directory and the backup live in the parent of `GOROOT`, which must be writable. When it is not, nothing has changed and the error wraps `fs.ErrPermission`; elevation (§3.5.A) is the caller's decision. The same holds for any failure of the system while resolving or inspecting the target (a directory that cannot be entered): it is `install_failed` wrapping the system's error, never `unsafe_goroot`, which is reserved for what the target is. A loop of symbolic links is `unsafe_goroot`.
- **Parent trust when privileged:** when the effective user is root (Unix), the parent of the resolved `GOROOT` and every directory above it up to `/` must be directories owned by root and not be writable by their group or by others unless sticky; otherwise `unsafe_goroot` with the reason (see §4). A directory above that cannot be inspected is `install_failed`. Runs by a user are not checked: a parent shared with a group is normal there.
- **Entry validation:** a name is rejected when it is longer than 4,096 bytes or has more than 64 components; a path element is rejected when it is empty, `.` or `..`, longer than 255 bytes, ends in a dot or a space, contains a control character or any of `<>:"|?*\`, or is a Windows device name (`CON`, `NUL`, `COM1`, ...; the part before the first dot decides). Names must be valid UTF-8, the first element must be `go`, and `go` must be a directory. These checks run on every platform so that an archive that is safe on Linux cannot be a problem when the same tree is later copied to Windows. Names that differ only in case, as files or as directories, are rejected as a collision. The PAX global header, symlinks, hard links, devices and FIFOs are rejected.
- **Limits:** 100,000 files and directories created (the directories a file implies count, each once), 16 MiB for all entry names together (which bounds the memory used to track them), 1 GiB in total and 256 MiB per file, against the declared sizes and also against the bytes actually read. Declaring fewer bytes than the data holds is an error, not a truncation. For a `.tar.gz` the decompressed stream is capped as a whole at the total plus 8 KiB for each entry allowed (headers, PAX records and padding), so that PAX headers cannot make it arbitrarily large. The numbers come from measuring the official Linux archives of ten releases between go1.4.3 and go1.27.0 (go1.4.3, 1.9.7, 1.12.17, 1.14.15, 1.17.13, 1.20.14, 1.22.12, 1.24.13, 1.26.12, 1.27.0), plus the Windows zips of go1.17.13, go1.27.0 and go1.27.5: 5,688 (go1.4.3) to 17,391 entries (go1.27.5); 212 MiB (go1.4.3 and go1.22.12) to 390 MiB (go1.17.13) unpacked on Linux, 403 MiB in the go1.17.13 zip, the largest seen, and 233 MiB for go1.27.5; no file above 27.4 MiB (the go1.27.0 zip); names of at most 115 bytes (go1.9.7) and 15 components (go1.26.12, go1.27.0). Releases not measured may differ, which is why the limits leave a wide margin. The limits on names bound the work done for one entry: a name of 8,000 components used to cost minutes and gigabytes, because of the directories above it.
- **Permissions:** directories 0755; files 0644, or 0755 when the entry has any execute bit. They are set with `Root.Chmod` after the data is written, independent of the `umask`. Modification times are not preserved.
- **Errors:** a bad archive wraps `ErrInstallFailed` and `ErrInvalidArchive`; a disk failure wraps `ErrInstallFailed` and the operating system's error. A canceled context returns the context's error without `ErrInstallFailed`; it is checked again once the signals are held, before `GOROOT` is touched.
- **Signals:** from the first rename to the end of the verification and the deletion of the backup, `SIGINT`, `SIGTERM` and `SIGHUP` are caught and not acted on, except one the process started with ignored (`SIGHUP` under `nohup`, `SIGINT` in a background job), which stays ignored and is never reported; the first one received is returned in `ArchiveResult.Signal` for the caller to report and exit with, after the swap or the rollback is complete. The context no longer cancels anything in this window: the swap and the version check run on a context detached from it, and the check is limited to one minute. A terminal sends `Ctrl+C` to every process of the foreground group, so `RunGoVersion` must start `go` in a process group of its own; otherwise the child is interrupted, the check fails and the installation is rolled back, with `Signal` set. `Signal` can therefore accompany a verification failure.
- **Verification:** the reported version must equal the target after trimming spaces, so `go1.27` does not match `go1.27.0`; the caller passes the version it expects `go version` to print. A panic in `RunGoVersion` does not leave the unchecked tree in place: the new tree is removed, the backup restored, and the panic goes on.
- **Durability:** after a successful verification and before the backup is deleted, one best-effort flush of the file systems (`sync(2)` on Linux and macOS, nothing on Windows). Files are not flushed one by one.
- **Retries on Windows:** the two renames, the removal of the new tree and the removal of the backup are tried up to five times, pausing 100 ms and doubling, because antivirus software and indexers hold files for a moment (`cmd/go` does the same). This could not be verified on a real Windows system; it is tested with injected failures.
- **Warnings** (`ArchiveResult.Warnings`, each with a code and the path): `backup_not_removed`, `staging_not_removed`, `leftover_backup_found`, `leftover_staging_found`. `BackupPath` is set whenever a backup remains on disk.
- **Leftovers:** only directories named `.go-up-backup-<name>+*` or `.go-up-staging-<name>+*` count, where `<name>` is the base name of the resolved `GOROOT` with everything but letters, digits, `.`, `_` and `-` replaced by `_`, cut to 64 bytes; the `+` cannot be in it, so `go1.27` is not a prefix of `go1.27-beta`. When `GOROOT` is absent or empty and a backup exists, `InstallArchive` stops with `ErrLeftoverBackup` naming every backup. When `GOROOT` is a recognized Go root they are reported as warnings and left alone.
- **Restore command:** moving a directory onto one that exists puts it inside, so `RestoreCommand` looks at `GOROOT`: absent, `mv`; an empty directory, `rmdir` first, in the same command; anything else (a tree that is only partly removed after a failed rollback), `occupied` is true and the command is right only once the user has inspected and removed or moved it. A recursive delete is never printed. The command is POSIX shell quoted, or PowerShell on Windows with `-LiteralPath` (`[` and `]` are wildcards otherwise) and single quotes, the typographic ones included, doubled.

#### C. macOS Installer Mode (`installer`: `.pkg`)

The official package removes `/usr/local/go` before installing and has no rollback; the confirmation prompt says so when a Go installation exists there.

- **Default (interactive GUI):** Run `open -W -b com.apple.installer <tmpDir>/<file>.pkg`: Installer by its bundle identifier, so that another application registered for `.pkg` files is not used. Per `open(1)`, this waits until Installer exits, including an instance that was already open, so `go-up` tells the user to quit Installer to finish. Because `open` does not report cancellation, an unchanged installed version—or Go remaining absent after a fresh install—is reported as `cancelled` (exit `0`). For a reinstall of the same version this cannot be detected, and `go-up` says so.
- **Silent (`--silent` / `--unattended`):** Run `installer -pkg <file>.pkg -target /` through the privileged step.

**Implementation notes:**
- **API:** `InstallNative(ctx, NativeOptions{Kind, Artifact, SHA256, Silent, Reinstall, Version, InstalledVersion, Elevation})` returns a `NativeResult{Status, RebootRequired, Notes, KeepArtifact, Signal, Warnings}`; `Status` is `installed` or `cancelled`. Programs are run by absolute path (`/usr/bin/open`, `/usr/sbin/installer`), never looked up in `PATH`, and their output goes to stderr.
- **Notes:** `NativeOptions.Notes(goInstalled)` gives, before anything runs, what to tell the user: `pkg_removes_goroot` when a Go is installed in `/usr/local/go` (the package deletes it first and has no rollback), `pkg_quit_installer` (interactive only) and, for an interactive reinstall, `pkg_cancel_undetectable`. `NativeResult.Notes` repeats them, with `goInstalled` taken from `InstalledVersion`.
- **Cancellation:** `InstalledVersion` (the version of `/usr/local/go`, `""` when there is none; required for every `.pkg`) is called before `open` and after it returns, then with a context that is not cancelled: an unchanged version that is not the target, or Go still absent, is `cancelled`; the target before and after is `installed` with `pkg_cancel_undetectable`; Go present before and absent after is `install_failed`, since the package deletes the old tree before installing. Any other change is `installed`, a version that is neither the old one nor the target included: verification (§3.6) then reports it. A non-zero status of `open` is `install_failed` with an `*InstallerExitError`.
- **Interruption:** `open` runs in a process group of its own, so the terminal's `Ctrl+C` reaches go-up and not `open`. When the context has ended by the time `open` returns, whatever `open` did, the result is the context's error with `KeepArtifact` (see below).
- **Silent:** `installer` runs in a process group of its own, so that the terminal's `Ctrl+C` does not reach it, with `SIGINT`, `SIGTERM` and `SIGHUP` held until it ends (except one the process started with ignored, as in §3.5.B): stopping it halfway would leave no Go at all, since the package deletes `/usr/local/go` first. The first signal is returned in `NativeResult.Signal`. It runs from the privileged step, on its private copy, or directly when go-up is already root; without either it is `elevation_required`.

#### D. Windows Installer Mode (`installer`: `.msi`)

- **Default (interactive GUI):** `msiexec /i <tmpDir>\<file>.msi`, run synchronously; when go-up itself is elevated, `msiexec /i <private copy>\go.msi` (see *Private copy*).
- **Silent (`--silent` / `--unattended`):** `msiexec /i <private copy>\go.msi /qn /norestart`, from an elevated process, on a private copy (see *Private copy*).
- **Reinstall:** add `REINSTALL=ALL REINSTALLMODE=amus`; otherwise Windows Installer opens maintenance mode. `a` replaces every file, also one changed since it was installed, which `o` (only older files) would keep; `m`, `u` and `s` rewrite the machine's and the user's registry entries and the shortcuts.
- **Downgrade:** allowed by the official package (`MajorUpgrade AllowDowngrades="yes"`).
- **Exit codes:** `0` success; `3010` success with `reboot_required`; `1602` cancelled by the user (`cancelled`, exit `0`); anything else is `install_failed`.

**Implementation notes:**
- **Command line:** `msiexec.exe` is taken from the system directory (`GetSystemDirectory`), never from `PATH` or the current directory. msiexec parses its command line itself, so it is built explicitly and passed verbatim through `SysProcAttr.CmdLine`: `"<msiexec>" /i "<path>"`, then ` /qn /norestart` when silent and ` REINSTALL=ALL REINSTALLMODE=amus` for a reinstall. Both paths are always quoted; one holding a double quote or a control character cannot be quoted and is refused.
- **Exit codes:** `1641` (a restart was started, possible only interactively) is success with `reboot_required` like `3010`. `1618` (another installation is in progress) is `install_failed` wrapping `ErrInstallerBusy`, so that the message can suggest trying again later. Every failure wraps an `*InstallerExitError` with the status.
- **Elevation:** a silent install is refused with `elevation_required` when the process is not elevated, in `Preflight` and again before running.
- **Private copy:** the artifact is in the user's temporary directory, where unelevated processes of the same user could replace it after verification, and an elevated go-up, silent or interactive, has msiexec run it with administrator rights and no consent prompt. So whenever go-up is elevated, the artifact is copied into a new directory `%SystemRoot%\Temp\go-up-msi-<random>`, created with a protected access list for SYSTEM and Administrators only (`D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)`, nothing inherited), not under the user's `%TEMP%`. The copy is checked against `NativeOptions.SHA256`, which every `.msi` requires since the copy depends on the process (`checksum_mismatch` otherwise), with the same limits as the privileged step's copy, and held open with read sharing only until msiexec ends, so nobody can write, rename or delete it meanwhile. If msiexec cannot open the package while it is held (`1619`), it runs once more without the hold; the directory is still private. The directory is removed at the end; when that fails, or when go-up stopped waiting for msiexec, the warning `privileged_temp_not_removed` names it. On Windows `os.SameFile` reads the identity of a file found by its path only when comparing, so for this copy the digest is the check that counts.
- **Interactive, not elevated:** no private copy. The installation does not need go-up elevated: msiexec shows the UAC prompt, with the publisher of the signed package, and elevates itself; without elevation go-up cannot create a directory only administrators can use (§4).
- **No log:** `/l*v` is not used: the log would be in the temporary directory, which is removed at the end of the run.

**Interruption during a native installer:** the installer may still be reading its file, so `go-up` keeps it and prints the path. When the context ends while Installer (`open -W -b`) or msiexec runs, `InstallNative` stops waiting without stopping the installer and returns the context's error with `NativeResult.KeepArtifact`; the caller must then keep the temporary directory (`Workspace.Keep`, §3.4). An `.msi` run by an elevated go-up uses its private copy instead: `KeepArtifact` is not set, so the temporary directory can be removed, and the private directory, which is kept, is named by a `privileged_temp_not_removed` warning. A silent `.pkg` is the exception: it is always installed to the end (§3.5.C).

---

### 3.6 `internal/verify` (Post-Install & `PATH` Verification)

Runs in the unprivileged process after installation:
1. When Windows Installer returns `3010` (`reboot_required: true`), the new `go` binary may not be active until reboot. Skip the strict version-match check (`verification_failed`), set `path_verified: false`, exit `0` with `reboot_required: true`, and advise the user to reboot and verify `go version` afterward.
2. Otherwise, run `<targetGOROOT>/bin/go version` (with `GOTOOLCHAIN=local`) to confirm the installed version. In installer mode the target is `/usr/local/go` (`.pkg`) or the MSI install location.
3. Run `exec.LookPath("go")`:
   - **Case A: Not found on `PATH`:** Print localized instructions to add `<targetGOROOT>/bin` to `PATH` (Bash/Zsh on Unix; System Environment Variables / PowerShell on Windows). After a fresh `.pkg` / `.msi` install the running process still has the old `PATH`, so if the installer registered the entry, ask the user to open a new terminal instead. Never modify shell startup files or the Windows registry.
   - **Case B: Resolves to a different binary than `<targetGOROOT>/bin/go`:** Run `<pathGo> version` and warn that it shadows the newly installed Go, with instructions to adjust `PATH` order.
   - **Case C: Matches:** Confirm success with the active `go version` output.

**Implementation notes:**
- **API:** `Verifier.Verify(ctx, Target{GOROOT, Version, RebootRequired, Installer})` returns a `Result` whose `Status` is `ok` (`path_verified`), `shadowed` (`path_shadowed`, with `PathBinary` as `shadow_binary`), `path_missing` or `reboot_required`. `Target.GOROOT` must be absolute by the rules of the target OS (a leading `/`; a drive letter or UNC prefix on Windows), otherwise `Verify` fails with a plain error, not `ErrVerificationFailed`: a relative root would be compared against `PATH` entries that depend on the current directory. `Result.PathBinary` is also set for `ok` (the new binary itself), so `shadow_binary` is only reported for `shadowed`. `Result.Guidance` renders the localized text for any status; go-up prints it and never acts on it.
- **Reboot required:** nothing is run, neither the version check nor the `PATH` lookup.
- **Version check:** both versions go through `upstream.NormalizeVersion` before they are compared, so `go1.20` and `go1.27` match `go1.20` and `go1.27.0`, and a release candidate never matches its release. A development build never matches. A wrong version, output that is not `go version` output, and a `go` that cannot be run all fail with `ErrVerificationFailed` (`verification_failed`), wrapping what `go` printed or why it could not be asked; for a `go` that exits with a status, the first lines of its stderr (at most 5 lines and 1 KiB) are appended, since that is where it says why (`go: parsing $GOFLAGS: unknown flag -badflag`). `GOFLAGS` is not cleared: a broken value is the user's to see.
- **Environment:** every `go` is run with the environment given to `verify.New`, the same as `internal/detect`'s (`GOTOOLCHAIN=local` and no `GOROOT`, or the privileged step's as root on Unix), and each command is limited to 15 seconds. Standard output is read up to 64 KiB; a `go` that prints more is stopped and fails verification, as that is not `go version`. Descendants that keep the output pipe open are given one second after the process ends. A cancelled context ends `Verify` with the context's error, not with a verification failure.
- **Relative `PATH` entries:** when the lookup reports `exec.ErrDot` (`go` was found through an empty entry, `.`, or another relative one), the result is `shadowed` with the relative path as `PathBinary`, an empty `PathVersion` and a `relative_path_entry` warning, and that `go` is never run: it would execute whatever the current directory holds. Its guidance is its own: the `go` was found through the current directory and not run, and the user should remove that entry from `PATH` or run go-up from another directory, because adding the new `bin` directory cannot fix it.
- **Case B:** the shadowing `go` is run with the same environment, and if it cannot answer the shadow is reported without a version plus a warning, not an error. Two paths are the same binary when they are equal after resolving symlinks, ignoring case and separators on Windows. Case C reuses the output already obtained from the target, since it is the same binary.
- **Case A:** a lookup failure other than "not found" is treated as not found and reported as a warning. When an installer ran, the advice first says to open a new terminal, because `.pkg` and `.msi` register `<GOROOT>/bin` for new sessions.
- **Instructions:** the shell is taken from `SHELL`, ignoring the leading dash of a login shell (`-zsh`); an unset `SHELL` on macOS means `zsh`. `zsh` points at `~/.zshrc`, `bash` at `~/.bashrc` (`~/.bash_profile` on macOS, where Terminal starts a login shell), and any other shell at `~/.profile`, all with `export PATH="$PATH:<dir>"`. `fish` gets `fish_add_path --append '<dir>'`. On Windows the text mentions System Environment Variables and prints one PowerShell command that edits the user's `Path` in the registry: it reads the raw value (`DoNotExpandEnvironmentNames`), so `%VARIABLES%` in it are kept and the machine's entries are not copied; does nothing when the directory is already an entry (ignoring case and a trailing backslash); joins with a single `;`, without a leading one when the value is empty or a doubled one when it ends in `;`; and writes it back as `REG_EXPAND_SZ`. It never uses `setx`, which truncates at 1024 characters, or the `[Environment]` getter and setter, which expand `%VARIABLES%` on reading and write the result back as `REG_SZ`. The text then adds that terminals opened before the change, or from Explorer, may not see the new `Path` until a new terminal is opened or the user signs out and back in, because `Set-ItemProperty` does not broadcast `WM_SETTINGCHANGE`. Directories are quoted for each shell, including the typographic single quotes that PowerShell treats as `'`.

---

### 3.7 `internal/cli` (Output & Build Metadata)

- Structured `--json` output uses `encoding/json/v2.MarshalWrite` with `jsontext.WithIndent("  ")`. Schemas, `status` values, and error codes are defined in [CLI.md](CLI.md).
- With `--json`, stdout holds exactly one JSON document; progress, warnings, and child process output go to stderr. Without it, warnings and errors go to stderr.
- Version metadata is injected with `ldflags` into `github.com/odinnordico/go-up/internal/cli.version`, `.commit` and `.date` (`-X github.com/odinnordico/go-up/internal/cli.version=v1.0.0`, and likewise). Each value left empty falls back on its own to `runtime/debug.ReadBuildInfo`: the main module version (`(devel)` if none), `vcs.revision` and `vcs.time`. The toolchain records the last two only when it builds inside a version-control checkout, so `go install github.com/odinnordico/go-up@<version>`, which builds from a module zip, reports the version alone. `go_version`, `os` and `arch` come from `runtime`, so `arch` is the architecture the binary was built for; `check` reports the machine's (§3.2).
- `Run` cancels its context on `SIGINT`, `SIGTERM` and, on Unix, `SIGHUP`, and releases the handler after the first signal (§3.4). A signal the process started with ignored (`SIGHUP` under `nohup`, `SIGINT` in a background job) stays ignored. The hidden `__install` step (§3.5.A) is dispatched on the first argument before the command tree is built, so no flag of `go-up` reads its arguments and it appears in no help or completion; it gets the same context.
- One table maps errors to the codes of [CLI.md](CLI.md#53-error-output---json-on-failure) with `errors.Is`, first match wins: `rollback_failed`; `interrupted` (`context.Canceled`); `elevation_required`; `unsafe_goroot`; `leftover_backup`; `verification_failed` (`install` and `verify`); `checksum_mismatch` (also the privileged step's copy, reported with `install_failed`); `install_failed` (`ErrInstallerBusy` with its own message, `ErrInvalidArchive`, `*InstallerExitError`); `network` (`upstream` and `download`); `version_not_found`; `artifact_not_found` (also `download.ErrInvalidArtifact`: the published metadata of the file is unusable, which `upstream` reports the same way); `invalid_arguments` (`upstream.ErrInvalidVersion`). An error that wraps none of them is `filesystem_error` when it is a local file error (`*fs.PathError`, `*os.LinkError`, `*os.SyscallError`, or `fs.ErrPermission`, the privileged step's `permission_denied`), which the packages report without a sentinel, and `internal_error` otherwise. Errors of the arguments carry their own code (`invalid_arguments`, or `unsupported_mode` for `--mode=installer` on Linux). Messages are localized, with the error's own text appended, less the texts of the sentinels it starts with.
- `check` detects the active Go, and the one at `--goroot` (`detect.Inspect`), and, unless a manager owns either, runs the `GOROOT` guard on `--goroot` (`unsafe_goroot`) and chooses the mode (`unsupported_mode` for `--mode=archive` or `--goroot` on the official installer's `GOROOT`) before it queries go.dev, so that these fail offline (§2). It then resolves the action (a Go whose version cannot be read is unrecognized) and selects the file unless the action is `none` or a manager owns the target or the active Go, which it reports with the manager's command: a version manager's always, since it names the target, and a package manager's only for `install` and `upgrade`, since it moves to the latest release the manager offers. `--exit-code` turns `install` and `upgrade` into exit status 2. Tests replace go.dev with an `http.RoundTripper` and detection with functions of `cli.system`, so they never reach the network.
- `go-up` shares the front half of `check`, which also guards the `GOROOT` an archive replaces (the detected one, or the default for a fresh install) before go.dev is queried; an archive install over a Go whose `GOROOT` cannot be determined is `unsafe_goroot`. `check` and the installation both guard `/usr/local/go` for the `.pkg`, which deletes it without a backup; what the guard finds there (a Go, or nothing) decides the note that the `.pkg` deletes it, so that no `go` runs before the user agrees. The `.msi` keeps its own records in a location of its own and is not guarded. The guard and the privileged step are given the home directory of `SUDO_USER` (`os/user`) when `go-up` runs as root through `sudo`. The leftovers of an earlier run, and the command that restores a backup, use the `GOROOT` that the guard resolved, so that a backup next to the target of a link is restored there. An action `none` reports `up_to_date` (`--force` turns an up-to-date Go into `reinstall`), and a Go that a manager owns is `package_manager_managed`, whatever the flags. Before it asks anything, it stops at a backup that holds the only copy of the previous installation (`leftover_backup`, with the command that restores it; other leftovers are left to the installation's warnings) and runs `install.Preflight`, so that a missing privilege fails before the question and the download. Without `--yes`, it asks only when stdin is a terminal and `--json` is not set (`confirmation_required` otherwise): a console (`golang.org/x/term`), or on Windows the pipe of the terminal of Cygwin or MSYS2 (mintty in Git Bash), recognized as `github.com/mattn/go-isatty` does, by its name (`GetFileInformationByHandleEx`, `\(cygwin|msys)-<hex>-pty<N>-(from|to)-master`), with `x/sys/windows`. The question goes to stderr, and a signal stops the wait: the read runs in a goroutine of its own, which a terminal read leaves blocked until the process ends.
- A signal that the installation held, or that ended the context while it ran, is reported once it returns: `interrupted`, saying that Go was installed and that the check of `PATH` was skipped when the installation succeeded, or with the installation's error otherwise; a failed rollback keeps `rollback_failed`, and its message, like that of `leftover_backup`, ends with the command that restores the backup (`install.RestoreCommand`). A signal during the verification is reported the same way, since Go is already installed. A signal that arrives once the verification is complete changes nothing: the run reports what it did, with exit status 0. `go version` runs with `GOTOOLCHAIN=local`, without `GOROOT`, in a process group of its own and for at most one minute (an error that says so when it does not answer); its output is refused past 64 KiB, which ends it. As root on Unix it gets the privileged step's whole environment instead (`GOTOOLCHAIN=local GOENV=off PATH=/usr/bin:/bin`). Once an `.msi` reports success (0, 3010 or 1641), the location that Windows Installer records for the `UpgradeCode` of the artifact's architecture (`detect.Detector.MSIInstallLocation`) is where Go is verified and reported; when it records none or cannot be queried, `go-up` warns and uses the expected one. The progress of the download is the only line of the download: the text has no line of its own for it.
- Help is text: `--help` with `--json` is `invalid_arguments`, and an error writing it is reported like any other output's (`filesystem_error` for `go-up --help >/dev/full`).

---

## 4. Security Considerations

- **HTTPS enforcement:** Reject plain HTTP URLs and any non-HTTPS redirect targets.
- **Strict JSON parsing:** `encoding/json/v2` rejects duplicate keys and invalid UTF-8 when decoding `go.dev` release metadata.
- **Integrity:** Mandatory SHA-256 verification before any extraction or installer execution, repeated inside the privileged step. This detects corrupted or tampered transfers, not a compromise of `go.dev`, which publishes both the files and the checksums.
- **Archive safety:** Extraction confined by `os.Root`; no links or special files.
- **Target safety:** The `GOROOT` guard prevents replacing a directory that is not a Go installation.
- **Privilege minimization:** Network access and downloads run unprivileged; only the install step runs as root.
- **Privileged step:** it never trusts what the user can change: it installs its own copy of the artifact, made in a directory only root can use, inside a temporary directory that, like every directory above it, only root can change (or that is sticky, where others cannot replace what root owns), and checked against the published digest. Its request travels as separate arguments, never through a shell, and is validated strictly; its result travels over the pipe of its stdout, never through a file, and is decoded strictly. Without a terminal, `sudo -n` fails instead of waiting for a password.
- **Interactive installers:** Installer, and the interactive Windows Installer when go-up is not elevated, read the artifact from the user's temporary directory, after go-up has verified it; another process of the same user could replace it in between. Both packages are signed (by Google): macOS Installer checks the signature, and the UAC prompt of the `.msi` shows the publisher, which the user has to read. When go-up is elevated there is no prompt to read, so every `.msi`, silent or interactive, runs on a private copy instead (§3.5.D).
- **Trust in the parent of `GOROOT`:** the archive installer stages the new tree, moves the old one aside and swaps them in the parent of `GOROOT`, and runs the installed `go` to check it. Anyone who can write in that directory could replace the staging directory between extraction and the swap, and what is verified and installed as root would be theirs. When the install step runs as root, the parent and every directory above it must therefore be owned by root and not be writable by group or others unless sticky (as `/tmp` is, where others cannot replace what root owns): whoever can write in a directory above can rename the parent away and put another in its place. `Preflight` applies the same rule before asking for a password. The check is not made for a run by a user, since there it protects nothing that the user does not already have, and parents shared with a group are normal; a user who elevates later should expect it to apply.
- **No deletion without a verified replacement:** In archive mode, the existing `GOROOT` is removed only after the new one is verified.

---

## 5. Testing Strategy

Tests are table-driven. Prefer temporary directory trees and function fields (command runner, MSI query) over new interfaces.

1. **Unit tests (cross-platform, zero network):**
   - `internal/upstream`: `httptest.Server` with mock feed fixtures; version normalization; every row of the action table; OS/arch/kind selection.
   - `internal/detect`: every row of the detection matrix, path-segment false positives, `go` run with exactly the environment given for it (the one detection reads aside), fresh install.
   - `internal/download`: streaming, SHA-256 pass/fail, oversized and stalled bodies, unsafe filenames, redirect downgrade rejection, temp cleanup.
   - `internal/install`: `GOROOT` guard (filesystem root, home, `GOPATH`, source checkout, symlinked `GOROOT`); traversal and link rejection; permissions under `umask 077`; swap with simulated failure and rollback; interrupt during swap; failed rollback keeps the backup; `sudo`, `installer`, and `msiexec` argument builders and exit codes.
   - `internal/gotool`: SHA-256 digest form; `go version` parsing, including development builds; Unix and Windows path rules; environment names folded on Windows; the `GOTOOLCHAIN=local` environment.
   - `internal/i18n`: key and placeholder parity, resolution order, yes/no input.
   - `internal/verify`: `PATH` missing, shadowed, fresh-installer, and Windows `3010` (`reboot_required`) cases.
   - `internal/cli`: JSON-only stdout, `--version --json`, `--check` rejecting install-only flags, global `--lang`/`--help`, failure when it cannot prompt, no guard bypass, localized help, completion scripts for all four shells.
2. **CI:**
   - `go test ./...` on `ubuntu-latest`, `macos-latest`, and `windows-latest`.
   - Containerized Linux end-to-end test (`e2e/`, build tag `e2e`), run by CI and so before every release: two real releases (`go1.27.4`, `go1.27.5`, pinned by SHA-256 and size) installed into `/usr/local/go` of a `debian:stable-slim` container (`e2e/Dockerfile`, pinned by digest, `linux/amd64`). Scenarios: upgrade as root, and rollback when the installed `go` does not report the target; upgrade by a user through `sudo -n` (with a `TMPDIR` of the user's), and `elevation_required` when `sudo` needs a password or with `--no-elevate`; `go-up` run as root through `sudo` keeping `HOME`; fresh install with `check --exit-code` and `check --json` before and after; `SIGTERM` during a stalled download and at points across a whole run, after which `GOROOT` holds one complete release and a new run completes the upgrade. After every step the test checks the tree (contents, modes, owners; byte for byte when it must not change), that nothing is left next to `GOROOT` or in a temporary directory, and that no home holds a file its user does not own. `go.dev` and `dl.google.com` are network aliases of a mock server (`e2e/mockgodev`) on an internal Docker network, which has no route out, and a CA made for the run is trusted in the container, so production code needs no URL override; `go-up` (built as a release is), the mock and the certificates are mounted, not built into the image. To run it locally: `go test -tags e2e -count=1 -v -timeout 30m ./e2e`. It needs Docker; the first run also needs the internet, for the release files (kept in `$GO_UP_E2E_CACHE`, by default `go-up-e2e` in the user cache directory), the base image and its packages; on an arm64 host the image is emulated. Every container, network and image it creates carries the label `go-up-e2e` (its value is when the run started) and is removed when the run ends; a run removes what one that started more than an hour earlier left (when `go test` stops it on `-timeout`), and `docker rm -f $(docker ps -aq --filter label=go-up-e2e); docker network prune -f --filter label=go-up-e2e; docker image prune -af --filter label=go-up-e2e` removes everything by hand. For gopls, add `-tags=e2e` to its `buildFlags`.
3. **Manual checks (macOS):** `.pkg` detection; GUI completion and cancellation; Installer already open (evaluate `open -n`); silent install; fresh-install `PATH` message; same-version reinstall.
4. **Manual checks (Windows):** MSI detection from another administrator account; GUI completion and cancellation; silent install with and without elevation; reinstall; downgrade; archive swap while `gopls` runs; Spanish UI detection; `chocolatey`, `scoop`, and `winget` installs.
