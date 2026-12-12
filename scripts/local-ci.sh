#!/usr/bin/env bash
set -Eeuo pipefail

GATE_START="$(date +%s)"

# Audit the checkout the hook runs in (a worktree included), not a fixed path.
REPO="$(git rev-parse --show-toplevel 2>/dev/null || echo /mnt/projects/touchflows.com/gohorizon)"
SOURCE_REPO="$REPO"
PROMTOOL="/mnt/docker/act/tools/promtool"

# A manual run has no pushed refs, so it takes the full gate. The pre-push hook sets both variables.
PIPED="${PIPED:-no}"
PUSH_REFS="${PUSH_REFS:-}"

die() {
    echo "ERROR: $*" >&2
    exit 1
}

step() {
    local now
    now="$(date +%s)"
    if [[ -n "${STEP_NAME:-}" ]]; then
        echo "TIMING: ${STEP_NAME} took $((now - STEP_START))s"
    fi
    STEP_NAME="$*"
    STEP_START="$now"
    echo
    echo "============================================================"
    echo " $*"
    echo "============================================================"
}

cleanup() {
    if [[ -n "${CI_WORKTREE:-}" ]]; then
        git -C "$SOURCE_REPO" worktree remove --force "$CI_WORKTREE" >/dev/null 2>&1 || true
    fi
}

for cmd in go node npm php composer redis-cli flock; do
    command -v "$cmd" >/dev/null 2>&1 || die "Required command not found: $cmd"
done

[[ -x "$PROMTOOL" ]] || die "promtool not executable: $PROMTOOL"
# -e, not -d: a linked worktree has a .git file, not a directory.
[[ -e "$REPO/.git" ]] || die "GoHorizon repository not found: $REPO"

cd "$REPO"

# Serialize runs: acceptance and browser tests share Redis namespaces.
exec 9>/tmp/gohorizon-local-ci.lock
flock 9

LOG_DIR="$(mktemp -d "${TMPDIR:-/tmp}/gohorizon-ci.XXXXXX")"
echo "GoHorizon local CI"
echo "Repository: $REPO"
echo "Logs:       $LOG_DIR"

# The pre-push hook passes the refs being pushed on stdin. GitHub's workflow skips a commit whose every
# changed file is Markdown (paths-ignore), so the local gate runs only the checks that can see a
# Markdown change for such a push. Any other input, including a manual run, gets the full gate.
SCOPE="full"
if [[ "$PIPED" == "yes" ]]; then
    SCOPE="docs"
    while read -r _local_ref local_sha _remote_ref remote_sha; do
        [[ -n "${local_sha:-}" ]] || continue
        # Deleting a ref removes no commits, so there is nothing to check.
        [[ "$local_sha" =~ ^0+$ ]] && continue
        if [[ "$remote_sha" =~ ^0+$ ]]; then
            base="$(git merge-base origin/main "$local_sha" 2>/dev/null)" || { SCOPE="full"; break; }
        else
            base="$remote_sha"
        fi
        files="$(git diff --name-only "$base" "$local_sha")" || { SCOPE="full"; break; }
        if [[ -n "$files" ]] && printf '%s\n' "$files" | grep -qv '\.md$'; then
            SCOPE="full"
            break
        fi
    done <<< "$PUSH_REFS"
fi
echo "Scope: $SCOPE"

# Test the commit being pushed, not whatever the shared checkout has checked out. The gate runs in a
# fresh detached worktree at that commit, and cleanup removes it on exit.
if [[ "$PIPED" == "yes" ]]; then
    PUSHED_SHAS="$(awk '$2 !~ /^0+$/ { print $2 }' <<< "$PUSH_REFS" | sort -u)"
    SHA_COUNT="$(grep -c . <<< "$PUSHED_SHAS" || true)"
    if [[ "$SHA_COUNT" -gt 1 ]]; then
        die "Push one branch at a time so the gate can test each commit (this push has $SHA_COUNT)"
    fi
    if [[ "$SHA_COUNT" -eq 1 ]]; then
        CI_WORKTREE="$(mktemp -d "${TMPDIR:-/tmp}/gohorizon-ci-wt.XXXXXX")"
        git -C "$SOURCE_REPO" worktree add --detach "$CI_WORKTREE" "$PUSHED_SHAS" >/dev/null
        REPO="$CI_WORKTREE"
        cd "$REPO"
        echo "Testing pushed commit $PUSHED_SHAS in $REPO"
    fi
fi

# Verify the expected Node major version.
EXPECTED_NODE="$(tr -d '[:space:]' < .nvmrc)"
EXPECTED_NODE="${EXPECTED_NODE#v}"
ACTUAL_NODE="$(node -p 'process.versions.node.split(".")[0]')"
[[ "$ACTUAL_NODE" == "$EXPECTED_NODE" ]] ||
    die "Node major mismatch: .nvmrc requires $EXPECTED_NODE, found $ACTUAL_NODE"

# Never run tests against an unavailable Redis service.
REDIS_STATUS="$(redis-cli -h 127.0.0.1 -p 6379 ping 2>&1)" ||
    die "Redis at 127.0.0.1:6379 is unavailable: $REDIS_STATUS"
[[ "$REDIS_STATUS" == "PONG" ]] || die "Unexpected Redis response: $REDIS_STATUS"

