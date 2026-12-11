#!/bin/sh
# Table test of check-packaged.sh, which CI runs: sh packaging/check-packaged_test.sh
# Each case sets GO_UP_PACKAGED and GO_UP_INSTALLERS ("-" leaves it unset) and the target.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

printf 'go-up' >"$work/bin"
hash=$(sha256sum "$work/bin" | cut -d ' ' -f 1)
other=$(printf '%s' "$hash" | tr '0-9a-f' '1-9a-f0')
mkdir "$work/dir"
: >"$work/empty"
printf '%s windows/amd64\n' "$hash" >"$work/good"
printf '%s windows/amd64\r\n%s darwin/arm64\r\n' "$hash" "$other" >"$work/crlf"
printf '%s darwin/arm64\n' "$other" >"$work/otherline"
printf '%s windows/amd64\n%s windows/amd64\n' "$hash" "$hash" >"$work/dup"
printf ' windows/amd64\n' >"$work/nohash"
printf '%s windows/amd64\n' "$other" >"$work/wrong"
printf '%s windows/amd64\n' "$(printf '%s' "$hash" | tr a-f A-F)" >"$work/upper"
printf '%s windows/amd64\n' "$(printf '%s' "$hash" | cut -c 1-63)" >"$work/short"
printf '%s windows/amd64 extra\n' "$hash" >"$work/extra"

failed=0
check() { # name want target packaged installers
	got=0
	(
		unset GO_UP_PACKAGED GO_UP_INSTALLERS
		[ "$4" = - ] || export GO_UP_PACKAGED="$4"
		[ "$5" = - ] || export GO_UP_INSTALLERS="$5"
		sh "$here/check-packaged.sh" "$work/bin" "$3"
	) >/dev/null 2>&1 || got=$?
	if [ "$got" -eq "$2" ]; then
		echo "ok   $1"
	else
		echo "FAIL $1: exit $got, want $2"
		failed=1
	fi
}

check 'neither variable set (snapshot)' 0 windows/amd64 - -
check 'linux is not in an installer' 0 linux/amd64 "$work/wrong" "$work"
check 'good record' 0 windows/amd64 "$work/good" "$work"
check 'good record, no installers variable' 0 windows/amd64 "$work/good" -
check 'CRLF record' 0 windows/amd64 "$work/crlf" "$work"
check 'installers set, record not' 1 windows/amd64 - "$work"
check 'record variable empty' 1 windows/amd64 '' "$work"
check 'record variable empty, no installers' 1 windows/amd64 '' -
check 'record is a directory' 1 windows/amd64 "$work/dir" "$work"
check 'record is missing' 1 windows/amd64 "$work/missing" "$work"
check 'record is empty' 1 windows/amd64 "$work/empty" "$work"
check 'no line for the target' 1 windows/amd64 "$work/otherline" "$work"
check 'line without hash' 1 windows/amd64 "$work/nohash" "$work"
check 'duplicate line' 1 windows/amd64 "$work/dup" "$work"
check 'different hash' 1 windows/amd64 "$work/wrong" "$work"
check 'upper-case hash' 1 windows/amd64 "$work/upper" "$work"
check 'short hash' 1 windows/amd64 "$work/short" "$work"
check 'extra field' 1 windows/amd64 "$work/extra" "$work"

exit "$failed"
