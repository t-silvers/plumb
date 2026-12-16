//go:build !unix

package lint

import "os/exec"

func configureFastGateProcessGroup(cmd *exec.Cmd) {}

func killFastGateProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}