# Do not overwrite pre-existing changes to the committed dashboard bundle.
[[ -z "$(git status --porcelain -- web/dist)" ]] ||
    die "web/dist is already modified or untracked. Resolve that before running CI."

step "Go formatting"
UNFORMATTED="$(gofmt -l .)"
if [[ -n "$UNFORMATTED" ]]; then
    printf '%s\n' "$UNFORMATTED"
    die "Go files need formatting"
fi
echo "PASS: gofmt"

step "Go vet"
go vet ./...

# The hook picks between the checkout's runner and the machine copy, and both
# choices end in a green run, so the choice itself is judged here.
step "The pre-push hook's choice of runner"
bash scripts/test-pre-push-hook.sh

if [[ "$SCOPE" == "docs" ]]; then
    step "Markdown-only push: rules and runbook checks"
    "$PROMTOOL" check rules deployments/prometheus/gohorizon.rules.yml
    "$PROMTOOL" test rules deployments/prometheus/gohorizon.rules.test.yml
    go test -count=1 -run 'Runbook|Rules|Alert' ./internal/api/
    step "LOCAL CI PASSED (Markdown only)"
    echo "TIMING: total $(( $(date +%s) - GATE_START ))s"
    echo "Skipped for a Markdown-only push, as GitHub's workflow does: dashboard, MariaDB, race,"
    echo "acceptance and browser suites. Logs retained at: $LOG_DIR"
    exit 0
fi

step "Dashboard: install, build and tests"
(
    cd web
    npm ci
    npm run build
    npm test
) 2>&1 | tee "$LOG_DIR/dashboard.log"

[[ -z "$(git status --porcelain -- web/dist)" ]] ||
    die "Dashboard build changed web/dist. Review the generated bundle."

step "Node SDK: install and tests"
(
    cd sdk/node
    npm ci
    npm test
) 2>&1 | tee "$LOG_DIR/sdk-node.log"

step "Prometheus rules"
"$PROMTOOL" check rules deployments/prometheus/gohorizon.rules.yml
"$PROMTOOL" test rules deployments/prometheus/gohorizon.rules.test.yml

step "MariaDB for the job plane"
# The job plane's row tests need a real server, exactly as CI's job starts one. This is a
# dedicated container on 3307, so the workstation's own MariaDB on 3306 is neither used nor
# written to; the image creates the schema and the user. The DSN is exported for every step
# below, so the acceptance suite's skip guard sees the tests run rather than skip.
MARIADB_CONTAINER="gohorizon-local-ci-mariadb"
MARIADB_PORT="3307"
command -v docker >/dev/null 2>&1 || die "docker is required to start the CI MariaDB"
docker rm -f "$MARIADB_CONTAINER" >/dev/null 2>&1 || true
trap 'docker rm -f "$MARIADB_CONTAINER" >/dev/null 2>&1 || true; cleanup' EXIT
docker run -d --name "$MARIADB_CONTAINER" \
    -e MARIADB_ROOT_PASSWORD=ci-root \
    -e MARIADB_DATABASE=gohorizon_test \
    -e MARIADB_USER=gohorizon \
    -e MARIADB_PASSWORD=gohorizon \
    -p "127.0.0.1:${MARIADB_PORT}:3306" \
    mariadb:11.4 >/dev/null
ready=""
for _ in $(seq 1 60); do
    if docker exec "$MARIADB_CONTAINER" healthcheck.sh --connect --innodb_initialized >/dev/null 2>&1; then
        ready="yes"
        break
    fi
    sleep 1
done
[[ -n "$ready" ]] || {
    docker logs "$MARIADB_CONTAINER" 2>&1 | tail -20
    die "the CI MariaDB did not become ready"
}
export GOHORIZON_TEST_APPLICATION_DSN="gohorizon:gohorizon@tcp(127.0.0.1:${MARIADB_PORT})/gohorizon_test?parseTime=true"
echo "MariaDB ready on 127.0.0.1:${MARIADB_PORT}"

step "Go race tests"
go test -race -count=1 ./...

step "Laravel fixture dependencies"
(
    cd tests/fixtures/laravel-app
    composer validate --strict --no-check-all --no-check-publish
    composer install --no-interaction --prefer-dist --no-progress
) 2>&1 | tee "$LOG_DIR/composer.log"

step "Laravel acceptance tests"
GOHORIZON_E2E=1 go test -count=1 -v ./tests/integration \
    2>&1 | tee "$LOG_DIR/acceptance.log"

if grep -Fq -- '--- SKIP' "$LOG_DIR/acceptance.log"; then
    die "Acceptance suite contains skipped tests"
fi

step "Playwright browser tests"
(
    cd tests/browser
    npm ci
    npx playwright install chromium
    GOHORIZON_E2E=1 npx playwright test
) 2>&1 | tee "$LOG_DIR/browser.log"

if grep -Eq '[0-9]+ skipped' "$LOG_DIR/browser.log"; then
    die "Playwright suite contains skipped tests"
fi

step "Final generated-file check"
[[ -z "$(git status --porcelain -- web/dist)" ]] ||
    die "web/dist changed during CI"

step "LOCAL CI PASSED"
echo "TIMING: total $(( $(date +%s) - GATE_START ))s"
echo "All GoHorizon checks passed."
echo "Logs retained at: $LOG_DIR"
echo
git status --short
