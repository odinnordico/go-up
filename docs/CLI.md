# `go-up` CLI & Localization Specification

## 1. Command Overview

`go-up` is designed primarily as a single-command utility (`go-up`), with optional convenience subcommands (`check`, `version`, `completion`).

### Synopsis

```text
go-up [flags]
go-up check [flags]
go-up version [--json] [--lang <lang>]
go-up completion <bash|zsh|fish|powershell> [--lang <lang>]
go-up help [command] [--lang <lang>]
```

### Commands

| Command | Behavior |
| :--- | :--- |
| `go-up` | Default flow: fetches the latest Go release (or `--go-version`), inspects the local Go installation, prompts for confirmation (unless `--yes`), verifies SHA-256, installs/updates Go, verifies `PATH`, and removes temporary files. |
| `go-up check` | Shortcut for `go-up --check`. Reports installed vs. target Go version without downloading or modifying the system. |
| `go-up version` | Prints `go-up` version metadata (version tag, Git commit, commit date, Go build version). Supports `--json`. |
| `go-up completion` | Writes the completion script for the given shell to stdout. `go-up` does not install it or edit shell profiles. |
| `go-up help` | Prints localized command help. |

---

## 2. Flags

All update flags apply to the root `go-up` command. `--lang` and `--help` are global flags accepted by `go-up` and all subcommands (`check`, `version`, `completion`, `help`). `go-up check` and `go-up --check` are equivalent and accept only `--go-version`, `--mode`, `--goroot`, `--lang`, `--json`, `--exit-code`, and `--help`.

| Flag | Short | Type | Default | Description |
| :--- | :--- | :--- | :--- | :--- |
| `--yes` | `-y` | `bool` | `false` | Skip the confirmation prompt. |
| `--check` | `-c` | `bool` | `false` | Check for updates only; do not download or install. |
| `--go-version` | | `string` | `""` | Target a specific Go version (e.g., `1.27.5`, `go1.27.5`, `1.28rc1`) instead of the latest stable. Required to downgrade. |
| `--mode` | `-m` | `string` | `auto` | Installation mode: `auto`, `archive`, or `installer`. |
| `--silent` | | `bool` | `false` | Run the native installer (`.pkg` / `.msi`) without a GUI. |
| `--unattended` | | `bool` | `false` | Alias for `--silent`. |
| `--force` | `-f` | `bool` | `false` | Reinstall the target version when it is already installed. Does **not** bypass the package manager guard. |
| `--lang` | `-l` | `string` | `""` | UI language (`en`, `es`, or `es-419`). Overrides environment variables. |
| `--goroot` | | `string` | `""` | Target `GOROOT` for `archive` mode. Must be absent, empty, or an existing Go root. |
| `--json` | | `bool` | `false` | Output structured JSON instead of human-readable text. |
| `--exit-code` | | `bool` | `false` | With `check`, exit with status `2` when an install or upgrade is available. |
| `--no-elevate` | | `bool` | `false` | Do not use `sudo`; fail with instructions if permissions are insufficient. |
| `--version` | | `bool` | `false` | Print `go-up`'s own version (same as `go-up version`; supports `--json` and `--lang`). |
| `--help` | `-h` | `bool` | `false` | Show localized help text. |

### Validation Rules

- `--mode=installer` is an error on Linux (official Linux releases are `.tar.gz` archives only).
- `--goroot` selects `archive` mode; combined with `--mode=installer` it is an error.
- `--mode=archive` is an error when the target `GOROOT` belongs to the official `.pkg` / `.msi`.
- `--silent` / `--unattended` are ignored in `archive` mode.
- `--exit-code` without `check` / `--check` is an error.
- `--check` rejects install-only flags (`--yes`, `--silent`, `--unattended`, `--force`, `--no-elevate`) and `--version` with `invalid_arguments`.
- `--version` rejects install and check flags (`--check`, `--yes`, `--go-version`, `--mode`, `--silent`, `--unattended`, `--force`, `--goroot`, `--exit-code`, `--no-elevate`) with `invalid_arguments`.
- Without `--yes`, a change that needs confirmation fails with `confirmation_required` when stdin is not a terminal or `--json` is set.
- No flag bypasses the package manager guard.

