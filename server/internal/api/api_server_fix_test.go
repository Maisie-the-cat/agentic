package api

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A live owner's lease is never taken over, however old the
// placeholder; an expired lease is.
func TestIdempotencyLeaseTakeoverRules(t *testing.T) {
	_, srv, _ := newRegressionServer(t)
	body := `{"title":"Leased"}`
	req := httptest.NewRequest("POST", "/api/v1/items", strings.NewReader(body))
	hash := requestHash(req, []byte(body))
	nowT := time.Now().UTC()
	// Placeholder created long ago but lease still live (heartbeat).
	if _, err := srv.DB.Exec(`INSERT INTO idempotency_keys
		(key,method,path,request_hash,status,created_at,owner_token,lease_expires_at)
		VALUES('k1','POST','/api/v1/items',?,0,?,'owner-a',?)`,
		hash, nowT.Add(-time.Hour).Format(time.RFC3339),
		nowT.Add(time.Minute).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	claimed, rec, err := srv.claimIdempotencyKey(context.Background(), "k1", req, hash, "owner-b")
	if err != nil || claimed || rec == nil || rec.owner != "owner-a" {
		t.Fatalf("live lease taken over: claimed=%v rec=%+v err=%v", claimed, rec, err)
	}
	// Expire the lease: takeover succeeds.
	if _, err := srv.DB.Exec(`UPDATE idempotency_keys SET lease_expires_at=?
		WHERE key='k1'`, nowT.Add(-time.Minute).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	claimed, _, err = srv.claimIdempotencyKey(context.Background(), "k1", req, hash, "owner-b")
	if err != nil || !claimed {
		t.Fatalf("expired lease not taken over: claimed=%v err=%v", claimed, err)
	}
	// The old owner finishing late must not overwrite the new claim.
	cw := &captureWriter{ResponseWriter: httptest.NewRecorder(), status: 201}
	cw.body.WriteString(`{"id":1}`)
	if err := srv.storeIdempotencyResponse(context.Background(), "k1", req, hash, "owner-a", cw); err == nil {
		t.Fatal("stale owner overwrote the new owner's claim")
	}
	var owner string
	var status int
	if err := srv.DB.QueryRow(`SELECT owner_token,status FROM idempotency_keys WHERE key='k1'`).
		Scan(&owner, &status); err != nil || owner != "owner-b" || status != 0 {
		t.Fatalf("claim after stale store: owner=%q status=%d err=%v", owner, status, err)
	}
}

func jpegSegment(marker byte, payload []byte) []byte {
	seg := []byte{0xff, marker, byte((len(payload) + 2) >> 8), byte(len(payload) + 2)}
	return append(seg, payload...)
}

func TestSanitizeJPEGStripsAppSegmentsEverywhere(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{255, 0, 0, 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	// APP13 (Photoshop IRB), APP2 (ICC), COM before the scan, and a
	// COM segment between scan data and EOI (progressive-style
	// inter-scan segment) — all must be stripped.
	evil := append([]byte{}, raw[:2]...)
	evil = append(evil, jpegSegment(0xed, []byte("Photoshop 3.0\x00SECRET-IRB"))...)
	evil = append(evil, jpegSegment(0xe2, []byte("ICC_PROFILE\x00SECRET-ICC"))...)
	evil = append(evil, jpegSegment(0xfe, []byte("SECRET-COMMENT"))...)
	evil = append(evil, raw[2:len(raw)-2]...)
	evil = append(evil, jpegSegment(0xfe, []byte("SECRET-AFTER-SCAN"))...)
	evil = append(evil, 0xff, 0xd9)
	out, err := sanitizeJPEG(evil)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"SECRET-IRB", "SECRET-ICC", "SECRET-COMMENT", "SECRET-AFTER-SCAN"} {
		if bytes.Contains(out, []byte(secret)) {
			t.Fatalf("%s survived JPEG sanitisation", secret)
		}
	}
	if _, _, err := image.Decode(bytes.NewReader(out)); err != nil {
		t.Fatalf("sanitized JPEG does not decode: %v", err)
	}
}

func pngChunk(typ string, payload []byte) []byte {
	var b bytes.Buffer
	var lb [4]byte
	binary.BigEndian.PutUint32(lb[:], uint32(len(payload)))
	b.Write(lb[:])
	b.WriteString(typ)
	b.Write(payload)
	binary.BigEndian.PutUint32(lb[:], crc32.ChecksumIEEE(append([]byte(typ), payload...)))
	b.Write(lb[:])
	return b.Bytes()
}

func TestSanitizePNGAllowlistAndAPNGFrames(t *testing.T) {
	// Insert unknown ancillary + XMP iTXt chunks before IEND.
	body := append([]byte{}, testPNG[:len(testPNG)-12]...)
	body = append(body, pngChunk("prVt", []byte("SECRET-PRIVATE"))...)
	body = append(body, pngChunk("iTXt", []byte("XML:com.adobe.xmp\x00SECRET-XMP"))...)
	body = append(body, testPNG[len(testPNG)-12:]...)
	out, err := sanitizePNG(body)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte("SECRET")) {
		t.Fatal("PNG metadata chunk survived")
	}
	// Unknown critical chunk: reject.
	body2 := append([]byte{}, testPNG[:len(testPNG)-12]...)
	body2 = append(body2, pngChunk("ABCD", []byte("x"))...)
	body2 = append(body2, testPNG[len(testPNG)-12:]...)
	if _, err := sanitizePNG(body2); err == nil {
		t.Fatal("unknown critical PNG chunk accepted")
	}
	// APNG frame larger than the 1x1 canvas: reject.
	fctl := make([]byte, 26)
	binary.BigEndian.PutUint32(fctl[4:8], 100) // width
	binary.BigEndian.PutUint32(fctl[8:12], 100)
	body3 := append([]byte{}, testPNG[:33]...) // sig + IHDR
	body3 = append(body3, pngChunk("acTL", []byte{0, 0, 0, 1, 0, 0, 0, 0})...)
	body3 = append(body3, pngChunk("fcTL", fctl)...)
	body3 = append(body3, testPNG[33:]...)
	if _, err := sanitizePNG(body3); err == nil {
		t.Fatal("APNG frame exceeding canvas accepted")
	}
}

func TestSanitizeGIFStripsExtensionsAndValidatesFrames(t *testing.T) {
	// 1x1 GIF with comment + XMP application extensions.
	gif := []byte("GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff")
	gif = append(gif, 0x21, 0xfe, 6)
	gif = append(gif, []byte("SECRET")...)
	gif = append(gif, 0x00)
	gif = append(gif, 0x21, 0xff, 11)
	gif = append(gif, []byte("XMP DataXMP")...)
	gif = append(gif, 4)
	gif = append(gif, []byte("SECR")...)
	gif = append(gif, 0x00)
	// Image descriptor 1x1, LZW min code 2, one sub-block, trailer.
	gif = append(gif, 0x2c, 0, 0, 0, 0, 1, 0, 1, 0, 0, 2, 2, 0x44, 0x01, 0x00, 0x3b)
	out, err := sanitizeGIF(gif)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte("SECRET")) || bytes.Contains(out, []byte("XMP")) {
		t.Fatal("GIF extension metadata survived")
	}
	// Frame wider than the logical screen: reject.
	bad := append([]byte{}, gif...)
	// Locate image descriptor and widen it.
	for i, b := range bad {
		if b == 0x2c && i+9 < len(bad) {
			bad[i+5] = 100
			break
		}
	}
	if _, err := sanitizeGIF(bad); err == nil {
		t.Fatal("GIF frame exceeding screen accepted")
	}
}

