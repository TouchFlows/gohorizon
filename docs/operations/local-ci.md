# Running CI locally

`act` runs the pushed workflow on this machine against Docker, so a failed run costs no Actions
minutes and no push.

```sh
act push -W .github/workflows/ci.yml --container-options "--init --network bridge"
```

Both flags are required, and each is here for a check the suite makes:

- `--init` puts Docker's init in as pid 1. The acceptance suite restarts the service and checks that
  the adopted worker's pid is gone once its supervisor stops. A container whose pid 1 does not reap
  leaves that worker a zombie, and `kill(pid, 0)` still finds it, so the same suite fails locally
  that passes on a runner, which is a VM where init reaps.
- `--network bridge` gives the job its own network. Without it the job shares this machine's network,
  so the pinned Redis cannot bind `127.0.0.1:6379` next to the developer's own Redis and the start
  step fails. With it the job starts the pinned server exactly as a runner does.

The job pins both servers it depends on rather than taking them from the runner image, so an image
update cannot change what the suite runs: PHP 8.4 by `shivammathur/setup-php` and Redis 7.4 by
`shogo82148/actions-setup-redis`, each started by the job and verified against its pin in a step of
its own. Nothing falls back to whatever answers on the port: a server it did not start fails the step
rather than silently satisfying the suite.

The nightly fixture has its own command; it runs the tagged scenarios the push workflow deliberately
leaves out:

```sh
act schedule -W .github/workflows/rehearsal.yml
```
