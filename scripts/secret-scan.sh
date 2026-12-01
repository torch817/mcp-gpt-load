#!/usr/bin/env bash
# Secret scan with a version-pinned gitleaks build.
#
# Three steps, all of which must hold:
#   1. resolve a pinned gitleaks binary. GITLEAKS_BIN may point at an already
#      verified local build (offline runs); otherwise the release tarball is
#      downloaded and its sha256 is checked before it is executed at all.
#   2. prove the scanner still detects a real leak: a GitHub-token-shaped value is
#      generated at runtime (never committed, never printed) in a temporary
#      directory and the scan must fail with the github-pat rule.
#   3. scan the full git history of this repository, which must be clean.
#
# Exit status is non-zero if any step fails, including a scanner that reports no
# leak for the synthetic fixture. There is no "skip" mode.
set -euo pipefail

GITLEAKS_VERSION="8.30.1"
GITLEAKS_SHA256="551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb"

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

if [[ -n "${GITLEAKS_BIN:-}" ]]; then
	gitleaks="$GITLEAKS_BIN"
	[[ -x "$gitleaks" ]] || { echo "GITLEAKS_BIN is not executable: $gitleaks" >&2; exit 1; }
else
	archive="$work/gitleaks.tar.gz"
	url="https://github.com/gitleaks/gitleaks/releases/download/v${GITLEAKS_VERSION}/gitleaks_${GITLEAKS_VERSION}_linux_x64.tar.gz"
	curl -fsSL --retry 3 --max-time 180 -o "$archive" "$url"
	printf '%s  %s\n' "$GITLEAKS_SHA256" "$archive" | sha256sum -c -
	tar -xzf "$archive" -C "$work" gitleaks
	gitleaks="$work/gitleaks"
fi

got_version="$("$gitleaks" version)"
if [[ "$got_version" != "$GITLEAKS_VERSION" ]]; then
	echo "gitleaks version is ${got_version}, pinned ${GITLEAKS_VERSION}" >&2
	exit 1
fi

# Runtime-generated synthetic token: 36 random alphanumerics after the ghp_ prefix.
synthetic="ghp_$(head -c 4096 /dev/urandom | LC_ALL=C tr -dc 'A-Za-z0-9' | cut -c1-36)"
fixture="$work/positive"
mkdir -p "$fixture"
printf 'synthetic scanner self-test token, not a credential:\ntoken = "%s"\n' "$synthetic" >"$fixture/synthetic.env"

set +e
positive_out="$("$gitleaks" dir --config "$repo_root/.gitleaks.toml" --redact --no-banner --exit-code 1 -v "$fixture" 2>&1)"
positive_status=$?
set -e
if [[ "$positive_status" -eq 0 ]]; then
	echo "FAIL: scanner reported no leak for the synthetic fixture" >&2
	printf '%s\n' "$positive_out" >&2
	exit 1
fi
if ! grep -q 'github-pat' <<<"$positive_out"; then
	echo "FAIL: synthetic fixture was not reported by the github-pat rule" >&2
	printf '%s\n' "$positive_out" | sed "s/${synthetic}/<redacted>/g" >&2
	exit 1
fi
echo "secret-scan: gitleaks ${GITLEAKS_VERSION} flagged the synthetic fixture (exit ${positive_status}, rule github-pat)"

"$gitleaks" git --config "$repo_root/.gitleaks.toml" --log-opts=--all --redact --no-banner --exit-code 1 "$repo_root"
echo "secret-scan: repository history is clean (gitleaks ${GITLEAKS_VERSION})"
