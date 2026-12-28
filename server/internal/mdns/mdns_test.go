// SPDX-License-Identifier: GPL-3.0-only
package mdns

import (
	"encoding/binary"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

type fakeConn struct {
	writes [][]byte
	dsts   []net.Addr
	closed bool
}

func (f *fakeConn) ReadFrom([]byte) (int, net.Addr, error) {
	select {} // tests drive handleQuery directly
}
func (f *fakeConn) WriteTo(p []byte, dst net.Addr) (int, error) {
	f.writes = append(f.writes, append([]byte(nil), p...))
	f.dsts = append(f.dsts, dst)
	return len(p), nil
}
func (f *fakeConn) Close() error                     { f.closed = true; return nil }
func (f *fakeConn) LocalAddr() net.Addr              { return &net.UDPAddr{Port: 5353} }
func (f *fakeConn) SetDeadline(time.Time) error      { return nil }
func (f *fakeConn) SetReadDeadline(time.Time) error  { return nil }
func (f *fakeConn) SetWriteDeadline(time.Time) error { return nil }

func testAdvertiser() (*Advertiser, *fakeConn) {
	conn := &fakeConn{}
	a := newAdvertiser(conn, Config{
		Instance:  "agentic on test-mac",
		HostLabel: "agentic-test-mac",
		Port:      8471,
		IPs:       []net.IP{net.ParseIP("192.168.1.10")},
		Version:   "1.2.3",
	})
	return a, conn
}

// buildQuery makes a one-question query packet; knownAnswers are
// appended as answer-section records for suppression tests.
func buildQuery(id uint16, name []string, qtype uint16, qu bool, knownAnswers []record, knownTTL uint32) []byte {
	e := &encoder{offsets: map[string]int{}}
	e.buf = make([]byte, 12)
	binary.BigEndian.PutUint16(e.buf[0:], id)
	binary.BigEndian.PutUint16(e.buf[4:], 1)
	binary.BigEndian.PutUint16(e.buf[6:], uint16(len(knownAnswers)))
	e.name(name)
	e.buf = binary.BigEndian.AppendUint16(e.buf, qtype)
	class := uint16(classIN)
	if qu {
		class |= classFlushBit
	}
	e.buf = binary.BigEndian.AppendUint16(e.buf, class)
	for _, r := range knownAnswers {
		e.record(r, knownTTL, false)
	}
	return e.buf
}

type decoded struct {
	id         uint16
	answers    []parsedRecord
	additional []parsedRecord
	questions  int
}

func decode(t *testing.T, pkt []byte) decoded {
	t.Helper()
	if len(pkt) < 12 {
		t.Fatalf("short packet %d bytes", len(pkt))
	}
	d := decoded{id: binary.BigEndian.Uint16(pkt[0:2])}
	if flags := binary.BigEndian.Uint16(pkt[2:4]); flags&0x8400 != 0x8400 {
		t.Fatalf("flags %#x: want QR+AA", flags)
	}
	qd := int(binary.BigEndian.Uint16(pkt[4:6]))
	an := int(binary.BigEndian.Uint16(pkt[6:8]))
	ns := int(binary.BigEndian.Uint16(pkt[8:10]))
	ar := int(binary.BigEndian.Uint16(pkt[10:12]))
	d.questions = qd
	off := 12
	for i := 0; i < qd; i++ {
		_, next, err := parseName(pkt, off)
		if err != nil {
			t.Fatal(err)
		}
		off = next + 4
	}
	read := func(n int) []parsedRecord {
		var out []parsedRecord
		for i := 0; i < n; i++ {
			rec, next, err := parseRecord(pkt, off)
			if err != nil {
				t.Fatalf("parse record %d: %v", i, err)
			}
			off = next
			out = append(out, rec)
		}
		return out
	}
	d.answers = read(an)
	_ = read(ns)
	d.additional = read(ar)
	if off != len(pkt) {
		t.Fatalf("trailing %d bytes", len(pkt)-off)
	}
	return d
}

func recordTypes(recs []parsedRecord) []uint16 {
	out := make([]uint16, len(recs))
	for i, r := range recs {
		out[i] = r.typ
	}
	return out
}

var src5353 = &net.UDPAddr{IP: net.ParseIP("192.168.1.20"), Port: 5353}

func TestPTRQueryReturnsFullService(t *testing.T) {
	a, _ := testAdvertiser()
	q := buildQuery(0, []string{"_agentic", "_tcp", "local"}, typePTR, false, nil, 0)
	resp, dst := a.handleQuery(q, src5353)
	if resp == nil {
		t.Fatal("no response to PTR query")
	}
	if dst.String() != "224.0.0.251:5353" {
		t.Fatalf("multicast response dst = %v", dst)
	}
	d := decode(t, resp)
	if len(d.answers) != 1 || d.answers[0].typ != typePTR {
		t.Fatalf("answers = %v", recordTypes(d.answers))
	}
	target, _, err := parseName(resp, d.answers[0].rdOff)
	if err != nil || strings.Join(target, ".") != "agentic on test-mac._agentic._tcp.local" {
		t.Fatalf("PTR target = %v err=%v", target, err)
	}
	// Additional: SRV (port 8471), TXT (path/version), A (192.168.1.10).
	if got := recordTypes(d.additional); len(got) != 3 || got[0] != typeSRV || got[1] != typeTXT || got[2] != typeA {
		t.Fatalf("additional types = %v", got)
	}
	srv := d.additional[0]
	if port := binary.BigEndian.Uint16(srv.rdata[4:6]); port != 8471 {
		t.Fatalf("SRV port = %d", port)
	}
	host, _, err := parseName(resp, srv.rdOff+6)
	if err != nil || strings.Join(host, ".") != "agentic-test-mac.local" {
		t.Fatalf("SRV target = %v err=%v", host, err)
	}
	txt := string(d.additional[1].rdata)
	for _, want := range []string{"txtvers=1", "proto=http", "path=/api/v1", "version=1.2.3"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("TXT %q missing %q", txt, want)
		}
	}
	if ip := net.IP(d.additional[2].rdata).String(); ip != "192.168.1.10" {
		t.Fatalf("A record = %s", ip)
	}
	for _, r := range append(d.answers, d.additional...) {
		if r.ttl != ttlSeconds {
			t.Fatalf("ttl = %d", r.ttl)
		}
	}
}

