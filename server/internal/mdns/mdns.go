// SPDX-License-Identifier: GPL-3.0-only
// Package mdns is a minimal, dependency-free mDNS/DNS-SD responder
// (RFC 6762/6763) that advertises one _agentic._tcp service so the
// Android app can find the server on the local network without the
// user typing an IP address.
//
// It is deliberately small: IPv4 multicast only, no probing or
// conflict resolution (if two servers advertise the same instance
// name, clients simply see both), and no AAAA/NSEC records. It
// answers PTR/SRV/TXT/A queries for its own names, sends unsolicited
// announcements on start and a TTL-0 goodbye on close, honours the
// QU (unicast-response) bit and legacy unicast queries (answers
// only, no additional records), applies known-answer suppression,
// and rate-limits responses per source IP and globally so spoofed
// queries cannot turn it into a reflector/amplifier. Advertising
// never carries the API token;
// TXT records hold only the protocol, API path and server version.
package mdns

import (
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// ServiceType is the DNS-SD service type advertised and discovered.
const ServiceType = "_agentic._tcp"

// multicastIP is the mDNS IPv4 multicast group (RFC 6762 §3),
// constructed rather than parsed from a string literal.
var multicastIP = net.IPv4(224, 0, 0, 251)

func multicastGroupAddr() *net.UDPAddr {
	return &net.UDPAddr{IP: multicastIP, Port: multicastPort}
}

const (
	multicastPort = 5353
	ttlSeconds    = 120

	// Response rate limiting (see allowResponseAt): at most one
	// response per source IP per interval, at most maxRateEntries
	// tracked IPs, and a global token bucket on top so rotating
	// (spoofed) source addresses cannot raise the total rate.
	responseMinInterval = 500 * time.Millisecond
	maxRateEntries      = 256
	globalBurst         = 32.0 // tokens
	globalRefillPerSec  = 16.0

	typeA   = 1
	typePTR = 12
	typeTXT = 16
	typeSRV = 33
	typeANY = 255

	classIN       = 1
	classFlushBit = 0x8000 // cache-flush (responses) / QU bit (queries)
)

// Config describes the service to advertise.
type Config struct {
	// Instance is the DNS-SD instance name, e.g. "agentic on my-mac".
	Instance string
	// HostLabel is the single label of the SRV target host name
	// ("<HostLabel>.local"). It is kept distinct from the machine's
	// own mDNS host name so our A records never fight the system
	// responder's.
	HostLabel string
	Port      int
	// IPs are the IPv4 addresses published in A records.
	IPs     []net.IP
	Version string
	Log     *slog.Logger
}

type record struct {
	name   []string
	typ    uint16
	flush  bool // cache-flush bit in multicast responses
	target []string
	port   uint16 // SRV
	txt    []string
	ip     net.IP // A
}

// key identifies a record for de-duplication and known-answer
// suppression.
func (r record) key() string {
	var b strings.Builder
	b.WriteString(strings.ToLower(strings.Join(r.name, ".")))
	fmt.Fprintf(&b, "/%d/", r.typ)
	switch r.typ {
	case typePTR:
		b.WriteString(strings.ToLower(strings.Join(r.target, ".")))
	case typeSRV:
		fmt.Fprintf(&b, "%d/%s", r.port, strings.ToLower(strings.Join(r.target, ".")))
	case typeTXT:
		b.WriteString(strings.Join(r.txt, "\x00"))
	case typeA:
		b.WriteString(r.ip.String())
	}
	return b.String()
}

// Advertiser owns the multicast socket and the responder goroutine.
type Advertiser struct {
	cfg     Config
	conn    net.PacketConn
	group   *net.UDPAddr
	records []record // PTR, SRV, TXT, A...
	ptr     record
	srv     record
	txt     record
	addrs   []record
	metaPTR record

	mu           sync.Mutex
	closed       bool
	lastResp     map[string]time.Time // source IP -> last response
	globalTokens float64
	globalLast   time.Time
	done         chan struct{}
}

// Start opens the multicast socket, announces the service and
// answers queries in the background until Close. A failure to start
// is not fatal to the server; callers log it and serve on.
func Start(cfg Config) (*Advertiser, error) {
	if cfg.Port <= 0 || cfg.Port > 65535 {
		return nil, fmt.Errorf("mdns: invalid port %d", cfg.Port)
	}
	if len(cfg.IPs) == 0 {
		return nil, errors.New("mdns: no IPv4 address to advertise")
	}
	conn, err := listenMulticast(cfg.Log)
	if err != nil {
		return nil, err
	}
	a := newAdvertiser(conn, cfg)
	if err := a.announce(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("mdns: announcement failed: %w", err)
	}
	go a.serve()
	// RFC 6762 §8.3: repeat the unsolicited announcement once,
	// about a second later, in case the first was lost.
	go func() {
		select {
		case <-time.After(time.Second):
			a.mu.Lock()
			closed := a.closed
			a.mu.Unlock()
			if !closed {
				if err := a.announce(); err != nil {
					a.cfg.Log.Warn("mdns announcement failed", "err", err)
				}
			}
		case <-a.done:
		}
	}()
	return a, nil
}

func newAdvertiser(conn net.PacketConn, cfg Config) *Advertiser {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	cfg.Instance = SanitiseInstance(cfg.Instance)
	cfg.HostLabel = sanitiseLabel(cfg.HostLabel)
	typeName := []string{"_agentic", "_tcp", "local"}
	instanceName := append([]string{cfg.Instance}, typeName...)
	hostName := []string{cfg.HostLabel, "local"}
	txt := []string{"txtvers=1", "proto=http", "path=/api/v1"}
	if v := sanitiseTXTValue(cfg.Version); v != "" {
		txt = append(txt, "version="+v)
	}
	a := &Advertiser{
		cfg:          cfg,
		conn:         conn,
		group:        multicastGroupAddr(),
		ptr:          record{name: typeName, typ: typePTR, target: instanceName},
		srv:          record{name: instanceName, typ: typeSRV, flush: true, target: hostName, port: uint16(cfg.Port)},
		txt:          record{name: instanceName, typ: typeTXT, flush: true, txt: txt},
		metaPTR:      record{name: []string{"_services", "_dns-sd", "_udp", "local"}, typ: typePTR, target: typeName},
		lastResp:     map[string]time.Time{},
		globalTokens: globalBurst,
		globalLast:   time.Now(),
		done:         make(chan struct{}),
	}
	for _, ip := range cfg.IPs {
		if ip4 := ip.To4(); ip4 != nil {
			a.addrs = append(a.addrs, record{name: hostName, typ: typeA, flush: true, ip: ip4})
		}
	}
	a.records = append([]record{a.ptr, a.srv, a.txt}, a.addrs...)
	return a
}

// Instance returns the advertised instance name.
func (a *Advertiser) Instance() string { return a.cfg.Instance }

func (a *Advertiser) serve() {
	buf := make([]byte, 9000)
	for {
		n, src, err := a.conn.ReadFrom(buf)
		if err != nil {
			select {
			case <-a.done:
			default:
				a.cfg.Log.Warn("mdns responder stopped", "err", err)
			}
			return
		}
		if resp, dst := a.handleQuery(buf[:n], src); resp != nil {
			if _, err := a.conn.WriteTo(resp, dst); err != nil {
				a.cfg.Log.Debug("mdns response failed", "err", err)
			}
		}
	}
}

func (a *Advertiser) announce() error {
	pkt := buildResponse(0, nil, a.records, nil, ttlSeconds, true)
	_, err := a.conn.WriteTo(pkt, a.group)
	return err
}

// Close sends a goodbye (the same records with TTL 0) so clients
// drop the service immediately, then closes the socket.
func (a *Advertiser) Close() error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil
	}
	a.closed = true
	a.mu.Unlock()
	close(a.done)
	pkt := buildResponse(0, nil, a.records, nil, 0, true)
	_, _ = a.conn.WriteTo(pkt, a.group)
	return a.conn.Close()
}

