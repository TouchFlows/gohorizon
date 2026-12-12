# Contributing to GoHorizon

Thank you for considering a contribution. GoHorizon is intended to become a dependable queue operations and worker orchestration platform, and high-quality contributions to code, tests, documentation, and issue triage are welcome.

## Before you start

1. Read the README and current roadmap.
2. Search existing issues and pull requests before opening a duplicate.
3. For substantial changes, open an issue or discussion first so the design can be agreed before significant work begins.
4. Read the license. GoHorizon is licensed under the [Apache License 2.0](LICENSE). Contributions are accepted under the same license. Sign off every commit with `git commit -s` to certify the [Developer Certificate of Origin](https://developercertificate.org/). Do not submit work you cannot license that way, and say so in the pull request if an employer or another party holds rights in it.

## Development setup

You need Go at the version in `go.mod`, Node for the dashboard, PHP with `pcntl` and Composer for
the Laravel package and the acceptance suite, and a Redis instance on `127.0.0.1:6379` for the
acceptance suite, which uses database 15. Run `nvm use` (from the repository root or `web/`) to pick
up `.nvmrc`, which is also what CI reads; each npm project's `engine-strict` setting makes `npm ci` fail
rather than warn on a different Node. The commands below are the ones CI runs
(`.github/workflows/ci.yml`), so a change that passes them locally should pass there.

### Control plane (Go)

```sh
gofmt -l .                        # must print nothing
go vet ./...
go build ./...
go test -race -count=1 ./...
```

To run the service against a local configuration:

```sh
go run ./cmd/gohorizon validate -config examples/gohorizon.yaml
go run ./cmd/gohorizon run -config examples/gohorizon.yaml
```

`examples/gohorizon.yaml` points at `/var/www/application`; adjust the application path and PHP
binary before running it.

### Dashboard (`web/`)

```sh
cd web
npm ci
npm test        # vitest run
npm run build   # tsc -b && vite build
npm run dev     # local development server
```

`web/dist` is committed and embedded into the Go binary, so a change under `web/` is only complete
once you have run `npm run build` and committed the rebuilt output. CI fails when the committed
bundle does not match its sources.

### Laravel package (`packages/laravel/`)

```sh
cd packages/laravel
composer install
vendor/bin/phpunit
```

### Acceptance suite

It supervises real `php artisan queue:work` processes against Redis, so it needs the fixture's
dependencies installed first:

```sh
cd tests/fixtures/laravel-app
composer validate --strict --no-check-all --no-check-publish
composer install --no-interaction --no-progress
cd -
GOHORIZON_E2E=1 go test -count=1 -v ./tests/integration
```

The suite skips when the fixture, PHP or Redis is unavailable, and CI treats a skip as a failure,
so confirm the output contains no `--- SKIP` lines.

### Browser smoke test

Run it after the acceptance fixture is installed; it drives the compiled binary, the fixture's worker
and a real store through Chromium:

```sh
cd tests/browser
npm ci
npx playwright install --with-deps chromium
GOHORIZON_E2E=1 npx playwright test
```

### Alerting rules

```sh
promtool check rules deployments/prometheus/gohorizon.rules.yml
promtool test rules deployments/prometheus/gohorizon.rules.test.yml
```

CI checks them with Prometheus 3.16.0, so a rule written for a much newer Prometheus may pass
locally and fail there.

### Pre-push local CI

The repository carries the local gate as `scripts/local-ci.sh` and the hook that runs it as
`.githooks/pre-push`. Git reads `.githooks` only when `core.hooksPath` points at it, and that
setting is per clone and cannot be committed, so run this once after cloning:

```sh
git config core.hooksPath .githooks
git config --get core.hooksPath    # must print .githooks
```

Every push then runs the full gate above before the objects leave the machine, and it tests the
commit being pushed in a fresh worktree. It needs the toolchain from this page, Redis on
`127.0.0.1:6379`, and Docker, because it starts a MariaDB container on `127.0.0.1:3307` for the
job-plane tests. Add `SKIP_LOCAL_CI=1` to a push command to bypass it deliberately; that prints a
warning so the bypass stays visible.

A branch cut before the runner moved into the repository has no `scripts/local-ci.sh`. The hook
then runs the copy installed on this machine, and the checkout's copy wins whenever both exist.
`scripts/test-pre-push-hook.sh` proves both choices with a stub runner, and the gate and CI run it.

### Before submitting a change

- Run the commands above that cover what you changed.
- Add or update tests for behavior changes.
- Update documentation and configuration examples where needed.
- List the commands you ran in the pull request and identify any checks you could not run.

## Architectural expectations

GoHorizon separates the control plane from brokers and application runtimes.

- Keep broker-specific behavior inside broker adapters.
- Keep framework/runtime-specific behavior inside runtime integrations.
- Expose capabilities explicitly.
- Preserve the native semantics of each broker.
- Avoid claiming exactly-once processing or other guarantees that the underlying integration cannot provide.
- Keep the initial Laravel/Redis path working while extending the architecture.
- Avoid introducing distributed control-plane complexity while the supported deployment model is single deployment.

## Pull request guidelines

A useful pull request should:

- Solve one coherent problem.
- Explain the motivation and user-visible impact.
- Describe important design choices.
- Include tests for new behavior and regressions.
- Update relevant documentation.
- Mention configuration changes and migration implications.
- Call out security or compatibility implications.
- Avoid unrelated formatting or refactoring.

For UI changes, include screenshots where practical. For API changes, document request/response behavior and compatibility implications.

## Reporting bugs

Include:

- GoHorizon version or commit.
- Operating system and deployment method.
- Relevant Go, PHP, Laravel, Redis, and package versions.
- Steps to reproduce.
- Expected and actual behavior.
- Relevant logs with secrets and personal data removed.
- Whether the issue is reproducible with a minimal configuration.

Never publish passwords, tokens, private keys, session cookies, or sensitive production data.

## Proposing features

Explain:

1. The operational problem.
2. Who experiences it and in what environment.
3. Which broker/runtime integrations are affected.
4. Whether the feature depends on broker-specific semantics.
5. Security and authorization implications.
6. How the feature could be tested.

A feature request is a proposal, not a commitment to implement it.

## Code of conduct

Be respectful, constructive, and welcoming. Critique ideas and code rather than people. Harassment, discrimination, intimidation, and abusive behavior are not acceptable.

If a separate `CODE_OF_CONDUCT.md` is adopted, follow its reporting and enforcement process.