func TestSRVAndAQueries(t *testing.T) {
	a, _ := testAdvertiser()
	instance := []string{"agentic on test-mac", "_agentic", "_tcp", "local"}
	resp, _ := a.handleQuery(buildQuery(0, instance, typeSRV, false, nil, 0), src5353)
	d := decode(t, resp)
	if len(d.answers) != 1 || d.answers[0].typ != typeSRV {
		t.Fatalf("SRV answers = %v", recordTypes(d.answers))
	}
	// Case-insensitive name matching.
	resp, _ = a.handleQuery(buildQuery(0, []string{"AGENTIC-TEST-MAC", "LOCAL"}, typeA, false, nil,
		0), &net.UDPAddr{IP: net.ParseIP("192.168.1.21"), Port: 5353})
	d = decode(t, resp)
	if len(d.answers) != 1 || net.IP(d.answers[0].rdata).String() != "192.168.1.10" {
		t.Fatalf("A answers = %+v", d.answers)
	}
}

func TestUnrelatedAndResponsePacketsIgnored(t *testing.T) {
	a, _ := testAdvertiser()
	for _, q := range [][]byte{
		buildQuery(0, []string{"_http", "_tcp", "local"}, typePTR, false, nil, 0),
		buildQuery(0, []string{"other", "_agentic", "_tcp", "local"}, typeSRV, false, nil, 0),
		{0, 0, 0x84, 0, 0, 1, 0, 0, 0, 0, 0, 0}, // QR set
		{1, 2, 3},                               // garbage
	} {
		if resp, _ := a.handleQuery(q, src5353); resp != nil {
			t.Fatalf("unexpected response to %x", q)
		}
	}
}

