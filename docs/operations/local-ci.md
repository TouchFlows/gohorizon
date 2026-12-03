# Running CI locally

`act` runs the pushed workflow on this machine against Docker, so a failed run costs no Actions
minutes and no push.

```sh
act push -W .github/workflows/ci.yml --container-options "--init"
```

`--init` is not optional here. The acceptance suite restarts the service and checks that the adopted
worker's pid is gone once its supervisor stops. A container whose pid 1 does not reap leaves that
worker a zombie, and `kill(pid, 0)` still finds it, so the same suite fails locally that passes on a
runner — which is a VM, where init reaps. `--init` puts Docker's init in as pid 1 and the check sees
what the runner sees.

The job pins both servers it depends on rather than taking them from the runner image, so an image
update cannot change what the suite runs: PHP 8.4 by `shivammathur/setup-php` and Redis 7.4 by
`shogo82148/actions-setup-redis`, each verified against the pin in a step of its own. `act` installs
both the same way, so the PHP pin holds locally too.

The Redis pin is checked only where it is started. `act` runs the job in the machine's own network
rather than a container network, so a Redis that is already answering on `127.0.0.1:6379` is what the
suite talks to — usually this machine's own, and the pinned server could not bind next to it. The
workflow therefore starts the pinned server only when nothing answers, which is the case on a runner.

To run the pin locally as a runner does, give the job its own network:

```sh
act push -W .github/workflows/ci.yml --container-options "--init --network bridge"
```

The job then starts the pinned Redis 7.4 and checks its version, exactly as on a runner.

The nightly fixture has its own command; it runs the tagged scenarios the push workflow deliberately
leaves out:

```sh
act schedule -W .github/workflows/rehearsal.yml
```
