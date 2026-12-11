#!/bin/sh
# Builds the unsigned Windows installer package of go-up for one architecture, with wixl in a
# container (Dockerfile). Needs Docker; runs on any host that has it.
#
#   packaging/windows/build-msi.sh VERSION ARCH BINARY OUTDIR
#
#   VERSION  the release version, with or without its leading "v": 1.2.3, v1.2.3-rc.1
#   ARCH     amd64 or arm64
#   BINARY   the windows go-up.exe of that architecture, installed as %ProgramFiles%\go-up\go-up.exe
#   OUTDIR   where go-up-<version>-windows-<arch>.msi is written
#
# Windows Installer versions are major.minor.build, each a number: major and minor up to 255,
# build up to 65535. So VERSION is MAJOR.MINOR.PATCH, with an optional prerelease (-rc.1), which
# is left out of the ProductVersion; anything else, including build metadata (+...) and a fourth
# number, is refused.
set -eu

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
	invalid "$version" "Windows Installer allows up to 255.255.65535"
fi
productversion=$core

# The PE header of an executable of the architecture: "MZ" at the start, and at the offset that
# byte 60 gives, "PE\0\0" and the machine type (little-endian): 0x8664 amd64, 0xAA64 arm64.
case $arch in
amd64) machine=504500006486 ;;
arm64) machine=5045000064aa ;;
*)
	echo "$0: unsupported architecture: $arch (amd64 or arm64)" >&2
	exit 2
	;;
esac
if [ ! -f "$binary" ]; then
	echo "$0: $binary is not a file" >&2
	exit 1
fi
offset=$(od -An -tu1 -j60 -N4 "$binary" 2>/dev/null | awk '{ print $1 + $2 * 256 + $3 * 65536 + $4 * 16777216 }')
if [ "$(od -An -tx1 -N2 "$binary" | tr -d ' \n')" != 4d5a ] || [ -z "$offset" ] ||
	[ "$(od -An -tx1 -j"$offset" -N6 "$binary" 2>/dev/null | tr -d ' \n')" != "$machine" ]; then
	echo "$0: $binary is not a windows/$arch executable" >&2
	exit 1
fi

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
binary=$(cd "$(dirname "$binary")" && pwd)/$(basename "$binary")
mkdir -p "$outdir"
outdir=$(cd "$outdir" && pwd)

docker build --quiet --tag go-up-msitools:build "$here" >/dev/null
docker run --rm --network none --user "$(id -u):$(id -g)" --env HOME=/tmp \
	--volume "$root:/src:ro" --volume "$binary:/in/go-up.exe:ro" --volume "$outdir:/out" \
	go-up-msitools:build /src/packaging/windows/wixl-build.sh "$productversion" "$version" "$arch"
