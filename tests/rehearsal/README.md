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

`.github/workflows/rehearsal.yml` runs this nightly, and on demand, with the pinned Prometheus and
Alertmanager installed by the job; it fails on a skipped scenario, the same rule the acceptance suite
follows. It is not part of `ci.yml`: the fixture's signal is the passage of time — a one-minute loss
hold, a 45-second fence allowance — so it takes about four minutes and cannot be made faster without
rehearsing different rules. Charging that to every push, on ports a shared runner may not have free,
would gate documentation-only commits on a rehearsal that cannot have changed.

## What each scenario asserts

Two kinds of scenario share the harness. The first three drive a scripted target at the scrape
level; the last two run the real command against a real Redis, because what they rehearse is the
supervisor's own behaviour under a failure — the fence, the record write it starts, and the drain
beside it.

| Scenario | Gap | Assertion |
| --- | --- | --- |
| `TestShortLivesBetweenScrapes` | Six lives that begin and end between two scrapes | The start series has one sample; `increase(gohorizon_supervisor_starts_total[15m])` returns nothing because the first sample is already the total (the residual); the restart rule stays quiet; the recorded loss is pending, which is the page that carries the loop |
| `TestBurstBetweenScrapesIsCounted` | Five launches between two scrapes | The counter's delta is five, and `GoHorizonSupervisorRestartLoop` is pending on it |
| `TestLossBetweenScrapesIsPaged` | A loss over before the next scrape | `GoHorizonSupervisorLockLost` becomes pending on the record, fires after its minute, and Alertmanager delivers it |
| `TestUnrecordableFencePagesWithoutTheRecord` | Redis silent, so no loss can be recorded | The fence line and a `could not record the supervisor lock loss` line in the real binary's log; `GoHorizonSupervisorLockUnconfirmed` pages and is delivered; `lock_losses_total` and the last-loss instant stay 0; `GoHorizonSupervisorLockLost` never appears; the record stays empty |
| `TestSIGKILLAtTheFenceLeavesNoRecord` | The write cut off by a kill | The process dies by SIGKILL on the fence line, with no drain line and no failed-write line; the record is empty; a restart reads `loss_count` 0 and no last-loss instant, so nothing pages for the loss |

Holds are the shipped ones, so a scenario waits for them: `GoHorizonSupervisorLockLost` has a
one-minute hold, `GoHorizonSupervisorRestartLoop` five, and the fence waits its 45-second silence
allowance. The scenarios therefore assert *pending* where a hold has not elapsed — the rules are not
a fixture's to shorten, and shortening them would rehearse different rules.

## How the silence is made

The real-binary scenarios put a TCP proxy between the supervisor and the rehearsal's Redis and make
the proxy drop the supervisor's bytes. A frozen Redis (`SIGSTOP`) was tried first and is wrong for
this: it keeps its socket buffer, so a write that timed out still executes when the process resumes,
and "no record was written" becomes a race the fixture sometimes loses. Measured once, that is exactly
what the first version of the fixture did — the loss key was there after the resume. The proxy makes
the absence a fact: the bytes never reach Redis, and nothing can land later.

Workers reach Redis through the same proxy, so the fixture's silence is one outage for the whole
process rather than a control-plane-only failure the workers do not share.

## Adding a scenario

Use `startEnv(t, scrapeEvery)` for a scripted target, or `startRealSupervisor(t)` for the real
binary. `e.target` drives `setUp`, `setLoss` and `setLock`; `realSetup.start` returns a supervisor
with `waitLog`, `wait` and `kill`. Read metrics with `e.query`/`e.queryMaybe`, alert states with
`e.alertState`, and waits with `e.waitFor`. Assert the state the shipped hold allows — pending where a
hold has not elapsed — and cite the ADR section the number belongs to in the test's comment, because
that is what keeps the docs and the fixture from drifting.
## Adding a scenario

Use `startEnv(t, scrapeEvery)` and drive `e.target`: `setUp`, `setLoss`, `setLock`. Read metrics
with `e.query`, alert states with `e.alertState`, and waits with `e.waitFor`. Assert the state the
shipped hold allows — pending where a hold has not elapsed — and cite the ADR section the number
belongs to in the test's comment, because that is what keeps the docs and the fixture from drifting.
