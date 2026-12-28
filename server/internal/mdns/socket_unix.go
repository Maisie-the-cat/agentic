// SPDX-License-Identifier: GPL-3.0-only
//go:build linux || darwin

package mdns

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"syscall"
	"unsafe"
)

// listenMulticast opens the mDNS multicast group address with SO_REUSEADDR and
// SO_REUSEPORT so it coexists with the system mDNS responder
// (mDNSResponder on macOS, Avahi on Linux), joins the multicast
// group on every multicast-capable IPv4 interface, and sets the
// RFC 6762 multicast TTL of 255. Binding the multicast address
// rather than the wildcard keeps us from stealing unicast traffic
// addressed to the system responder via SO_REUSEPORT load balancing.
func listenMulticast(log *slog.Logger) (net.PacketConn, error) {
	if log == nil {
		log = slog.Default()
	}
	lc := net.ListenConfig{
		Control: func(_, _ string, c syscall.RawConn) error {
			var opErr error
			err := c.Control(func(fd uintptr) {
				for _, opt := range []int{syscall.SO_REUSEADDR, soReusePort} {
					if err := syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, opt, 1); err != nil {
						opErr = err
						return
					}
				}
			})
			if err != nil {
				return err
			}
			return opErr
		},
	}
	conn, err := lc.ListenPacket(context.Background(), "udp4", multicastGroupAddr().String())
	if err != nil {
		return nil, fmt.Errorf("mdns: listen %s: %w", multicastGroupAddr(), err)
	}
	udp, ok := conn.(*net.UDPConn)
	if !ok {
		conn.Close()
		return nil, fmt.Errorf("mdns: unexpected socket type %T", conn)
	}
	raw, err := udp.SyscallConn()
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("mdns: raw socket: %w", err)
	}
	joined := 0
	var joinErr error
	err = raw.Control(func(fd uintptr) {
		// Best effort: TTL 255 and loopback delivery (so tools on
		// the same host can discover the service too).
		_ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, 255)
		_ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_LOOP, 1)
		for _, ifaceIP := range multicastInterfaceIPv4s() {
			if err := joinGroup(int(fd), ifaceIP); err != nil {
				joinErr = err
				log.Debug("mdns: joining multicast group failed on one interface",
					"interface_ip", ifaceIP.String(), "err", err)
				continue
			}
			joined++
		}
		if joined == 0 {
			// Fall back to the kernel's default interface.
			if err := joinGroup(int(fd), net.IPv4zero); err == nil {
				joined++
			} else {
				joinErr = err
			}
		}
	})
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("mdns: configure socket: %w", err)
	}
	if joined == 0 {
		conn.Close()
		return nil, fmt.Errorf("mdns: could not join multicast group on any interface: %v", joinErr)
	}
	return conn, nil
}

// joinGroup issues IP_ADD_MEMBERSHIP for the mDNS group on the
// interface with the given IPv4 address (0.0.0.0 = default).
func joinGroup(fd int, ifaceIP net.IP) error {
	var mreq [8]byte
	copy(mreq[0:4], multicastIP.To4())
	copy(mreq[4:8], ifaceIP.To4())
	_, _, errno := syscall.Syscall6(syscall.SYS_SETSOCKOPT,
		uintptr(fd), uintptr(syscall.IPPROTO_IP), uintptr(syscall.IP_ADD_MEMBERSHIP),
		uintptr(unsafe.Pointer(&mreq[0])), uintptr(len(mreq)), 0)
	if errno != 0 {
		return errno
	}
	return nil
}

func multicastInterfaceIPv4s() []net.IP {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var ips []net.IP
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 ||
			iface.Flags&net.FlagMulticast == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			if ipnet, ok := addr.(*net.IPNet); ok {
				if ip4 := ipnet.IP.To4(); ip4 != nil && !ip4.IsLoopback() {
					ips = append(ips, ip4)
					break // one membership per interface
				}
			}
		}
	}
	return ips
}
