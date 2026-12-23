# Running a supervisor's workers as another account (run_as)

`run_as` starts a supervisor's `queue:work` workers as a named local account instead of
GoHorizon's own user. Use it when the workers must read and write files that the account
owns, and GoHorizon's user should not have access to them.

## Configuration

```yaml
supervisors:
  - id: queue-worker
    run_as: app-worker          # a local, non-root account
    worker_env: [APP_ENV]       # variables the workers receive, read at startup
    # ...queues, workers and worker settings as usual...
```

## What GoHorizon checks

- The account must exist and must not be root. An account in the root group or in a privileged
  group (`adm`, `sudo`, `wheel`, `shadow`, `disk`, `kmem`, `docker`, `lxd`, `kvm`,
  `systemd-journal`) is refused, and so is an account whose primary group is GoHorizon's own
  primary group. A shared supplementary group is allowed, for example the web server's group.
- The service must run as root or hold `CAP_SETUID`, `CAP_SETGID` and `CAP_KILL` in its effective
  set. The error names any that are missing. The shipped unit has none of them; see
  `deployments/systemd/gohorizon.run-as.conf.example` for the drop-in.
- An adopted worker must belong to the account. A worker with the right name and another owner
  is skipped and logged.

## What a worker receives

- Supplementary groups are the account's own; GoHorizon's groups are not passed on.
- The environment is rebuilt from a short fixed list (`PATH`, `LANG`, `LC_ALL`, `LC_CTYPE`, `TZ`),
  plus `HOME`, `USER` and `LOGNAME` for the account, plus the names in `worker_env`. Other variables
  of GoHorizon's environment, such as database and Redis secrets, are not passed on.
- Capabilities: every child GoHorizon starts goes through one helper. For each start, on the thread
  that forks, it clears the ambient and inheritable capability sets. A child then holds no
  capabilities in its inheritable, permitted, effective or ambient sets after `exec`. The
  concurrency test checks all four.

## Verifying the capability clear

The concurrency test runs as a non-root user with the three capabilities as ambient capabilities:

```sh
setpriv --reuid=gohorizon --regid=gohorizon --init-groups \
  --inh-caps=+setuid,+setgid,+kill --ambient-caps=+setuid,+setgid,+kill \
  env GOHORIZON_SPAWN_CAPTEST=1 go test ./internal/spawn -run Concurrent
```

It fails if any of 60 concurrent children keeps a capability. As root the test is skipped, because
root children always hold capabilities.

## Limits

- Workers that run as the account need read access to the application path and write access to
  the directories they use. GoHorizon does not change file ownership.
- Existing supervisors without `run_as` keep their behaviour, except that GoHorizon's children
  start with an empty ambient capability set, which is what the unit already gives them.
