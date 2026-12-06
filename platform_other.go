//go:build !linux && !windows

package main

import "syscall"

func setPdeathsig(a *syscall.SysProcAttr) {}
