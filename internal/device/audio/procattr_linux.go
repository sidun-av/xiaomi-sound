//go:build linux

package audio

import (
	"os/exec"
	"syscall"
)

// setPdeathsig makes the child die with spkd so no arecord/aplay is ever left holding the sound card.
func setPdeathsig(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}
