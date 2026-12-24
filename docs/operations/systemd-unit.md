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
    systemd_restart_limit: 10          # optional; restarts of any result in ten minutes that make the unit broken
```

Refused at validation: templates and instances (`worker@.service`, `worker@1.service`), GoHorizon's own
unit (`gohorizon.service`), a unit named by two supervisors, `systemd_stop_on_exit` or
`systemd_restart_limit` without `systemd_unit`, a `systemd_restart_limit` outside 1 to 1000, `run_as` or
`worker_env` with `systemd_unit` (the unit file decides them), and a name that is not a plain service name.

### A unit that consumes a job stream

A worker that reads a job stream (`gohorizon:{application}:{environment}:jobs:{name}`) names it with `stream`, in
place of `queues`:

```yaml
  - id: talkwalker-consumer
    stream: talkwalker                 # the {name} in the key
    systemd_unit: gohorizon-consume-talkwalker.service
    # balance, workers, worker and shutdown_grace as above
```

Do not put a stream's name under `queues`: GoHorizon then asks Laravel for a queue of that name, which is another
key and reads as empty however long the stream is. With `stream`, GoHorizon measures the stream every 15 seconds
and exports `gohorizon_stream_*`; the `GoHorizonStream*` alerts in `docs/runbook.md` read them. Several units may name
the same stream, which is measured once (docs/adr/0022).

`stream` is refused without `systemd_unit`, together with `queues`, and for a stream GoHorizon reads itself (a
pipeline without `external`, or a route source).

To go back to a GoHorizon version without `stream`, restore the configuration first: it refuses the unknown
`stream` key and does not start.

## What GoHorizon does with the unit

| State GoHorizon reads | What it does | Health |
| --- | --- | --- |
| running, activating, deactivating, reloading | nothing | fine |
| inactive at the first reading | starts it once, at GoHorizon's startup | fine once active |
| inactive after that | nothing: an operator's stop stays stopped | fine; the note says it was stopped outside GoHorizon |
| failed | nothing: systemd's restart policy owns failures | broken: `failed` |
| not installed, masked, bad setting | nothing | broken: `not-found`, `masked`, `bad-setting` |
| start fails (for example a polkit refusal, or a timeout) | nothing more; the error is kept until the unit is seen active | broken: `start failed` |
| `systemctl show` fails | nothing; the error is kept | broken: `unreadable` |
| three automatic restarts after failures in ten minutes | nothing | broken: `crash loop` |
| `systemd_restart_limit` automatic restarts in ten minutes (default 10), whatever their result | nothing | broken: `restarting often` |

The first successful reading uses up GoHorizon's one start decision, whatever state the unit is in.
A unit that was running, failed, or deactivating when GoHorizon started is never started by it.

Restarts that systemd made before GoHorizon adopted the unit are history, not a crash loop: the first
reading only sets the baseline. Two rules count restarts in a ten-minute window:

- `crash loop`: three restarts after a failure. systemd reports the failure in `Result` only at a
  reading, so a fast loop can show no failure at all.
- `restarting often`: `systemd_restart_limit` restarts of any result, default 10. This catches a fast loop,
  and a worker that exits cleanly often by design under `Restart=always`. Raise the limit for such a worker.
  Its reason says that the cause is often a crash with a non-zero exit code, so read the exit code in the
  journal before you change the limit.

`gohorizon_unit_restarts` exports systemd's own counter per unit. It is not written while the unit cannot be
read, because the count is then stale.

A broken unit sets the health `status` to `degraded` and the `gohorizon_unit_broken` metric to 1. The
HTTP answer of `/api/v1/health` stays 200: only a lost ownership lock answers 503. The alert
`GoHorizonUnitBroken` fires after two minutes; its runbook is in `docs/runbook.md`.

## GoHorizon restarts and operator stops

GoHorizon's start decision is made once per process. When GoHorizon itself restarts, the first reading
of a unit an operator stopped is inactive, so GoHorizon starts it again. This is the agreed rule, not a
bug. For maintenance, stop GoHorizon first, do the work, then start GoHorizon. The unit keeps running while
GoHorizon is stopped, unless you stop it yourself.

## Polkit rule for the GoHorizon account

GoHorizon runs as its own account and needs permission to manage the one unit it watches. The rule
below grants only that unit, only that account, and only the `start` verb:

```js
polkit.addRule(function (action, subject) {
  if (action.id == "org.freedesktop.systemd1.manage-units" &&
      subject.user == "gohorizon" &&
      action.lookup("unit") == "worker.service" &&
      action.lookup("verb") == "start") {
    return polkit.Result.YES;
  }
});
```

Add the `stop` verb only on a host that sets `systemd_stop_on_exit: true`, because GoHorizon stops the
unit at shutdown only then:

```js
      (action.lookup("verb") == "start" || action.lookup("verb") == "stop")) {
```

The narrowed rule was tested on a host with systemd 255 and polkit 124: a start is allowed, a restart is
refused, and the worker's main process was not touched.

Save it as `/etc/polkit-1/rules.d/50-gohorizon-worker.rules`. JavaScript rules need polkit 0.106 or
later; check the installed version before relying on the rule. Replace `gohorizon` and `worker.service`
with this host's account and unit. Do not grant the rule for a wildcard unit.

GoHorizon runs systemctl with `--no-ask-password`, so a missing rule fails at once with an authorization
error, which the unit's `last_error` shows.

## Taking over an existing worker unit

Do these steps in order on the host. Each step is a check, and none of them restarts the worker.

1. Install the polkit rule, then check the authorization without touching the unit. Start a throwaway
   process as the GoHorizon account and ask polkit about it:

   Run it as an administrator. The throwaway process must run as the GoHorizon account, not as root:
   polkit allows root, so a root process proves nothing.

   ```sh
   sudo sh -c '
   setpriv --reuid=gohorizon --regid=gohorizon --init-groups sleep 300 &
   pid=$!; sleep 1; ps -o user=,args= -p $pid
   for verb in start restart; do pkcheck -p "$pid" -a org.freedesktop.systemd1.manage-units -d unit worker.service -d verb $verb; echo "$verb: $?"; done
   kill "$pid"'
   ```

   `ps` must show `gohorizon`. The start check must print 0 and the restart check 2 (not authorized). Without
   the rule both print 2. Add a `stop` check only on a host that sets `systemd_stop_on_exit`. The throwaway
   process is not the worker, so the worker is not touched.
2. Confirm the unit is active. Record its `MainPID` and `NRestarts` (`systemctl show -p MainPID,NRestarts worker.service`).
3. Check the unit's restart policy. With `Restart=always`, a worker that exits 0 is restarted; with
   `Restart=on-failure`, a worker that exits 0 stays down and nothing alerts. Use the policy the worker needs.
4. Leave `systemd_stop_on_exit` off for the takeover.
5. Make sure no `processes:` entry or other supervisor runs the same worker. One unit has one supervisor.
6. Start GoHorizon with `systemd_unit` set. Afterwards, check that `MainPID` is unchanged and that the
   health report shows the unit as active and not broken.
7. Rollback: stop GoHorizon and leave it stopped. The unit keeps running, because GoHorizon does not stop
   it unless `systemd_stop_on_exit` is set; or restore the previous config. Do not only remove `systemd_unit`
   and start GoHorizon: the supervisor then becomes a normal pool, and GoHorizon starts a second worker under
   its own account. To remove `systemd_unit` on purpose, run `systemctl disable --now worker.service` first:
   an enabled unit comes back at reboot beside the new pool.

## Verification on a host

Before you rely on the route, run the pkcheck step of the takeover on the host. It shows that the rule
allows the start (and the stop, with `systemd_stop_on_exit`) and refuses a restart. CI does not run it; it
needs a live systemd host with polkit.

## Not covered

- Health and metrics show what GoHorizon observes, not what the worker does with its jobs. The unit's
  own logs show that.
- Multi-host coordination: a second host watching the same unit may start it.
- Restarts that systemd made between two readings are counted only by the `restarting often` rule, which
  does not tell failures from clean exits; read the exit code in the journal.
- The narrowed polkit rule was tested only on the one host named above.