// handleQuery parses one packet and, if it asks about our service,
// returns the response packet and where to send it.
func (a *Advertiser) handleQuery(pkt []byte, src net.Addr) ([]byte, net.Addr) {
	if len(pkt) < 12 {
		return nil, nil
	}
	id := binary.BigEndian.Uint16(pkt[0:2])
	flags := binary.BigEndian.Uint16(pkt[2:4])
	if flags&0x8000 != 0 || flags&0x7800 != 0 || flags&0x0200 != 0 {
		return nil, nil // a response, a non-query opcode, or truncated
	}
	qd := int(binary.BigEndian.Uint16(pkt[4:6]))
	an := int(binary.BigEndian.Uint16(pkt[6:8]))
	if qd == 0 || qd > 32 || an > 256 {
		return nil, nil
	}
	off := 12
	type question struct {
		name  []string
		qtype uint16
		qu    bool
		raw   []byte // encoded question, for legacy unicast replies
	}
	var questions []question
	for i := 0; i < qd; i++ {
		start := off
		name, next, err := parseName(pkt, off)
		if err != nil || next+4 > len(pkt) {
			return nil, nil
		}
		qtype := binary.BigEndian.Uint16(pkt[next : next+2])
		qclass := binary.BigEndian.Uint16(pkt[next+2 : next+4])
		off = next + 4
		if qclass&^classFlushBit != classIN {
			continue
		}
		questions = append(questions, question{
			name: name, qtype: qtype, qu: qclass&classFlushBit != 0,
			raw: pkt[start:off],
		})
	}
	// Known answers: records the querier already holds with at
	// least half our TTL left need not be repeated (RFC 6762 §7.1).
	known := map[string]bool{}
	for i := 0; i < an; i++ {
		rec, next, err := parseRecord(pkt, off)
		if err != nil {
			break
		}
		off = next
		if rec.ttl >= ttlSeconds/2 {
			if key, ok := rec.key(); ok {
				known[key] = true
			}
		}
	}

	var answers, additional []record
	seen := map[string]bool{}
	add := func(dst *[]record, recs ...record) {
		for _, r := range recs {
			if !seen[r.key()] {
				seen[r.key()] = true
				*dst = append(*dst, r)
			}
		}
	}
	unicast := false
	for _, q := range questions {
		matched := true
		switch {
		case equalName(q.name, a.metaPTR.name) && (q.qtype == typePTR || q.qtype == typeANY):
			add(&answers, a.metaPTR)
		case equalName(q.name, a.ptr.name) && (q.qtype == typePTR || q.qtype == typeANY):
			add(&answers, a.ptr)
			add(&additional, a.srv, a.txt)
			add(&additional, a.addrs...)
		case equalName(q.name, a.srv.name) && (q.qtype == typeSRV || q.qtype == typeANY):
			add(&answers, a.srv)
			if q.qtype == typeANY {
				add(&answers, a.txt)
			} else {
				add(&additional, a.txt)
			}
			add(&additional, a.addrs...)
		case equalName(q.name, a.txt.name) && q.qtype == typeTXT:
			add(&answers, a.txt)
		case len(a.addrs) > 0 && equalName(q.name, a.addrs[0].name) && (q.qtype == typeA || q.qtype == typeANY):
			add(&answers, a.addrs...)
		default:
			matched = false
		}
		if matched && q.qu {
			unicast = true
		}
	}
	if len(answers) == 0 {
		return nil, nil
	}
	answers = suppressKnown(answers, known)
	if len(answers) == 0 {
		return nil, nil
	}
	additional = suppressKnown(additional, known)

	// Legacy unicast queries come from a port other than the mDNS
	// port and get a unicast reply echoing the ID and question
	// (RFC 6762 §6.7). They get answers only, no additional
	// records: a legacy source address is trivially spoofed, so
	// the reply to it stays as small as the question allows.
	legacy := false
	if udp, ok := src.(*net.UDPAddr); ok && udp.Port != multicastPort {
		legacy = true
	}
	if legacy {
		unicast = true
	}

	// Rate-limit responses (per source IP and globally):
	// discovery retries are seconds apart, so this only damps
	// loops, spoofed-source reflection and amplification.
	if !a.allowResponse(src) {
		return nil, nil
	}

	if unicast {
		var qraw []byte
		respID := uint16(0)
		if legacy {
			respID = id
			additional = nil // answers only (see above)
			for _, q := range questions {
				qraw = append(qraw, q.raw...)
			}
		}
		return buildResponse(respID, qraw, answers, additional, ttlSeconds, false), src
	}
	return buildResponse(0, nil, answers, additional, ttlSeconds, true), a.group
}

