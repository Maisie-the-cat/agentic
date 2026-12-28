// SPDX-License-Identifier: GPL-3.0-only
//go:build !linux && !darwin

package mdns

import (
	"errors"
	"log/slog"
	"net"
	"runtime"
)

// listenMulticast is only implemented for Linux and macOS, the
// server's supported platforms. Elsewhere (including Windows)
// advertising is skipped with a warning and clients enter the
// server address manually.
func listenMulticast(_ *slog.Logger) (net.PacketConn, error) {
	return nil, errors.New("mdns: advertising is not supported on " + runtime.GOOS + " yet")
}
