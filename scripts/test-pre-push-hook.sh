#!/usr/bin/env bash
# The pre-push hook does one job before the runner starts: it picks the runner.
# It has to find the checkout's scripts/local-ci.sh when the branch has it, and
# the copy installed on this machine for a branch cut before the runner moved
# into the repository. Neither choice shows in a green run, because both end in
# "the suite passed", so each case here judges the hook on the path it prints
# and on the runner that actually ran, with a stub runner in a throwaway git
# repository. The local gate and GitHub's workflow both run this script.
set -Eeuo pipefail

ROOT="$(git rev-parse --show-toplevel 2>/dev/null || echo "$(cd "$(dirname "$0")/.." && pwd)")"
HOOK="$ROOT/.githooks/pre-push"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/gohorizon-hook-test.XXXXXX")"
trap 'rm -rf "$WORK"' EXIT

PASSED=0
FAILED=0

ok() {
    echo "PASS: $*"
    PASSED=$((PASSED + 1))
}

no() {
    echo "FAIL: $1: $2"
    FAILED=$((FAILED + 1))
}

[[ -x "$HOOK" ]] || {
    echo "ERROR: the hook is missing or not executable: $HOOK" >&2
    exit 1
}

stub() {  # FILE MARKER — a runner that says which copy was chosen and exits clean
    printf '#!/bin/sh\necho "%s"\n' "$2" > "$1" || return 1
    chmod +x "$1"
}

repo() {  # DIR — a git repository that holds only the hook under test
    mkdir -p "$1/.githooks" "$1/scripts" || return 1
    git -C "$1" init -q || return 1
    cp "$HOOK" "$1/.githooks/pre-push"
}

run_hook() {  # DIR [VAR=VALUE...] — runs the hook in DIR with empty stdin, prints its output
    local dir=$1
    shift
    (cd "$dir" && env "$@" "$dir/.githooks/pre-push" </dev/null 2>&1)
}

verdict() {  # NAME RC OUTPUT WANTED-PATH MARKER
    local name=$1 rc=$2 out=$3 want=$4 mark=$5 why=
    [[ "$rc" -eq 0 ]] || why="$why the hook exited $rc;"
    grep -qF "Local CI runner: $want" <<<"$out" || why="$why it did not name '$want';"
    grep -qF "$mark" <<<"$out" || why="$why the runner it chose never ran;"
    if [[ -n "$why" ]]; then no "$name" "$why"; else ok "$name"; fi
}

# Case 1: a branch that carries the runner uses the checkout's copy.
name="the hook runs the checkout's scripts/local-ci.sh"
dir="$WORK/hook-checkout"
if repo "$dir" && stub "$dir/scripts/local-ci.sh" 'CHECKOUT RUNNER RAN'; then
    set +e
    out="$(run_hook "$dir")"
    rc=$?
    set -e
    verdict "$name" "$rc" "$out" "$dir/scripts/local-ci.sh" 'CHECKOUT RUNNER RAN'
else
    no "$name" "could not build the throwaway repository the hook runs in"
fi

# Case 2: a branch cut before the runner moved has no runner, so the hook falls
# back to the machine path. The fallback is pointed at a stub through
# LOCAL_CI_FALLBACK, because the real machine copy would start a second suite.
# The default that variable stands in for is read from the hook itself, so a
# redirect of the default alone still fails here.
name="a checkout without the runner falls back to the machine path"
dir="$WORK/hook-fallback"
machine="$WORK/hook-machine.sh"
why=
if repo "$dir" && rm -f "$dir/scripts/local-ci.sh" && stub "$machine" 'MACHINE RUNNER RAN'; then
    set +e
    out="$(run_hook "$dir" "LOCAL_CI_FALLBACK=$machine")"
    rc=$?
    set -e
    [[ "$rc" -eq 0 ]] || why="$why the hook exited $rc;"
    grep -qF "Local CI runner: $machine" <<<"$out" || why="$why it did not name the fallback;"
    grep -qF 'MACHINE RUNNER RAN' <<<"$out" || why="$why the fallback runner never ran;"
    # A whole line, not a substring: a redirected default such as
    # gohorizon-ci-moved still contains the path, so only an exact line bites.
    grep -qxF 'FALLBACK="${LOCAL_CI_FALLBACK:-/mnt/docker/act/bin/gohorizon-ci}"' "$HOOK" ||
        why="$why the default fallback is no longer /mnt/docker/act/bin/gohorizon-ci;"
else
    why="could not build the throwaway repository the fallback is judged in"
fi
if [[ -n "$why" ]]; then no "$name" "$why"; else ok "$name"; fi

echo
echo "Tests: $PASSED passed, $FAILED failed"
[[ "$FAILED" -eq 0 ]] || exit 1
