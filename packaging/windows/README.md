# Windows installer package

`build-msi.sh` builds the unsigned Windows Installer package of go-up for one architecture, with
`wixl` from [msitools](https://gitlab.gnome.org/GNOME/msitools) (LGPL; no EULA or fee) in a
container, so that it runs on any host with Docker, Windows excluded. The installers workflow
(`.github/workflows/installers.yml`) runs it on every push to `main`, which publishes nothing,
and for every `v*` tag, when the release workflow attaches `go-up-<version>-windows-amd64.msi`
and `go-up-<version>-windows-arm64.msi` to the release, listed in its `checksums.txt`.

```bash
packaging/windows/build-msi.sh VERSION ARCH BINARY OUTDIR
# for example, from a GOOS=windows build:
packaging/windows/build-msi.sh v1.2.3 amd64 ./go-up.exe ./out
```

| File | Purpose |
| :--- | :--- |
| `build-msi.sh` | Checks its arguments, builds the image and runs `wixl-build.sh` in it |
| `wixl-build.sh` | Runs in the container: compiles `go-up.wxs`, then checks the package |
| `go-up.wxs` | The package: files, `PATH` entry, upgrade rules, Programs and Features |
| `Dockerfile` | Debian 13 with wixl and msitools, pinned |
| `test-msi.ps1` | Installs, upgrades and removes the package of the machine's architecture on Windows (the `msi-test` jobs) |

## Contents

- `%ProgramFiles%\go-up\go-up.exe`, `LICENSE` and `THIRD_PARTY_NOTICES.txt`, in the 64-bit
  Program Files for both architectures. The folder cannot be changed. There is no installer
  window, only the progress of Windows Installer.
- The folder is appended to the `PATH` of the machine and removed from it again on uninstall.
  Terminals opened afterwards find `go-up`; those already open do not.
- An entry in Settings → Apps and in Programs and Features (publisher "go-up project", with the
  project URLs and the version), without a Change button.
- It is installed for all users, so it needs an administrator: Windows asks for consent and
  shows an unknown publisher, since the package is not signed. A silent install without
  administrator rights fails.

## Install and uninstall

```powershell
# Install: double-click the file, or, from an elevated prompt:
msiexec /i go-up-1.2.3-windows-amd64.msi /qn
msiexec /i go-up-1.2.3-windows-amd64.msi /qn /l*v install.log   # with a log

# Uninstall: Settings → Apps → Installed apps → go-up → Uninstall, or Programs and Features, or:
msiexec /x go-up-1.2.3-windows-amd64.msi /qn
```

Use the package of the processor: `amd64` for x64 Windows, `arm64` for ARM64 Windows. Windows
x64 refuses the `arm64` package; ARM64 Windows also runs the `amd64` one, under emulation, which
is not what to install.

The official Go `.msi` packages of `amd64` and `arm64` also have different upgrade codes. On
Windows on ARM, uninstall the Go `.msi` of the other architecture before installing Go for the
other one with go-up, or two Go products stay registered.

## Versions and upgrades

- **ProductVersion:** Windows Installer versions are `major.minor.build`, numbers only, up to
  `255.255.65535`. A tag `vMAJOR.MINOR.PATCH` maps to itself. A prerelease (`v1.2.3-rc.1`) maps
  to `1.2.3`, and the release version, with its prerelease, is in the file name, in the summary
  and in the Comments of Programs and Features. A build of `main` is a prerelease too
  (`0.0.0-SNAPSHOT-4f2c9e1`, or `1.2.3-SNAPSHOT-4f2c9e1` after the tag `v1.2.3`), so it maps to
  `0.0.0`, or `1.2.3`. Anything else (`1.2`, `1.2.3.4`, `1.2.3+build`,
  a number above its limit, a leading zero) is refused by `build-msi.sh`, which stops the
  release.
- **Upgrades:** all packages share one `UpgradeCode`, amd64 and arm64 alike: there is one go-up
  per machine, in one folder. Installing a later version, or the package of the other
  architecture where the machine accepts it, replaces the installed one. The old one is removed
  first and then the new one installed, so the `PATH` has the folder once.
- **Same ProductVersion:** a prerelease and its release have the same ProductVersion, and
  installing either replaces the other. Windows Installer cannot order them.
- **Downgrades:** installing an earlier ProductVersion is refused with the message "A newer
  version of go-up is already installed."
- **ProductCode:** it comes from the version, the architecture and the SHA-256 of the files, so
  the same inputs give the same one and any other change gives a new one, which replacing a
  package requires.

## How it is built and checked

- The image is `debian:trixie-slim`, pinned by digest, with wixl, wixl-data and msitools at the
  version in the `Dockerfile` (0.106; `<Environment>`, which edits the `PATH`, needs 0.105 or
  later, and Ubuntu 24.04 ships 0.103). Dependabot updates the digest, and not the apt version:
  when Debian replaces it, the build fails, and the `Dockerfile` names where to find the new one.
- wixl 0.106 has no arm64 target. The arm64 package is the x64 one, whose components are
  64-bit and install in the 64-bit Program Files, which is the native one on ARM64, with the
  platform of its summary information set to `Arm64`. Windows Installer then accepts it only
  on ARM64.
- wixl 0.106 writes the `-` of the `PATH` entry (`=-*PATH`: set on install, remove on
  uninstall, in the machine's environment) for `Permanent="yes"`, which WiX reads the other way
  round; the build checks the row, so a wixl that changes this fails instead of leaving the
  folder in the `PATH` after uninstall.
- `wixl-build.sh` extracts the package with `msiextract` and fails unless it holds the given
  `go-up.exe` byte for byte, with the platform and the `PATH` row above.
- The package is not byte-for-byte reproducible: it records its own creation time and package
  code. The release checks instead that the binary inside is the release's own: each
  `msi-test` job records the SHA-256 of the `go-up.exe` that it really installed, and the
  GoReleaser job refuses to publish unless its own build is the same (`../check-packaged.sh`).
- The `msi-test` jobs run `test-msi.ps1` on a Windows runner of each architecture:
  `windows-latest` (x64) with the `amd64` package, and `windows-11-arm` (ARM64) with the
  `arm64` one. It picks the package of the architecture of Windows, not of its own process. It
  installs it, and checks the version, that `go-up version` reports the architecture of the
  package, the files, the entry of Programs and Features and that the `PATH` of the machine is
  the old one plus the folder, once and last, of the same kind of registry value; upgrades it
  with a package of the next patch version; checks that an earlier one is refused; and
  uninstalls it with `msiexec /x`, checking that the folder, the `PATH` item and the entry are
  gone. On x64 Windows it also checks that the `arm64` package is refused (error 1633); on
  ARM64 Windows nothing is expected to be refused, as it runs `amd64` packages too. It runs
  `msiexec` again, up to three times, when another installation is in progress (1618).
- It does not restore anything on failure. After a failed run on a machine of your own, go-up
  may be left installed, with its `PATH` item: remove it before running the script again.
- To repeat a failed release, re-run all its jobs, not only the failed ones. The packages of
  one run are kept for a day, and a package built again for the same version has another package
  code, so the records and the tests of the first one would no longer be about it.

## Signing

None. SmartScreen may warn about the file, and the consent prompt shows an unknown publisher;
choose *More info* → *Run anyway*. Check the SHA-256 against `checksums.txt` first.

## Go's own installer

go-up looks for the official Go installation by the `UpgradeCode` of Go's own package. This
package has another one, so neither affects the other.
