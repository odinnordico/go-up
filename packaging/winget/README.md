# Winget manifest template

These files are a template of the [winget](https://learn.microsoft.com/windows/package-manager/)
manifest of go-up (schema 1.10.0). They are not published automatically: for a release, fill
them and submit them to [microsoft/winget-pkgs](https://github.com/microsoft/winget-pkgs)
under `manifests/o/odinnordico/go-up/<version>/`.

| Placeholder | Value |
| :--- | :--- |
| `${VERSION}` | The release version without the leading `v`, such as `1.2.3` |
| `${RELEASE_DATE}` | The release date, `YYYY-MM-DD` |
| `${SHA256_AMD64}`, `${SHA256_ARM64}` | The SHA-256 of `go-up_<version>_windows_amd64.zip` and `…_arm64.zip`, from the release's `checksums.txt` |

In a clone of your fork of winget-pkgs, with `TEMPLATE` set to this folder and the release's
`checksums.txt` downloaded to the clone's parent folder:

```bash
export VERSION=1.2.3 RELEASE_DATE=2026-01-31
export SHA256_AMD64=$(awk -v f="go-up_${VERSION}_windows_amd64.zip" '$2 == f {print $1}' ../checksums.txt)
export SHA256_ARM64=$(awk -v f="go-up_${VERSION}_windows_arm64.zip" '$2 == f {print $1}' ../checksums.txt)
out="manifests/o/odinnordico/go-up/$VERSION"; mkdir -p "$out"
for f in "$TEMPLATE"/odinnordico.go-up*.yaml; do
  envsubst '${VERSION} ${RELEASE_DATE} ${SHA256_AMD64} ${SHA256_ARM64}' < "$f" > "$out/${f##*/}"
done
winget validate --manifest "$out"   # on Windows
```

go-up is not code-signed, so SmartScreen may warn when it runs; the winget-pkgs review may ask
about it too.
