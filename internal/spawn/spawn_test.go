//go:build linux

package spawn

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
)

// TestConcurrentChildrenHoldNoCapabilities checks the property that matters: when this process holds
// ambient capabilities and starts many children at once, no child keeps any. It must run as a non-root
// user that holds CAP_SETUID, CAP_SETGID and CAP_KILL as ambient capabilities, which is how the
// service runs; as root every child has full capabilities, so the test is skipped there.
//
// Run it under setpriv, for example:
//
//	setpriv --reuid=gohorizon --regid=gohorizon --init-groups \
//	  --inh-caps=+setuid,+setgid,+kill --ambient-caps=+setuid,+setgid,+kill \
//	  env GOHORIZON_SPAWN_CAPTEST=1 go test ./internal/spawn -run Concurrent
func TestConcurrentChildrenHoldNoCapabilities(t *testing.T) {
	if os.Getenv("GOHORIZON_SPAWN_CAPTEST") != "1" {
		t.Skip("set GOHORIZON_SPAWN_CAPTEST=1 and run as a non-root user with ambient capabilities")
	}
	if os.Geteuid() == 0 {
		t.Skip("run as a non-root user; root children always hold capabilities")
	}
	const children = 60
	// Four sets are asserted: inheritable, permitted, effective and ambient. The bounding set is the
	// service's own limit, not something a child can gain, so it is not asserted here.
	var wg sync.WaitGroup
	errs := make(chan error, children)
	for i := 0; i < children; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command("/bin/sh", "-c", "grep -E '^Cap(Inh|Prm|Eff|Amb):' /proc/self/status")
			var buf strings.Builder
			cmd.Stdout = &buf
			if err := Run(cmd); err != nil {
				errs <- fmt.Errorf("spawn.Run failed: %w", err)
				return
			}
			for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
				if !strings.HasSuffix(line, "0000000000000000") {
					errs <- fmt.Errorf("child kept capabilities: %s", line)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
