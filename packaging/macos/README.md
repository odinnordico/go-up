# macOS installer package

`build-pkg.sh` builds the unsigned installer package of go-up for one architecture with
`pkgbuild` and `productbuild`, on macOS. The installers workflow
(`.github/workflows/installers.yml`) runs it on every push to `main`, which publishes nothing,
and for every `v*` tag, when the release workflow attaches `go-up-<version>-darwin-amd64.pkg`
and `go-up-<version>-darwin-arm64.pkg` to the release, listed in its `checksums.txt`.

```bash
packaging/macos/build-pkg.sh VERSION ARCH BINARY OUTDIR
# for example, from a release archive or a GOOS=darwin build:
packaging/macos/build-pkg.sh 1.2.3 arm64 ./go-up ./out
```

- **Contents:** `/usr/local/bin/go-up` only, owned by `root:wheel`, mode `0755`. The payload
  starts at `/usr/local/bin`, so the package lists no directory above it. There are no scripts.
- **Identifier:** `io.github.odinnordico.go-up`, with the release version without its `v`.
- **Requirements:** macOS 13 Ventura or later, the minimum of binaries built by Go 1.27.
- **Architecture:** each package installs only on its kind of Mac (`distribution.xml`). The
  `arm64` go-up does not run on an Intel Mac at all, and the `amd64` one would run on Apple
  silicon only under Rosetta 2, which is optional there, so Apple silicon is told to install the
  native package. (go-up installs the Go of the architecture of the machine, not of its own
  binary, so the architecture of Go is not the reason.)
- **License pane:** the installer shows `LICENSE` followed by `THIRD_PARTY_NOTICES.txt`, each
  under a heading, as one text. Only `/usr/local/bin/go-up` is installed; the files are not.
- **Reproducibility:** with `SOURCE_DATE_EPOCH` set, which the workflow takes from the commit,
  the installed file has that modification time. The package itself records when it was built,
  so two builds differ; the release workflow checks instead that the binary inside each package
  is the release's own (`../check-packaged.sh`).
- **Signing:** none. Gatekeeper refuses to open the package from Finder; choose *Open Anyway* in
  System Settings → Privacy & Security, or install it from Terminal:
  `sudo installer -pkg go-up-1.2.3-darwin-arm64.pkg -target /`.

## Tests

The installers workflow installs each package on a Mac of its kind with `installer`:
`macos-latest` (Apple silicon) the `arm64` one and `macos-15-intel` the `amd64` one. It checks
that `/usr/local/bin` keeps its owner and mode, that `go-up version` reports the version that
was built and the architecture of the package, that the binary is the one recorded from the
package with `pkgutil --expand-full`, and that removing it (below) leaves nothing. Then it
installs the package of the other kind of Mac, which `installationCheck()` must refuse: the job
fails if `installer` accepts it. A refusal on a real Mac has been checked by hand only; the
first run on `main` shows whether `installer` honors it in a runner.

## Uninstall

macOS packages have no uninstaller. Remove the file and the receipt:

```bash
sudo rm /usr/local/bin/go-up
sudo pkgutil --forget io.github.odinnordico.go-up
```

This package does not affect how go-up detects Go: an installation of the official Go package
is recognized by its own receipt, `org.golang.go`, and by `/usr/local/go`, neither of which this
package touches.
