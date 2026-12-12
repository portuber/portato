package doctor

import (
	"os/exec"
	"strconv"
	"strings"
)

// ProcessIsPortato reports whether pid is a running portato process, best
// effort, via `ps`. It guards wedged-daemon recovery against PID reuse (a dead
// daemon whose PID the OS reassigned to an unrelated process). A false
// negative only skips recovery — it never causes a wrong signal. The wedged
// scenario is unix-specific (macOS), so the windows lack of `ps` (a false
// negative) simply falls through to "no daemon running", which is correct
// there. Exported so the CLI can keep it as its own overridable seam.
func ProcessIsPortato(pid int) bool {
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output()
	if err != nil {
		return false
	}
	return strings.Contains(string(out), "portato")
}
