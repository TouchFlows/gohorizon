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

The nightly fixture has its own command; it runs the tagged scenarios the push workflow deliberately
leaves out:

```sh
act schedule -W .github/workflows/rehearsal.yml
```
