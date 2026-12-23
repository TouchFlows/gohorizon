//go:build unix

package process

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

// RunAs is a local account a worker is started as. Resolving it once, at startup, means a
// missing or renamed account fails the service's start instead of a later spawn.
type RunAs struct {
	Name   string
	UID    uint32
	GID    uint32
	Groups []uint32
	Home   string
}

// runAsNameRE is the shape of a Unix account name. It is deliberately narrower than what the
// system accepts, so a typo never reaches the account lookup.
var runAsNameRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// workerEnvKeep lists the inherited variables a run_as worker keeps. Everything else from the
// service's environment (Redis and database secrets in particular) is dropped; a worker gets
// the variables it names in its own env list on top of these.
var workerEnvKeep = []string{"PATH", "LANG", "LC_ALL", "LC_CTYPE", "TZ"}

// ResolveRunAs looks up the account a supervisor's workers run as. An empty name means no
// switch and returns nil. Root, and any account in the root group, is refused: a worker that
// could run as root would make the supervisor a way to become root.
func ResolveRunAs(name string) (*RunAs, error) {
	if name == "" {
		return nil, nil
	}
	if !runAsNameRE.MatchString(name) {
		return nil, fmt.Errorf("run_as: %q is not a valid account name", name)
	}
	if name == "root" {
		return nil, fmt.Errorf("run_as: root is not allowed; workers must run as a non-root account")
	}
	account, err := user.Lookup(name)
	if err != nil {
		return nil, fmt.Errorf("run_as: account %q not found: %w", name, err)
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("run_as: account %q has a non-numeric uid %q", name, account.Uid)
	}
	gid, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("run_as: account %q has a non-numeric gid %q", name, account.Gid)
	}
	groupStrings, err := account.GroupIds()
	if err != nil {
		return nil, fmt.Errorf("run_as: reading the groups of %q: %w", name, err)
	}
	groups := make([]uint32, 0, len(groupStrings))
	for _, g := range groupStrings {
		n, err := strconv.ParseUint(g, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("run_as: account %q has a non-numeric group %q", name, g)
		}
		if n == 0 {
			return nil, fmt.Errorf("run_as: account %q is in the root group; choose another account", name)
		}
		groups = append(groups, uint32(n))
	}
	if uid == 0 || gid == 0 {
		return nil, fmt.Errorf("run_as: account %q resolves to uid or gid 0; choose another account", name)
	}
	return &RunAs{
		Name:   name,
		UID:    uint32(uid),
		GID:    uint32(gid),
		Groups: groups,
		Home:   account.HomeDir,
	}, nil
}

// PrepareRunAs is called once, at startup, when a supervisor has a run_as account. It checks the
// rights and then clears the ambient capability set. The service's capabilities stay in the
// effective and permitted sets, so this process can still switch accounts and signal workers.
// What it stops is the inheritance: without the clear, every child keeps CAP_SETUID, CAP_SETGID
// and CAP_KILL across its exec, which is the opposite of what run_as is for.
func PrepareRunAs() error {
	if err := CheckRunAsRights(); err != nil {
		return err
	}
	return clearAmbientCapabilities()
}

// runAsCapabilities are the capability bits a non-root supervisor needs to start a worker as
// another account and to stop it again. CAP_SETGID and CAP_SETUID switch the account at
// spawn; CAP_KILL lets the supervisor signal a process owned by that account.
var runAsCapabilities = []struct {
	name string
	bit  uint
}{
	{"CAP_SETGID", 6},
	{"CAP_SETUID", 7},
	{"CAP_KILL", 5},
}

// CheckRunAsRights reports whether this process may start and stop a worker as another account.
// Root may. Anyone else needs the capabilities listed above in their effective set, which the
// service unit grants with AmbientCapabilities=.
func CheckRunAsRights() error {
	if os.Geteuid() == 0 {
		return nil
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return fmt.Errorf("run_as: cannot read this process's capabilities: %w", err)
	}
	return checkCapabilities(string(status))
}

// checkCapabilities is the part of CheckRunAsRights that reads a /proc status text, so it can be
// tested without privileges.
func checkCapabilities(status string) error {
	effective, err := effectiveCapabilities(status)
	if err != nil {
		return err
	}
	var missing []string
	for _, c := range runAsCapabilities {
		if effective&(1<<c.bit) == 0 {
			missing = append(missing, c.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("run_as needs %s in the process's effective set; GoHorizon is not root. "+
			"Grant them with AmbientCapabilities= in the service unit", strings.Join(missing, ", "))
	}
	return nil
}

func effectiveCapabilities(status string) (uint64, error) {
	for _, line := range strings.Split(status, "\n") {
		hex, ok := strings.CutPrefix(line, "CapEff:")
		if !ok {
			continue
		}
		value, err := strconv.ParseUint(strings.TrimSpace(hex), 16, 64)
		if err != nil {
			return 0, fmt.Errorf("run_as: unreadable CapEff %q: %w", strings.TrimSpace(hex), err)
		}
		return value, nil
	}
	return 0, fmt.Errorf("run_as: no CapEff line in /proc/self/status")
}

// applyRunAs makes cmd start as the account: the supplementary groups are the account's own
// (not the supervisor's), and the environment is rebuilt from an allow-list so no secret the
// supervisor holds reaches the worker. extra is the worker's own env list, added last.
func applyRunAs(cmd *exec.Cmd, r *RunAs, extra []string) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Credential = &syscall.Credential{
		Uid:    r.UID,
		Gid:    r.GID,
		Groups: r.Groups,
	}
	env := make([]string, 0, len(workerEnvKeep)+len(extra)+3)
	for _, key := range workerEnvKeep {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	env = append(env, "HOME="+r.Home, "USER="+r.Name, "LOGNAME="+r.Name)
	cmd.Env = append(env, extra...)
}
