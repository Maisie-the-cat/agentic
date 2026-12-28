// SPDX-License-Identifier: GPL-3.0-only
//go:build linux

package mdns

// SO_REUSEPORT is not exposed by the standard syscall package.
const soReusePort = 15
