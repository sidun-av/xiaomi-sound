//go:build !linux

package audio

import "os/exec"

func setPdeathsig(cmd *exec.Cmd) {}
