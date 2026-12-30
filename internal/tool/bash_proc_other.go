//go:build !unix

package tool

import "os/exec"

// configureProcessGroup is a no-op on platforms without Unix process groups.
func configureProcessGroup(cmd *exec.Cmd) {}
