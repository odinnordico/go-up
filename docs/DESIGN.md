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
├── go.mod                      # module github.com/odinnordico/go-up, go 1.27
├── LICENSE                     # Apache-2.0
├── README.md
├── README.es.md
├── docs/
│   ├── PLAN.md
│   ├── DESIGN.md
│   └── CLI.md
├── packaging/                  # Packaging templates (nfpm, macOS pkg, WiX msi)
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
    └── verify/                 # Post-install `go version` & PATH shadowing checks
```

### End-to-End Execution Flow

```mermaid
flowchart TD
    Start["Start go-up"] --> Locale["Resolve locale (en / es-419), then parse and validate flags"]
    Locale --> Upstream["Fetch release metadata from go.dev/dl/?mode=json"]
    Upstream --> Detect["Inspect local Go installation (PATH, GOROOT, OS receipts, package managers)"]
    Detect --> Resolve["Resolve target version, action, mode, GOROOT and artifact"]
    Resolve --> CheckOnly{"check?"}
    CheckOnly -- "Yes" --> PrintCheck["Output status (text or --json) & exit"]
    CheckOnly -- "No" --> Needed{"Action required?"}
    Needed -- "No" --> ExitOK["Report up to date & exit 0"]
    Needed -- "Yes" --> PkgMgr{"Owned by a package or version manager?"}
    PkgMgr -- "Yes" --> WarnPkg["Print the manager's command & exit 1"]
    PkgMgr -- "No" --> Preflight["Preflight: GOROOT guard, leftover backups, permissions"]
    Preflight -- "Failed" --> ExitErr["Report & exit 1"]
    Preflight -- "Passed" --> Confirm{"Confirm with user (unless --yes)"}
    Confirm -- "Declined" --> ExitCancel["Cancel & exit 0"]
    Confirm -- "Cannot prompt" --> ExitErr
    Confirm -- "Confirmed" --> Download["Create temp dir, download over HTTPS, verify SHA-256"]
    Download --> Install["Install (only this step is elevated, if required)"]
    Install --> Verify["Verify installed go & check PATH shadowing (unprivileged)"]
    Verify --> Cleanup["Remove temp files"]
    Cleanup --> Done["Exit 0"]
