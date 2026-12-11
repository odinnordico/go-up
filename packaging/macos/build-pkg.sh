#!/bin/sh
# Builds the unsigned macOS installer package of go-up for one architecture. Runs on macOS.
#
#   packaging/macos/build-pkg.sh VERSION ARCH BINARY OUTDIR
#
#   VERSION  the release version, with or without its leading "v": 1.2.3, v1.2.3-rc.1; the same
#            rule as packaging/windows/build-msi.sh, so that both installers accept the same tags
#            (below)
#   ARCH     amd64 or arm64
#   BINARY   the darwin go-up binary of that architecture, installed as /usr/local/bin/go-up
#   OUTDIR   where go-up-<version>-darwin-<arch>.pkg is written
#
# The version is MAJOR.MINOR.PATCH, numbers without leading zeros (major and minor up to 255,
# patch up to 65535), with an optional prerelease of letters, digits, dots and hyphens (-rc.1,
# -SNAPSHOT-4f2c9e1). Anything else, including build metadata (+...) and a fourth number, is
# refused.
#
# The license pane of the installer shows LICENSE and THIRD_PARTY_NOTICES.txt of the repository.
#
# When SOURCE_DATE_EPOCH is set, the installed file gets that modification time, so that the
# payload does not depend on when the package is built; the release workflow sets it to the
# time of the commit.
set -eu

identifier=io.github.odinnordico.go-up

invalid() {
	echo "$0: invalid version: $1 ($2)" >&2
	exit 2
}

if [ $# -ne 4 ]; then
	echo "usage: $0 VERSION ARCH BINARY OUTDIR" >&2
	exit 2
fi
version=${1#v}
arch=$2
binary=$3
outdir=$4

core=${version%%-*}
prerelease=${version#"$core"}
case $core in
'' | .* | *. | *..* | *[!0-9.]*) invalid "$1" "expected MAJOR.MINOR.PATCH, optionally followed by -PRERELEASE" ;;
esac
case $prerelease in
'') ;;
-) invalid "$1" "empty prerelease" ;;
-*[!0-9A-Za-z.-]*) invalid "$1" "a prerelease holds only letters, digits, dots and hyphens" ;;
esac
oldifs=$IFS
IFS=.
# shellcheck disable=SC2086 # split on the dots, which holds only digits and dots
set -- $core
IFS=$oldifs
if [ $# -ne 3 ]; then
	invalid "$version" "expected MAJOR.MINOR.PATCH"
fi
for field in "$1" "$2" "$3"; do
	case $field in
	0 | [1-9]*) ;;
	*) invalid "$version" "empty numbers and leading zeros are not allowed" ;;
	esac
done
if [ ${#1} -gt 3 ] || [ ${#2} -gt 3 ] || [ ${#3} -gt 5 ] || [ "$1" -gt 255 ] || [ "$2" -gt 255 ] || [ "$3" -gt 65535 ]; then
	invalid "$version" "up to 255.255.65535"
fi
# The first 8 bytes of a 64-bit Mach-O executable of the architecture: the magic number and the
# CPU type, little-endian.
case $arch in
amd64) header=cffaedfe07000001 ;;
arm64) header=cffaedfe0c000001 ;;
*)
	echo "$0: unsupported architecture: $arch (amd64 or arm64)" >&2
	exit 2
	;;
esac
if [ "$(uname -s)" != Darwin ]; then
	echo "$0: pkgbuild and productbuild run only on macOS" >&2
	exit 1
fi

# A binary of the other architecture, or a universal one, would install the wrong go-up.
if [ "$(od -An -tx1 -N8 "$binary" | tr -d ' \n')" != "$header" ]; then
	echo "$0: $binary is not a darwin/$arch executable" >&2
	exit 1
fi

here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/go-up-pkg.XXXXXX")
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM

# The root of the payload is /usr/local/bin itself, so that the package lists no other
# directory and leaves the owner and mode of those above it alone.
mkdir -m 0755 "$work/root"
mkdir "$work/resources"
install -m 0755 "$binary" "$work/root/go-up"
if [ -n "${SOURCE_DATE_EPOCH:-}" ]; then
	stamp=$(TZ=UTC date -r "$SOURCE_DATE_EPOCH" +%Y%m%d%H%M.%S)
	TZ=UTC touch -t "$stamp" "$work/root/go-up" "$work/root"
fi
{
	printf 'go-up: license\n--------------\n\n'
	cat "$here/../../LICENSE"
	printf '\n\n==============================================================================\n\n'
	printf 'go-up: third-party notices\n--------------------------\n\n'
	cat "$here/../../THIRD_PARTY_NOTICES.txt"
} >"$work/resources/LICENSE.txt"
sed -e "s/@VERSION@/$version/g" -e "s/@ARCH@/$arch/g" "$here/distribution.xml" >"$work/distribution.xml"

pkgbuild --root "$work/root" --install-location /usr/local/bin --ownership recommended \
	--identifier "$identifier" --version "$version" "$work/go-up.pkg"
mkdir -p "$outdir"
productbuild --distribution "$work/distribution.xml" --resources "$work/resources" \
	--package-path "$work" "$outdir/go-up-$version-darwin-$arch.pkg"
