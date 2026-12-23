# Watching an existing systemd worker unit (systemd_unit)

`systemd_unit` names a systemd service that already runs a supervisor's workers. GoHorizon watches
that unit and reports its state in the health report, instead of spawning `queue:work` processes for
it. The unit file keeps the account the worker runs as and its hardening, so GoHorizon needs no
user-switching rights on this route.

Use it on one host only. On a multi-host install every host watches the same unit, and each may start
it.

## Configuration

```yaml
supervisors:
  - id: queue-worker
    queues: [default]
    balance: {strategy: fixed}
    workers: {min: 1, max: 1}          # not used for a watched unit; still required by validation
    worker: {sleep: 3, tries: 3, timeout: 60, memory: 256}
    systemd_unit: worker.service       # a plain *.service name
    systemd_stop_on_exit: false        # default: a running unit keeps running when GoHorizon stops
```

Refused at validation: templates and instances (`worker@.service`, `worker@1.service`), GoHorizon's own
unit (`gohorizon.service`), a unit named by two supervisors, `systemd_stop_on_exit` without
`systemd_unit`, and a name that is not a plain service name.

## What GoHorizon does with the unit

| State GoHorizon reads | What it does | Health |
| --- | --- | --- |
| running, activating, deactivating, reloading | nothing | fine |
| inactive at the first reading | starts it once, at GoHorizon's startup | fine once active |
| inactive after that | nothing: an operator's stop stays stopped | fine; the note says it was stopped outside GoHorizon |
| failed | nothing: systemd's restart policy owns failures | broken: `failed` |
| not installed, masked, bad setting | nothing | broken: `not-found`, `masked`, `bad-setting` |
| start refused (for example polkit) | nothing more; the error is kept until the unit is seen active | broken: `start refused` |
| `systemctl show` fails | nothing; the error is kept | broken: `unreadable` |
| three automatic restarts in ten minutes | nothing | broken: `crash loop` |

The first successful reading uses up GoHorizon's one start decision, whatever state the unit is in.
A unit that was running, failed, or deactivating when GoHorizon started is never started by it.

A broken unit sets the health `status` to `degraded` and the `gohorizon_unit_broken` metric to 1. The
HTTP answer of `/api/v1/health` stays 200: only a lost ownership lock answers 503. The alert
`GoHorizonUnitBroken` fires after two minutes; its runbook is in `docs/runbook.md`.

## Polkit rule for the GoHorizon account

GoHorizon runs as its own account and needs permission to manage the one unit it watches. The rule
below grants only that unit, to only that account:

```js
polkit.addRule(function (action, subject) {
  if (action.id == "org.freedesktop.systemd1.manage-units" &&
      subject.user == "gohorizon" &&
      action.lookup("unit") == "worker.service") {
    return polkit.Result.YES;
  }
});
```

Save it as `/etc/polkit-1/rules.d/50-gohorizon-worker.rules`. JavaScript rules need polkit 0.106 or
later; check the installed version before relying on the rule. Replace `gohorizon` and `worker.service`
with this host's account and unit. Do not grant the rule for a wildcard unit.

GoHorizon runs systemctl with `--no-ask-password`, so a missing rule fails at once with an authorization
error, which the unit's `last_error` shows.

## Verification on a host

Before you rely on the route, check it on the host with a throwaway unit that has the same hardening as
GoHorizon's own service: start, stop, restart and status must work as the GoHorizon account, and the
same account must be refused for a unit that is not in the rule. The test is not run by CI; it needs a
live systemd host.

## Not covered

- Health and metrics show what GoHorizon observes, not what the worker does with its jobs. The unit's
  own logs show that.
- Multi-host coordination: a second host watching the same unit may start it.