func suppressKnown(recs []record, known map[string]bool) []record {
	out := recs[:0]
	for _, r := range recs {
		if !known[r.key()] {
			out = append(out, r)
		}
	}
	return out
}

func (a *Advertiser) allowResponse(src net.Addr) bool {
	return a.allowResponseAt(src, time.Now())
}

// allowResponseAt decides whether a response to src may be sent
// now. The per-source key is the IP address only — not the port,
// which a querier (or spoofer) can rotate freely, and not the
// answer set, which alternating query types would multiply. One
// response per IP per responseMinInterval is ample for discovery:
// a PTR answer already carries SRV/TXT/A as additional records,
// and real clients retry seconds apart. The tracked-IP map is
// hard-bounded (expired entries are pruned, then new IPs are
// refused rather than growing it), and a global token bucket caps
// the total response rate no matter how many source addresses are
// spoofed, bounding multicast amplification and unicast reflection.
func (a *Advertiser) allowResponseAt(src net.Addr, now time.Time) bool {
	key := ""
	if udp, ok := src.(*net.UDPAddr); ok && udp.IP != nil {
		key = udp.IP.String()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lastResp == nil {
		a.lastResp = map[string]time.Time{}
	}
	if last, ok := a.lastResp[key]; ok && now.Sub(last) < responseMinInterval {
		return false
	}
	if _, ok := a.lastResp[key]; !ok && len(a.lastResp) >= maxRateEntries {
		for k, t := range a.lastResp {
			if now.Sub(t) >= responseMinInterval {
				delete(a.lastResp, k)
			}
		}
		if len(a.lastResp) >= maxRateEntries {
			return false
		}
	}
	if a.globalLast.IsZero() {
		a.globalTokens = globalBurst
		a.globalLast = now
	} else if elapsed := now.Sub(a.globalLast).Seconds(); elapsed > 0 {
		a.globalTokens = min(globalBurst, a.globalTokens+elapsed*globalRefillPerSec)
		a.globalLast = now
	}
	if a.globalTokens < 1 {
		return false
	}
	a.globalTokens--
	a.lastResp[key] = now
	return true
}

// --- DNS wire format -------------------------------------------------

type encoder struct {
	buf     []byte
	offsets map[string]int // lowercased name suffix -> offset, for compression
}

func (e *encoder) name(labels []string) {
	for i, label := range labels {
		suffix := strings.ToLower(strings.Join(labels[i:], "."))
		if off, ok := e.offsets[suffix]; ok && off < 0x4000 {
			e.buf = append(e.buf, byte(0xC0|off>>8), byte(off))
			return
		}
		if len(e.buf) < 0x4000 {
			e.offsets[suffix] = len(e.buf)
		}
		e.buf = append(e.buf, byte(len(label)))
		e.buf = append(e.buf, label...)
	}
	e.buf = append(e.buf, 0)
}

func (e *encoder) record(r record, ttl uint32, flush bool) {
	e.name(r.name)
	class := uint16(classIN)
	if flush && r.flush {
		class |= classFlushBit
	}
	e.buf = binary.BigEndian.AppendUint16(e.buf, r.typ)
	e.buf = binary.BigEndian.AppendUint16(e.buf, class)
	e.buf = binary.BigEndian.AppendUint32(e.buf, ttl)
	lenPos := len(e.buf)
	e.buf = append(e.buf, 0, 0)
	start := len(e.buf)
	switch r.typ {
	case typePTR:
		e.name(r.target)
	case typeSRV:
		e.buf = binary.BigEndian.AppendUint16(e.buf, 0) // priority
		e.buf = binary.BigEndian.AppendUint16(e.buf, 0) // weight
		e.buf = binary.BigEndian.AppendUint16(e.buf, r.port)
		e.name(r.target)
	case typeTXT:
		for _, s := range r.txt {
			e.buf = append(e.buf, byte(len(s)))
			e.buf = append(e.buf, s...)
		}
		if len(r.txt) == 0 {
			e.buf = append(e.buf, 0)
		}
	case typeA:
		e.buf = append(e.buf, r.ip.To4()...)
	}
	binary.BigEndian.PutUint16(e.buf[lenPos:], uint16(len(e.buf)-start))
}

// buildResponse assembles a response packet. qraw, when set, is the
// echoed question section of a legacy unicast query.
func buildResponse(id uint16, qraw []byte, answers, additional []record, ttl uint32, flush bool) []byte {
	e := &encoder{offsets: map[string]int{}}
	e.buf = make([]byte, 12)
	binary.BigEndian.PutUint16(e.buf[0:], id)
	binary.BigEndian.PutUint16(e.buf[2:], 0x8400) // QR + authoritative
	qd := 0
	if len(qraw) > 0 {
		// Count questions in the echoed section by re-parsing.
		off := 0
		for off < len(qraw) {
			_, next, err := parseName(qraw, off)
			if err != nil || next+4 > len(qraw) {
				break
			}
			off = next + 4
			qd++
		}
		e.buf = append(e.buf, qraw...)
	}
	binary.BigEndian.PutUint16(e.buf[4:], uint16(qd))
	binary.BigEndian.PutUint16(e.buf[6:], uint16(len(answers)))
	binary.BigEndian.PutUint16(e.buf[10:], uint16(len(additional)))
	for _, r := range answers {
		e.record(r, ttl, flush)
	}
	for _, r := range additional {
		e.record(r, ttl, flush)
	}
	return e.buf
}

// parseName decodes a possibly compressed DNS name at off, returning
// the labels and the offset just past the name in the original stream.
func parseName(pkt []byte, off int) ([]string, int, error) {
	var labels []string
	next := -1
	jumps := 0
	for {
		if off >= len(pkt) {
			return nil, 0, errors.New("name out of bounds")
		}
		l := int(pkt[off])
		switch {
		case l == 0:
			if next < 0 {
				next = off + 1
			}
			return labels, next, nil
		case l&0xC0 == 0xC0:
			if off+1 >= len(pkt) {
				return nil, 0, errors.New("truncated compression pointer")
			}
			if next < 0 {
				next = off + 2
			}
			off = (l&0x3F)<<8 | int(pkt[off+1])
			jumps++
			if jumps > 16 {
				return nil, 0, errors.New("compression pointer loop")
			}
		case l&0xC0 == 0:
			if off+1+l > len(pkt) {
				return nil, 0, errors.New("label out of bounds")
			}
			labels = append(labels, string(pkt[off+1:off+1+l]))
			off += 1 + l
			if len(labels) > 32 {
				return nil, 0, errors.New("name too long")
			}
		default:
			return nil, 0, errors.New("invalid label type")
		}
	}
}

type parsedRecord struct {
	name  []string
	typ   uint16
	ttl   uint32
	rdata []byte
	pkt   []byte
	rdOff int
}

// key renders the record in the same form as record.key, for the
// record types we publish; ok is false for anything else.
func (p parsedRecord) key() (string, bool) {
	r := record{name: p.name, typ: p.typ}
	switch p.typ {
	case typePTR:
		target, _, err := parseName(p.pkt, p.rdOff)
		if err != nil {
			return "", false
		}
		r.target = target
	case typeSRV:
		if len(p.rdata) < 7 {
			return "", false
		}
		r.port = binary.BigEndian.Uint16(p.rdata[4:6])
		target, _, err := parseName(p.pkt, p.rdOff+6)
		if err != nil {
			return "", false
		}
		r.target = target
	case typeTXT:
		rest := p.rdata
		for len(rest) > 0 {
			l := int(rest[0])
			if 1+l > len(rest) {
				return "", false
			}
			r.txt = append(r.txt, string(rest[1:1+l]))
			rest = rest[1+l:]
		}
	case typeA:
		if len(p.rdata) != 4 {
			return "", false
		}
		r.ip = net.IP(p.rdata)
	default:
		return "", false
	}
	return r.key(), true
}

func parseRecord(pkt []byte, off int) (parsedRecord, int, error) {
	name, next, err := parseName(pkt, off)
	if err != nil || next+10 > len(pkt) {
		return parsedRecord{}, 0, errors.New("truncated record")
	}
	typ := binary.BigEndian.Uint16(pkt[next : next+2])
	ttl := binary.BigEndian.Uint32(pkt[next+4 : next+8])
	rdlen := int(binary.BigEndian.Uint16(pkt[next+8 : next+10]))
	rdOff := next + 10
	if rdOff+rdlen > len(pkt) {
		return parsedRecord{}, 0, errors.New("truncated rdata")
	}
	return parsedRecord{
		name: name, typ: typ, ttl: ttl,
		rdata: pkt[rdOff : rdOff+rdlen], pkt: pkt, rdOff: rdOff,
	}, rdOff + rdlen, nil
}

func equalName(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !strings.EqualFold(a[i], b[i]) {
			return false
		}
	}
	return true
}

