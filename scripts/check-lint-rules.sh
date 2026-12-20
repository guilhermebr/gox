#!/usr/bin/env bash
# check-lint-rules.sh: prove the depguard dependency rules actually fire.
#
# A depguard rule whose file glob silently stops matching reports nothing and
# looks green. This script plants a deliberate violation (a pkg/* package
# importing the root package), runs golangci-lint, and requires the finding.
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
fixture="$root/pkg/zz_depguard_probe"

cleanup() { rm -rf "$fixture"; }
trap cleanup EXIT

if [ -e "$fixture" ]; then
	echo "fixture dir $fixture already exists; refusing to overwrite" >&2
	exit 2
fi

mkdir -p "$fixture"
cat >"$fixture/probe.go" <<'EOF'
// Package zz_depguard_probe is a temporary fixture planted by scripts/check-lint-rules.sh.
package zz_depguard_probe

import _ "github.com/guilhermebr/gox" // deliberate violation: pkg/* must not import the root
EOF

out=$(cd "$root" && golangci-lint run --config "$root/.golangci.yml" ./pkg/zz_depguard_probe/... 2>&1 || true)

if ! grep -q "is not allowed from list 'pkg'" <<<"$out"; then
	echo "FAIL: depguard did not flag pkg/* importing the root package. Output:" >&2
	echo "$out" >&2
	exit 1
fi
echo "ok: depguard pkg rule fires on a pkg/* -> root import"

# The same for the exhaustiveness linters, against this repository's config
# and the preset `gox new` gives every service: a switch that misses an enum
# member or a variant of a sealed interface must fail lint.
cat >"$fixture/probe.go" <<'EOF'
// Package zz_depguard_probe is a temporary fixture planted by scripts/check-lint-rules.sh.
package zz_depguard_probe

// Status is an enum.
type Status string

// The statuses.
const (
	Open   Status = "open"
	Closed Status = "closed"
)

// Label misses Closed.
func Label(s Status) string {
	switch s {
	case Open:
		return "open"
	}
	return ""
}

// Payment is a sealed union: only this package can add a variant.
//
//sumtype:decl
type Payment interface{ payment() }

// Card is a variant.
type Card struct{}

// Bank is a variant.
type Bank struct{}

func (Card) payment() {}
func (Bank) payment() {}

// Describe misses Bank.
func Describe(p Payment) string {
	switch p.(type) {
	case Card:
		return "card"
	}
	return ""
}
EOF

for config in "$root/.golangci.yml" "$root/cmd/gox/internal/scaffold/_template/base/.golangci.yml"; do
	out=$(cd "$root" && golangci-lint run --config "$config" ./pkg/zz_depguard_probe/... 2>&1 || true)
	# The wording differs between versions of the linter ("in switch of type
	# X: Closed", "in expression switch: Closed"), so match what they share.
	if ! grep -q "missing cases in .*switch.*Closed.*(exhaustive)" <<<"$out"; then
		echo "FAIL: exhaustive did not flag a switch missing an enum member with $config. Output:" >&2
		echo "$out" >&2
		exit 1
	fi
	if ! grep -q "exhaustiveness check failed for sum type.*Payment.*Bank" <<<"$out"; then
		echo "FAIL: gochecksumtype did not flag a type switch missing a variant with $config. Output:" >&2
		echo "$out" >&2
		exit 1
	fi
done
echo "ok: exhaustive and gochecksumtype fire on a missing enum member and a missing union variant"