```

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
- Filter `Files` by `OS == runtime.GOOS`, `Arch == runtime.GOARCH`, and `Kind == desiredKind` (`"archive"` or `"installer"`).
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

Every `go` invocation sets `GOTOOLCHAIN=local` and removes `GOROOT` from the child environment. Otherwise a `go.mod` in the working directory can switch, or download, another toolchain, which is neither read-only nor the installed version.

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
| **Windows** | `%ProgramData%\chocolatey\lib\golang` exists, or binary under `%ProgramData%\chocolatey\` | `chocolatey` | `choco upgrade golang` |

If no manager matches:

| Platform | Signal Checked | Mode |
| :--- | :--- | :--- |
| **macOS** | `pkgutil --pkg-info org.golang.go` succeeds & `GOROOT == /usr/local/go` | `installer` (`.pkg`) |
| **Windows** | Official MSI product found by `UpgradeCode`, with an install location equal to `GOROOT` | `installer` (`.msi`) |
| **Any** | Standalone `<GOROOT>` with a `VERSION` file | `archive` |
| **Any** | No `go` on `PATH` and no standalone `GOROOT` at the default location | `not_installed` |

**Notes:**
- **Package manager guard:** Applies to the active Go and to the target `GOROOT` (including one given with `--goroot`). The user must remove the managed Go before `go-up` will install anything. `check` still reports status.
- **MSI detection:** Uses `MsiEnumRelatedProductsW` with the official `UpgradeCode`: `{22ea7650-4ac6-4001-bf29-f4b8775db1c0}` (amd64) or `{21ade9a3-3fdd-4ba6-bea6-c85abadc9488}` (arm64), as defined in `golang.org/x/build/internal/installer/windowsmsi` (both GUIDs were checked against that source in Phase 2). The `HKCU\Software\GoProgrammingLanguage` key is per user and is not used. Both codes are queried whatever the architecture of `go-up`, so a Go installed under emulation is still recognized.
- **`winget`:** `winget install GoLang.Go` runs the official `.msi` and cannot be reliably told apart from a manual MSI install, so it is treated as `installer` (`.msi`).

#### Mode Selection

- Fresh install defaults: Linux `archive` into `/usr/local/go`; macOS `installer` (`.pkg`); Windows `installer` (`.msi`).
- Existing install: the detected mode.
- `--goroot` selects `archive` under `--mode=auto`; combined with `--mode=installer` it is an error.
- `--mode=archive` on a `GOROOT` owned by the official `.pkg` / `.msi` is an error, because the installer's records would no longer match the files.
- `--mode=installer` installs to the installer's own location. If the current archive install is elsewhere, `go-up` warns that it remains.
- `--mode=installer` is unavailable on Linux.

---

### 3.4 `internal/download` (Download, Integrity & Temp Lifecycle)

1. **Workspace isolation:** Creates a unique temp directory per run, `os.MkdirTemp("", "go-up-*")`, used for downloads only. Its path is made absolute, so a relative `TMPDIR` cannot make it depend on the working directory.
2. **Guaranteed cleanup:** Deletes the temp directory on completion, cancellation, error, or `SIGINT` / `SIGTERM` (except during a native installer, see 3.5). Signals cancel a context (`signal.NotifyContext`) so that deferred cleanup runs, and `main` exits with the code returned by `run()`. The package does not wrap `signal.NotifyContext`: the caller creates the context, releases the handler after the first signal (`go func() { <-ctx.Done(); stop() }()`) so that a second Ctrl-C is not swallowed during cleanup, and defers `Workspace.Close`. A cancelled `Download` removes its partial file and returns an error wrapping `context.Canceled`, which the CLI maps to `interrupted`.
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

1. **Preflight (before downloading):** Determine whether root is required (an archive install where `GOROOT` or its parent is not writable, or a silent `.pkg` install). With `--no-elevate`, fail with `elevation_required`. Without a terminal, `sudo -n` is used so the run fails instead of waiting for a password.
2. Download and verification run as the invoking user.
3. `go-up` runs `sudo -- <absolute path of go-up> __install ...` (hidden command), passing the artifact path, SHA-256, kind, version, `GOROOT`, and language.
4. The privileged step copies the artifact into a root-only temp directory, verifies the SHA-256 **of that copy** (the original is user-writable), applies the `GOROOT` guard again, installs, and returns one JSON result on stdout; progress goes to stderr.

Do not grant passwordless `sudo` for `go-up`: the hidden command installs the artifact it is given. Running `sudo go-up` produces a warning, because detection then sees root's `PATH`.

**Windows.** `go-up` does not elevate itself. If an archive target is not writable, it fails with instructions to use an elevated terminal. The interactive MSI shows its own UAC prompt. A silent MSI install without administrator rights fails with `elevation_required`.

#### B. Archive Mode (`archive`: Linux `.tar.gz`, macOS `.tar.gz`, Windows `.zip`)

Upgrading an archive-based Go installation **must never extract over an existing `GOROOT`**, as stale standard-library files cause build errors.

1. **`GOROOT` guard:** Resolve symlinks, then require the target to be (a) absent, (b) an empty directory, or (c) a recognized Go root (`VERSION` begins with `go` and `bin/go` exists). It must never be a filesystem root, the home directory, or a source checkout (contains `.git`). Otherwise fail with `unsafe_goroot`.
2. **Stage extraction:** Extract into `<parent of GOROOT>/.go-up-staging-*`, on the same filesystem as `GOROOT` (the system temp directory is often a different filesystem, where `os.Rename` fails).
   - All writes go through `os.Root`; entry names must satisfy `filepath.IsLocal` and be under `go/`.
   - Only directories and regular files are accepted. Symlinks, hard links, and special files are rejected (official archives contain none).
   - Permissions are set explicitly, so a restrictive `umask` cannot make Go unreadable to other users.
   - Verify that the staged `go/bin/go` (or `go.exe`) exists.
3. **Backup & swap:**
   - `SIGINT` / `SIGTERM` are held from here until step 4 finishes.
   - Rename `GOROOT` to `<parent>/.go-up-backup-*`, then rename the staged `go` directory to `GOROOT`.
   - If the first rename fails (mount point, or files in use on Windows by `go` / `gopls`), nothing changes. If the second fails, restore the backup.
4. **Verify & clean:**
   - Run `<GOROOT>/bin/go version` and compare it with the target.
   - On success, delete the backup. If deletion fails, warn with its path.
   - On failure, remove the new tree and restore the backup. If the restore fails, keep the backup, print its path, and fail with `rollback_failed`.
5. **Interrupted runs:** A leftover `.go-up-backup-*` (after `SIGKILL` or power loss) is reported with the restore command and never deleted automatically. If `GOROOT` is also missing, `go-up` stops with `leftover_backup`. Leftover staging directories are reported too.

#### C. macOS Installer Mode (`installer`: `.pkg`)

The official package removes `/usr/local/go` before installing and has no rollback; the confirmation prompt says so when a Go installation exists there.

- **Default (interactive GUI):** Run `open -W <tmpDir>/<file>.pkg`. Per `open(1)`, this waits until Installer exits, including an instance that was already open, so `go-up` tells the user to quit Installer to finish. Because `open` does not report cancellation, an unchanged installed version—or Go remaining absent after a fresh install—is reported as `cancelled` (exit `0`). For a reinstall of the same version this cannot be detected, and `go-up` says so.
- **Silent (`--silent` / `--unattended`):** Run `installer -pkg <file>.pkg -target /` through the privileged step.

#### D. Windows Installer Mode (`installer`: `.msi`)

- **Default (interactive GUI):** `msiexec /i <tmpDir>\<file>.msi`, run synchronously.
- **Silent (`--silent` / `--unattended`):** `msiexec /i <tmpDir>\<file>.msi /qn /norestart`.
- **Reinstall:** add `REINSTALL=ALL REINSTALLMODE=vomus`; otherwise Windows Installer opens maintenance mode.
- **Downgrade:** allowed by the official package (`MajorUpgrade AllowDowngrades="yes"`).
- **Exit codes:** `0` success; `3010` success with `reboot_required`; `1602` cancelled by the user (`cancelled`, exit `0`); anything else is `install_failed`.

**Interruption during a native installer:** the installer may still be reading its file, so `go-up` keeps it and prints the path.

---

### 3.6 `internal/verify` (Post-Install & `PATH` Verification)

Runs in the unprivileged process after installation:
1. When Windows Installer returns `3010` (`reboot_required: true`), the new `go` binary may not be active until reboot. Skip the strict version-match check (`verification_failed`), set `path_verified: false`, exit `0` with `reboot_required: true`, and advise the user to reboot and verify `go version` afterward.
2. Otherwise, run `<targetGOROOT>/bin/go version` (with `GOTOOLCHAIN=local`) to confirm the installed version. In installer mode the target is `/usr/local/go` (`.pkg`) or the MSI install location.
3. Run `exec.LookPath("go")`:
   - **Case A: Not found on `PATH`:** Print localized instructions to add `<targetGOROOT>/bin` to `PATH` (Bash/Zsh on Unix; System Environment Variables / PowerShell on Windows). After a fresh `.pkg` / `.msi` install the running process still has the old `PATH`, so if the installer registered the entry, ask the user to open a new terminal instead. Never modify shell startup files or the Windows registry.
   - **Case B: Resolves to a different binary than `<targetGOROOT>/bin/go`:** Run `<pathGo> version` and warn that it shadows the newly installed Go, with instructions to adjust `PATH` order.
   - **Case C: Matches:** Confirm success with the active `go version` output.

---

### 3.7 `internal/cli` (Output & Build Metadata)

- Structured `--json` output uses `encoding/json/v2.MarshalWrite` with `jsontext.WithIndent("  ")`. Schemas, `status` values, and error codes are defined in [CLI.md](CLI.md).
- With `--json`, stdout holds exactly one JSON document; progress, warnings, and child process output go to stderr. Without it, warnings and errors go to stderr.
- Version metadata is injected with `ldflags`, falling back to `runtime/debug.ReadBuildInfo` for `go install` builds.

---

## 4. Security Considerations

- **HTTPS enforcement:** Reject plain HTTP URLs and any non-HTTPS redirect targets.
- **Strict JSON parsing:** `encoding/json/v2` rejects duplicate keys and invalid UTF-8 when decoding `go.dev` release metadata.
- **Integrity:** Mandatory SHA-256 verification before any extraction or installer execution, repeated inside the privileged step. This detects corrupted or tampered transfers, not a compromise of `go.dev`, which publishes both the files and the checksums.
- **Archive safety:** Extraction confined by `os.Root`; no links or special files.
- **Target safety:** The `GOROOT` guard prevents replacing a directory that is not a Go installation.
- **Privilege minimization:** Network access and downloads run unprivileged; only the install step runs as root.
- **No deletion without a verified replacement:** In archive mode, the existing `GOROOT` is removed only after the new one is verified.

---

## 5. Testing Strategy

Tests are table-driven. Prefer temporary directory trees and function fields (command runner, MSI query) over new interfaces.

1. **Unit tests (cross-platform, zero network):**
   - `internal/upstream`: `httptest.Server` with mock feed fixtures; version normalization; every row of the action table; OS/arch/kind selection.
   - `internal/detect`: every row of the detection matrix, path-segment false positives, `GOTOOLCHAIN=local` in the child environment, fresh install.
   - `internal/download`: streaming, SHA-256 pass/fail, oversized and stalled bodies, unsafe filenames, redirect downgrade rejection, temp cleanup.
   - `internal/install`: `GOROOT` guard (filesystem root, home, `GOPATH`, source checkout, symlinked `GOROOT`); traversal and link rejection; permissions under `umask 077`; swap with simulated failure and rollback; interrupt during swap; failed rollback keeps the backup; `sudo`, `installer`, and `msiexec` argument builders and exit codes.
   - `internal/i18n`: key and placeholder parity, resolution order, yes/no input.
   - `internal/verify`: `PATH` missing, shadowed, fresh-installer, and Windows `3010` (`reboot_required`) cases.
   - `internal/cli`: JSON-only stdout, `--version --json`, `--check` rejecting install-only flags, global `--lang`/`--help`, failure when it cannot prompt, no guard bypass, localized help, completion scripts for all four shells.
2. **CI:**
   - `go test ./...` on `ubuntu-latest`, `macos-latest`, and `windows-latest`.
   - Containerized Linux end-to-end upgrade and rollback of `/usr/local/go`. `go.dev` and `dl.google.com` are mapped to a mock server (`--add-host`) with a test CA trusted inside the container, so production code needs no URL override.
3. **Manual checks (macOS):** `.pkg` detection; GUI completion and cancellation; Installer already open (evaluate `open -n`); silent install; fresh-install `PATH` message; same-version reinstall.
4. **Manual checks (Windows):** MSI detection from another administrator account; GUI completion and cancellation; silent install with and without elevation; reinstall; downgrade; archive swap while `gopls` runs; Spanish UI detection; `chocolatey`, `scoop`, and `winget` installs.
