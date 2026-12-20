//go:build unix

package workspacesnapshot

import "syscall"

const nonblock = syscall.O_NONBLOCK
