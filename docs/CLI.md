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
| `go-up version` | Prints `go-up` version metadata (version tag, Git commit, build date, Go build version). Supports `--json`. |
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

### 5.3 Error Output (`--json` on failure)

```json
{
  "status": "error",
  "code": "package_manager_managed",
  "message": "Go is managed by Homebrew (/opt/homebrew/bin/go). go-up does not modify package-managed installations; run 'brew upgrade go'."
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
| `interrupted` | `SIGINT` / `SIGTERM` received, or `SIGHUP` on Unix (the terminal was closed) |

### 5.4 `go-up version --json`

```json
{
  "version": "v1.0.0",
  "commit": "abc1234",
  "date": "2026-12-08T00:00:00Z",
  "go_version": "go1.27.0",
  "os": "linux",
  "arch": "amd64"
}
```

---

## 6. Interactive Flows & Localization (`en` vs `es-419`)

### Language Guidelines for `es-419` (Latin American Spanish)

- **Register:** Formal (*usted*: *"¿Desea continuar?"*, *"Por favor..."*, *"Verifique su variable PATH"*).
- **Vocabulary:** Neutral Latin American technical terms (*archivo*, *carpeta*, *instalador*, *descargando*, *comprobando*, *paquete*). Avoid Spain-specific terms (*fichero*, *vosotros*, *ordenador*).
- **Confirmation input:** Accepts `s`, `sí`, `si`, `y`, `yes` (case-insensitive) as affirmative; `n`, `no`, or Enter defaults to cancel (`[s/N]`).

### Sample Output Comparison

#### Scenario A: Update Available (Archive Mode on Linux)

**English (`--lang en`):**
```text
Checking official Go releases...
Installed Go: go1.27.0 (/usr/local/go, mode: archive)
Latest Go:    go1.27.5 (linux/amd64)
Artifact:     go1.27.5.linux-amd64.tar.gz (67.5 MiB)

Update Go from go1.27.0 to go1.27.5? [y/N]: y
Downloading go1.27.5.linux-amd64.tar.gz...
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
Descargando go1.27.5.linux-amd64.tar.gz...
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
Detected Go installed via Homebrew (/opt/homebrew/bin/go).
go-up does not modify installations owned by a package manager. To update Go, run:
  brew upgrade go

To manage Go with go-up instead, remove the Homebrew package first.
```

**Latin American Spanish (`--lang es-419`):**
```text
Se detectó que Go fue instalado mediante Homebrew (/opt/homebrew/bin/go).
go-up no modifica instalaciones administradas por un gestor de paquetes. Para actualizar Go, ejecute:
  brew upgrade go

Si prefiere administrar Go con go-up, primero elimine el paquete de Homebrew.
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