---

## 3. Exit Codes

| Exit Code | Meaning |
| :---: | :--- |
| `0` | Success: Go is up to date (or newer than the target without `--go-version`), installation/update completed, `check` succeeded, or the user declined or cancelled. |
| `1` | Error: any of the codes in [5.3](#53-error-output---json-on-failure). |
| `2` | Install or upgrade available (only with `check` and `--exit-code`). |

---

## 4. Environment Variables

| Variable | Purpose |
| :--- | :--- |
| `GO_UP_LANG` | Language override (`en`, `es`, `es-419`). Highest priority after `--lang`. |
| `LC_ALL` / `LC_MESSAGES` / `LANG` | POSIX locale fallback chain (`es*` maps to `es-419`, otherwise `en`). On Windows, the user UI language is used when none is set. |
| `HTTP_PROXY` / `HTTPS_PROXY` / `NO_PROXY` | Standard Go HTTP proxy configuration for `go.dev` queries and downloads. |

`go-up` always runs `go` with `GOTOOLCHAIN=local`.

---

## 5. JSON Output Schemas (`--json`)

stdout contains exactly one JSON document; everything else goes to stderr.

### 5.1 Check Status (`go-up check --json`)

```json
{
  "installed": true,
  "current_version": "go1.27.0",
  "target_version": "go1.27.5",
  "action": "upgrade",
  "update_available": true,
  "os": "linux",
  "arch": "amd64",
  "detected_mode": "archive",
  "package_manager": "",
  "suggested_command": "",
  "goroot": "/usr/local/go",
  "go_binary": "/usr/local/go/bin/go",
  "artifact": {
    "filename": "go1.27.5.linux-amd64.tar.gz",
    "kind": "archive",
    "size": 70771336,
    "sha256": "174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91",
    "url": "https://go.dev/dl/go1.27.5.linux-amd64.tar.gz"
  }
}
```

| Field | Values |
| :--- | :--- |
| `installed`, `current_version`, `go_binary` | The Go checked: the active one, or the one at `--goroot`. `current_version` is empty when it cannot be read, which counts as unrecognized. |
| `os`, `arch` | The system `go-up` selects the file for: the operating system and the architecture of the machine (`amd64`, `arm64`). Under emulation, which is Rosetta 2 on Apple silicon and x64 emulation on Windows on ARM, `go-up` selects for the machine, so `arch` is `arm64` for an `amd64` build. The architecture of the Go that is installed is not compared: a later version, or `--force`, replaces it with one for the machine. On Windows on ARM, the official Go `.msi` packages of `amd64` and `arm64` have different upgrade codes, so installing one does not replace the other: uninstall the Go `.msi` of the other architecture first, or two Go products stay registered. |
| `action` | `none`, `install`, `upgrade`, `downgrade`, `replace` |
| `update_available` | `true` when `action` is `install` or `upgrade` (`false` for `downgrade` and `replace`) |
| `detected_mode` | `archive`, `installer`, `managed`, `not_installed`; `managed` when a manager owns the Go checked or, with `--goroot`, the active Go, since `go-up` installs over neither |
| `package_manager`, `suggested_command` | The manager, empty when none owns Go, and its command to get `target_version`: a version manager's (`mise`, `asdf`, …), which names the version, whatever the action; a package manager's (`brew`, `apt`, `scoop`, …), which moves to the latest release it offers, only for `install` and `upgrade` without `--go-version`. Empty otherwise, and when the manager has no command (Homebrew `go@<version>`, Nix). |
| `goroot` | Where `go-up` installs: the detected `GOROOT`, the one given with `--goroot`, the installer's own location for the installer over an archive, or the platform default for a fresh install; the managed `GOROOT` for a managed Go. Empty when the installed `GOROOT` cannot be determined. |
| `artifact` | The file `go-up` would install, selected for this system and mode; `null` when it would install nothing: `action` is `none`, or `detected_mode` is `managed` |

Without `--json`, `check` prints the lines of [Scenario A](#scenario-a-update-available-archive-mode-on-linux) (Scenario B for a fresh install) up to the blank line, then what `go-up` can do: `Go can be updated from go1.27.0 to go1.27.5.`, `Go go1.27.5 can be installed.`, `Go can be downgraded from go1.28rc1 to go1.27.5.`, `The unrecognized Go (…) can be replaced with go1.27.5.`, `Go is up to date.`, `The installed Go (go1.28rc1) is newer than the latest release (go1.27.5); no change is needed.`, or, for an unrecognized Go without `--go-version`, a hint to choose a version with it. For a managed Go, which `go-up` does not install over, the line only says what is available (`Go go1.27.5 is available.`, `Go go1.26.9 was requested; the installed Go is go1.27.5.`), followed by the manager's command, or the advice to use the manager, unless Go is up to date. With `--goroot`, `check` first applies the installation's guard to that directory (`unsafe_goroot`) unless a manager owns it or the active Go. `Requested Go:` replaces `Latest Go:` with `--go-version`. With `--json`, the progress line is not shown. Detection warnings, and a warning when `go-up` runs as root through `sudo` (Linux and macOS), go to stderr in both forms.

### 5.2 Install Result (`go-up --yes --json`)

```json
{
  "status": "updated",
  "previous_version": "go1.27.0",
  "installed_version": "go1.27.5",
  "mode": "archive",
  "goroot": "/usr/local/go",
  "path_verified": true,
  "path_shadowed": false,
  "shadow_binary": "",
  "reboot_required": false
}
```

`status` is one of `installed`, `updated`, `downgraded`, `replaced`, `reinstalled`, `up_to_date`, `cancelled`. `path_verified` is `true` when `go` on `PATH` resolves to the installed binary (set to `false` when `reboot_required` is `true` until reboot completes).

`previous_version` is the version detected before the run (empty for a fresh install). With `--mode=installer` over an archive installation elsewhere, which stays, it is the version in the installer's own location, and `status` describes that location: `installed` when no Go was there. `installed_version` is the version installed when the run ends: the target once it is installed, and the previous version for `up_to_date` and `cancelled`. A Go whose version is not one that `go-up` recognizes is left as it is without `--go-version`: `status` is then `up_to_date`. `goroot` is where Go is installed: for the `.msi`, the folder that Windows Installer records, which the user can change in the installer (`go-up` warns and reports the expected folder when Windows Installer does not say). `mode` is how the target is installed (`archive` or `installer`); for `up_to_date` it is the detected mode of the installed Go (`managed` for a Go that a manager owns, which is up to date). `shadow_binary` is the `go` that `PATH` resolves to when `path_shadowed` is `true`, and empty otherwise. When nothing is installed, `path_verified`, `path_shadowed` and `reboot_required` are `false`. With `--json`, `cancelled` means that the official installer was cancelled: no question is asked, since `--json` requires `--yes`. Notes, warnings, the `sudo` notice and the guidance of `PATH` verification go to stderr.

### 5.3 Error Output (`--json` on failure)

```json
{
  "status": "error",
  "code": "package_manager_managed",
  "message": "Detected Go installed via brew (/opt/homebrew/bin/go).\ngo-up does not modify an installation that another tool manages. To update Go, run:\n  brew upgrade go\n\nTo manage Go with go-up instead, first remove the Go that brew installed."
}
```

| Code | Cause |
| :--- | :--- |
| `invalid_arguments` | Unknown or conflicting flags, arguments, or language |
| `unsupported_mode` | Mode not available for this platform or installation |
| `confirmation_required` | Confirmation needed but no prompt is possible |
| `network` | Request or download failed |
| `version_not_found` | Requested Go version does not exist |
| `artifact_not_found` | No artifact for this OS, architecture, and mode |
| `checksum_mismatch` | Size or SHA-256 differs from upstream metadata |
| `package_manager_managed` | Go belongs to a package or version manager |
| `unsafe_goroot` | Target is not absent, empty, or a Go root |
| `leftover_backup` | `GOROOT` is missing and a backup from an interrupted run exists |
| `elevation_required` | Administrator privileges needed and not available |
| `install_failed` | Extraction or installer failed |
| `verification_failed` | Installed `go` does not report the target version |
| `rollback_failed` | The previous Go could not be restored; the backup path is in `message` |
| `filesystem_error` | A local file operation failed (disk full, permissions), including while downloading or writing the output |
| `internal_error` | An unexpected error; `message` has its details |
| `interrupted` | `SIGINT` / `SIGTERM` received, or `SIGHUP` on Unix (the terminal was closed); a signal that arrives once Go is installed and verified, `PATH` included, changes nothing: the run ends with exit status `0` and its status (such as `updated`) |

### 5.4 `go-up version --json`

```json
{
  "version": "v1.0.0",
  "commit": "4f2c9e1d7b3a5c8e0f6d2b9a1c4e7f3a8d5b0c6e",
  "date": "2026-12-08T00:00:00Z",
  "go_version": "go1.27.0",
  "os": "linux",
  "arch": "amd64"
}
```

`os` and `arch` are those the binary was built for, which differ from the machine's when it runs emulated; `check` reports the machine's. `commit` is the full Git commit and `date` the date of that commit (RFC 3339, UTC), not the time of the build, so that rebuilding a release gives the same binary. Both are empty when unknown, as in a `go install module@version` build, which has no version-control data; the text output then shows `unknown`.

---

## 6. Interactive Flows & Localization (`en` vs `es-419`)

### Language Guidelines for `es-419` (Latin American Spanish)

- **Register:** Formal (*usted*: *"¿Desea continuar?"*, *"Por favor..."*, *"Verifique su variable PATH"*).
- **Vocabulary:** Neutral Latin American technical terms (*archivo*, *carpeta*, *instalador*, *descargando*, *comprobando*, *paquete*). Avoid Spain-specific terms (*fichero*, *vosotros*, *ordenador*).
- **Confirmation input:** Accepts `s`, `sí`, `si`, `y`, `yes` (case-insensitive) as affirmative; `n`, `no`, or Enter defaults to cancel (`[s/N]`).

### Installation Flow

`go-up` prints the lines of `check` up to the blank line, then asks for confirmation unless `--yes` is given. The question goes to stderr, like the progress of the download, so that it is seen when stdout is redirected; the other lines go to stdout. The progress is the line of the download: it names the file and ends with its percentage. stdin must be a terminal for the question: a console, or on Windows the terminal of Cygwin or MSYS2, such as mintty in Git Bash. Before the question, a warning says when `--mode=installer` leaves an archive installation elsewhere, which may come first on `PATH`, and the notes of the macOS installer say whether it deletes a Go in `/usr/local/go`; nothing is run before the user agrees. Enter or the end of input answers no, which ends with `Cancelled; nothing was changed.` and exit code `0`; a signal at the question ends with `interrupted`. When `sudo` will run the install step, a line says so before it runs (on stderr with `--json`). Notes about the macOS installer, warnings, and the guidance of Scenario D go to stderr. A successful run ends with one line for its status: `Go go1.27.5 installed successfully in /usr/local/go.`, `Go updated successfully to go1.27.5.`, `Go changed successfully to the earlier version go1.27.5.`, `The unrecognized Go was replaced successfully with go1.27.5.`, or `Go go1.27.5 reinstalled successfully.`. A failed rollback, or a backup that blocks the installation (`leftover_backup`), names the backup and the command that restores it.

### Sample Output Comparison

#### Scenario A: Update Available (Archive Mode on Linux)

**English (`--lang en`):**
```text
Checking official Go releases...
Installed Go: go1.27.0 (/usr/local/go, mode: archive)
Latest Go:    go1.27.5 (linux/amd64)
Artifact:     go1.27.5.linux-amd64.tar.gz (67.5 MiB)

Update Go from go1.27.0 to go1.27.5? [y/N]: y
Downloading go1.27.5.linux-amd64.tar.gz... 100% (67.5 MiB of 67.5 MiB)
Verifying SHA-256 checksum... OK
Administrator privileges are required to write to /usr/local. Running the install step with sudo.
Backing up /usr/local/go and installing go1.27.5...
Verified: go version go1.27.5 linux/amd64
Cleaning up temporary files...
Go updated successfully to go1.27.5.
```

**Latin American Spanish (`--lang es-419`):**
```text
Consultando las versiones oficiales de Go...
Go instalado:   go1.27.0 (/usr/local/go, modo: archivo)
Última versión: go1.27.5 (linux/amd64)
Paquete:        go1.27.5.linux-amd64.tar.gz (67.5 MiB)

¿Desea actualizar Go de go1.27.0 a go1.27.5? [s/N]: s
Descargando go1.27.5.linux-amd64.tar.gz... 100% (67.5 MiB de 67.5 MiB)
Verificando suma SHA-256... Correcto
Se requieren privilegios de administrador para escribir en /usr/local. El paso de instalación se ejecutará con sudo.
Respaldando /usr/local/go e instalando go1.27.5...
Verificado: go version go1.27.5 linux/amd64
Eliminando archivos temporales...
Go se actualizó correctamente a go1.27.5.
```

#### Scenario B: Fresh Install (Go Not Installed)

**English (`--lang en`):**
```text
Checking official Go releases...
No existing Go installation was found on this system.
Latest Go: go1.27.5 (windows/amd64)
Mode:      installer (go1.27.5.windows-amd64.msi, 63.3 MiB)

Install Go go1.27.5? [y/N]:
```

**Latin American Spanish (`--lang es-419`):**
```text
Consultando las versiones oficiales de Go...
No se encontró una instalación previa de Go en este sistema.
Última versión: go1.27.5 (windows/amd64)
Modo:           instalador (go1.27.5.windows-amd64.msi, 63.3 MiB)

¿Desea instalar Go go1.27.5? [s/N]:
```

#### Scenario C: Package Manager Detected (Guardrail)

**English (`--lang en`):**
```text
Detected Go installed via brew (/opt/homebrew/bin/go).
go-up does not modify an installation that another tool manages. To update Go, run:
  brew upgrade go

To manage Go with go-up instead, first remove the Go that brew installed.
```

**Latin American Spanish (`--lang es-419`):**
```text
Se detectó que Go fue instalado mediante brew (/opt/homebrew/bin/go).
go-up no modifica instalaciones que administra otra herramienta. Para actualizar Go, ejecute:
  brew upgrade go

Si prefiere administrar Go con go-up, primero elimine el Go que instaló brew.
```

#### Scenario D: `PATH` Missing or Shadowed Warning

**English (`--lang en`):**
```text
Warning: Go was installed to /opt/go/bin/go, but 'go' on your PATH resolves to /usr/local/go/bin/go (go1.27.0).
Ensure /opt/go/bin appears before /usr/local/go/bin in your PATH.
```

**Latin American Spanish (`--lang es-419`):**
```text
Advertencia: Go se instaló en /opt/go/bin/go, pero el comando 'go' en su PATH apunta a /usr/local/go/bin/go (go1.27.0).
Asegúrese de que /opt/go/bin aparezca antes que /usr/local/go/bin en su variable PATH.
```

#### Scenario E: Requested Downgrade (`--go-version`)

**English (`--lang en`):**
```text
Downgrade Go from go1.28rc1 to go1.27.5? [y/N]:
```

**Latin American Spanish (`--lang es-419`):**
```text
¿Desea cambiar Go de go1.28rc1 a la versión anterior go1.27.5? [s/N]:
```

#### Scenario F: Replacing an Unrecognized Local Version (`--go-version`)

**English (`--lang en`):**
```text
Replace unrecognized Go (devel go1.28-abc1234) with go1.27.5? [y/N]:
```

**Latin American Spanish (`--lang es-419`):**
```text
¿Desea reemplazar Go no reconocido (devel go1.28-abc1234) por go1.27.5? [s/N]:
```
