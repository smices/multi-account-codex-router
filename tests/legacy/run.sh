#!/usr/bin/env bash
# Historical compatibility fixture only. The installed product never uses this.
set -euo pipefail
cd "$(dirname "$0")/../.."
baseline=e262a208b57179e5d4dcd01db7ce76f925d7e53f
stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT
git archive "$baseline" | tar -x -C "$stage"
cp tests/legacy/test_*.py "$stage/tests/"
python="$(command -v "${PYTHON:-python3}")"
export CODEX_ROUTER_PYTHON="$python"
(cd "$stage" && "$python" -m unittest discover -s tests)
