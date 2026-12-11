#!/bin/sh
# Runs inside the image of the Dockerfile; build-msi.sh starts it, after checking its arguments.
#
#   wixl-build.sh PRODUCT_VERSION FULL_VERSION ARCH
#
# It reads /src (the repository, read-only) and /in/go-up.exe, and writes
# /out/go-up-<full>-windows-<arch>.msi, only when the package holds that go-up.exe, byte for byte,
# and the PATH entry, and has the platform of ARCH.
set -eu

productversion=$1
fullversion=$2
arch=$3
binary=/in/go-up.exe
license=/src/LICENSE
notices=/src/THIRD_PARTY_NOTICES.txt
msi=/out/go-up-$fullversion-windows-$arch.msi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
built=$work/go-up.msi

# The platform of the package is the Template of its summary information.
case $arch in
amd64) template='x64;1033' ;;
arm64) template='Arm64;1033' ;;
*)
	echo "$0: unsupported architecture: $arch" >&2
	exit 2
	;;
esac

# A GUID made from a string: the same inputs give the same ProductCode. The package code and the
# creation time are the build's, so two builds of the same inputs are not byte-identical.
guid() {
	printf '%s' "$1" | sha256sum | cut -c1-32 |
		sed -E 's/^(.{8})(.{4}).(.{3}).(.{3})(.{12})$/\1-\2-4\3-8\4-\5/'
}
inputs="$fullversion $arch $(sha256sum "$binary" "$license" "$notices" | cut -d ' ' -f 1 | tr '\n' ' ')"

# wixl 0.106 knows the architectures x86, ia64 and x64, and not arm64. A package for arm64 is the
# one for x64 (64-bit components, in the 64-bit Program Files, which is the native one on arm64)
# with the platform of its summary information changed, below.
wixl --arch x64 \
	-D "Version=$productversion" -D "FullVersion=$fullversion" \
	-D "ProductCode=$(guid "product $inputs")" \
	-D "Binary=$binary" -D "License=$license" -D "Notices=$notices" \
	-o "$built" /src/packaging/windows/go-up.wxs

# A value of the summary information; msiinfo ends its lines with CR LF.
summary() {
	msiinfo suminfo "$built" | tr -d '\r' | sed -n "s/^$1: //p"
}
if [ "$arch" = arm64 ]; then
	msibuild "$built" -s "$(summary Subject)" "$(summary Author)" "$template" "$(summary 'Revision number (UUID)')"
fi
if [ "$(summary Template)" != "$template" ]; then
	echo "$0: the package has the platform '$(summary Template)', not '$template'" >&2
	exit 1
fi

mkdir "$work/extracted"
msiextract -C "$work/extracted" "$built" >/dev/null
found=$(find "$work/extracted" -name go-up.exe)
if [ -z "$found" ] || [ "$(printf '%s\n' "$found" | wc -l)" -ne 1 ] ||
	[ "$(sha256sum <"$found")" != "$(sha256sum <"$binary")" ]; then
	echo "$0: the package does not hold go-up.exe as it was given" >&2
	exit 1
fi
# Set on install and removed on uninstall (=-), in the environment of the machine (*). The first
# column, the identifier of the row, is made up by wixl.
if [ "$(msiinfo export "$built" Environment | tr -d '\r' | tail -n +4 | cut -f 2-)" != "$(printf '%s\t%s\t%s' '=-*PATH' '[~];[INSTALLDIR]' GoUp)" ]; then
	echo "$0: the package does not have the PATH entry, and only it, in the Environment table" >&2
	exit 1
fi
cp "$built" "$msi"
