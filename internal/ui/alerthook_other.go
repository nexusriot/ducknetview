//go:build !unix

package ui

import "os/exec"

func isolateHook(*exec.Cmd) {}
