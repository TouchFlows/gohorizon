# Rehearsal fixture

The alerting rules are only as good as the rehearsals behind them. This package replays the
scrape-level shape of the lock-loss gaps against the shipped rules, through a real Prometheus and
Alertmanager, so the numbers `docs/adr/0014-capability-descriptor.md` and
`docs/runbook.md` quote can be reproduced instead of trusted.

It is behind the `rehearsal` build tag: `go test ./...` does not start three processes or wait
minutes for a hold to elapse.

## Running it

Prerequisites, all local: `prometheus` and `alertmanager` binaries, and `redis-server` on `PATH`.

```bash
PROMETHEUS_BIN=/path/to/prometheus \
ALERTMANAGER_BIN=/path/to/alertmanager \
go test -tags rehearsal ./tests/rehearsal/ -v -timeout 10m
```

The defaults are the throwaway Prometheus 3.16 and Alertmanager 0.28 the rehearsals used
(`/tmp/prometheus-3.16.0.linux-amd64/prometheus`,
`/tmp/alertmanager-0.28.1.linux-amd64/alertmanager`). The test skips, rather than fails, when a
binary is missing.

Every rehearsal starts its own Redis, Prometheus, Alertmanager and webhook sink on ports reserved by
the OS, in a temporary directory, and kills all four on cleanup. Nothing touches the machine's own
Prometheus or Redis, and nothing is left running.

## What each scenario asserts

| Scenario | Gap | Assertion |
| --- | --- | --- |
| `TestShortLivesBetweenScrapes` | Six lives that begin and end between two scrapes | The start series has one sample; `increase(gohorizon_supervisor_starts_total[15m])` is 0 because the first sample is already the total (the residual); the restart rule stays quiet; the recorded loss is pending, which is the page that carries the loop |
| `TestBurstBetweenScrapesIsCounted` | Five launches between two scrapes | The counter's delta is five, and `GoHorizonSupervisorRestartLoop` is pending on it |
| `TestLossBetweenScrapesIsPaged` | A loss over before the next scrape | `GoHorizonSupervisorLockLost` becomes pending on the record, fires after its minute, and Alertmanager delivers it |

Holds are the shipped ones, so a scenario waits for them: `GoHorizonSupervisorLockLost` has a
one-minute hold and `GoHorizonSupervisorRestartLoop` five. The burst scenario therefore asserts
*pending*, not firing — the rule's five minutes are not a fixture's to shorten, and shortening them
would rehearse a different rule.

## Still to build

Two of the four gaps need the real binary rather than a scripted target, because what they rehearse
is the supervisor's own behaviour under a failure:

- **The unrecordable fence** (Redis stops answering, so no loss can be recorded): a real supervisor
  with `redis.password_env` pointing at a Redis that is stopped or silent, asserting that
  `GoHorizonSupervisorLockUnconfirmed` pages and `GoHorizonSupervisorLockLost` never does.
- **SIGKILL at the fence** (the record write cut off): the supervisor killed while draining, with
  Redis frozen (`SIGSTOP`) so its memory survives the check that no record landed, then
  `SIGCONT`/restart to show `lock.loss_count` 0 and no `last_loss_at`.

Both were rehearsed by hand and recorded in ADR 0014; neither is in the fixture yet. The harness
already has the pieces they need (throwaway Redis on a known port, webhook sink, alert-state
assertions) — the missing piece is starting the repository's binary against a generated config
instead of the scripted target.

## Adding a scenario

Use `startEnv(t, scrapeEvery)` and drive `e.target`: `setUp`, `setLoss`, `setLock`. Read metrics
with `e.query`, alert states with `e.alertState`, and waits with `e.waitFor`. Assert the state the
shipped hold allows — pending where a hold has not elapsed — and cite the ADR section the number
belongs to in the test's comment, because that is what keeps the docs and the fixture from drifting.