func webpChunk(fourCC string, payload []byte) []byte {
	var b bytes.Buffer
	b.WriteString(fourCC)
	var lb [4]byte
	binary.LittleEndian.PutUint32(lb[:], uint32(len(payload)))
	b.Write(lb[:])
	b.Write(payload)
	if len(payload)%2 == 1 {
		b.WriteByte(0)
	}
	return b.Bytes()
}

func riffWebP(chunks ...[]byte) []byte {
	var body bytes.Buffer
	body.WriteString("WEBP")
	for _, c := range chunks {
		body.Write(c)
	}
	var out bytes.Buffer
	out.WriteString("RIFF")
	var lb [4]byte
	binary.LittleEndian.PutUint32(lb[:], uint32(body.Len()))
	out.Write(lb[:])
	out.Write(body.Bytes())
	return out.Bytes()
}

func TestSanitizeWebPAllowlistAndAnimFrames(t *testing.T) {
	vp8l := webpChunk("VP8L", []byte{0x2f, 0, 0, 0, 0, 0, 0, 0, 0})
	data := riffWebP(vp8l,
		webpChunk("EXIF", []byte("SECRET-EXIF")),
		webpChunk("XMP ", []byte("SECRET-XMP")),
		webpChunk("ICCP", []byte("SECRET-ICC")),
		webpChunk("zzzz", []byte("SECRET-UNKNOWN")))
	out, err := sanitizeWebP(data)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte("SECRET")) {
		t.Fatal("WebP metadata/unknown chunk survived")
	}
	// Animated: VP8X canvas 1x1, ANMF frame claiming 10x10.
	vp8x := make([]byte, 10)
	vp8x[0] = 0x02 // animation flag
	anim := webpChunk("ANIM", []byte{0, 0, 0, 0, 0, 0})
	anmfPayload := make([]byte, 16)
	anmfPayload[6] = 9 // width-1 = 9
	anmfPayload[9] = 9 // height-1 = 9
	anmf := webpChunk("ANMF", append(anmfPayload, vp8l...))
	bad := riffWebP(webpChunk("VP8X", vp8x), anim, anmf)
	if _, err := sanitizeWebP(bad); err == nil {
		t.Fatal("WebP ANMF frame exceeding canvas accepted")
	}
}