func TestQUAndLegacyUnicast(t *testing.T) {
	a, _ := testAdvertiser()
	name := []string{"_agentic", "_tcp", "local"}
	// QU bit: unicast reply to the querier, ID 0, no question echo.
	resp, dst := a.handleQuery(buildQuery(0, name, typePTR, true, nil, 0), src5353)
	if dst.String() != src5353.String() {
		t.Fatalf("QU dst = %v", dst)
	}
	if d := decode(t, resp); d.id != 0 || d.questions != 0 || len(d.additional) != 3 {
		t.Fatalf("QU id/questions/additional = %d/%d/%d", d.id, d.questions, len(d.additional))
	}
	// Legacy unicast (source port != 5353): echo ID and question.
	legacySrc := &net.UDPAddr{IP: net.ParseIP("192.168.1.22"), Port: 53123}
	resp, dst = a.handleQuery(buildQuery(0x1234, name, typePTR, false, nil, 0), legacySrc)
	if dst.String() != legacySrc.String() {
		t.Fatalf("legacy dst = %v", dst)
	}
	// Legacy unicast gets answers only: no additional records for
	// a trivially spoofed source address to reflect.
	if d := decode(t, resp); d.id != 0x1234 || d.questions != 1 ||
		len(d.answers) != 1 || len(d.additional) != 0 {
		t.Fatalf("legacy id/questions/answers/additional = %#x/%d/%d/%d",
			d.id, d.questions, len(d.answers), len(d.additional))
	}
}

func TestKnownAnswerSuppression(t *testing.T) {
	a, _ := testAdvertiser()
	name := []string{"_agentic", "_tcp", "local"}
	// Querier already holds the PTR with plenty of TTL: no reply.
	q := buildQuery(0, name, typePTR, false, []record{a.ptr}, ttlSeconds)
	if resp, _ := a.handleQuery(q, src5353); resp != nil {
		t.Fatal("known answer was not suppressed")
	}
	// With a nearly-expired copy it must be answered again.
	other := &net.UDPAddr{IP: net.ParseIP("192.168.1.23"), Port: 5353}
	q = buildQuery(0, name, typePTR, false, []record{a.ptr}, 10)
	if resp, _ := a.handleQuery(q, other); resp == nil {
		t.Fatal("stale known answer wrongly suppressed the reply")
	}
}

func TestQueriesRateLimitedPerIP(t *testing.T) {
	a, _ := testAdvertiser()
	q := buildQuery(0, []string{"_agentic", "_tcp", "local"}, typePTR, false, nil, 0)
	if resp, _ := a.handleQuery(q, src5353); resp == nil {
		t.Fatal("first query unanswered")
	}
	if resp, _ := a.handleQuery(q, src5353); resp != nil {
		t.Fatal("repeat query within the interval was not rate-limited")
	}
	// Rotating the source port, or asking a different question,
	// does not evade the limit: the key is the IP only.
	rotated := &net.UDPAddr{IP: src5353.IP, Port: 53123}
	if resp, _ := a.handleQuery(q, rotated); resp != nil {
		t.Fatal("same IP from another port was not rate-limited")
	}
	srvQ := buildQuery(0, []string{"agentic on test-mac", "_agentic", "_tcp", "local"}, typeSRV, false, nil, 0)
	if resp, _ := a.handleQuery(srvQ, src5353); resp != nil {
		t.Fatal("different question from same IP was not rate-limited")
	}
	// A different IP is unaffected.
	other := &net.UDPAddr{IP: net.ParseIP("192.168.1.24"), Port: 5353}
	if resp, _ := a.handleQuery(q, other); resp == nil {
		t.Fatal("query from another IP was wrongly rate-limited")
	}
}