// --- Names and addresses ---------------------------------------------

// SanitiseInstance makes a user/host-derived string safe as a single
// DNS label (max 63 bytes), falling back to "agentic".
func SanitiseInstance(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, ".", "-"))
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	for len(s) > 63 {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return "agentic"
	}
	return s
}

// DefaultInstance is the advertised name when none is configured:
// "agentic on <hostname>".
func DefaultInstance(hostname string) string {
	short := shortHostname(hostname)
	if short == "" {
		return "agentic"
	}
	return SanitiseInstance("agentic on " + short)
}

// DefaultHostLabel is the SRV target label, distinct from the
// machine's own mDNS host name.
func DefaultHostLabel(hostname string) string {
	short := sanitiseLabel(shortHostname(hostname))
	if short == "" {
		return "agentic-server"
	}
	return sanitiseLabel("agentic-" + short)
}

func shortHostname(hostname string) string {
	hostname = strings.TrimSpace(hostname)
	hostname = strings.TrimSuffix(hostname, ".")
	if i := strings.Index(hostname, "."); i >= 0 {
		hostname = hostname[:i]
	}
	return hostname
}

// sanitiseLabel reduces s to a lowercase LDH label.
func sanitiseLabel(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	for len(out) > 63 {
		out = strings.TrimSuffix(out[:63], "-")
	}
	if out == "" {
		return "agentic-server"
	}
	return out
}

