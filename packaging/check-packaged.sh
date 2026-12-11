#!/bin/sh
# A post-build hook of .goreleaser.yaml: check-packaged.sh BINARY OS/ARCH
#
# The release attaches installers (macOS .pkg, Windows .msi), and the binary in each must be the
# one that the release builds, byte for byte. Earlier jobs record the SHA-256 of the binaries in
# the installers in the file named by GO_UP_PACKAGED, one line "<sha256> <os>/<arch>" each; the
# release builds every binary again, and this hook compares.
#
# It fails closed. For a darwin or windows target, GO_UP_PACKAGED must name a readable file with
# exactly one line for the target, whose hash is 64 lowercase hex digits (a CR before the line
# end is ignored), and the binary must have that hash. A variable that is unset, empty or names
# a directory, an empty file, a missing, duplicate or malformed line, or a different hash stops
# the release before anything is published. It also stops it when GO_UP_INSTALLERS, the folder
# of the installers being attached, is set and GO_UP_PACKAGED is not.
#
# It does nothing only when neither variable is set (a snapshot or a local build), and for
# targets that no installer holds (linux).
set -eu

fail() {
	echo "$0: $1 ($2): $3" >&2
	exit 1
}

case $2 in
darwin/* | windows/*) ;;
*) exit 0 ;;
esac

if [ -z "${GO_UP_PACKAGED+x}" ]; then
	if [ -z "${GO_UP_INSTALLERS+x}" ]; then
		exit 0
	fi
	fail "$1" "$2" "GO_UP_INSTALLERS is set, so the installers' binaries must be listed, but GO_UP_PACKAGED is not set"
fi
[ -n "$GO_UP_PACKAGED" ] || fail "$1" "$2" "GO_UP_PACKAGED is empty"
[ -f "$GO_UP_PACKAGED" ] && [ -r "$GO_UP_PACKAGED" ] || fail "$1" "$2" "GO_UP_PACKAGED ($GO_UP_PACKAGED) is not a readable file"

lines=$(tr -d '\r' <"$GO_UP_PACKAGED" | awk -v target="$2" '$2 == target')
case $lines in
'') fail "$1" "$2" "$GO_UP_PACKAGED has no line for the target" ;;
*"
"*) fail "$1" "$2" "$GO_UP_PACKAGED has more than one line for the target" ;;
esac
want=${lines%% *}
if [ "$lines" != "$want $2" ] || ! printf '%s\n' "$want" | grep -Eq '^[0-9a-f]{64}$'; then
	fail "$1" "$2" "the line for the target in $GO_UP_PACKAGED is not '<64 lowercase hex digits> $2'"
fi

got=$(sha256sum "$1" | cut -d ' ' -f 1)
if [ "$got" != "$want" ]; then
	fail "$1" "$2" "is not the binary in the installers: SHA-256 $got, not $want"
fi
