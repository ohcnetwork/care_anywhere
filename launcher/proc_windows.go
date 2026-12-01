package main

import (
	"os/exec"
	"syscall"
)

// hideConsole keeps child processes from opening console windows next to the launcher's window.
func hideConsole(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}