func TestRateLimitMapBoundedAndGlobalBucket(t *testing.T) {
	a, _ := testAdvertiser()
	now := time.Now()
	// A full map of unexpired entries refuses a new IP instead of
	// growing; expired entries are pruned to make room.
	for i := 0; i < maxRateEntries; i++ {
		a.lastResp[fmt.Sprintf("10.0.%d.%d", i/256, i%256)] = now
	}
	newIP := &net.UDPAddr{IP: net.ParseIP("192.168.1.30"), Port: 5353}
	if a.allowResponseAt(newIP, now) {
		t.Fatal("new IP admitted with a full rate-limit map")
	}
	if len(a.lastResp) != maxRateEntries {
		t.Fatalf("rate-limit map grew to %d, want bound %d", len(a.lastResp), maxRateEntries)
	}
	if !a.allowResponseAt(newIP, now.Add(responseMinInterval)) {
		t.Fatal("expired entries were not pruned for a new IP")
	}

	// The global bucket caps the total rate across distinct
	// (possibly spoofed) source IPs, then refills.
	a.lastResp = map[string]time.Time{}
	a.globalTokens = 1
	a.globalLast = now
	first := &net.UDPAddr{IP: net.ParseIP("192.168.1.31"), Port: 5353}
	second := &net.UDPAddr{IP: net.ParseIP("192.168.1.32"), Port: 5353}
	if !a.allowResponseAt(first, now) {
		t.Fatal("first response refused with a token available")
	}
	if a.allowResponseAt(second, now) {
		t.Fatal("global bucket did not cap a second distinct IP")
	}
	if !a.allowResponseAt(second, now.Add(time.Second)) {
		t.Fatal("global bucket did not refill")
	}
}

func TestAnnounceAndGoodbye(t *testing.T) {
	a, conn := testAdvertiser()
	if err := a.announce(); err != nil {
		t.Fatal(err)
	}
	if len(conn.writes) != 1 || conn.dsts[0].String() != "224.0.0.251:5353" {
		t.Fatalf("announce writes = %d dsts=%v", len(conn.writes), conn.dsts)
	}
	d := decode(t, conn.writes[0])
	if got := recordTypes(d.answers); len(got) != 4 {
		t.Fatalf("announcement records = %v, want PTR/SRV/TXT/A", got)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if !conn.closed || len(conn.writes) != 2 {
		t.Fatalf("close: closed=%v writes=%d", conn.closed, len(conn.writes))
	}
	d = decode(t, conn.writes[1])
	for _, r := range d.answers {
		if r.ttl != 0 {
			t.Fatalf("goodbye ttl = %d, want 0", r.ttl)
		}
	}
	if err := a.Close(); err != nil { // idempotent
		t.Fatal(err)
	}
}

func TestNames(t *testing.T) {
	if got := DefaultInstance("Samuels-MacBook-Pro.local"); got != "agentic on Samuels-MacBook-Pro" {
		t.Fatalf("DefaultInstance = %q", got)
	}
	if got := DefaultInstance(""); got != "agentic" {
		t.Fatalf("DefaultInstance empty = %q", got)
	}
	if got := DefaultHostLabel("Samuels-MacBook-Pro.local"); got != "agentic-samuels-macbook-pro" {
		t.Fatalf("DefaultHostLabel = %q", got)
	}
	if got := SanitiseInstance("  my.server  "); got != "my-server" {
		t.Fatalf("SanitiseInstance = %q", got)
	}
	long := SanitiseInstance(strings.Repeat("é", 40)) // 80 bytes
	if len(long) > 63 {
		t.Fatalf("instance label %d bytes > 63", len(long))
	}
}

func TestAdvertiseIPs(t *testing.T) {
	specific := &net.TCPAddr{IP: net.ParseIP("192.168.1.10"), Port: 8471}
	if ips := AdvertiseIPs(specific); len(ips) != 1 || ips[0].String() != "192.168.1.10" {
		t.Fatalf("specific bind ips = %v", ips)
	}
	v6 := &net.TCPAddr{IP: net.ParseIP("fd00::1"), Port: 8471}
	if ips := AdvertiseIPs(v6); len(ips) != 0 {
		t.Fatalf("IPv6-only bind must publish no IPv4, got %v", ips)
	}
	// Wildcard/loopback enumerate this machine's LAN addresses;
	// whatever they are, none may be loopback or link-local.
	for _, addr := range []*net.TCPAddr{
		{IP: net.IPv4zero, Port: 8471},
		{IP: net.ParseIP("127.0.0.1"), Port: 8471},
	} {
		for _, ip := range AdvertiseIPs(addr) {
			if ip.To4() == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				t.Fatalf("bad advertised ip %v for %v", ip, addr)
			}
		}
	}
}