func TestOptimisticConcurrencyAndAuthLimiterBuckets(t *testing.T) {
	ts, _ := newTestServer(t)
	item := createItem(t, ts, map[string]any{"title": "Versioned"})
	id := int64(item["id"].(float64))
	updated := item["updated_at"].(string)
	// Stale expected_updated_at: 409, item unchanged.
	status, data := do(t, ts, "PUT", "/api/v1/items/"+jsonNumber(id), testToken,
		map[string]any{"title": "Hijack", "expected_updated_at": "2000-01-01T00:00:00Z"})
	if status != 409 {
		t.Fatalf("stale PUT: %d %s", status, data)
	}
	// Current value: applies. Missing value (old clients): applies.
	status, data = do(t, ts, "PUT", "/api/v1/items/"+jsonNumber(id), testToken,
		map[string]any{"title": "Updated", "expected_updated_at": updated})
	if status != 200 {
		t.Fatalf("current-version PUT: %d %s", status, data)
	}
	status, _ = do(t, ts, "PUT", "/api/v1/items/"+jsonNumber(id), testToken,
		map[string]any{"title": "No Version"})
	if status != 200 {
		t.Fatalf("unversioned PUT: %d", status)
	}

	// A success must not clear another token's failures from the
	// same (NAT) IP.
	l := &authLimiter{failures: map[string][]time.Time{}}
	nowT := time.Now()
	for i := 0; i < authFailLimit; i++ {
		l.recordFailure(net.IPv4(203, 0, 113, 1).String(), nowT, "attackerfp")
	}
	l.recordSuccess(net.IPv4(203, 0, 113, 1).String(), "legitfp")
	if !l.limited(net.IPv4(203, 0, 113, 1).String(), nowT, "attackerfp") {
		t.Fatal("success cleared attacker's failures on shared IP")
	}
}

func TestHealthCacheAndExportHeaders(t *testing.T) {
	ts, srv, _ := newRegressionServer(t)
	status, _ := do(t, ts, "GET", "/api/v1/health", "", nil)
	if status != 200 {
		t.Fatalf("health: %d", status)
	}
	// Break the database; within the cache window health must
	// still answer from cache instead of querying.
	srv.DB.Close()
	status, _ = do(t, ts, "GET", "/api/v1/health", "", nil)
	if status != 200 {
		t.Fatalf("cached health: %d", status)
	}

	ts2, _ := newTestServer(t)
	createItem(t, ts2, map[string]any{"title": "Exported", "tags": []string{"b-tag", "a-tag"}})
	status, hdr, data := doHeaders(t, ts2, "GET", "/api/v1/export", authHeaders(), nil)
	if status != 200 || hdr.Get("X-Agentic-Reimportable") != "true" {
		t.Fatalf("export headers: %d reimportable=%q", status, hdr.Get("X-Agentic-Reimportable"))
	}
	var doc ExportDoc
	mustJSON(t, data, &doc)
	if len(doc.Items) != 1 || len(doc.Items[0].Tags) != 2 ||
		doc.Items[0].Tags[0] != "a-tag" || doc.Items[0].Tags[1] != "b-tag" {
		t.Fatalf("export tags missing/out of order: %+v", doc.Items)
	}
	_ = http.StatusOK
}
