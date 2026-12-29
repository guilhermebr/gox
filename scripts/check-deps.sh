#!/usr/bin/env bash
# check-deps.sh: prove that an example binary does (or does not) link a module,
# or that a package does not import another.
#
# Usage:
#   scripts/check-deps.sh <example-dir> absent    <module-path>...
#   scripts/check-deps.sh <example-dir> present   <module-path>...
#   scripts/check-deps.sh <package-dir> no-import <package-path>...
#
# absent and present build the example and inspect `go version -m` on the
# binary. This is the ground truth for the import-as-opt-in rule: a service
# that does not import gox/postgres must not carry pgx in its binary, and one
# that does must.
#
# no-import reads `go list -deps` of the package in <package-dir> and fails
# when a named package is among them, directly or through another import. A
# path ending in /... names every package under it. Modules cannot answer
# this for the packages under pkg/: they live in the root module, so a binary
# that imports only pkg/log still lists the root module as a dependency.
set -euo pipefail

if [ $# -lt 3 ]; then
	echo "usage: $0 <dir> absent|present|no-import <path>..." >&2
	exit 2
fi

dir=$1
mode=$2
shift 2

case "$mode" in
absent | present) ;;
no-import)
	imports=$(cd "$dir" && go list -deps .)
	fail=0
	for pkg in "$@"; do
		case "$pkg" in
		*/...) hit=$(awk -v prefix="${pkg%...}" 'index($0, prefix) == 1 { print; exit }' <<<"$imports") ;;
		*) hit=$(grep -m1 -x -F -- "$pkg" <<<"$imports" || true) ;;
		esac
		if [ -n "$hit" ]; then
			echo "FAIL: $dir imports $hit but must not import $pkg" >&2
			fail=1
		else
			echo "ok: $dir does not import $pkg"
		fi
	done
	exit $fail
	;;
*)
	echo "mode must be 'absent', 'present' or 'no-import', got '$mode'" >&2
	exit 2
	;;
esac

out=$(mktemp)
trap 'rm -f "$out"' EXIT

(cd "$dir" && go build -o "$out" .)
deps=$(go version -m "$out")

fail=0
for mod in "$@"; do
	if grep -qE "^\s+dep\s+$mod(\s|/)" <<<"$deps"; then
		found=1
	else
		found=0
	fi
	case "$mode" in
	absent)
		if [ "$found" = 1 ]; then
			echo "FAIL: $dir links $mod but must not" >&2
			fail=1
		else
			echo "ok: $dir does not link $mod"
		fi
		;;
	present)
		if [ "$found" = 0 ]; then
			echo "FAIL: $dir does not link $mod but must" >&2
			fail=1
		else
			echo "ok: $dir links $mod"
		fi
		;;
	esac
done

exit $fail