func sanitiseTXTValue(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Map(func(r rune) rune {
		if r < 0x21 || r > 0x7e || r == '=' {
			return -1
		}
		return r
	}, s)
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

// AdvertiseIPs picks the IPv4 addresses to publish for a listener.
// A specific non-loopback IPv4 bind publishes exactly that address;
// a wildcard (or loopback, when advertising was forced with --mdns)
// publishes the machine's LAN addresses. A specific IPv6 bind
// publishes nothing: this responder is IPv4-only, and inventing an
// IPv4 address the server is not listening on would mislead clients.
func AdvertiseIPs(listener net.Addr) []net.IP {
	tcp, ok := listener.(*net.TCPAddr)
	if ok && tcp.IP != nil && !tcp.IP.IsUnspecified() && !tcp.IP.IsLoopback() {
		if ip4 := tcp.IP.To4(); ip4 != nil {
			return []net.IP{ip4}
		}
		return nil
	}
	return lanIPv4s()
}

func lanIPv4s() []net.IP {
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
			ipnet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipnet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() ||
				ip4.IsUnspecified() {
				continue
			}
			ips = append(ips, ip4)
		}
	}
	// Prefer typical home-LAN ranges over VPN/container bridges so a
	// client that picks the first A record gets a reachable address.
	sort.SliceStable(ips, func(i, j int) bool { return ipRank(ips[i]) < ipRank(ips[j]) })
	// De-duplicate (the same address can appear on several ifaces).
	out := ips[:0]
	seen := map[string]bool{}
	for _, ip := range ips {
		if !seen[ip.String()] {
			seen[ip.String()] = true
			out = append(out, ip)
		}
	}
	if len(out) > 8 {
		out = out[:8]
	}
	return out
}

func ipRank(ip net.IP) int {
	switch {
	case ip[0] == 192 && ip[1] == 168:
		return 0
	case ip[0] == 10:
		return 1
	case ip[0] == 172 && ip[1] >= 16 && ip[1] <= 31:
		return 2
	case ip.IsPrivate():
		return 3
	case ip[0] == 100 && ip[1] >= 64 && ip[1] <= 127: // CGNAT / Tailscale
		return 4
	default:
		return 5
	}
}
