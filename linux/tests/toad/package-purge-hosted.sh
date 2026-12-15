#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Exercise remove and purge only on a clean, disposable GitHub-hosted runner.
set -Eeuo pipefail

[[ "${GITHUB_ACTIONS:-}" == true && "${RUNNER_ENVIRONMENT:-}" == github-hosted ]] || {
    echo "This test requires a GitHub-hosted runner" >&2
    exit 2
}
[[ "$(id -u)" -eq 0 && $# -eq 2 && -f "$1" && "$2" =~ ^[0-9a-f]{40}$ ]] || {
    echo "Usage (root): package-purge-hosted.sh <candidate.deb> <source-sha>" >&2
    exit 2
}
candidate="$1"
source_sha="$2"
if dpkg-query -W kikimora >/dev/null 2>&1 ||
   [[ -e /etc/kikimora || -e /var/lib/kikimora || -e /run/kikimora ]]; then
    echo "Refusing to modify an existing Kikimora installation or state" >&2
    exit 2
fi

export DEBIAN_FRONTEND=noninteractive
apt-get install -y "$candidate"
jq -e --arg sha "$source_sha" '.source_sha == $sha and .build_type == "release"' \
    /usr/share/kikimora/build-info.json >/dev/null
mkdir -p /etc/kikimora /var/lib/kikimora
printf 'synthetic configuration\n' > /etc/kikimora/hosted-purge-test
printf 'synthetic state\n' > /var/lib/kikimora/hosted-purge-test

apt-get remove -y kikimora
grep -Fxq 'synthetic configuration' /etc/kikimora/hosted-purge-test
grep -Fxq 'synthetic state' /var/lib/kikimora/hosted-purge-test
[[ ! -e /usr/bin/kikimora-ui && ! -e /usr/local/bin/kikimora-core ]]
echo "PASS: remove preserves operator state and removes package binaries"

apt-get install -y "$candidate"
grep -Fxq 'synthetic configuration' /etc/kikimora/hosted-purge-test
grep -Fxq 'synthetic state' /var/lib/kikimora/hosted-purge-test
apt-get purge -y kikimora
[[ ! -e /etc/kikimora && ! -e /var/lib/kikimora && ! -e /run/kikimora ]]
[[ ! -e /usr/bin/kikimora-ui && ! -e /usr/local/bin/kikimora-core ]]
if dpkg-query -W kikimora >/dev/null 2>&1; then
    echo "Package remains registered after purge" >&2
    exit 1
fi
echo "PASS: purge removes package-owned state and binaries"
